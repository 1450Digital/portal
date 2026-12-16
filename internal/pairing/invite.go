package pairing

import (
	"encoding/json"
	"fmt"

	pcrypto "github.com/1450digital/portal/internal/crypto"
)

// Team invites (PROTOCOL.md §8.3) use the same mailbox and code exchange
// as pairing, the other way round: the project's owner opens the mailbox
// and shows the code (the joiner's side), the teammate enters it (the
// approver's side). The owner's message is an Invite, the teammate's
// answer an InviteAnswer. Each side learns the other's account ID from a
// message only the holder of the code could have sealed, and pins it.

// InviteKind marks an invite, so a device pairing request is never read as
// one, or the other way round.
const InviteKind = "portal-team-invite"

// TeamInviteKind marks an invite to a team that spans projects (PROTOCOL.md
// §5.9). A client from before teams refuses it, rather than join a project
// that isn't one.
const TeamInviteKind = "portal-team-join"

// NotAnInvite is the reason a client gives for refusing a kind of invite
// it doesn't know.
const NotAnInvite = "not an invite"

// Roles a member can have.
const (
	RoleWriter = "writer"
	RoleReader = "reader"
)

// Invite is what the owner, or an admin, offers.
type Invite struct {
	Kind    string `json:"kind"`
	Account string `json:"account"` // the inviter's account ID
	Name    string `json:"name"`    // what the inviter calls themself
	// Owner is the project's owner, when an admin invites (empty: the
	// inviter). The teammate trusts it because the inviter vouches for it.
	Owner     string `json:"owner,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
	Project   string `json:"project"`
	Vault     string `json:"vault"`
	Role      string `json:"role"`
	// Service: the invite is for a team-owned machine (a CI runner, a
	// shared agent box), which joins as a reader that only injects.
	Service bool `json:"service,omitempty"`
	// Ticket lets a teammate with no account create one on the relay the
	// invite came through, without its registration token.
	Ticket string `json:"ticket,omitempty"`
	// Team, for a TeamInviteKind, is the team's name (Vault is the team's),
	// and Projects what it reaches now, for the teammate to see.
	Team     string        `json:"team,omitempty"`
	Projects []TeamProject `json:"projects,omitempty"`
	// More counts projects left out of Projects to keep the message small.
	More int `json:"more,omitempty"`
}

// TeamProject is a project a team reaches, as its invite shows it.
type TeamProject struct {
	Project string `json:"project"`
	Role    string `json:"role"`
	// Envs are the environments it reads, or none for every open one.
	Envs []string `json:"envs,omitempty"`
}

// ToTeam reports whether the invite is to a team that spans projects.
func (in Invite) ToTeam() bool { return in.Kind == TeamInviteKind }

// What is what the invite is to: the team's name, or the project.
func (in Invite) What() string {
	if in.ToTeam() {
		return in.Team
	}
	return in.Project
}

// InviteAnswer is the teammate's answer.
type InviteAnswer struct {
	Kind     string `json:"kind"`
	Accepted bool   `json:"accepted"`
	Account  string `json:"account,omitempty"` // the teammate's account ID
	Name     string `json:"name,omitempty"`    // what they call themself
	Reason   string `json:"reason,omitempty"`
}

// ValidAccount reports whether id is a well-formed account ID.
func ValidAccount(id string) bool {
	raw, err := pcrypto.DecodeID(id)
	return err == nil && len(raw) == 32
}

// ParseInvite reads and checks an owner's message.
func ParseInvite(b []byte) (Invite, error) {
	var in Invite
	if err := json.Unmarshal(b, &in); err != nil || in.Kind != InviteKind && in.Kind != TeamInviteKind {
		return in, fmt.Errorf("%w: this code is not a team invite (to add one of your own machines, use `portal device approve`)", ErrMalformed)
	}
	if !ValidAccount(in.Account) || in.Owner != "" && !ValidAccount(in.Owner) || in.Vault == "" || in.What() == "" {
		return in, fmt.Errorf("%w: incomplete invite", ErrMalformed)
	}
	if in.ToTeam() {
		if in.Service {
			return in, fmt.Errorf("%w: a team has no service machines", ErrMalformed)
		}
		return in, nil
	}
	if in.Role != RoleWriter && in.Role != RoleReader {
		return in, fmt.Errorf("%w: unknown role %q", ErrMalformed, in.Role)
	}
	return in, nil
}

// ParseInviteAnswer reads and checks a teammate's answer.
func ParseInviteAnswer(b []byte) (InviteAnswer, error) {
	var a InviteAnswer
	if err := json.Unmarshal(b, &a); err != nil || a.Kind != InviteKind && a.Kind != TeamInviteKind {
		return a, fmt.Errorf("%w: not an answer to a team invite", ErrMalformed)
	}
	if a.Accepted && !ValidAccount(a.Account) {
		return a, fmt.Errorf("%w: the answer carries a malformed account id", ErrMalformed)
	}
	return a, nil
}

// OwnerAccount is the project's owner: Owner, or the inviter.
func (in Invite) OwnerAccount() string {
	if in.Owner != "" {
		return in.Owner
	}
	return in.Account
}
