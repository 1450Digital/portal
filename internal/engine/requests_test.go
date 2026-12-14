package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/relayproto"
)

// A teammate asks for a project she isn't in; the owner approves; she takes
// the answer only once she has seen who approved it.
func TestAskForAccess(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop := newLaptopAt(t, ctx, relayURL)
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	invite(t, ctx, laptop, sara, RoleWriter)

	// Mo's second project, which Sara doesn't have.
	billing := repo(t, "git@github.com:acme/billing.git")
	writeFile(t, billing, ".env", "BILLING_KEY=bk_1\n")
	p, _ := project.Detect(billing, "")
	bs, _, err := laptop.e.InitProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bs.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}

	// Someone who shares nothing has no one to ask.
	lone := newTeammate(t, ctx, relayURL, "lone")
	if _, err := lone.e.AskAccess(ctx, p.ID, "Lone"); !errors.Is(err, ErrNoTeammates) {
		t.Fatalf("asked with no teammates: %v", err)
	}
	// Nor can they write to a stranger's inbox past the engine.
	stray := []relayproto.InboxItem{{Device: "any", Data: []byte("x")}}
	if err := lone.e.Client.SendInbox(ctx, laptop.e.Config.AccountID, stray); err == nil {
		t.Fatal("the relay took a message from someone who shares nothing")
	}

	asked, err := sara.e.AskAccess(ctx, p.ID, "Sara")
	if err != nil || len(asked) != 1 || asked[0] != "Mo" {
		t.Fatalf("asked %v: %v", asked, err)
	}
	if _, err := sara.e.AskAccess(ctx, "github.com/acme/storefront-api", "Sara"); err == nil {
		t.Fatal("asked for a project she has")
	}

	reqs, err := laptop.e.CheckRequests(ctx)
	if err != nil || len(reqs) != 1 || reqs[0].Name != "Sara" || reqs[0].Project != p.ID {
		t.Fatalf("requests %+v: %v", reqs, err)
	}
	r, err := laptop.e.FindRequest("sara", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := laptop.e.AnswerRequest(ctx, r, RoleReader); err != nil {
		t.Fatal(err)
	}
	if reqs, _ := laptop.e.CheckRequests(ctx); len(reqs) != 0 {
		t.Fatalf("still waiting: %+v", reqs)
	}

	answers, err := sara.e.Answers(ctx)
	if err != nil || len(answers) != 1 || !answers[0].Accepted || answers[0].FromName != "Mo" || answers[0].Owner != laptop.e.Config.AccountID {
		t.Fatalf("answers %+v: %v", answers, err)
	}
	clone := &machine{t: t, h: sara.h, e: sara.e, root: repo(t, "https://github.com/acme/billing")}
	if err := sara.e.UseAnswer(ctx, answers[0]); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, clone)
	if got := readFile(t, clone.root, ".env"); got != "BILLING_KEY=bk_1\n" {
		t.Fatalf("billing .env: %q", got)
	}
	if asks, _ := sara.h.Asks(); len(asks) != 1 || asks[0].Answer != "approved" {
		t.Fatalf("asks: %+v", asks)
	}
	if answers, _ := sara.e.Answers(ctx); len(answers) != 0 {
		t.Fatalf("answer still waiting: %+v", answers)
	}

	// An answer for something she never asked about is dropped.
	if err := laptop.e.sendInbox(ctx, sara.e.Config.AccountID, inboxMsg{Kind: kindAccessAnswer, Project: "github.com/acme/other", Accepted: true, Vault: "x", Owner: laptop.e.Config.AccountID, Role: RoleWriter}); err != nil {
		t.Fatal(err)
	}
	if answers, _ := sara.e.Answers(ctx); len(answers) != 0 {
		t.Fatalf("took an answer to nothing: %+v", answers)
	}
}
