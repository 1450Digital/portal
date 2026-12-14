// Package pairing adds a machine to an account with a short code like
// 7-guitar-ocean (docs/PROTOCOL.md §8). The number is a public slot on the
// relay; the two words are a one-time password for a CPace PAKE, so the
// relay, which carries every message, can neither learn the words offline
// nor sit in the middle: a wrong guess just makes the pairing fail.
//
// This package is transport-free: it turns the four pairing messages into
// bytes and back. The relay mailbox carries them (internal/relay).
package pairing

import (
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"filippo.io/cpace"

	pcrypto "github.com/1450digital/portal/internal/crypto"
)

// Errors.
var (
	ErrBadCode   = errors.New("pairing: not a pairing code (expected something like 7-guitar-ocean)")
	ErrWrongCode = errors.New("pairing: the codes don't match (mistyped, or someone interfered); start again")
	ErrMalformed = errors.New("pairing: malformed message")
)

const (
	// MaxNameplate bounds the public slot number.
	MaxNameplate = 999

	idJoiner   = "portal joiner"
	idApprover = "portal approver"
	adLabel    = "portal/v1/pair"
	sessionLen = 16
)

// Code is a pairing code: a public nameplate and a two-word secret.
type Code struct {
	Nameplate int
	Words     [2]string
}

func (c Code) String() string {
	return strconv.Itoa(c.Nameplate) + "-" + c.Words[0] + "-" + c.Words[1]
}

func (c Code) password() string { return password(c.Words) }

func password(w [2]string) string { return w[0] + "-" + w[1] }

// NewWords picks the secret half of a code.
func NewWords() ([2]string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return [2]string{}, err
	}
	return [2]string{wordlist[b[0]], wordlist[b[1]]}, nil
}

// ParseCode accepts "7-guitar-ocean", "7 guitar ocean", any case.
func ParseCode(s string) (Code, error) {
	f := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(s)), func(r rune) bool { return r == '-' || r == ' ' })
	if len(f) != 3 {
		return Code{}, ErrBadCode
	}
	n, err := strconv.Atoi(f[0])
	if err != nil || n < 1 || n > MaxNameplate {
		return Code{}, ErrBadCode
	}
	c := Code{Nameplate: n, Words: [2]string{f[1], f[2]}}
	for _, w := range c.Words {
		if !isWord(w) {
			return Code{}, fmt.Errorf("%w: %q is not a pairing word", ErrBadCode, w)
		}
	}
	return c, nil
}

func isWord(w string) bool {
	for _, x := range wordlist {
		if x == w {
			return true
		}
	}
	return false
}

// NewSessionID returns the random session ID the joiner registers with the relay.
func NewSessionID() ([]byte, error) {
	b := make([]byte, sessionLen)
	_, err := rand.Read(b)
	return b, err
}

// context binds the PAKE to the session. The nameplate is not bound: the
// joiner only learns it from the relay after sending msgA, and it is just a
// routing slot; the random session ID is what ties the two sides together.
func context(session []byte) *cpace.ContextInfo {
	return cpace.NewContextInfo(idJoiner, idApprover, pcrypto.Enc(adLabel, session))
}

func aad(slot string, session []byte) []byte { return pcrypto.Enc(adLabel, slot, session) }

// keys are the per-direction secrets derived from the PAKE output.
type keys struct {
	confirm, joiner, approver []byte
}

func deriveKeys(k []byte) (*keys, error) {
	var ks keys
	for _, d := range []struct {
		dst  *[]byte
		info string
	}{{&ks.confirm, "portal/v1/pair/confirm"}, {&ks.joiner, "portal/v1/pair/joiner"}, {&ks.approver, "portal/v1/pair/approver"}} {
		v, err := hkdf.Expand(sha256.New, k, d.info, 32)
		if err != nil {
			return nil, err
		}
		*d.dst = v
	}
	return &ks, nil
}

// Request is what the joining machine asks for, sent encrypted under the
// PAKE key, so it is authenticated by the words.
type Request struct {
	Device   pcrypto.DevicePublic `json:"device"`
	Hostname string               `json:"hostname"`
	OS       string               `json:"os"`
	Arch     string               `json:"arch"`
	Mode     string               `json:"mode"` // "files" or "inject"
}

// Reply is the trusted machine's answer, also under the PAKE key.
type Reply struct {
	Approved  bool   `json:"approved"`
	AccountID string `json:"account_id,omitempty"`
	Approver  string `json:"approver,omitempty"`
	Projects  int    `json:"projects,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Mode, if set, is how the approver decided secrets reach the new
	// machine ("files" or "inject"), overriding what it asked for.
	Mode string `json:"mode,omitempty"`
}

// Joiner is the new machine's side.
type Joiner struct {
	session []byte
	state   *cpace.State
	keys    *keys
}

// StartJoin begins pairing with the secret words. Send msgA to the relay when
// opening the session; the relay answers with the nameplate to display.
func StartJoin(words [2]string, session []byte) (*Joiner, []byte, error) {
	msgA, st, err := cpace.Start(password(words), context(session))
	if err != nil {
		return nil, nil, err
	}
	return &Joiner{session: session, state: st}, msgA, nil
}

// HandleApprover processes the approver's first message (msgB plus key
// confirmation) and returns the encrypted request to send back. If the
// codes differ, it fails here, before revealing anything.
func (j *Joiner) HandleApprover(b1 []byte, req Request) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	return j.HandleApproverBody(b1, body)
}

// HandleApproverBody is HandleApprover with any message: what an invite
// sends (invite.go).
func (j *Joiner) HandleApproverBody(b1, body []byte) ([]byte, error) {
	if len(b1) != 32+32 {
		return nil, ErrMalformed
	}
	k, err := j.state.Finish(b1[:32])
	if err != nil {
		return nil, ErrWrongCode
	}
	if j.keys, err = deriveKeys(k); err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(b1[32:], j.keys.confirm) != 1 {
		return nil, ErrWrongCode
	}
	return pcrypto.SealAEAD(j.keys.joiner, body, aad("a2", j.session))
}

// OpenReply decrypts the approver's verdict.
func (j *Joiner) OpenReply(b2 []byte) (Reply, error) {
	var r Reply
	pt, err := j.OpenReplyBody(b2)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(pt, &r); err != nil {
		return r, ErrMalformed
	}
	return r, nil
}

// OpenReplyBody decrypts the approver's answer.
func (j *Joiner) OpenReplyBody(b2 []byte) ([]byte, error) {
	if j.keys == nil {
		return nil, errors.New("pairing: reply before handshake")
	}
	pt, err := pcrypto.OpenAEAD(j.keys.approver, b2, aad("b2", j.session))
	if err != nil {
		return nil, ErrWrongCode
	}
	return pt, nil
}

// Approver is the trusted machine's side.
type Approver struct {
	session []byte
	keys    *keys
}

// Approve answers the joiner's PAKE message. Send b1 to the relay.
func Approve(code Code, session, msgA []byte) (*Approver, []byte, error) {
	msgB, k, err := cpace.Exchange(code.password(), context(session), msgA)
	if err != nil {
		return nil, nil, ErrMalformed
	}
	ks, err := deriveKeys(k)
	if err != nil {
		return nil, nil, err
	}
	return &Approver{session: session, keys: ks}, append(msgB, ks.confirm...), nil
}

// OpenRequest decrypts and checks the joiner's request. Failure means the
// joiner did not have the same code.
func (a *Approver) OpenRequest(a2 []byte) (Request, error) {
	var r Request
	pt, err := a.OpenRequestBody(a2)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(pt, &r); err != nil {
		return r, ErrMalformed
	}
	if err := r.Device.Validate(); err != nil {
		return r, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if r.Mode != "files" && r.Mode != "inject" {
		return r, fmt.Errorf("%w: unknown mode %q", ErrMalformed, r.Mode)
	}
	return r, nil
}

// OpenRequestBody decrypts the joiner's message.
func (a *Approver) OpenRequestBody(a2 []byte) ([]byte, error) {
	pt, err := pcrypto.OpenAEAD(a.keys.joiner, a2, aad("a2", a.session))
	if err != nil {
		return nil, ErrWrongCode
	}
	return pt, nil
}

// SealReply encrypts the verdict for the joiner.
func (a *Approver) SealReply(r Reply) ([]byte, error) {
	body, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return a.SealReplyBody(body)
}

// SealReplyBody encrypts any answer for the joiner.
func (a *Approver) SealReplyBody(body []byte) ([]byte, error) {
	return pcrypto.SealAEAD(a.keys.approver, body, aad("b2", a.session))
}
