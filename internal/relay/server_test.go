package relay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/relay"
	"github.com/1450digital/portal/internal/relayclient"
	"github.com/1450digital/portal/internal/relayproto"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

const regToken = "test-registration-token"

func startRelay(t *testing.T, cfg relay.Config) *httptest.Server {
	t.Helper()
	store, err := relay.OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	srv := httptest.NewServer(relay.NewServer(store, cfg))
	t.Cleanup(func() { srv.Close(); store.Close() })
	return srv
}

func dev(t *testing.T, name string) *pcrypto.DeviceKeys {
	t.Helper()
	k, err := pcrypto.GenerateDevice(name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// machine is one device with its own client and its own verified view.
type machine struct {
	t      *testing.T
	keys   *pcrypto.DeviceKeys
	c      *relayclient.Client
	chain  *devicechain.State
	trust  *devicechain.Checkpoint
	vkey   *vault.Key
	head   vaultlog.Head
	files  map[string]string
	latest map[string]uint64 // path -> seq of newest version
}

func newMachine(t *testing.T, url, name, account string) *machine {
	t.Helper()
	k := dev(t, name)
	c, err := relayclient.New(url, k, account)
	if err != nil {
		t.Fatal(err)
	}
	return &machine{t: t, keys: k, c: c, head: vaultlog.EmptyHead(), files: map[string]string{}, latest: map[string]uint64{}}
}

func (m *machine) clientFor(url, account string) {
	c, err := relayclient.New(url, m.keys, account)
	if err != nil {
		m.t.Fatal(err)
	}
	m.c = c
}

// syncChain pulls and verifies the chain, refusing rollbacks and forks.
func (m *machine) syncChain(ctx context.Context) {
	m.t.Helper()
	links, err := m.c.Chain(ctx)
	if err != nil {
		m.t.Fatal(err)
	}
	var st *devicechain.State
	if m.trust == nil {
		st, err = devicechain.Verify(links, m.c.Account())
	} else {
		st, err = devicechain.VerifyExtends(links, *m.trust)
	}
	if err != nil {
		m.t.Fatalf("%s: chain: %v", m.keys.Public().Name, err)
	}
	cp := st.Checkpoint()
	m.chain, m.trust = st, &cp
}

// pull verifies and applies every new log entry.
func (m *machine) pull(ctx context.Context) {
	m.t.Helper()
	entries, err := m.c.Log(ctx, m.vkey.VaultID, m.head.Seq, 0)
	if err != nil {
		m.t.Fatal(err)
	}
	for i := range entries {
		e := &entries[i]
		h, err := vaultlog.Verify(e, m.vkey.VaultID, m.head, m.chain)
		if err != nil {
			m.t.Fatalf("%s: entry %d: %v", m.keys.Public().Name, e.Seq, err)
		}
		path, content, err := m.vkey.OpenFile(e.Seq, e.Ciphertext)
		if err != nil {
			m.t.Fatal(err)
		}
		if e.Op == vaultlog.OpDelete {
			delete(m.files, path)
		} else {
			m.files[path] = string(content)
		}
		m.latest[path] = e.Seq
		m.head = h
	}
}

// draft seals a put at the next seq.
func (m *machine) draft(path, content string) vaultlog.Entry {
	m.t.Helper()
	ct, err := m.vkey.SealFile(m.head.Seq+1, path, []byte(content))
	if err != nil {
		m.t.Fatal(err)
	}
	return vaultlog.Sign(m.keys, m.vkey.VaultID, m.head, m.chain.Seq,
		vaultlog.Draft{Op: vaultlog.OpPut, Epoch: m.vkey.Epoch, BaseVersion: m.latest[path], Ciphertext: ct}, time.Now())
}

func (m *machine) put(ctx context.Context, path, content string) error {
	m.t.Helper()
	e := m.draft(path, content)
	if err := m.c.Append(ctx, e); err != nil {
		return err
	}
	m.head = vaultlog.HeadOf(&e)
	m.files[path], m.latest[path] = content, e.Seq
	return nil
}

// fleet: a Mac that created the account and a VPS it added and granted.
type fleet struct {
	url      string
	mac, vps *machine
	vaultID  string
}

func newFleet(t *testing.T, ctx context.Context, cfg relay.Config) *fleet {
	t.Helper()
	return fleetAt(t, ctx, startRelay(t, cfg).URL)
}

func fleetAt(t *testing.T, ctx context.Context, url string) *fleet {
	t.Helper()
	f := &fleet{url: url}

	f.mac = newMachine(t, url, "macbook-pro", "")
	g := devicechain.Genesis(f.mac.keys, time.Now())
	account, err := f.mac.c.CreateAccount(ctx, g, regToken)
	if err != nil {
		t.Fatal(err)
	}
	f.mac.syncChain(ctx)

	f.vps = newMachine(t, url, "hetzner-agents-1", account)
	add, err := f.mac.chain.NewAdd(f.mac.keys, f.vps.keys.Public(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.mac.c.AppendLink(ctx, add); err != nil {
		t.Fatal(err)
	}
	f.mac.syncChain(ctx)
	f.vps.syncChain(ctx)

	f.vaultID, _ = vault.NewVaultID()
	if err := f.mac.c.CreateVault(ctx, f.vaultID); err != nil {
		t.Fatal(err)
	}
	f.mac.vkey, _ = vault.NewKey(f.vaultID, 1)
	var grants []vault.Grant
	for _, d := range []*pcrypto.DeviceKeys{f.mac.keys, f.vps.keys} {
		gr, err := f.mac.vkey.GrantTo(f.mac.keys, d.Public())
		if err != nil {
			t.Fatal(err)
		}
		grants = append(grants, gr)
	}
	if err := f.mac.c.PutGrants(ctx, f.vaultID, grants); err != nil {
		t.Fatal(err)
	}

	// The VPS fetches its own grant and checks it against its own chain view.
	gs, err := f.vps.c.Grants(ctx, f.vaultID)
	if err != nil || len(gs) != 1 {
		t.Fatalf("vps grants: %v %v", gs, err)
	}
	if f.vps.vkey, err = vault.Accept(gs[0], f.vps.keys, f.vps.chain, 0); err != nil {
		t.Fatal(err)
	}
	return f
}

func open() relay.Config { return relay.Config{RegistrationToken: regToken} }

// M2 exit criterion: two devices sync an encrypted file through a relay,
// with live push.
func TestTwoMachinesSyncThroughRelay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	syncScenario(t, ctx, newFleet(t, ctx, open()))
}

// TestAgainstRunningRelay runs the same scenario against a real
// `portal relay --dev` process:
//
//	PORTAL_TEST_RELAY_URL=http://127.0.0.1:8740 go test ./internal/relay -run Running
func TestAgainstRunningRelay(t *testing.T) {
	url := os.Getenv("PORTAL_TEST_RELAY_URL")
	if url == "" {
		t.Skip("set PORTAL_TEST_RELAY_URL to run against a live relay")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	syncScenario(t, ctx, fleetAt(t, ctx, url))
}

func syncScenario(t *testing.T, ctx context.Context, f *fleet) {
	t.Helper()
	events, err := f.vps.c.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.mac.put(ctx, ".env", "DATABASE_URL=postgres://localhost/dev\nSTRIPE_KEY=sk_test_123\n"); err != nil {
		t.Fatal(err)
	}

	select {
	case ev, ok := <-events:
		if !ok || ev.Type != "log" || ev.VaultID != f.vaultID || ev.Seq != 1 {
			t.Fatalf("event: %+v ok=%v", ev, ok)
		}
	case <-ctx.Done():
		t.Fatal("no push event")
	}
	f.vps.pull(ctx)
	if got := f.vps.files[".env"]; !strings.Contains(got, "sk_test_123") {
		t.Fatalf("vps .env = %q", got)
	}

	// And back the other way.
	if err := f.vps.put(ctx, ".env", f.vps.files[".env"]+"OPENAI_API_KEY=sk-agent\n"); err != nil {
		t.Fatal(err)
	}
	f.mac.pull(ctx)
	if !strings.Contains(f.mac.files[".env"], "OPENAI_API_KEY") || f.mac.head.Seq != 2 {
		t.Fatalf("mac did not get the VPS edit: %q", f.mac.files[".env"])
	}

	vs, err := f.mac.c.Vaults(ctx)
	if err != nil || len(vs) != 1 || vs[0].Head != 2 {
		t.Fatalf("vaults: %+v %v", vs, err)
	}
}

func TestConcurrentWritesConflict(t *testing.T) {
	ctx := context.Background()
	f := newFleet(t, ctx, open())
	f.mac.put(ctx, ".env", "A=1\n")
	f.vps.pull(ctx)

	// Both edit from seq 1. The Mac lands first.
	if err := f.mac.put(ctx, ".env", "A=2\n"); err != nil {
		t.Fatal(err)
	}
	err := f.vps.put(ctx, ".env", "A=3\n")
	head, ok := relayclient.IsConflict(err)
	if !ok || head != 2 {
		t.Fatalf("want conflict at head 2, got %v", err)
	}
	// Pull, then retry on top.
	f.vps.pull(ctx)
	if err := f.vps.put(ctx, ".env", "A=3\n"); err != nil {
		t.Fatal(err)
	}
}

// rawRequest builds a signed request by hand, for attack tests.
func rawRequest(t *testing.T, base string, k *pcrypto.DeviceKeys, account, method, path string, body []byte, now time.Time, nonce string) *http.Request {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, bytes.NewReader(body))
	relayproto.Sign(req.Header, k, account, method, path, body, now, nonce)
	return req
}

func status(t *testing.T, req *http.Request) int {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// A refused request says why: only "removed" is about the device itself.
func TestRefusalsSayWhy(t *testing.T) {
	ctx := context.Background()
	f := newFleet(t, ctx, open())
	account := f.mac.c.Account()
	path := "/v1/accounts/" + account + "/chain"
	now, nonce := time.Now(), relayproto.NewNonce()
	if s := status(t, rawRequest(t, f.url, f.mac.keys, account, "GET", path, nil, now, nonce)); s != 200 {
		t.Fatalf("first: %d", s)
	}
	for want, req := range map[string]*http.Request{
		relayproto.CodeReplayed:     rawRequest(t, f.url, f.mac.keys, account, "GET", path, nil, now, nonce),
		relayproto.CodeStale:        rawRequest(t, f.url, f.mac.keys, account, "GET", path, nil, now.Add(-10*time.Minute), relayproto.NewNonce()),
		relayproto.CodeRemoved:      rawRequest(t, f.url, dev(t, "stranger"), account, "GET", path, nil, now, relayproto.NewNonce()),
		relayproto.CodeUnauthorized: rawRequest(t, f.url, f.mac.keys, account, "POST", path, nil, now, relayproto.NewNonce()),
	} {
		if want == relayproto.CodeUnauthorized {
			req.Method = "GET" // signed for another method
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var e relayproto.Error
		err = json.NewDecoder(res.Body).Decode(&e)
		res.Body.Close()
		if err != nil || res.StatusCode != 401 || e.Code != want {
			t.Errorf("want %s, got %d %+v (%v)", want, res.StatusCode, e, err)
		}
	}
}

func TestRequestAuthentication(t *testing.T) {
	ctx := context.Background()
	f := newFleet(t, ctx, open())
	account := f.mac.c.Account()
	path := "/v1/accounts/" + account + "/chain"

	t.Run("unsigned", func(t *testing.T) {
		req, _ := http.NewRequest("GET", f.url+path, nil)
		if s := status(t, req); s != 401 {
			t.Fatalf("got %d", s)
		}
	})
	t.Run("valid then replayed", func(t *testing.T) {
		req := rawRequest(t, f.url, f.mac.keys, account, "GET", path, nil, time.Now(), relayproto.NewNonce())
		replay := req.Clone(ctx)
		if s := status(t, req); s != 200 {
			t.Fatalf("first: %d", s)
		}
		if s := status(t, replay); s != 401 {
			t.Fatalf("replay: %d", s)
		}
	})
	t.Run("stale timestamp", func(t *testing.T) {
		req := rawRequest(t, f.url, f.mac.keys, account, "GET", path, nil, time.Now().Add(-10*time.Minute), relayproto.NewNonce())
		if s := status(t, req); s != 401 {
			t.Fatalf("got %d", s)
		}
	})
	t.Run("body swapped after signing", func(t *testing.T) {
		vid, _ := vault.NewVaultID()
		body, _ := json.Marshal(relayproto.CreateVaultRequest{VaultID: vid})
		req := rawRequest(t, f.url, f.mac.keys, account, "POST", "/v1/accounts/"+account+"/vaults", body, time.Now(), relayproto.NewNonce())
		other, _ := vault.NewVaultID()
		evil, _ := json.Marshal(relayproto.CreateVaultRequest{VaultID: other})
		req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(evil)), int64(len(evil))
		if s := status(t, req); s != 401 {
			t.Fatalf("got %d", s)
		}
	})
	t.Run("path swapped after signing", func(t *testing.T) {
		req := rawRequest(t, f.url, f.mac.keys, account, "GET", path, nil, time.Now(), relayproto.NewNonce())
		req.URL.Path = "/v1/accounts/" + account + "/vaults"
		if s := status(t, req); s != 401 {
			t.Fatalf("got %d", s)
		}
	})
	t.Run("device not on the account", func(t *testing.T) {
		req := rawRequest(t, f.url, dev(t, "stranger"), account, "GET", path, nil, time.Now(), relayproto.NewNonce())
		if s := status(t, req); s != 401 {
			t.Fatalf("got %d", s)
		}
	})
	t.Run("signed for another account", func(t *testing.T) {
		other := newMachine(t, f.url, "other", "")
		g := devicechain.Genesis(other.keys, time.Now())
		otherAccount, err := other.c.CreateAccount(ctx, g, regToken)
		if err != nil {
			t.Fatal(err)
		}
		// A valid device of account B tries to read account A's vault log:
		// B is no member of it, so it doesn't exist as far as B can tell.
		req := rawRequest(t, f.url, other.keys, otherAccount, "GET", "/v1/accounts/"+account+"/vaults/"+f.vaultID+"/log", nil, time.Now(), relayproto.NewNonce())
		if s := status(t, req); s != 404 {
			t.Fatalf("got %d", s)
		}
		// And can't see it through its own account either.
		req = rawRequest(t, f.url, other.keys, otherAccount, "GET", "/v1/accounts/"+otherAccount+"/vaults/"+f.vaultID+"/log", nil, time.Now(), relayproto.NewNonce())
		if s := status(t, req); s != 404 {
			t.Fatalf("got %d", s)
		}
	})
	t.Run("oversized body", func(t *testing.T) {
		big := make([]byte, relayproto.MaxBody+1)
		req := rawRequest(t, f.url, f.mac.keys, account, "POST", "/v1/accounts/"+account+"/vaults", big, time.Now(), relayproto.NewNonce())
		if s := status(t, req); s != 413 {
			t.Fatalf("got %d", s)
		}
	})
}

func TestRelayRefusesForgeries(t *testing.T) {
	ctx := context.Background()
	f := newFleet(t, ctx, open())
	f.mac.put(ctx, ".env", "A=1\n")
	f.vps.pull(ctx)

	apiErr := func(err error, status int) {
		t.Helper()
		var e *relayclient.APIError
		if !errors.As(err, &e) || e.Status != status {
			t.Fatalf("want %d, got %v", status, err)
		}
	}

	// Appending an entry authored by someone else.
	e := f.vps.draft(".env", "A=2\n")
	apiErr(f.mac.c.Append(ctx, e), 403)

	// A tampered entry.
	e.Ciphertext[len(e.Ciphertext)-1] ^= 1
	apiErr(f.vps.c.Append(ctx, e), 400)

	// A grant signed by a device that isn't on the chain.
	stranger := dev(t, "stranger")
	planted, _ := vault.NewKey(f.vaultID, 2)
	g, _ := planted.GrantTo(stranger, f.vps.keys.Public())
	apiErr(f.mac.c.PutGrants(ctx, f.vaultID, []vault.Grant{g}), 400)

	// A grant to a device that isn't on the chain.
	g, _ = planted.GrantTo(f.mac.keys, stranger.Public())
	apiErr(f.mac.c.PutGrants(ctx, f.vaultID, []vault.Grant{g}), 400)

	// A chain link adding a device, signed by a non-member.
	l, _ := f.mac.chain.NewAdd(f.mac.keys, stranger.Public(), time.Now())
	l.SignerID = stranger.ID()
	l.Sig = stranger.Sign("link", l.Body())
	apiErr(f.mac.c.AppendLink(ctx, l), 400)

	// A link at the wrong seq gets a conflict with the head.
	l, _ = f.mac.chain.NewAdd(f.mac.keys, stranger.Public(), time.Now())
	l.Seq = 7
	if head, ok := relayclient.IsConflict(f.mac.c.AppendLink(ctx, l)); !ok || head != 1 {
		t.Fatalf("want conflict at head 1")
	}

	// Garbage vault IDs.
	apiErr(f.mac.c.CreateVault(ctx, "../../etc"), 400)
	apiErr(f.mac.c.CreateVault(ctx, f.vaultID), 409)
}

func TestRevokedDeviceIsCutOff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := newFleet(t, ctx, open())

	events, err := f.vps.c.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rev, _ := f.mac.chain.NewRevoke(f.mac.keys, f.vps.keys.ID(), time.Now())
	if err := f.mac.c.AppendLink(ctx, rev); err != nil {
		t.Fatal(err)
	}

	// Its socket is closed...
	for range events {
	}
	// ...and its requests are refused.
	if _, err := f.vps.c.Chain(ctx); err == nil {
		t.Fatal("revoked device can still read the chain")
	}
	if _, err := f.vps.c.Log(ctx, f.vaultID, 0, 0); err == nil {
		t.Fatal("revoked device can still read the log")
	}
}

func TestRegistrationPolicy(t *testing.T) {
	ctx := context.Background()
	closed := startRelay(t, relay.Config{})
	withToken := startRelay(t, relay.Config{RegistrationToken: regToken})
	openReg := startRelay(t, relay.Config{OpenRegistration: true})

	try := func(url, token string) error {
		m := newMachine(t, url, "m", "")
		_, err := m.c.CreateAccount(ctx, devicechain.Genesis(m.keys, time.Now()), token)
		return err
	}
	if try(closed.URL, regToken) == nil {
		t.Error("closed relay accepted a registration")
	}
	if try(withToken.URL, "wrong") == nil {
		t.Error("wrong token accepted")
	}
	if try(withToken.URL, "") == nil {
		t.Error("missing token accepted")
	}
	if err := try(withToken.URL, regToken); err != nil {
		t.Errorf("right token refused: %v", err)
	}
	if err := try(openReg.URL, ""); err != nil {
		t.Errorf("open registration refused: %v", err)
	}

	// Forged genesis and duplicates.
	m := newMachine(t, openReg.URL, "m", "")
	g := devicechain.Genesis(m.keys, time.Now())
	if _, err := m.c.CreateAccount(ctx, g, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.c.CreateAccount(ctx, g, ""); err == nil {
		t.Error("duplicate account accepted")
	}
	bad := devicechain.Genesis(dev(t, "x"), time.Now())
	bad.Subject.Name = "tampered"
	if _, err := m.c.CreateAccount(ctx, bad, ""); err == nil {
		t.Error("tampered genesis accepted")
	}
}

func TestClientRefusesPlainHTTP(t *testing.T) {
	k := dev(t, "x")
	for _, u := range []string{"http://relay.example.com", "http://10.0.0.5:8740", "ftp://x"} {
		if _, err := relayclient.New(u, k, "a"); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	for _, u := range []string{"https://relay.example.com", "http://localhost:8740", "http://127.0.0.1:8740", "http://[::1]:8740"} {
		if _, err := relayclient.New(u, k, "a"); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
}

// The core promise: nothing the relay stores contains a secret, a file name
// or a file's content.
func TestRelayStoresNoPlaintext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	store, err := relay.OpenSQLite(filepath.Join(dir, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(relay.NewServer(store, relay.Config{
		RegistrationToken: regToken,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}))
	defer srv.Close()

	f := fleetAt(t, ctx, srv.URL)
	secrets := map[string]string{
		".env.production":       "STRIPE_SECRET_KEY=sk_live_PLAINTEXT_CANARY_1\n",
		"terraform/prod.tfvars": "db_password = \"PLAINTEXT_CANARY_2\"\n",
	}
	for path, content := range secrets {
		if err := f.mac.put(ctx, path, content); err != nil {
			t.Fatal(err)
		}
	}
	f.vps.pull(ctx)
	store.Close()

	files, _ := filepath.Glob(filepath.Join(dir, "relay.db*")) // db, -wal, -shm
	if len(files) == 0 {
		t.Fatal("no database files found")
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range []string{"PLAINTEXT_CANARY", "sk_live", ".env.production", "prod.tfvars", "terraform"} {
			if bytes.Contains(b, []byte(needle)) {
				t.Errorf("%s contains %q", filepath.Base(file), needle)
			}
		}
	}
	if f.vps.files[".env.production"] != secrets[".env.production"] {
		t.Fatal("the VPS should still have received the file")
	}
}
