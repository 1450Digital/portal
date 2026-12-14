package engine

import (
	"context"
	"strings"
	"testing"
)

func clashList(cs []Clash) string {
	var out []string
	for _, c := range cs {
		s := c.Path + ":" + c.Key
		if c.Machine != "" {
			s += "@machine"
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

func edit(t *testing.T, m *machine, from, to string) {
	t.Helper()
	cur := readFile(t, m.root, ".env")
	if !strings.Contains(cur, from) {
		t.Fatalf("%q isn't in .env:\n%s", from, cur)
	}
	writeFile(t, m.root, ".env", strings.Replace(cur, from, to, 1))
}

// T2 exit test, first half: a share that meets a teammate's newer value asks
// mine or theirs, key by key; a machine's own value gets a notice.
func TestShareClash(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop, vps := newPairAt(t, ctx, relayURL)
	pull(t, ctx, vps)
	if _, err := laptop.session(ctx).Keep(ctx, ".env", []string{"DATABASE_URL"}, map[string]string{"DATABASE_URL": "postgres://localhost/mo"}); err != nil {
		t.Fatal(err)
	}
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	invite(t, ctx, laptop, sara, RoleWriter)
	pull(t, ctx, sara)

	// Mo sets PORT and STRIPE_KEY for himself; Sara changes them, and the
	// database URL, for the team.
	edit(t, laptop, "PORT=3000", "PORT=4000")
	edit(t, laptop, "sk_test_1", "sk_test_mo")
	push(t, ctx, laptop)
	edit(t, sara, "PORT=3000", "PORT=5000")
	edit(t, sara, "sk_test_1", "sk_test_sara")
	edit(t, sara, "postgres://localhost/dev", "postgres://db.internal/team")
	push(t, ctx, sara)
	if _, err := sara.session(ctx).Share(ctx, ShareOptions{}); err != nil {
		t.Fatal(err)
	}

	pull(t, ctx, laptop)
	ls := laptop.session(ctx)
	if got := clashList(ls.Clashes()); got != ".env:DATABASE_URL@machine,.env:PORT,.env:STRIPE_KEY" {
		t.Fatalf("clashes: %s", got)
	}
	if got := clashList(ls.Notices()); got != ".env:DATABASE_URL@machine" {
		t.Fatalf("notices: %s", got)
	}
	if by := ls.ChangedBy(ls.Clashes()[1]); by != "Sara · sara-mbp" {
		t.Fatalf("changed by: %q", by)
	}
	env := readFile(t, laptop.root, ".env")
	if !strings.Contains(env, "PORT=4000") || !strings.Contains(env, "sk_test_mo") || !strings.Contains(env, "localhost/mo") {
		t.Fatalf("mo's own values didn't hold:\n%s", env)
	}
	// His other machine sees the same clashes, but not the laptop's notice.
	pull(t, ctx, vps)
	if vs := vps.session(ctx); clashList(vs.Clashes()) != clashList(ls.Clashes()) || len(vs.Notices()) != 0 {
		t.Fatalf("vps: clashes %s, notices %s", clashList(vs.Clashes()), clashList(vs.Notices()))
	}

	// A plain share holds both keys back.
	cs, err := ls.Share(ctx, ShareOptions{})
	if err != nil || actions(cs) != ".env:clash" || strings.Join(cs[0].Keys, ",") != "PORT,STRIPE_KEY" {
		t.Fatalf("share: %s %+v %v", actions(cs), cs, err)
	}
	pull(t, ctx, sara)
	if senv := readFile(t, sara.root, ".env"); !strings.Contains(senv, "PORT=5000") || !strings.Contains(senv, "sk_test_sara") {
		t.Fatalf("a held key reached the team:\n%s", senv)
	}

	// Theirs for PORT, mine for STRIPE_KEY.
	cs, err = laptop.session(ctx).Share(ctx, ShareOptions{Theirs: []string{"PORT"}, Mine: []string{"STRIPE_KEY"}})
	if err != nil || actions(cs) != ".env:took theirs,.env:shared" {
		t.Fatalf("settle: %s %v", actions(cs), err)
	}
	if env := readFile(t, laptop.root, ".env"); !strings.Contains(env, "PORT=5000") || !strings.Contains(env, "sk_test_mo") {
		t.Fatalf("laptop after settling:\n%s", env)
	}
	pull(t, ctx, sara)
	if senv := readFile(t, sara.root, ".env"); !strings.Contains(senv, "PORT=5000") || !strings.Contains(senv, "sk_test_mo") {
		t.Fatalf("sara after mo settled:\n%s", senv)
	}
	pull(t, ctx, vps)
	if env := readFile(t, vps.root, ".env"); !strings.Contains(env, "PORT=5000") {
		t.Fatalf("theirs didn't reach mo's other machine:\n%s", env)
	}
	ls = laptop.session(ctx)
	if got := clashList(ls.Clashes()); got != ".env:DATABASE_URL@machine" {
		t.Fatalf("clashes after settling: %s", got)
	}

	// Keeping the database URL again answers the notice; the value stays.
	if _, err := ls.Keep(ctx, ".env", []string{"DATABASE_URL"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := clashList(laptop.session(ctx).Clashes()); got != "" {
		t.Fatalf("clashes after keep: %s", got)
	}
	if !strings.Contains(readFile(t, laptop.root, ".env"), "localhost/mo") {
		t.Fatal("keeping again lost the machine's value")
	}

	// A teammate's change that Mo hasn't touched isn't a clash.
	edit(t, sara, "PORT=5000", "PORT=6000")
	push(t, ctx, sara)
	if _, err := sara.session(ctx).Share(ctx, ShareOptions{}); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, laptop)
	if ls := laptop.session(ctx); len(ls.Clashes()) != 0 || !strings.Contains(readFile(t, laptop.root, ".env"), "PORT=6000") {
		t.Fatalf("clashes %s:\n%s", clashList(ls.Clashes()), readFile(t, laptop.root, ".env"))
	}
}
