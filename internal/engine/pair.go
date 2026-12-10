package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"time"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
	"github.com/mohamed-aalabou/portal/internal/home"
	"github.com/mohamed-aalabou/portal/internal/pairing"
	"github.com/mohamed-aalabou/portal/internal/relayclient"
)

// Pairing errors.
var (
	ErrDeclined = errors.New("the other machine declined this pairing")
	ErrNoAnswer = errors.New("the other machine didn't answer in time; start again")
)

// Machine modes. An inject-only machine never writes secret files to disk:
// secrets reach programs only through `portal run`.
const (
	ModeFiles  = "files"
	ModeInject = "inject"
)

// approverWait bounds how long an approver waits for the joiner's request.
// The joiner is already waiting when the code is typed, so this is short.
const approverWait = 2 * time.Minute

// JoinOptions configure PairJoin.
type JoinOptions struct {
	Relay string
	Name  string
	Mode  string
	// ShowCode is called once the relay has assigned a nameplate.
	ShowCode func(code string)
}

// PairJoin adds this machine to an account with a pairing code
// (PROTOCOL.md §8): it shows a code, waits for a trusted machine to type it
// and approve, then verifies it is on the account's signed device list.
func PairJoin(ctx context.Context, h *home.Home, o JoinOptions) (*Engine, pairing.Reply, error) {
	var reply pairing.Reply
	if o.Mode == "" {
		o.Mode = ModeFiles
	}
	if o.Mode != ModeFiles && o.Mode != ModeInject {
		return nil, reply, fmt.Errorf("unknown machine mode %q", o.Mode)
	}
	switch cfg, err := h.LoadConfig(); {
	case err == nil && cfg.Approved:
		return nil, reply, fmt.Errorf("%w to account %s", ErrAlreadyIn, cfg.AccountID)
	case err != nil && !errors.Is(err, home.ErrNotLoggedIn):
		return nil, reply, err
	}
	cfg := &home.Config{Relay: o.Relay, Mode: o.Mode, Vaults: map[string]string{}}
	e, err := build(h, cfg, o.Name)
	if err != nil {
		return nil, reply, err
	}
	words, err := pairing.NewWords()
	if err != nil {
		return nil, reply, err
	}
	session, err := pairing.NewSessionID()
	if err != nil {
		return nil, reply, err
	}
	j, a1, err := pairing.StartJoin(words, session)
	if err != nil {
		return nil, reply, err
	}
	n, token, err := e.Client.OpenPairing(ctx, session, a1)
	if err != nil {
		return nil, reply, err
	}
	if o.ShowCode != nil {
		o.ShowCode(pairing.Code{Nameplate: n, Words: words}.String())
	}

	b1, err := e.Client.AwaitPairing(ctx, n, "b1", token)
	if err != nil {
		return nil, reply, waitErr(err)
	}
	host, _ := os.Hostname()
	a2, err := j.HandleApprover(b1, pairing.Request{
		Device: e.Device.Public(), Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH, Mode: o.Mode,
	})
	if err != nil {
		// Tell the approver at once rather than letting it time out. The
		// marker is not a valid ciphertext, so it fails the same way.
		_ = e.Client.PutPairing(ctx, n, "a2", token, []byte{0})
		return nil, reply, err
	}
	if err := e.Client.PutPairing(ctx, n, "a2", token, a2); err != nil {
		return nil, reply, err
	}
	b2, err := e.Client.AwaitPairing(ctx, n, "b2", token)
	if err != nil {
		return nil, reply, waitErr(err)
	}
	if reply, err = j.OpenReply(b2); err != nil {
		return nil, reply, err
	}
	if reply.Mode == ModeFiles || reply.Mode == ModeInject {
		cfg.Mode = reply.Mode
	}
	if !reply.Approved {
		if reply.Reason != "" {
			return nil, reply, fmt.Errorf("%w: %s", ErrDeclined, reply.Reason)
		}
		return nil, reply, ErrDeclined
	}
	if raw, err := pcrypto.DecodeID(reply.AccountID); err != nil || len(raw) != 32 {
		return nil, reply, fmt.Errorf("%w: approver sent a malformed account id", pairing.ErrMalformed)
	}

	// The reply is authenticated by the words, so this account is the one
	// the approver is on. Pin it, then let the signed chain prove we're in.
	cfg.AccountID = reply.AccountID
	cfg.DeviceName = e.Device.Public().Name
	if err := h.SaveConfig(cfg); err != nil {
		return nil, reply, err
	}
	e, err = Load(ctx, h)
	if errors.Is(err, ErrPending) {
		return nil, reply, fmt.Errorf("%w: approved, but this machine is not on the account's device list", ErrChainInvalid)
	}
	return e, reply, err
}

func waitErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrNoAnswer
	}
	return err
}

// JoinRequest is what the approver is asked to confirm.
type JoinRequest struct {
	pairing.Request
	// PeerIP is the joiner's address as the relay reports it: informative,
	// not authenticated.
	PeerIP string
}

// ApprovePairing answers a pairing code shown on another machine. confirm
// sees the joiner's authenticated request and decides. On approval the
// machine is added to the device chain and granted every project before the
// joiner is told.
func (e *Engine) ApprovePairing(ctx context.Context, code string, confirm func(JoinRequest) bool) (pcrypto.DevicePublic, int, error) {
	return e.ApprovePairingWith(ctx, code, func(r JoinRequest) Decision { return Decision{Approve: confirm(r)} })
}

// Decision is the approver's answer to a join request.
type Decision struct {
	Approve bool
	// Vaults limits which vaults the machine is granted (nil: all of them).
	Vaults []string
	// Mode overrides how secrets reach the machine ("": as it asked).
	Mode string
}

// ApprovePairingWith is ApprovePairing with a choice of projects and mode,
// as the desktop app offers.
func (e *Engine) ApprovePairingWith(ctx context.Context, code string, decide func(JoinRequest) Decision) (pcrypto.DevicePublic, int, error) {
	var none pcrypto.DevicePublic
	c, err := pairing.ParseCode(code)
	if err != nil {
		return none, 0, err
	}
	claim, err := e.Client.ClaimPairing(ctx, c.Nameplate)
	var apiErr *relayclient.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusNotFound:
			return none, 0, fmt.Errorf("no machine is waiting with code %d-… (codes expire after 10 minutes; check the number)", c.Nameplate)
		case http.StatusConflict:
			return none, 0, errors.New("this code was already answered; run `portal join` again for a new one")
		}
	}
	if err != nil {
		return none, 0, err
	}
	a, b1, err := pairing.Approve(c, claim.Session, claim.A1)
	if err != nil {
		return none, 0, err
	}
	if err := e.Client.PutPairing(ctx, c.Nameplate, "b1", claim.Token, b1); err != nil {
		return none, 0, err
	}
	wctx, cancel := context.WithTimeout(ctx, approverWait)
	a2, err := e.Client.AwaitPairing(wctx, c.Nameplate, "a2", claim.Token)
	cancel()
	if err != nil {
		return none, 0, waitErr(err)
	}
	req, err := a.OpenRequest(a2)
	if err != nil {
		return none, 0, err
	}
	answer := func(r pairing.Reply) error {
		b2, err := a.SealReply(r)
		if err != nil {
			return err
		}
		return e.Client.PutPairing(ctx, c.Nameplate, "b2", claim.Token, b2)
	}
	dec := decide(JoinRequest{Request: req, PeerIP: claim.PeerIP})
	if dec.Mode != "" && dec.Mode != ModeFiles && dec.Mode != ModeInject {
		dec.Approve = false
	}
	if !dec.Approve {
		if err := answer(pairing.Reply{Reason: "declined on " + e.Device.Public().Name}); err != nil {
			return req.Device, 0, err
		}
		return req.Device, 0, ErrDeclined
	}
	var only map[string]bool
	if dec.Vaults != nil {
		only = map[string]bool{}
		for _, v := range dec.Vaults {
			only[v] = true
		}
	}
	n, err := e.addDeviceTo(ctx, req.Device, only)
	if err != nil {
		_ = answer(pairing.Reply{Reason: "approval failed on " + e.Device.Public().Name})
		return req.Device, 0, err
	}
	return req.Device, n, answer(pairing.Reply{
		Approved: true, AccountID: e.Config.AccountID, Approver: e.Device.Public().Name, Projects: n, Mode: dec.Mode,
	})
}
