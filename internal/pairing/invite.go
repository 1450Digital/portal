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
	if err := json.Unmarshal(b, &in); err != nil || in.Kind != InviteKind {
		return in, fmt.Errorf("%w: this code is not a team invite (to add one of your own machines, use `portal device approve`)", ErrMalformed)
	}
	if !ValidAccount(in.Account) || in.Owner != "" && !ValidAccount(in.Owner) || in.Vault == "" || in.Project == "" {
		return in, fmt.Errorf("%w: incomplete invite", ErrMalformed)
	}
	if in.Role != RoleWriter && in.Role != RoleReader {
		return in, fmt.Errorf("%w: unknown role %q", ErrMalformed, in.Role)
	}
	return in, nil
}

// ParseInviteAnswer reads and checks a teammate's answer.
func ParseInviteAnswer(b []byte) (InviteAnswer, error) {
	var a InviteAnswer
	if err := json.Unmarshal(b, &a); err != nil || a.Kind != InviteKind {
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
