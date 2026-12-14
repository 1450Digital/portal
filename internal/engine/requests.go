package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/1450digital/portal/internal/relayclient"
	"github.com/1450digital/portal/internal/relayproto"
)

// Asking for access (SYNC-RULES.md §4.9, PROTOCOL.md §8.4).
//
// The relay never learns project names, so it can't tell anyone who has a
// project. Instead, someone whose clone isn't on Portal for them asks the
// people they already share a project with: a signed message, sealed to
// each of their machines, naming the project. A machine whose account runs
// that project (its owner or an admin) keeps the request until someone
// there approves or declines it; everyone else drops it unread by people.
//
// Approving adds the asker as a member, like an accepted invite, and sends
// an answer naming the vault and its owner. The asker's machine takes the
// answer only for a project it asked about, and only once its person
// confirms who approved and whose project it is: a teammate could answer
// with a vault of their own.

const (
	kindAccessRequest = "portal-access-request"
	kindAccessAnswer  = "portal-access-answer"
	inboxSigContext   = "portal/v1/inbox"
	// requestTTL is how long a request or an ask stays open.
	requestTTL = 7 * 24 * time.Hour
)

type inboxMsg struct {
	Kind    string `json:"kind"`
	From    string `json:"from"`   // sender account
	Device  string `json:"device"` // sender machine
	To      string `json:"to"`     // recipient account
	At      int64  `json:"at"`
	Project string `json:"project"`
	Name    string `json:"name,omitempty"` // what the sender calls themself
	// Answers:
	Accepted  bool   `json:"accepted,omitempty"`
	Vault     string `json:"vault,omitempty"`
	Owner     string `json:"owner,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
	Role      string `json:"role,omitempty"`
}

type inboxEnvelope struct {
	Msg []byte `json:"msg"`
	Sig []byte `json:"sig"`
}

func inboxAAD(device string) []byte { return []byte("portal/v1/inbox\x00" + device) }

// sendInbox signs m and seals it to each machine of account to.
func (e *Engine) sendInbox(ctx context.Context, to string, m inboxMsg) error {
	st, err := e.loadPeer(ctx, to)
	if err != nil {
		return err
	}
	m.From, m.Device, m.To, m.At = e.Config.AccountID, e.Device.ID(), to, e.Now().Unix()
	body, _ := json.Marshal(m)
	env, _ := json.Marshal(inboxEnvelope{Msg: body, Sig: e.Device.Sign(inboxSigContext, body)})
	var items []relayproto.InboxItem
	for _, d := range st.Devices() {
		if IsRecoveryKit(d) {
			continue
		}
		sealed, err := pcrypto.SealTo(d.BoxPub, env, inboxAAD(d.ID))
		if err != nil {
			return err
		}
		items = append(items, relayproto.InboxItem{Device: d.ID, Data: sealed})
	}
	if len(items) == 0 {
		return nil
	}
	return e.Client.SendInbox(ctx, to, items)
}

// openInbox opens and checks a message: sealed to this machine, signed by
// an active machine of the account the relay says sent it, addressed to
// this account, and not stale.
func (e *Engine) openInbox(ctx context.Context, it relayproto.InboxItem) (*inboxMsg, error) {
	raw, err := e.Device.Open(it.Data, inboxAAD(e.Device.ID()))
	if err != nil {
		return nil, fmt.Errorf("unreadable message: %w", err)
	}
	var env inboxEnvelope
	var m inboxMsg
	if json.Unmarshal(raw, &env) != nil || json.Unmarshal(env.Msg, &m) != nil {
		return nil, errors.New("malformed message")
	}
	if m.From != it.From || m.To != e.Config.AccountID || m.From == e.Config.AccountID {
		return nil, errors.New("message isn't from whom it says, or not for this account")
	}
	if age := e.Now().Sub(time.Unix(m.At, 0)); age > requestTTL || age < -5*time.Minute {
		return nil, errors.New("stale message")
	}
	st, err := e.loadPeer(ctx, m.From)
	if err != nil {
		return nil, err
	}
	d, ok := st.Device(m.Device)
	if !ok || !pcrypto.Verify(d.SignPub, inboxSigContext, env.Msg, env.Sig) {
		return nil, errors.New("message isn't signed by one of the sender's machines")
	}
	return &m, nil
}

// ErrNoTeammates: there is no one to ask.
var ErrNoTeammates = errors.New("you don't share a project with anyone on Portal yet, so there's no one to ask: ask the project's owner to run `portal team invite`")

// AskAccess asks everyone this account shares a project with for
// projectID. It returns their names.
func (e *Engine) AskAccess(ctx context.Context, projectID, name string) ([]string, error) {
	vs, err := e.ReadableVaults(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		if v.Kind == "" && !v.Deleted && v.ProjectID == projectID {
			return nil, fmt.Errorf("you already have %s: run `portal pull` in your clone", projectID)
		}
	}
	peers, err := e.Home.Peers()
	if err != nil {
		return nil, err
	}
	var asked []string
	var lastErr error
	for _, p := range peers {
		if p.Account == e.Config.AccountID {
			continue
		}
		err := e.sendInbox(ctx, p.Account, inboxMsg{Kind: kindAccessRequest, Project: projectID, Name: strings.TrimSpace(name)})
		if isNotFound(err) {
			continue // no longer shares a project with this account
		}
		if err != nil {
			lastErr = err
			continue
		}
		asked = append(asked, cmp.Or(p.Name, short(p.Account)))
	}
	if len(asked) == 0 {
		return nil, cmp.Or(lastErr, ErrNoTeammates)
	}
	err = e.Home.UpdateRequests(func(reqs []home.AccessRequest, asks []home.Ask) ([]home.AccessRequest, []home.Ask) {
		asks = slices.DeleteFunc(asks, func(a home.Ask) bool { return a.Project == projectID })
		return reqs, append(asks, home.Ask{Project: projectID, At: e.Now()})
	})
	return asked, err
}

// AccessAnswer is a teammate's answer to this account's ask.
type AccessAnswer struct {
	ID        int64  `json:"id"`
	From      string `json:"from"`
	FromName  string `json:"from_name"`
	Project   string `json:"project"`
	Accepted  bool   `json:"accepted"`
	Vault     string `json:"vault,omitempty"`
	Owner     string `json:"owner,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
	Role      string `json:"role,omitempty"`
}

// Answers lists answers to this account's open asks. They aren't used
// until UseAnswer.
func (e *Engine) Answers(ctx context.Context) ([]AccessAnswer, error) {
	asks, err := e.Home.Asks()
	if err != nil {
		return nil, err
	}
	items, err := e.Client.Inbox(ctx)
	if err != nil {
		return nil, err
	}
	var out []AccessAnswer
	for _, it := range items {
		m, err := e.openInbox(ctx, it)
		if err != nil || m.Kind != kindAccessAnswer {
			continue
		}
		asked := slices.ContainsFunc(asks, func(a home.Ask) bool {
			return a.Project == m.Project && a.Answer == "" && e.Now().Sub(a.At) < requestTTL
		})
		if !asked {
			_ = e.Client.DeleteInbox(ctx, it.ID)
			continue
		}
		a := AccessAnswer{ID: it.ID, From: m.From, FromName: cmp.Or(m.Name, e.PeerName(m.From)), Project: m.Project, Accepted: m.Accepted}
		if m.Accepted {
			if !pairing.ValidAccount(m.Owner) || m.Vault == "" || (m.Role != RoleWriter && m.Role != RoleReader) {
				_ = e.Client.DeleteInbox(ctx, it.ID)
				continue
			}
			a.Vault, a.Owner, a.OwnerName, a.Role = m.Vault, m.Owner, m.OwnerName, m.Role
		}
		out = append(out, a)
	}
	return out, nil
}

// UseAnswer takes an approval: this account trusts the project's vault as
// the one it asked for. A declined answer is only marked.
func (e *Engine) UseAnswer(ctx context.Context, a AccessAnswer) error {
	if a.Accepted {
		if a.Owner == e.Config.AccountID {
			return errors.New("that answer names a project of your own")
		}
		if err := e.trustProject(a.Vault, a.Owner, a.OwnerName, a.From, a.FromName); err != nil {
			return err
		}
	}
	if err := e.Home.UpdateRequests(func(reqs []home.AccessRequest, asks []home.Ask) ([]home.AccessRequest, []home.Ask) {
		for i := range asks {
			if asks[i].Project == a.Project {
				asks[i].Answer, asks[i].By = "declined", a.FromName
				if a.Accepted {
					asks[i].Answer = "approved"
				}
			}
		}
		return reqs, asks
	}); err != nil {
		return err
	}
	return e.Client.DeleteInbox(ctx, a.ID)
}

// DropAnswer ignores an answer.
func (e *Engine) DropAnswer(ctx context.Context, a AccessAnswer) error {
	return e.Client.DeleteInbox(ctx, a.ID)
}

// CheckRequests reads new access requests for projects this account runs,
// and returns every one still waiting for an answer here.
func (e *Engine) CheckRequests(ctx context.Context) ([]home.AccessRequest, error) {
	items, err := e.Client.Inbox(ctx)
	if err != nil {
		return nil, err
	}
	var add []home.AccessRequest
	for _, it := range items {
		m, err := e.openInbox(ctx, it)
		if relayclient.IsUnreachable(err) {
			return nil, err
		}
		if err == nil && m.Kind == kindAccessAnswer {
			continue // for `portal team ask` on the machine that asked
		}
		if err == nil && m.Kind == kindAccessRequest {
			if v := e.runsProject(ctx, m.Project); v != nil && v.RoleOf(m.From) == "" {
				add = append(add, home.AccessRequest{Account: m.From, Name: cmp.Or(m.Name, e.PeerName(m.From)), Device: m.Device, Project: m.Project, Vault: v.ID, At: time.Unix(m.At, 0)})
			}
		}
		_ = e.Client.DeleteInbox(ctx, it.ID)
	}
	var out []home.AccessRequest
	err = e.Home.UpdateRequests(func(reqs []home.AccessRequest, asks []home.Ask) ([]home.AccessRequest, []home.Ask) {
		for _, r := range add {
			reqs = slices.DeleteFunc(reqs, func(x home.AccessRequest) bool { return x.Account == r.Account && x.Vault == r.Vault })
			reqs = append(reqs, r)
		}
		reqs = slices.DeleteFunc(reqs, func(r home.AccessRequest) bool {
			if e.Now().Sub(r.At) > requestTTL {
				return true
			}
			v, err := e.OpenVault(ctx, r.Vault)
			return err == nil && v.RoleOf(r.Account) != "" // let in since
		})
		asks = slices.DeleteFunc(asks, func(a home.Ask) bool { return e.Now().Sub(a.At) > requestTTL })
		out = slices.Clone(reqs)
		return reqs, asks
	})
	return out, err
}

// runsProject returns the vault of projectID if this account runs its team.
func (e *Engine) runsProject(ctx context.Context, projectID string) *Vault {
	for id, pid := range e.Config.Vaults {
		if pid != projectID {
			continue
		}
		v, err := e.OpenVault(ctx, id)
		if err == nil && v.Kind == "" && !v.Deleted && v.Manages() {
			return v
		}
	}
	return nil
}

// FindRequest finds a waiting request by the asker's name or account.
func (e *Engine) FindRequest(who, projectID string) (home.AccessRequest, error) {
	reqs, err := e.Home.Requests()
	if err != nil {
		return home.AccessRequest{}, err
	}
	var found []home.AccessRequest
	for _, r := range reqs {
		if (projectID == "" || r.Project == projectID) && (r.Account == who || strings.EqualFold(r.Name, who)) {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		return home.AccessRequest{}, fmt.Errorf("no request from %q: `portal team requests` lists them", who)
	case 1:
		return found[0], nil
	}
	return home.AccessRequest{}, fmt.Errorf("%d requests match %q: use their account ID", len(found), who)
}

// AnswerRequest approves a request with a role, or declines it (role "").
func (e *Engine) AnswerRequest(ctx context.Context, r home.AccessRequest, role string) (Member, error) {
	var m Member
	v, err := e.OpenVault(ctx, r.Vault)
	if err != nil {
		return m, err
	}
	if err := e.mayManageTeam(v); err != nil {
		return m, err
	}
	ans := inboxMsg{Kind: kindAccessAnswer, Project: r.Project, Name: e.PeerNameOf(v)}
	if role != "" {
		if role != RoleWriter && role != RoleReader {
			return m, fmt.Errorf("unknown role %q: writer or reader", role)
		}
		m = Member{Account: r.Account, Name: r.Name, Role: role}
		if v.RoleOf(r.Account) == "" {
			if err := e.addMember(ctx, v, m, v.mem.list.OwnerName); err != nil {
				return m, err
			}
		}
		ans.Accepted, ans.Vault, ans.Owner, ans.OwnerName, ans.Role = true, v.ID, v.owner(), v.mem.list.OwnerName, role
	}
	if err := e.sendInbox(ctx, r.Account, ans); err != nil {
		return m, err
	}
	return m, e.Home.UpdateRequests(func(reqs []home.AccessRequest, asks []home.Ask) ([]home.AccessRequest, []home.Ask) {
		return slices.DeleteFunc(reqs, func(x home.AccessRequest) bool { return x.Account == r.Account && x.Vault == r.Vault }), asks
	})
}

// PeerNameOf is what this account is called in v's team.
func (e *Engine) PeerNameOf(v *Vault) string {
	if v.Mine() {
		return v.mem.list.OwnerName
	}
	return v.accountName(e.Config.AccountID)
}
