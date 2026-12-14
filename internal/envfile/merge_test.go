package envfile

import (
	"strings"
	"testing"
)

const base = `# API
DATABASE_URL=postgres://localhost/dev
STRIPE_KEY=sk_test_1
PORT=3000
LOG_LEVEL=info
`

func mustMerge(t *testing.T, b, m, th string) string {
	t.Helper()
	out, cs := Merge([]byte(b), []byte(m), []byte(th), nil)
	if cs != nil {
		t.Fatalf("unexpected conflicts: %v", ConflictKeys(cs))
	}
	return string(out)
}

func TestTrivialMerges(t *testing.T) {
	changed := strings.Replace(base, "PORT=3000", "PORT=4000", 1)
	if got := mustMerge(t, base, base, changed); got != changed {
		t.Error("only theirs changed: should take theirs exactly")
	}
	if got := mustMerge(t, base, changed, base); got != changed {
		t.Error("only mine changed: should keep mine exactly")
	}
	if got := mustMerge(t, base, changed, changed); got != changed {
		t.Error("same change on both sides")
	}
}

func TestDisjointChangesMerge(t *testing.T) {
	// Laptop: rotates the Stripe key and adds a comment next to it.
	mine := strings.Replace(base, "STRIPE_KEY=sk_test_1", "# rotated 12/10\nSTRIPE_KEY=sk_test_2", 1)
	// VPS: changes the port, deletes LOG_LEVEL, adds an agent key after PORT.
	theirs := strings.Replace(base, "PORT=3000\nLOG_LEVEL=info\n", "PORT=8080\nOPENAI_API_KEY=\"sk-agent\"\n", 1)

	got := mustMerge(t, base, mine, theirs)
	want := `# API
DATABASE_URL=postgres://localhost/dev
# rotated 12/10
STRIPE_KEY=sk_test_2
PORT=8080
OPENAI_API_KEY="sk-agent"
`
	if got != want {
		t.Errorf("merge:\n%s\nwant:\n%s", got, want)
	}
}

func TestSameKeyConflict(t *testing.T) {
	mine := strings.Replace(base, "PORT=3000", "PORT=4000", 1)
	mine = strings.Replace(mine, "LOG_LEVEL=info", "LOG_LEVEL=debug", 1)
	theirs := strings.Replace(base, "PORT=3000", "PORT=5000", 1)
	theirs = strings.Replace(theirs, "STRIPE_KEY=sk_test_1\n", "", 1) // they delete; we keep

	out, cs := Merge([]byte(base), []byte(mine), []byte(theirs), nil)
	if out != nil || len(cs) != 1 || cs[0].Key != "PORT" {
		t.Fatalf("want one PORT conflict, got out=%q conflicts=%v", out, ConflictKeys(cs))
	}
	c := cs[0]
	if *c.Base != "3000" || *c.Mine != "4000" || *c.Theirs != "5000" {
		t.Errorf("conflict values: %v %v %v", *c.Base, *c.Mine, *c.Theirs)
	}

	pick := func(s Side) Resolver { return func(string) Side { return s } }
	got, cs := Merge([]byte(base), []byte(mine), []byte(theirs), pick(Theirs))
	if cs != nil || !strings.Contains(string(got), "PORT=5000") || !strings.Contains(string(got), "LOG_LEVEL=debug") ||
		strings.Contains(string(got), "STRIPE_KEY") {
		t.Errorf("resolve theirs:\n%s", got)
	}
	got, _ = Merge([]byte(base), []byte(mine), []byte(theirs), pick(Mine))
	if !strings.Contains(string(got), "PORT=4000") || strings.Contains(string(got), "STRIPE_KEY") {
		t.Errorf("resolve mine:\n%s", got)
	}
}

// R5: an edit beats a delete, whichever side made which.
func TestEditBeatsDelete(t *testing.T) {
	deleted := strings.Replace(base, "PORT=3000\n", "", 1)
	edited := strings.Replace(base, "PORT=3000", "PORT=9999", 1)
	for name, c := range map[string][2]string{"I deleted": {deleted, edited}, "they deleted": {edited, deleted}} {
		got := mustMerge(t, base, c[0], c[1])
		if !strings.Contains(got, "PORT=9999") {
			t.Fatalf("%s: the edit was lost:\n%s", name, got)
		}
		if k := EditsOverDeletes([]byte(base), []byte(c[0]), []byte(c[1])); len(k) != 1 || k[0] != "PORT" {
			t.Fatalf("%s: reported %v", name, k)
		}
	}
	if got := mustMerge(t, base, deleted, deleted); strings.Contains(got, "PORT") {
		t.Fatal("deleted on both sides should stay deleted")
	}
}

func TestRevert(t *testing.T) {
	mine := strings.Replace(base, "PORT=3000", "PORT=4000", 1) + "LOCAL=1\n"
	mine = strings.Replace(mine, "LOG_LEVEL=info\n", "", 1)
	got := string(Revert([]byte(mine), []byte(base), []string{"PORT", "LOCAL", "LOG_LEVEL"}))
	if got != base {
		t.Fatalf("revert:\n%s", got)
	}
	if d := Differ([]byte(mine), []byte(base), []string{"PORT", "STRIPE_KEY", "LOCAL"}); strings.Join(d, ",") != "PORT,LOCAL" {
		t.Fatalf("differ: %v", d)
	}
}

func TestBothAddSameKey(t *testing.T) {
	_, cs := Merge([]byte(base), []byte(base+"NEW=a\n"), []byte(base+"NEW=b\n"), nil)
	if len(cs) != 1 || cs[0].Base != nil {
		t.Fatalf("add/add: %+v", cs)
	}
	got := mustMerge(t, base, base+"NEW=a\n", base+"NEW=a\n")
	if strings.Count(got, "NEW=a") != 1 {
		t.Errorf("identical adds duplicated: %s", got)
	}
}

func TestMergeKeepsTheirQuoting(t *testing.T) {
	mine := base + "MINE=1\n"
	theirs := strings.Replace(base, "PORT=3000", "export PORT='3001'", 1)
	got := mustMerge(t, base, mine, theirs)
	if !strings.Contains(got, "export PORT='3001'\n") {
		t.Errorf("their exact line should be used:\n%s", got)
	}
}

func TestMergeWhole(t *testing.T) {
	if out, cs := MergeWhole([]byte("a"), []byte("a"), []byte("b"), nil); cs != nil || string(out) != "b" {
		t.Error("theirs-only change")
	}
	if out, cs := MergeWhole([]byte("a"), []byte("b"), []byte("c"), nil); out != nil || len(cs) != 1 {
		t.Error("both changed should conflict")
	}
	out, _ := MergeWhole([]byte("a"), []byte("b"), []byte("c"), func(string) Side { return Mine })
	if string(out) != "b" {
		t.Error("resolve mine")
	}
}
