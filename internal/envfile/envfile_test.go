package envfile

import (
	"math/rand"
	"strings"
	"testing"
)

const gnarly = `# Storefront API — local dev
DATABASE_URL=postgres://dev:dev@localhost:5432/store   # local only

export STRIPE_KEY="sk_test_123"
  OPENAI_API_KEY = sk-proj-abc
EMPTY=
SINGLE='it''s raw $HOME'
DOUBLE="line1\nline2 \"quoted\" \$HOME"
MULTI="-----BEGIN KEY-----
abc
-----END KEY-----"
HASH_IN_VALUE=abc#def
DUP=first
not a valid line
DUP=second
WINDOWS=crlf` + "\r\n" + `LAST_NO_NEWLINE=yes`

func TestRoundTripIsByteExact(t *testing.T) {
	for _, src := range []string{gnarly, "", "\n\n", "A=1", "# only a comment", "UNTERMINATED=\"oops\nB=2\n", "=novalue\n"} {
		if got := string(Parse([]byte(src)).Bytes()); got != src {
			t.Errorf("round trip changed the file:\n--- in\n%q\n--- out\n%q", src, got)
		}
	}
}

func TestValues(t *testing.T) {
	d := Parse([]byte(gnarly))
	want := map[string]string{
		"DATABASE_URL":    "postgres://dev:dev@localhost:5432/store",
		"STRIPE_KEY":      "sk_test_123",
		"OPENAI_API_KEY":  "sk-proj-abc",
		"EMPTY":           "",
		"DOUBLE":          "line1\nline2 \"quoted\" $HOME",
		"MULTI":           "-----BEGIN KEY-----\nabc\n-----END KEY-----",
		"HASH_IN_VALUE":   "abc#def",
		"DUP":             "second",
		"WINDOWS":         "crlf",
		"LAST_NO_NEWLINE": "yes",
	}
	for k, w := range want {
		if got, ok := d.Get(k); !ok || got != w {
			t.Errorf("%s = %q (present=%v), want %q", k, got, ok, w)
		}
	}
	// 'it''s raw $HOME' is not one valid single-quoted value; it is kept
	// verbatim rather than guessed at.
	if _, ok := d.Get("SINGLE"); ok {
		t.Error("ambiguous single-quoted line should not parse as an assignment")
	}
	keys := strings.Join(d.Keys(), ",")
	if keys != "DATABASE_URL,STRIPE_KEY,OPENAI_API_KEY,EMPTY,DOUBLE,MULTI,HASH_IN_VALUE,DUP,WINDOWS,LAST_NO_NEWLINE" {
		t.Errorf("keys: %s", keys)
	}
}

func TestEditsTouchOnlyTheirLines(t *testing.T) {
	d := Parse([]byte(gnarly))
	if err := d.Set("STRIPE_KEY", "sk_test_456", ""); err != nil {
		t.Fatal(err)
	}
	d.Delete("EMPTY")
	if err := d.Set("NEW_KEY", "has space", ""); err != nil {
		t.Fatal(err)
	}
	out := string(d.Bytes())

	if !strings.Contains(out, "export STRIPE_KEY=sk_test_456\n") {
		t.Error("Set should keep the export prefix")
	}
	if strings.Contains(out, "EMPTY=") {
		t.Error("Delete left the key behind")
	}
	if !strings.HasSuffix(out, "LAST_NO_NEWLINE=yes\nNEW_KEY='has space'\n") {
		t.Errorf("append should fix the missing newline first:\n%s", out)
	}
	for _, keep := range []string{"# Storefront API — local dev\n", "   # local only\n", "not a valid line\n", "MULTI=\"-----BEGIN KEY-----\nabc\n-----END KEY-----\"\n"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost untouched text %q", keep)
		}
	}

	// Setting a duplicated key collapses it to one assignment.
	d.Set("DUP", "only", "")
	if strings.Count(string(d.Bytes()), "DUP=") != 1 {
		t.Error("duplicate assignments should collapse on Set")
	}
	if err := d.Set("bad key", "x", ""); err == nil {
		t.Error("invalid key accepted")
	}
}

func TestInsertAfter(t *testing.T) {
	d := Parse([]byte("A=1\nB=2\nC=3\n"))
	d.InsertAfter("A", "A2", "x", "")
	d.InsertAfter("missing", "Z", "z", "")
	if got := string(d.Bytes()); got != "A=1\nA2=x\nB=2\nC=3\nZ=z\n" {
		t.Errorf("got %q", got)
	}
	d.InsertAfter("C", "C2", "y", "C2=\"y\"")
	if got := string(d.Bytes()); !strings.Contains(got, "C=3\nC2=\"y\"\nZ=z\n") {
		t.Errorf("raw insert: %q", got)
	}
}

func TestQuoteRoundTrips(t *testing.T) {
	alphabet := []rune("aZ09_ -#'\"\\\n\r\t$`=:/é😀")
	rng := rand.New(rand.NewSource(1))
	cases := []string{"", "plain", "with space", "it's", `say "hi"`, "a\nb", "$HOME", `C:\path`, "#notcomment", "trailing "}
	for i := 0; i < 2000; i++ {
		n := rng.Intn(12)
		var b strings.Builder
		for j := 0; j < n; j++ {
			b.WriteRune(alphabet[rng.Intn(len(alphabet))])
		}
		cases = append(cases, b.String())
	}
	for _, v := range cases {
		d := Parse([]byte("K=" + Quote(v) + "\n"))
		if got, ok := d.Get("K"); !ok || got != v {
			t.Fatalf("Quote(%q) = %q parsed back as %q (ok=%v)", v, Quote(v), got, ok)
		}
	}
}

// Backticks and single quotes hold several lines, as dotenv reads them: a
// private key pasted in either is one value, not a cut one.
func TestQuotedValuesSpanLines(t *testing.T) {
	src := "A=`hello\nworld`\nPEM='-----BEGIN KEY-----\nabc=\n-----END KEY-----' # github app\nJSON=`{\"a\": \"it's\"}`\nTICK=`oops\nB=2\nC='3'\nOPEN='never\nD=4\n"
	d := Parse([]byte(src))
	if got := string(d.Bytes()); got != src {
		t.Fatalf("round trip: %q", got)
	}
	for k, w := range map[string]string{
		"A": "hello\nworld", "PEM": "-----BEGIN KEY-----\nabc=\n-----END KEY-----", "JSON": `{"a": "it's"}`,
		"TICK": "`oops", "B": "2", "C": "3", "D": "4", // one that isn't closed takes nothing with it
	} {
		if got, ok := d.Get(k); !ok || got != w {
			t.Errorf("%s = %q (present=%v), want %q", k, got, ok, w)
		}
	}
	if _, ok := d.Get("abc"); ok {
		t.Error("a line inside a quoted value was read as a key")
	}
	// A merge moves the whole value, not its first line.
	out, cs := Merge([]byte("A=1\nB=2\n"), []byte("A=1\nB=3\n"), []byte("A=`x\ny`\nB=2\n"), nil)
	if string(out) != "A=`x\ny`\nB=3\n" || cs != nil {
		t.Errorf("merge: %q %v", out, cs)
	}
}
