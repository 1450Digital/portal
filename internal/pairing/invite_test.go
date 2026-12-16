package pairing

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestParseTeamInvite(t *testing.T) {
	acct := strings.Repeat("a", 52)
	if !ValidAccount(acct) {
		t.Skip("account id format changed")
	}
	parse := func(in Invite) (Invite, error) {
		b, _ := json.Marshal(in)
		return ParseInvite(b)
	}
	in, err := parse(Invite{Kind: TeamInviteKind, Account: acct, Vault: "v", Team: "Design"})
	if err != nil || !in.ToTeam() || in.What() != "Design" {
		t.Fatalf("%+v %v", in, err)
	}
	for _, bad := range []Invite{
		{Kind: TeamInviteKind, Account: acct, Vault: "v"},                                // no name
		{Kind: TeamInviteKind, Account: acct, Team: "Design"},                            // no vault
		{Kind: TeamInviteKind, Account: acct, Vault: "v", Team: "Design", Service: true}, // a machine
		{Kind: InviteKind, Account: acct, Vault: "v", Team: "Design", Role: RoleReader},  // a project's, with no project
		{Kind: "portal-something", Account: acct, Vault: "v", Team: "Design"},            // not an invite
	} {
		if _, err := parse(bad); !errors.Is(err, ErrMalformed) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}
