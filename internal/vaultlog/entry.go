// Package vaultlog implements the signed, hash-linked vault log from
// docs/PROTOCOL.md §5.4. Both clients and the relay use it: clients to trust
// nothing the relay says, the relay to refuse garbage at the door.
package vaultlog

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
)

// Op is what an entry does.
type Op string

const (
	OpPut    Op = "put"
	OpDelete Op = "delete"
	OpRotate Op = "rotate"
)

const (
	entryVersion   uint64 = 1
	entryLabel            = "portal/v1/entry"
	entryHashLabel        = "portal/v1/entry-hash"
	entrySigCtx           = "entry"

	// MaxCiphertext is the largest ciphertext one entry may carry.
	MaxCiphertext = 4 << 20
)

// Verification errors. Every rejection wraps one of these.
var (
	ErrLinkage   = errors.New("vaultlog: entry does not follow its predecessor")
	ErrChainSeq  = errors.New("vaultlog: invalid chain_seq")
	ErrAuthor    = errors.New("vaultlog: author was not an active device")
	ErrSignature = errors.New("vaultlog: bad entry signature")
	ErrEpoch     = errors.New("vaultlog: invalid epoch")
	ErrShape     = errors.New("vaultlog: malformed entry")
)

// Entry is one signed write to a vault.
type Entry struct {
	VaultID     string `json:"vault_id"`
	Seq         uint64 `json:"seq"`
	Prev        []byte `json:"prev"`
	ChainSeq    uint64 `json:"chain_seq"`
	Epoch       uint64 `json:"epoch"`
	Op          Op     `json:"op"`
	BaseVersion uint64 `json:"base_version"`
	Ciphertext  []byte `json:"ciphertext"`
	AuthorID    string `json:"author_id"`
	IssuedAt    int64  `json:"issued_at"`
	Sig         []byte `json:"sig"`
}

// Body is the canonical encoding that the author signs.
func (e *Entry) Body() []byte {
	ch := sha256.Sum256(e.Ciphertext)
	return pcrypto.Enc(entryLabel, entryVersion, e.VaultID, e.Seq, e.Prev, e.ChainSeq,
		e.Epoch, string(e.Op), e.BaseVersion, ch[:], e.AuthorID, uint64(e.IssuedAt))
}

// Hash is entry_hash(e): it commits to the body and the signature.
func (e *Entry) Hash() []byte {
	h := sha256.New()
	h.Write([]byte(entryHashLabel))
	h.Write(e.Body())
	h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(e.Sig))))
	h.Write(e.Sig)
	return h.Sum(nil)
}

// Head is what a writer needs to know about the end of the log.
type Head struct {
	Seq      uint64
	Hash     []byte // 32 zero bytes for an empty log
	ChainSeq uint64
	Epoch    uint64 // 0 for an empty log
	// Account is the account of the last entry's author, if known.
	Account string
	// ChainSeqs is the newest chain_seq each author account has written at,
	// when the whole log was verified. Rule 2 holds per account: each
	// entry's chain_seq is on its author's own chain (PROTOCOL.md §5.7).
	ChainSeqs map[string]uint64
}

// minChainSeq is the lowest chain_seq an entry by account may carry.
func (h Head) minChainSeq(account string) uint64 {
	if h.ChainSeqs != nil {
		return h.ChainSeqs[account]
	}
	if h.Account == "" || h.Account == account {
		return h.ChainSeq
	}
	return 0
}

// EmptyHead is the head of a log with no entries.
func EmptyHead() Head { return Head{Hash: make([]byte, 32)} }

// HeadOf returns the head after e.
func HeadOf(e *Entry) Head {
	return Head{Seq: e.Seq, Hash: e.Hash(), ChainSeq: e.ChainSeq, Epoch: e.Epoch}
}

// Draft is an unsigned entry. Seal it with Sign.
type Draft struct {
	Op          Op
	Epoch       uint64
	BaseVersion uint64
	Ciphertext  []byte
}

// Sign builds and signs the entry that follows head. chainSeq must be the
// author's current verified chain head (PROTOCOL.md §5.4 rule 2). For put and
// delete the ciphertext must already be sealed at version head.Seq+1.
func Sign(author *pcrypto.DeviceKeys, vaultID string, head Head, chainSeq uint64, d Draft, now time.Time) Entry {
	e := Entry{
		VaultID:     vaultID,
		Seq:         head.Seq + 1,
		Prev:        head.Hash,
		ChainSeq:    chainSeq,
		Epoch:       d.Epoch,
		Op:          d.Op,
		BaseVersion: d.BaseVersion,
		Ciphertext:  d.Ciphertext,
		AuthorID:    author.ID(),
		IssuedAt:    now.Unix(),
	}
	e.Sig = author.Sign(entrySigCtx, e.Body())
	return e
}

// Verify checks e as the entry following head, against the verified device
// chains of the accounts that may write the vault (PROTOCOL.md §5.4, §5.7).
// On success it returns the new head.
func Verify(e *Entry, vaultID string, head Head, chains devicechain.Chains) (Head, error) {
	if e.VaultID != vaultID {
		return Head{}, fmt.Errorf("%w: entry belongs to another vault", ErrLinkage)
	}
	if e.Seq != head.Seq+1 || len(e.Prev) != 32 || string(e.Prev) != string(head.Hash) {
		return Head{}, ErrLinkage
	}
	chain, ok := chains.ChainOf(e.AuthorID)
	if !ok {
		return Head{}, ErrAuthor
	}
	if e.ChainSeq < head.minChainSeq(chain.AccountID) || e.ChainSeq > chain.Seq {
		return Head{}, ErrChainSeq
	}
	author, ok := chain.ActiveAt(e.AuthorID, e.ChainSeq)
	if !ok {
		return Head{}, ErrAuthor
	}
	if !pcrypto.Verify(author.SignPub, entrySigCtx, e.Body(), e.Sig) {
		return Head{}, ErrSignature
	}
	if err := checkShape(e, head); err != nil {
		return Head{}, err
	}
	next := HeadOf(e)
	next.Account = chain.AccountID
	next.ChainSeqs = map[string]uint64{}
	for a, n := range head.ChainSeqs {
		next.ChainSeqs[a] = n
	}
	next.ChainSeqs[chain.AccountID] = e.ChainSeq
	return next, nil
}

func checkShape(e *Entry, head Head) error {
	if len(e.Ciphertext) > MaxCiphertext {
		return fmt.Errorf("%w: ciphertext over %d bytes", ErrShape, MaxCiphertext)
	}
	switch e.Op {
	case OpRotate:
		if head.Seq == 0 {
			return fmt.Errorf("%w: a log cannot start with rotate", ErrEpoch)
		}
		if e.Epoch != head.Epoch+1 {
			return fmt.Errorf("%w: rotate must move to epoch %d", ErrEpoch, head.Epoch+1)
		}
		if e.BaseVersion != 0 || len(e.Ciphertext) == 0 {
			return fmt.Errorf("%w: rotate carries the new epoch's grants and no base", ErrShape)
		}
	case OpPut, OpDelete:
		want := head.Epoch
		if head.Seq == 0 {
			want = 1
		}
		if e.Epoch != want {
			return fmt.Errorf("%w: got %d, want %d", ErrEpoch, e.Epoch, want)
		}
		if len(e.Ciphertext) == 0 {
			return fmt.Errorf("%w: %s needs a ciphertext", ErrShape, e.Op)
		}
		if e.BaseVersion >= e.Seq {
			return fmt.Errorf("%w: base_version must be an earlier entry", ErrShape)
		}
	default:
		return fmt.Errorf("%w: unknown op %q", ErrShape, e.Op)
	}
	return nil
}

// VerifyAll checks a whole log from the start and returns its head.
func VerifyAll(entries []Entry, vaultID string, chain devicechain.Chains) (Head, error) {
	h := EmptyHead()
	h.ChainSeqs = map[string]uint64{}
	for i := range entries {
		var err error
		if h, err = Verify(&entries[i], vaultID, h, chain); err != nil {
			return Head{}, fmt.Errorf("entry %d: %w", entries[i].Seq, err)
		}
	}
	return h, nil
}
