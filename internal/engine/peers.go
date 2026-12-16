package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/relayclient"
)

// Other accounts' device chains (PROTOCOL.md §5.7).
//
// A shared project's entries are signed by the machines of several
// accounts. Each account's chain proves itself from its account ID (the
// hash of its genesis), so this machine can fetch a teammate's chain from
// the relay and verify it without trusting the relay. Which accounts count
// is a separate question: the owner of a shared vault must be one this
// account accepted an invite from, and other accounts must be on the
// owner's signed member list (team.go).

// peerSet holds the verified chains of other accounts.
type peerSet struct {
	once   sync.Once
	mu     sync.Mutex
	chains map[string]*devicechain.State
}

func (p *peerSet) get(account string) *devicechain.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.chains[account]
}

func (p *peerSet) set(st *devicechain.State) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.chains == nil {
		p.chains = map[string]*devicechain.State{}
	}
	p.chains[st.AccountID] = st
}

func (p *peerSet) all() []*devicechain.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*devicechain.State, 0, len(p.chains))
	for _, st := range p.chains {
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b *devicechain.State) int {
		if a.AccountID < b.AccountID {
			return -1
		}
		return 1
	})
	return out
}

// chains is this account's chain and every teammate's this machine knows.
func (e *Engine) chains() devicechain.Set {
	e.peers.once.Do(e.loadSavedPeers)
	return append(devicechain.Set{e.Chain}, e.peers.all()...)
}

// loadSavedPeers verifies the teammates' chains saved on this machine, so
// their entries verify offline. The relay's newer copies replace them as
// they are fetched.
func (e *Engine) loadSavedPeers() {
	ps, err := e.Home.Peers()
	if err != nil {
		return
	}
	for _, p := range ps {
		if p.Account == e.Config.AccountID || e.peers.get(p.Account) != nil {
			continue
		}
		if st, err := devicechain.VerifyExtends(p.Links, p.Checkpoint); err == nil {
			e.peers.set(st)
		}
	}
}

// learnMembers fetches the chains of a team project's members this machine
// hasn't verified yet, so Access knows their machines.
func (e *Engine) learnMembers(ctx context.Context, v *Vault, fresh bool) error {
	for _, a := range v.accounts() {
		if a == e.Config.AccountID || (!fresh && e.peers.get(a) != nil) {
			continue
		}
		if _, err := e.loadPeer(ctx, a); isNotFound(err) || isForbidden(err) {
			continue // no such account, or the relay doesn't serve the vault to it
		} else if err != nil {
			return err
		}
	}
	return nil
}

// chains are the chains this machine knows, those of v's accounts first, in
// the order they came in: a device someone added to their account that is
// also on an earlier one's counts as the earlier one's.
func (v *Vault) chains() devicechain.Set {
	all := v.e.chains()
	out := make(devicechain.Set, 0, len(all))
	for _, a := range v.accounts() {
		if st := all.Account(a); st != nil && !slices.Contains(out, st) {
			out = append(out, st)
		}
	}
	for _, st := range all {
		if !slices.Contains(out, st) {
			out = append(out, st)
		}
	}
	return out
}

// accountOf returns the account a device in v is or was on ("" if unknown).
func (v *Vault) accountOf(deviceID string) string {
	if st, ok := v.chains().ChainOf(deviceID); ok {
		return st.AccountID
	}
	return ""
}

// accountOf returns the account a device is or was on ("" if unknown).
func (e *Engine) accountOf(deviceID string) string {
	if st, ok := e.chains().ChainOf(deviceID); ok {
		return st.AccountID
	}
	return ""
}

// ErrNotTrusted: a vault is shared by an account this one never accepted an
// invite from. It is ignored rather than trusted as one of your projects.
var ErrNotTrusted = errors.New("shared by an account you didn't accept an invite from")

// loadPeer fetches an account's chain and verifies it, extending the last
// one this machine saw so the relay can't roll it back. Offline, it uses the
// saved copy.
func (e *Engine) loadPeer(ctx context.Context, account string) (*devicechain.State, error) {
	if account == e.Config.AccountID {
		return e.Chain, nil
	}
	saved, err := e.Home.LoadPeer(account)
	if err != nil {
		return nil, err
	}
	pinned := saved != nil && len(saved.Links) > 0 // named before its chain was seen
	links, err := e.Client.ChainOf(ctx, account)
	if relayclient.IsUnreachable(err) && pinned {
		st, verr := devicechain.VerifyExtends(saved.Links, saved.Checkpoint)
		if verr != nil {
			return nil, fmt.Errorf("%w: saved chain of %s: %v", ErrChainInvalid, short(account), verr)
		}
		e.peers.set(st)
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	var st *devicechain.State
	if pinned {
		st, err = devicechain.VerifyExtends(links, saved.Checkpoint)
	} else {
		st, err = devicechain.Verify(links, account)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: chain of %s: %v", ErrChainInvalid, short(account), err)
	}
	if saved == nil {
		saved = &home.Peer{Account: account}
	}
	if saved.Checkpoint != st.Checkpoint() || len(saved.Links) != len(links) {
		saved.Links, saved.Checkpoint = links, st.Checkpoint()
		if err := e.Home.SavePeer(saved); err != nil {
			return nil, err
		}
	}
	e.peers.set(st)
	return st, nil
}

// knownOwner returns the account a vault belongs to as far as this machine
// knows, and whether that's settled: it opened the vault before, or accepted
// an invite to it. Otherwise it's a team's word.
func (e *Engine) knownOwner(vaultID string) (owner string, sure bool) {
	if o := e.Config.Owners[vaultID]; o != "" {
		return o, true
	}
	if _, ok := e.Config.Vaults[vaultID]; ok {
		return e.Config.AccountID, true // from before every owner was kept
	}
	return e.Config.TeamProjects[vaultID].Owner, false
}

// keepOwner settles whose vault v is, the first time it's opened.
func (e *Engine) keepOwner(v *Vault) error {
	if v.head.Seq == 0 || e.Config.Owners[v.ID] != "" {
		return nil
	}
	if e.Config.Owners == nil {
		e.Config.Owners = map[string]string{}
	}
	e.Config.Owners[v.ID] = v.owner()
	return e.Home.SaveConfig(e.Config)
}

// trustsOwner reports whether a vault owned by account may be one of this
// account's projects: its own, or one an inviter shared with it.
func (e *Engine) trustsOwner(account string) bool {
	if account == "" || account == e.Config.AccountID {
		return true
	}
	p, err := e.Home.LoadPeer(account)
	return err == nil && p != nil && p.Inviter
}

// PeerName returns what an account was called when it was pinned.
func (e *Engine) PeerName(account string) string {
	if account == e.Config.AccountID {
		return ""
	}
	if p, err := e.Home.LoadPeer(account); err == nil && p != nil && p.Name != "" {
		return p.Name
	}
	return short(account)
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// learnAccounts loads the chains of every account the relay lists for a
// vault, and the admin who invited this account to it.
func (e *Engine) learnAccounts(ctx context.Context, vaultID string) error {
	accounts, err := e.Client.Members(ctx, vaultID)
	if err != nil {
		return err
	}
	if a := e.Config.InvitedBy[vaultID]; a != "" {
		accounts = append(accounts, a)
	}
	for _, a := range accounts {
		if a == e.Config.AccountID {
			continue
		}
		if _, err := e.loadPeer(ctx, a); err != nil {
			return err
		}
	}
	return nil
}
