// Package engine is the client side of Portal: it binds this machine to an
// account, keeps a verified view of the device chain and vault logs, and
// syncs project files. The CLI (and later the daemon) are thin shells over it.
//
// Trust rule: nothing from the relay is used until it has been verified
// against the pinned account and the last verified chain checkpoint.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/keystore"
	"github.com/1450digital/portal/internal/relayclient"
)

// Errors the CLI turns into guidance.
var (
	ErrPending      = errors.New("this machine is waiting to be approved")
	ErrRemoved      = errors.New("this machine is no longer on the account: it was removed")
	ErrClock        = errors.New("the relay refuses this machine's requests because its clock is more than 5 minutes off: turn on automatic time")
	ErrAlreadyIn    = errors.New("already logged in")
	ErrChainInvalid = errors.New("SECURITY: the relay served a device list that does not verify")
)

// Engine is a logged-in machine.
type Engine struct {
	Home   *home.Home
	Config *home.Config
	Device *pcrypto.DeviceKeys
	Client *relayclient.Client
	Chain  *devicechain.State
	Now    func() time.Time
	// peers are teammates' verified chains (peers.go).
	peers peerSet
	// envAdmins are, per environment vault, its project's admins as this
	// machine last read them (envteam.go).
	envAdmins vouchers
	// listed is, per vault, the member list (its seq) the relay was last
	// seen to serve by, and granted the epoch whose grants this machine
	// last handed the relay (teamaccess.go).
	listed, granted map[string]uint64
	// invited are the accounts this one let into a vault itself, as
	// "vault/account": their machines take its word (mayKey).
	invited map[string]bool
	// Offline, if set, is why the relay couldn't be reached: the engine is
	// working from its verified local cache, which may be out of date.
	Offline error
}

// cmpOr returns a if it is non-nil, else b.
func cmpOr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// Load opens the logged-in machine and verifies the current device chain.
func Load(ctx context.Context, h *home.Home) (*Engine, error) {
	cfg, err := h.LoadConfig()
	if err != nil {
		return nil, err
	}
	e, err := build(h, cfg, "")
	if err != nil {
		return nil, err
	}
	if !cfg.Approved {
		if err := e.SyncChain(ctx); err != nil {
			if errors.Is(err, ErrRemoved) {
				return nil, ErrPending
			}
			return nil, err
		}
		cfg.Approved = true
		return e, h.SaveConfig(cfg)
	}
	return e, e.SyncChain(ctx)
}

func build(h *home.Home, cfg *home.Config, name string) (*Engine, error) {
	dev, err := loadOrCreateDevice(h, name, cfg.AccountID == "")
	if err != nil {
		return nil, err
	}
	c, err := relayclient.New(cfg.Relay, dev, cfg.AccountID)
	if err != nil {
		return nil, err
	}
	e := &Engine{Home: h, Config: cfg, Device: dev, Client: c, Now: time.Now}
	c.KnownOwner = e.knownOwner
	return e, nil
}

// loadOrCreateDevice returns this machine's keys, making them the first
// time. With rename (no account yet), keys an earlier sign-up made that the
// relay refused take the name asked for now: no signed record names them.
func loadOrCreateDevice(h *home.Home, name string, rename bool) (*pcrypto.DeviceKeys, error) {
	ks, err := h.Keystore()
	if err != nil {
		return nil, err
	}
	secret, err := ks.Load()
	if err == nil {
		dev, err := pcrypto.UnmarshalDeviceSecret(secret)
		if err != nil || !rename || name == "" || name == dev.Public().Name {
			return dev, err
		}
		if name == RecoveryKitName {
			return nil, fmt.Errorf("%q is reserved for recovery kits: pick another name with --name", name)
		}
		if dev, err = dev.Renamed(name); err != nil {
			return nil, err
		}
		return dev, ks.Save(dev.MarshalSecret())
	}
	if !errors.Is(err, keystore.ErrNotFound) {
		return nil, err
	}
	if name == "" {
		name = DefaultDeviceName()
	}
	if name == RecoveryKitName {
		return nil, fmt.Errorf("%q is reserved for recovery kits: pick another name with --name", name)
	}
	dev, err := pcrypto.GenerateDevice(name)
	if err != nil {
		return nil, err
	}
	if err := ks.Save(dev.MarshalSecret()); err != nil {
		return nil, err
	}
	return dev, nil
}

var nameSanitizer = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// DefaultDeviceName is the hostname, cleaned up.
func DefaultDeviceName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "machine"
	}
	h = strings.TrimSuffix(strings.TrimSuffix(h, ".local"), ".lan")
	return strings.ToLower(strings.Trim(nameSanitizer.ReplaceAllString(h, "-"), "-"))
}

// CreateAccount makes this machine the first device of a new account.
func CreateAccount(ctx context.Context, h *home.Home, relayURL, name, token string) (*Engine, error) {
	if cfg, err := h.LoadConfig(); err == nil {
		return nil, fmt.Errorf("%w to account %s", ErrAlreadyIn, cfg.AccountID)
	}
	cfg := &home.Config{Relay: relayURL, Vaults: map[string]string{}}
	e, err := build(h, cfg, name)
	if err != nil {
		return nil, err
	}
	g := devicechain.Genesis(e.Device, e.Now())
	acct, err := e.Client.CreateAccount(ctx, g, token)
	if err != nil {
		return nil, err
	}
	cfg.AccountID, cfg.DeviceName, cfg.Approved = acct, e.Device.Public().Name, true
	if err := e.SyncChain(ctx); err != nil {
		return nil, err
	}
	return e, nil
}

// Join binds this machine to an existing account. It returns the device
// card to approve on a trusted machine; e is nil until approval.
func Join(ctx context.Context, h *home.Home, relayURL, account, name string) (e *Engine, card string, err error) {
	if raw, err := pcrypto.DecodeID(account); err != nil || len(raw) != 32 {
		return nil, "", fmt.Errorf("%q is not an account id", account)
	}
	cfg, err := h.LoadConfig()
	switch {
	case err == nil && cfg.AccountID != account:
		return nil, "", fmt.Errorf("%w to account %s", ErrAlreadyIn, cfg.AccountID)
	case err == nil && cfg.Relay != relayURL:
		return nil, "", fmt.Errorf("%w via relay %s", ErrAlreadyIn, cfg.Relay)
	case errors.Is(err, home.ErrNotLoggedIn):
		cfg = &home.Config{Relay: relayURL, AccountID: account, Vaults: map[string]string{}}
	case err != nil:
		return nil, "", err
	}
	if e, err = build(h, cfg, name); err != nil {
		return nil, "", err
	}
	cfg.DeviceName = e.Device.Public().Name
	if err := h.SaveConfig(cfg); err != nil {
		return nil, "", err
	}
	card = Card(e.Device.Public())
	if e, err = Load(ctx, h); errors.Is(err, ErrPending) {
		return nil, card, nil
	}
	return e, card, err
}

// SyncChain fetches the device chain and accepts it only if it verifies
// against the pinned account and extends the last checkpoint.
func (e *Engine) SyncChain(ctx context.Context) error {
	links, err := e.Client.Chain(ctx)
	if relayclient.IsUnreachable(err) && e.Config.Approved {
		return e.offlineChain(err)
	}
	if err != nil {
		switch {
		case relayclient.IsRemoved(err):
			return ErrRemoved
		case relayclient.IsStale(err):
			return ErrClock
		}
		return err
	}
	e.Offline = nil
	var st *devicechain.State
	if cp := e.Config.Checkpoint; cp != nil {
		st, err = devicechain.VerifyExtends(links, *cp)
	} else {
		st, err = devicechain.Verify(links, e.Config.AccountID)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrChainInvalid, err)
	}
	if _, ok := st.Device(e.Device.ID()); !ok {
		return ErrRemoved
	}
	e.Chain = st
	cp := st.Checkpoint()
	if e.Config.Checkpoint == nil || *e.Config.Checkpoint != cp {
		if err := e.Home.SaveChain(links); err != nil {
			return err
		}
		e.Config.Checkpoint = &cp
		return e.Home.SaveConfig(e.Config)
	}
	if cached, _ := e.Home.LoadChain(); len(cached) != len(links) {
		return e.Home.SaveChain(links)
	}
	return nil
}

// offlineChain uses the cached chain when the relay can't be reached. It is
// re-verified and must end exactly at the stored checkpoint.
func (e *Engine) offlineChain(cause error) error {
	links, err := e.Home.LoadChain()
	if err != nil || len(links) == 0 || e.Config.Checkpoint == nil {
		return cause
	}
	st, err := devicechain.VerifyExtends(links, *e.Config.Checkpoint)
	if err != nil || st.Checkpoint() != *e.Config.Checkpoint {
		return cause
	}
	if _, ok := st.Device(e.Device.ID()); !ok {
		return ErrRemoved
	}
	e.Chain = st
	e.Offline = cause
	return nil
}

const cardPrefix = "portal-device:"

// Card encodes a device's public identity for copy-paste approval.
func Card(d pcrypto.DevicePublic) string {
	return cardPrefix + pcrypto.EncodeID(pcrypto.Enc("portal/v1/card", d.ID, d.Name, d.SignPub, d.BoxPub))
}

// ParseCard decodes and validates a device card.
func ParseCard(s string) (pcrypto.DevicePublic, error) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(s), cardPrefix)
	if !ok {
		return pcrypto.DevicePublic{}, fmt.Errorf("not a device card (they start with %q)", cardPrefix)
	}
	b, err := pcrypto.DecodeID(raw)
	if err != nil {
		return pcrypto.DevicePublic{}, fmt.Errorf("device card is damaged: %w", err)
	}
	dec := pcrypto.NewDecoder(b)
	label := dec.Text()
	d := pcrypto.DevicePublic{ID: dec.Text(), Name: dec.Text(), SignPub: dec.Bytes(), BoxPub: dec.Bytes()}
	if err := dec.Finish(); err != nil || label != "portal/v1/card" {
		return pcrypto.DevicePublic{}, errors.New("device card is damaged")
	}
	if err := d.Validate(); err != nil {
		return pcrypto.DevicePublic{}, fmt.Errorf("device card does not verify: %w", err)
	}
	return d, nil
}

// AddDevice approves a device card: it signs the device onto the chain and
// hands it the key of every vault this machine can read.
func (e *Engine) AddDevice(ctx context.Context, card string) (pcrypto.DevicePublic, int, error) {
	d, err := ParseCard(card)
	if err != nil {
		return d, 0, err
	}
	n, err := e.addDevice(ctx, d)
	return d, n, err
}

// addDevice signs d onto the chain (if it isn't already) and grants it every
// vault. It returns how many projects d can now read.
func (e *Engine) addDevice(ctx context.Context, d pcrypto.DevicePublic) (int, error) {
	return e.addDeviceTo(ctx, d, nil)
}

// addDeviceTo is addDevice limited to the vaults in only (nil: all).
func (e *Engine) addDeviceTo(ctx context.Context, d pcrypto.DevicePublic, only map[string]bool) (int, error) {
	if _, ok := e.Chain.Device(d.ID); !ok {
		for attempt := 0; ; attempt++ {
			l, err := e.Chain.NewAdd(e.Device, d, e.Now())
			if err != nil {
				return 0, err
			}
			err = e.Client.AppendLink(ctx, l)
			if _, conflict := relayclient.IsConflict(err); conflict && attempt < 2 {
				if err := e.SyncChain(ctx); err != nil {
					return 0, err
				}
				continue
			}
			if err != nil {
				return 0, err
			}
			break
		}
		if err := e.SyncChain(ctx); err != nil {
			return 0, err
		}
	}
	return e.grant(ctx, d, only)
}

// grant gives d every vault this machine can open, or only the projects in
// only. Given only, d is recorded as left out of every other vault, the
// account vault included, so it doesn't get new projects and no later key
// rotation hands it one. It returns how many projects d got.
func (e *Engine) grant(ctx context.Context, d pcrypto.DevicePublic, only map[string]bool) (int, error) {
	vs, err := e.openVaults(ctx)
	if err != nil {
		return 0, err
	}
	// What this account was invited to has to be known to d as well. One
	// given chosen projects reads that in its copies of them, so there has
	// to be one, and never gets the key of an account vault made here.
	for _, v := range vs {
		if only[v.ID] && !v.Mine() && v.Kind == "" && !v.Deleted {
			if _, err := e.personalVault(ctx, v, true); err != nil {
				return 0, err
			}
		}
	}
	if vs, err = e.openVaults(ctx); err != nil {
		return 0, err
	}
	if err := e.shareTrust(ctx, vs, only == nil); err != nil {
		return 0, err
	}
	if vs, err = e.openVaults(ctx); err != nil {
		return 0, err
	}
	n, account := 0, false
	for _, v := range vs {
		account = account || v.Kind == kindAccount
		id := v.ID
		if v.Personal() {
			id = v.Shared // goes with its project
		}
		if v.IsEnvironment() {
			id = v.EnvOf // goes with its project
		}
		if only != nil && !only[id] {
			if err := v.setAccess(ctx, func(cur []string) []string {
				return slices.DeleteFunc(cur, func(id string) bool { return id == d.ID })
			}); err != nil {
				return n, err
			}
			continue
		}
		if v.IsEnvironment() {
			continue // its project gives it (GiveAccess)
		}
		if err := e.GiveAccess(ctx, v, d); err != nil {
			return n, err
		}
		if v.Kind == "" && !v.Deleted {
			n++
		}
	}
	if only != nil && !account {
		if err := e.SetGetsNewProjects(ctx, d, false); err != nil && !errors.Is(err, ErrLimited) {
			return n, err
		}
	}
	return n, nil
}
