package pairing

import (
	"bytes"
	"errors"
	"regexp"
	"testing"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
)

func TestWordlist(t *testing.T) {
	seen := map[string]bool{}
	ok := regexp.MustCompile(`^[a-z]{3,8}$`)
	for _, w := range wordlist {
		if seen[w] || !ok.MatchString(w) {
			t.Errorf("bad or duplicate word %q", w)
		}
		seen[w] = true
	}
}

func TestParseCode(t *testing.T) {
	for _, s := range []string{"7-guitar-ocean", "7 guitar ocean", " 7-GUITAR-Ocean\n"} {
		c, err := ParseCode(s)
		if err != nil || c.String() != "7-guitar-ocean" {
			t.Errorf("%q → %v %v", s, c, err)
		}
	}
	for _, s := range []string{"", "guitar-ocean", "0-guitar-ocean", "1000-guitar-ocean", "7-guitar-notaword", "7-guitar-ocean-extra", "x-guitar-ocean"} {
		if _, err := ParseCode(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func device(t *testing.T) pcrypto.DevicePublic {
	t.Helper()
	k, err := pcrypto.GenerateDevice("hetzner-agents-1")
	if err != nil {
		t.Fatal(err)
	}
	return k.Public()
}

// run plays both sides with possibly different codes and sessions.
func run(t *testing.T, joinCode, approveCode Code, joinSession, approveSession []byte) (Request, Reply, error) {
	t.Helper()
	j, msgA, err := StartJoin(joinCode.Words, joinSession)
	if err != nil {
		t.Fatal(err)
	}
	a, b1, err := Approve(approveCode, approveSession, msgA)
	if err != nil {
		return Request{}, Reply{}, err
	}
	want := Request{Device: device(t), Hostname: "vps", OS: "linux", Arch: "amd64", Mode: "inject"}
	a2, err := j.HandleApprover(b1, want)
	if err != nil {
		return Request{}, Reply{}, err
	}
	got, err := a.OpenRequest(a2)
	if err != nil {
		return Request{}, Reply{}, err
	}
	b2, _ := a.SealReply(Reply{Approved: true, AccountID: "acct", Approver: "macbook-pro", Projects: 3})
	reply, err := j.OpenReply(b2)
	return got, reply, err
}

func TestPairing(t *testing.T) {
	code := Code{Nameplate: 7, Words: [2]string{"guitar", "ocean"}}
	sess, _ := NewSessionID()
	req, reply, err := run(t, code, code, sess, sess)
	if err != nil {
		t.Fatal(err)
	}
	if req.Device.Name != "hetzner-agents-1" || req.Mode != "inject" || !reply.Approved || reply.AccountID != "acct" {
		t.Fatalf("req=%+v reply=%+v", req, reply)
	}
}

func TestWrongWordsFailBeforeAnythingIsRevealed(t *testing.T) {
	sess, _ := NewSessionID()
	good := Code{Nameplate: 7, Words: [2]string{"guitar", "ocean"}}
	for name, other := range map[string]Code{
		"one word off":  {Nameplate: 7, Words: [2]string{"guitar", "otter"}},
		"swapped words": {Nameplate: 7, Words: [2]string{"ocean", "guitar"}},
	} {
		// The joiner refuses at HandleApprover: its request is never sent.
		if _, _, err := run(t, good, other, sess, sess); !errors.Is(err, ErrWrongCode) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestSessionBinding(t *testing.T) {
	code := Code{Nameplate: 7, Words: [2]string{"guitar", "ocean"}}
	s1, _ := NewSessionID()
	s2, _ := NewSessionID()
	// A relay that tells each side a different session gets a failed pairing.
	if _, _, err := run(t, code, code, s1, s2); !errors.Is(err, ErrWrongCode) {
		t.Fatalf("got %v", err)
	}
}

func TestTamperedMessages(t *testing.T) {
	code := Code{Nameplate: 7, Words: [2]string{"guitar", "ocean"}}
	sess, _ := NewSessionID()
	j, msgA, _ := StartJoin(code.Words, sess)
	a, b1, _ := Approve(code, sess, msgA)

	bad := bytes.Clone(b1)
	bad[40] ^= 1 // flip a confirmation byte
	if _, err := j.HandleApprover(bad, Request{Device: device(t), Mode: "files"}); !errors.Is(err, ErrWrongCode) {
		t.Fatalf("tampered confirmation accepted: %v", err)
	}
	if _, err := j.HandleApprover(b1[:10], Request{}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short message: %v", err)
	}

	j, msgA, _ = StartJoin(code.Words, sess)
	a, b1, _ = Approve(code, sess, msgA)
	a2, _ := j.HandleApprover(b1, Request{Device: device(t), Mode: "files"})
	a2[len(a2)-1] ^= 1
	if _, err := a.OpenRequest(a2); !errors.Is(err, ErrWrongCode) {
		t.Fatalf("tampered request accepted: %v", err)
	}
	if _, _, err := Approve(code, sess, []byte("short")); err == nil {
		t.Fatal("garbage msgA accepted")
	}
}

func TestRequestValidation(t *testing.T) {
	code := Code{Nameplate: 7, Words: [2]string{"guitar", "ocean"}}
	sess, _ := NewSessionID()
	j, msgA, _ := StartJoin(code.Words, sess)
	a, b1, _ := Approve(code, sess, msgA)
	d := device(t)
	d.Name = "renamed-after-id" // still valid: name isn't part of the ID
	forged := d
	forged.BoxPub = device(t).BoxPub // ID no longer matches the keys
	a2, _ := j.HandleApprover(b1, Request{Device: forged, Mode: "files"})
	if _, err := a.OpenRequest(a2); !errors.Is(err, ErrMalformed) {
		t.Fatalf("forged device identity accepted: %v", err)
	}
}

func TestWordsAreRandom(t *testing.T) {
	seen := map[[2]string]bool{}
	for i := 0; i < 50; i++ {
		w, err := NewWords()
		if err != nil {
			t.Fatal(err)
		}
		seen[w] = true
	}
	if len(seen) < 45 {
		t.Fatalf("only %d distinct codes in 50 draws", len(seen))
	}
}
