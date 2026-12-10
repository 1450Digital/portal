package devicechain

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
)

var t0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func dev(t *testing.T, name string) *pcrypto.DeviceKeys {
	t.Helper()
	k, err := pcrypto.GenerateDevice(name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// fleet builds: genesis(mac) → add(vps1 by mac) → add(vps2 by vps1).
type fleet struct {
	mac, vps1, vps2 *pcrypto.DeviceKeys
	links           []Link
	account         string
}

func newFleet(t *testing.T) *fleet {
	t.Helper()
	f := &fleet{mac: dev(t, "macbook-pro"), vps1: dev(t, "hetzner-agents-1"), vps2: dev(t, "hetzner-agents-2")}
	g := Genesis(f.mac, t0)
	f.links = []Link{g}
	f.account = AccountIDOf(&g)
	f.add(t, f.mac, f.vps1)
	f.add(t, f.vps1, f.vps2)
	return f
}

func (f *fleet) state(t *testing.T) *State {
	t.Helper()
	s, err := Verify(f.links, f.account)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	return s
}

func (f *fleet) add(t *testing.T, signer, subject *pcrypto.DeviceKeys) {
	t.Helper()
	l, err := f.state(t).NewAdd(signer, subject.Public(), t0)
	if err != nil {
		t.Fatal(err)
	}
	f.links = append(f.links, l)
}

func (f *fleet) revoke(t *testing.T, signer *pcrypto.DeviceKeys, id string) {
	t.Helper()
	l, err := f.state(t).NewRevoke(signer, id, t0)
	if err != nil {
		t.Fatal(err)
	}
	f.links = append(f.links, l)
}

// resign re-signs link i with key k after a test mutates it.
func resign(l *Link, k *pcrypto.DeviceKeys) { l.Sig = k.Sign(linkSigCtx, l.Body()) }

func clone(links []Link) []Link { return append([]Link(nil), links...) }

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got error %v, want %v", err, target)
	}
}

func TestHappyPath(t *testing.T) {
	f := newFleet(t)
	f.revoke(t, f.vps2, f.mac.ID())
	s := f.state(t)

	if s.Active() != 2 || s.Seq != 3 {
		t.Fatalf("active=%d seq=%d, want 2 and 3", s.Active(), s.Seq)
	}
	if _, ok := s.Device(f.mac.ID()); ok {
		t.Fatal("revoked device still active")
	}
	if d, ok := s.Device(f.vps2.ID()); !ok || !d.Equal(f.vps2.Public()) {
		t.Fatal("vps2 should be active with its exact keys")
	}
	if s.Head != f.links[3].Hash() {
		t.Fatal("head should be the hash of the last link")
	}
}

func TestPinnedAccount(t *testing.T) {
	f := newFleet(t)
	other := Genesis(dev(t, "attacker"), t0)
	_, err := Verify([]Link{other}, f.account)
	wantErr(t, err, ErrAccountMismatch)

	_, err = Verify(nil, f.account)
	wantErr(t, err, ErrEmptyChain)
}

func TestGenesisMustBeSelfSigned(t *testing.T) {
	f := newFleet(t)
	links := clone(f.links)
	links[0].SignerID = f.vps1.ID()
	_, err := Verify(links, f.account)
	wantErr(t, err, ErrBadGenesis)
}

func TestTamperedLinksAreRejected(t *testing.T) {
	f := newFleet(t)

	renamed := clone(f.links)
	renamed[1].Subject.Name = "evil"
	_, err := Verify(renamed, f.account)
	wantErr(t, err, ErrBadSignature)

	badSig := clone(f.links)
	badSig[2].Sig = append([]byte(nil), badSig[2].Sig...)
	badSig[2].Sig[0] ^= 1
	_, err = Verify(badSig, f.account)
	wantErr(t, err, ErrBadSignature)

	backdated := clone(f.links)
	backdated[2].IssuedAt = 0
	_, err = Verify(backdated, f.account)
	wantErr(t, err, ErrBadSignature)
}

func TestLinkageIsEnforced(t *testing.T) {
	f := newFleet(t)

	skipped := []Link{f.links[0], f.links[2]}
	_, err := Verify(skipped, f.account)
	wantErr(t, err, ErrBadLinkage)

	wrongPrev := clone(f.links)
	wrongPrev[2].Prev = [32]byte{1}
	resign(&wrongPrev[2], f.vps1)
	_, err = Verify(wrongPrev, f.account)
	wantErr(t, err, ErrBadLinkage)

	secondGenesis := clone(f.links)
	g2 := Genesis(f.mac, t0)
	g2.Seq, g2.Prev = 3, f.links[2].Hash()
	resign(&g2, f.mac)
	secondGenesis = append(secondGenesis, g2)
	_, err = Verify(secondGenesis, f.account)
	wantErr(t, err, ErrBadLinkage)
}

// The central threat: a compromised relay tries to add its own device.
func TestRelayCannotInjectADevice(t *testing.T) {
	f := newFleet(t)
	relay := dev(t, "relay-controlled")
	s := f.state(t)

	forged := Link{Seq: s.Seq + 1, Prev: s.Head, Op: OpAdd, Subject: relay.Public(), SignerID: relay.ID(), IssuedAt: t0.Unix()}
	resign(&forged, relay)
	_, err := Verify(append(clone(f.links), forged), f.account)
	wantErr(t, err, ErrUnknownSigner)

	// Claiming to be an active device without its key fails too.
	forged.SignerID = f.mac.ID()
	resign(&forged, relay)
	_, err = Verify(append(clone(f.links), forged), f.account)
	wantErr(t, err, ErrBadSignature)
}

func TestRevokedDeviceLosesAuthority(t *testing.T) {
	f := newFleet(t)
	f.revoke(t, f.mac, f.vps1.ID())
	s := f.state(t)

	if _, err := s.NewAdd(f.vps1, dev(t, "x").Public(), t0); !errors.Is(err, ErrUnknownSigner) {
		t.Fatalf("revoked device built a link: %v", err)
	}
	// Even a hand-built link signed by the revoked device is refused.
	l := Link{Seq: s.Seq + 1, Prev: s.Head, Op: OpAdd, Subject: dev(t, "y").Public(), SignerID: f.vps1.ID()}
	resign(&l, f.vps1)
	_, err := Verify(append(clone(f.links), l), f.account)
	wantErr(t, err, ErrUnknownSigner)
}

func TestRevokedDeviceCannotBeReAdded(t *testing.T) {
	f := newFleet(t)
	f.revoke(t, f.mac, f.vps1.ID())
	s := f.state(t)
	l, err := s.NewAdd(f.mac, f.vps1.Public(), t0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Verify(append(clone(f.links), l), f.account)
	wantErr(t, err, ErrReAdd)
}

func TestRevokeRules(t *testing.T) {
	f := newFleet(t)
	s := f.state(t)

	unknown, _ := s.NewRevoke(f.mac, dev(t, "never-added").ID(), t0)
	_, err := Verify(append(clone(f.links), unknown), f.account)
	wantErr(t, err, ErrNotActive)

	withKeys, _ := s.NewRevoke(f.mac, f.vps1.ID(), t0)
	withKeys.Subject = f.vps1.Public()
	resign(&withKeys, f.mac)
	_, err = Verify(append(clone(f.links), withKeys), f.account)
	wantErr(t, err, ErrInvalidSubject)

	solo := &fleet{mac: dev(t, "solo")}
	g := Genesis(solo.mac, t0)
	solo.links, solo.account = []Link{g}, AccountIDOf(&g)
	last, _ := solo.state(t).NewRevoke(solo.mac, solo.mac.ID(), t0)
	_, err = Verify(append(solo.links, last), solo.account)
	wantErr(t, err, ErrLastDevice)
}

func TestForgedSubjectIdentity(t *testing.T) {
	f := newFleet(t)
	victim := dev(t, "victim").Public()
	attacker := dev(t, "attacker").Public()
	// Victim's ID with the attacker's encryption key: the ID no longer matches.
	mixed := victim
	mixed.BoxPub = attacker.BoxPub
	if _, err := f.state(t).NewAdd(f.mac, mixed, t0); !errors.Is(err, ErrInvalidSubject) {
		t.Fatalf("NewAdd accepted a forged identity: %v", err)
	}
	s := f.state(t)
	l := Link{Seq: s.Seq + 1, Prev: s.Head, Op: OpAdd, Subject: mixed, SignerID: f.mac.ID()}
	resign(&l, f.mac)
	_, err := Verify(append(clone(f.links), l), f.account)
	wantErr(t, err, ErrInvalidSubject)
}

func TestRollbackAndForkProtection(t *testing.T) {
	f := newFleet(t)
	trusted := f.state(t).Checkpoint() // seq 2

	// Same chain: fine.
	if _, err := VerifyExtends(f.links, trusted); err != nil {
		t.Fatalf("same chain rejected: %v", err)
	}

	// Extension: fine.
	f.add(t, f.vps2, dev(t, "do-vps-staging"))
	if _, err := VerifyExtends(f.links, trusted); err != nil {
		t.Fatalf("extension rejected: %v", err)
	}

	// Rollback: the relay serves an older chain that still has vps2 missing.
	_, err := VerifyExtends(f.links[:2], trusted)
	wantErr(t, err, ErrRollback)

	// Fork: a different, validly signed history from the same genesis.
	g := f.links[0]
	base, _ := Verify([]Link{g}, f.account)
	alt, _ := base.NewAdd(f.mac, dev(t, "other-vps").Public(), t0)
	altState, _ := Verify([]Link{g, alt}, f.account)
	alt2, _ := altState.NewAdd(f.mac, dev(t, "other-vps-2").Public(), t0)
	_, err = VerifyExtends([]Link{g, alt, alt2}, trusted)
	wantErr(t, err, ErrFork)
}

func TestJSONRoundTrip(t *testing.T) {
	f := newFleet(t)
	b, err := json.Marshal(f.links)
	if err != nil {
		t.Fatal(err)
	}
	var back []Link
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(back, f.account); err != nil {
		t.Fatalf("chain no longer verifies after JSON round trip: %v", err)
	}
}

func TestActiveAt(t *testing.T) {
	f := newFleet(t)                // 0 genesis(mac), 1 add vps1, 2 add vps2
	f.revoke(t, f.mac, f.vps1.ID()) // 3 revoke vps1
	s := f.state(t)

	cases := []struct {
		name string
		id   string
		seq  uint64
		want bool
	}{
		{"mac at genesis", f.mac.ID(), 0, true},
		{"vps1 before it was added", f.vps1.ID(), 0, false},
		{"vps1 once added", f.vps1.ID(), 1, true},
		{"vps1 just before revoke", f.vps1.ID(), 2, true},
		{"vps1 at revoke", f.vps1.ID(), 3, false},
		{"vps2 now", f.vps2.ID(), 3, true},
		{"beyond the head", f.mac.ID(), 4, false},
		{"unknown device", dev(t, "x").ID(), 3, false},
	}
	for _, c := range cases {
		d, ok := s.ActiveAt(c.id, c.seq)
		if ok != c.want {
			t.Errorf("%s: got %v, want %v", c.name, ok, c.want)
		}
		if ok && d.ID != c.id {
			t.Errorf("%s: returned the wrong device", c.name)
		}
	}
}
