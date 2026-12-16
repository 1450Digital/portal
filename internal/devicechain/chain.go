// Package devicechain implements the account device chain from
// docs/PROTOCOL.md §4: an append-only, hash-linked list of signed links that
// says which devices belong to an account. The relay stores it but cannot
// forge it; clients verify it end to end and refuse rollbacks and forks.
package devicechain

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
)

// Op is the kind of change a link makes.
type Op string

const (
	OpGenesis Op = "genesis"
	OpAdd     Op = "add"
	OpRevoke  Op = "revoke"
)

const (
	linkVersion   uint64 = 1
	linkLabel            = "portal/v1/link"
	linkHashLabel        = "portal/v1/link-hash"
	linkSigCtx           = "link"
)

// Verification errors. Every rejection wraps one of these.
var (
	ErrEmptyChain      = errors.New("devicechain: empty chain")
	ErrAccountMismatch = errors.New("devicechain: genesis does not match pinned account")
	ErrBadGenesis      = errors.New("devicechain: invalid genesis link")
	ErrBadLinkage      = errors.New("devicechain: link does not follow its predecessor")
	ErrBadSignature    = errors.New("devicechain: bad link signature")
	ErrUnknownSigner   = errors.New("devicechain: signer is not an active device")
	ErrInvalidSubject  = errors.New("devicechain: invalid subject device")
	ErrReAdd           = errors.New("devicechain: device was already added before")
	ErrNotActive       = errors.New("devicechain: revoked device is not active")
	ErrLastDevice      = errors.New("devicechain: cannot revoke the last active device")
	ErrUnknownOp       = errors.New("devicechain: unknown operation")
	ErrRollback        = errors.New("devicechain: chain is older than the trusted checkpoint")
	ErrFork            = errors.New("devicechain: chain diverges from the trusted checkpoint")
)

// Link is one signed change to the device set (PROTOCOL.md §4.1).
type Link struct {
	Seq      uint64               `json:"seq"`
	Prev     [32]byte             `json:"prev"`
	Op       Op                   `json:"op"`
	Subject  pcrypto.DevicePublic `json:"subject"`
	SignerID string               `json:"signer_id"`
	IssuedAt int64                `json:"issued_at"`
	Sig      []byte               `json:"sig"`
}

// Body is the canonical, signed encoding of the link.
func (l *Link) Body() []byte {
	return pcrypto.Enc(linkLabel, linkVersion, l.Seq, l.Prev[:], string(l.Op),
		l.Subject.Encode(), l.SignerID, uint64(l.IssuedAt))
}

// Hash is link_hash(l): it commits to the body and the signature.
func (l *Link) Hash() [32]byte {
	h := sha256.New()
	h.Write([]byte(linkHashLabel))
	h.Write(l.Body())
	h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(l.Sig))))
	h.Write(l.Sig)
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// AccountIDOf returns the account ID defined by a genesis link.
func AccountIDOf(genesis *Link) string {
	h := genesis.Hash()
	return pcrypto.EncodeID(h[:])
}

// Genesis creates the first link of a new account, self-signed by its first device.
func Genesis(first *pcrypto.DeviceKeys, now time.Time) Link {
	l := Link{
		Seq:      0,
		Op:       OpGenesis,
		Subject:  first.Public(),
		SignerID: first.ID(),
		IssuedAt: now.Unix(),
	}
	l.Sig = first.Sign(linkSigCtx, l.Body())
	return l
}

// Checkpoint is what a client persists after accepting a chain, so later
// chains can be checked for rollback and forks (PROTOCOL.md §4.4).
type Checkpoint struct {
	AccountID string   `json:"account_id"`
	Seq       uint64   `json:"seq"`
	Head      [32]byte `json:"head"`
}

// State is the verified result of a chain.
type State struct {
	AccountID string
	Seq       uint64
	Head      [32]byte
	active    map[string]pcrypto.DevicePublic
	history   map[string]*span // every device ever added
	// lastRevoke is the seq of the newest revoke link (0: none).
	lastRevoke uint64
}

// span records when a device was added and, if so, revoked.
type span struct {
	dev     pcrypto.DevicePublic
	added   uint64
	revoked uint64
	gone    bool
	// signed: the device signed a link of this chain, so it's really on it.
	signed bool
}

// Checkpoint returns the state to persist for future verification.
func (s *State) Checkpoint() Checkpoint {
	return Checkpoint{AccountID: s.AccountID, Seq: s.Seq, Head: s.Head}
}

// Device returns an active device by ID.
func (s *State) Device(id string) (pcrypto.DevicePublic, bool) {
	d, ok := s.active[id]
	return d, ok
}

// AddedAt returns the seq of the link that added a device (0: never added, or
// the genesis device).
func (s *State) AddedAt(id string) uint64 {
	if sp, ok := s.history[id]; ok {
		return sp.added
	}
	return 0
}

// Active returns the number of active devices.
func (s *State) Active() int { return len(s.active) }

// Devices returns the active devices in the order they were added.
func (s *State) Devices() []pcrypto.DevicePublic {
	out := make([]pcrypto.DevicePublic, 0, len(s.active))
	for _, d := range s.active {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return s.history[out[i].ID].added < s.history[out[j].ID].added })
	return out
}

// Ever returns a device that is or was on the chain, and the seq of the link
// that revoked it (0 while it is active). Grants signed by a since-revoked
// device stay checkable this way (PROTOCOL.md §5.1).
func (s *State) Ever(id string) (d pcrypto.DevicePublic, revokedAt uint64, ok bool) {
	sp, ok := s.history[id]
	if !ok {
		return pcrypto.DevicePublic{}, 0, false
	}
	if sp.gone {
		revokedAt = sp.revoked
	}
	return sp.dev, revokedAt, true
}

// Revoked returns the devices that were removed, oldest first.
func (s *State) Revoked() []pcrypto.DevicePublic {
	var out []pcrypto.DevicePublic
	for _, sp := range s.history {
		if sp.gone {
			out = append(out, sp.dev)
		}
	}
	sort.Slice(out, func(i, j int) bool { return s.history[out[i].ID].revoked < s.history[out[j].ID].revoked })
	return out
}

// LastRevoke is the seq of the newest revoke link, or 0. A vault whose
// current epoch began before it must rotate (PROTOCOL.md §5.3).
func (s *State) LastRevoke() uint64 { return s.lastRevoke }

// ActiveAt returns the device if it was active at chain sequence seq: added at
// or before seq and not revoked at or before seq. Used to check log entries
// written against an older chain head (PROTOCOL.md §5.4).
func (s *State) ActiveAt(id string, seq uint64) (pcrypto.DevicePublic, bool) {
	sp, ok := s.history[id]
	if !ok || seq > s.Seq || sp.added > seq || (sp.gone && sp.revoked <= seq) {
		return pcrypto.DevicePublic{}, false
	}
	return sp.dev, true
}

// Chains finds the verified chain a device is or was on. A *State is the
// chain of one account; a Set holds several, for vaults shared between
// accounts (PROTOCOL.md §5.7). Device IDs come from the device's keys, but an
// account can add a device that isn't its own: see Set.ChainOf.
type Chains interface {
	ChainOf(deviceID string) (*State, bool)
}

// ChainOf returns s if the device is or was on it.
func (s *State) ChainOf(id string) (*State, bool) {
	if _, ok := s.history[id]; ok {
		return s, true
	}
	return nil, false
}

// Set is several accounts' verified chains.
type Set []*State

// ChainOf returns the chain the device is or was on. Nothing asks a device
// before an account adds it, so it can be on several: the one it signed a
// link of is its own, and otherwise the first of the set counts.
func (cs Set) ChainOf(id string) (*State, bool) {
	var first *State
	for _, s := range cs {
		if sp, ok := s.history[id]; ok {
			if sp.signed {
				return s, true
			}
			if first == nil {
				first = s
			}
		}
	}
	return first, first != nil
}

// Account returns the chain of an account, or nil.
func (cs Set) Account(account string) *State {
	for _, s := range cs {
		if s.AccountID == account {
			return s
		}
	}
	return nil
}

// Verify checks a full chain against a pinned account ID (PROTOCOL.md §4.3).
func Verify(links []Link, accountID string) (*State, error) {
	if len(links) == 0 {
		return nil, ErrEmptyChain
	}
	g := &links[0]
	if g.Op != OpGenesis || g.Seq != 0 || g.Prev != [32]byte{} ||
		g.SignerID != g.Subject.ID {
		return nil, ErrBadGenesis
	}
	if err := g.Subject.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadGenesis, err)
	}
	if !pcrypto.Verify(g.Subject.SignPub, linkSigCtx, g.Body(), g.Sig) {
		return nil, fmt.Errorf("link 0: %w", ErrBadSignature)
	}
	if AccountIDOf(g) != accountID {
		return nil, ErrAccountMismatch
	}

	s := &State{
		AccountID: accountID,
		Seq:       0,
		Head:      g.Hash(),
		active:    map[string]pcrypto.DevicePublic{g.Subject.ID: g.Subject},
		history:   map[string]*span{g.Subject.ID: {dev: g.Subject, signed: true}},
	}
	for i := 1; i < len(links); i++ {
		if err := s.apply(&links[i]); err != nil {
			return nil, fmt.Errorf("link %d: %w", i, err)
		}
	}
	return s, nil
}

// VerifyExtends verifies a chain and additionally requires it to extend a
// previously trusted checkpoint: same account, at least as long, and with the
// checkpoint's head at the checkpoint's position.
func VerifyExtends(links []Link, trusted Checkpoint) (*State, error) {
	s, err := Verify(links, trusted.AccountID)
	if err != nil {
		return nil, err
	}
	if uint64(len(links)) <= trusted.Seq {
		return nil, ErrRollback
	}
	if links[trusted.Seq].Hash() != trusted.Head {
		return nil, ErrFork
	}
	return s, nil
}

func (s *State) apply(l *Link) error {
	if l.Seq != s.Seq+1 || l.Prev != s.Head {
		return ErrBadLinkage
	}
	signer, ok := s.active[l.SignerID]
	if !ok {
		return ErrUnknownSigner
	}
	if !pcrypto.Verify(signer.SignPub, linkSigCtx, l.Body(), l.Sig) {
		return ErrBadSignature
	}
	switch l.Op {
	case OpAdd:
		if err := l.Subject.Validate(); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidSubject, err)
		}
		if _, seen := s.history[l.Subject.ID]; seen {
			return ErrReAdd
		}
		s.active[l.Subject.ID] = l.Subject
		s.history[l.Subject.ID] = &span{dev: l.Subject, added: l.Seq}
	case OpRevoke:
		if !l.Subject.Equal(pcrypto.DevicePublic{ID: l.Subject.ID}) {
			return fmt.Errorf("%w: revoke carries only the device id", ErrInvalidSubject)
		}
		if _, ok := s.active[l.Subject.ID]; !ok {
			return ErrNotActive
		}
		if len(s.active) == 1 {
			return ErrLastDevice
		}
		delete(s.active, l.Subject.ID)
		s.history[l.Subject.ID].revoked, s.history[l.Subject.ID].gone = l.Seq, true
		s.lastRevoke = l.Seq
	case OpGenesis:
		return fmt.Errorf("%w: genesis after link 0", ErrBadLinkage)
	default:
		return ErrUnknownOp
	}
	s.history[l.SignerID].signed = true
	s.Seq = l.Seq
	s.Head = l.Hash()
	return nil
}

// NewAdd creates a link, signed by an active device, that adds subject.
// The caller appends it and re-verifies before trusting the new state.
func (s *State) NewAdd(signer *pcrypto.DeviceKeys, subject pcrypto.DevicePublic, now time.Time) (Link, error) {
	if err := subject.Validate(); err != nil {
		return Link{}, fmt.Errorf("%w: %v", ErrInvalidSubject, err)
	}
	return s.newLink(signer, OpAdd, subject, now)
}

// NewRevoke creates a link, signed by an active device, that revokes id.
func (s *State) NewRevoke(signer *pcrypto.DeviceKeys, id string, now time.Time) (Link, error) {
	return s.newLink(signer, OpRevoke, pcrypto.DevicePublic{ID: id}, now)
}

func (s *State) newLink(signer *pcrypto.DeviceKeys, op Op, subject pcrypto.DevicePublic, now time.Time) (Link, error) {
	if _, ok := s.active[signer.ID()]; !ok {
		return Link{}, ErrUnknownSigner
	}
	l := Link{
		Seq:      s.Seq + 1,
		Prev:     s.Head,
		Op:       op,
		Subject:  subject,
		SignerID: signer.ID(),
		IssuedAt: now.Unix(),
	}
	l.Sig = signer.Sign(linkSigCtx, l.Body())
	return l, nil
}
