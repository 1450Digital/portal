package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
	"github.com/mohamed-aalabou/portal/internal/home"
	"github.com/mohamed-aalabou/portal/internal/relayclient"
)

// RecoveryKitName is the device name a recovery kit has on the chain. Names
// are signed into the chain, so it can't be spoofed by the relay, and
// `portal login`/`join` refuse it for real machines.
const RecoveryKitName = "recovery-kit"

const recoveryLabel = "portal/v1/recovery"

// IsRecoveryKit reports whether d is a recovery kit rather than a machine.
func IsRecoveryKit(d pcrypto.DevicePublic) bool { return d.Name == RecoveryKitName }

// ErrKitInvalid means the recovery key was mistyped (its checksum fails).
var ErrKitInvalid = errors.New("that recovery key doesn't check out: look for a mistyped group")

// ErrKitRevoked means the kit was replaced or removed from the account.
var ErrKitRevoked = errors.New("this recovery kit is no longer on the account (it was replaced or removed)")

// RecoveryKit is a paper device: a secret from which the kit's device keys
// are derived. It is on the device chain like any machine, gets every
// project's key, and can approve a new machine when all others are lost.
type RecoveryKit struct {
	AccountID string
	Relay     string
	Secret    []byte // 32 bytes
	Created   time.Time
}

// The key is the secret plus a 2-byte checksum, in uppercase base32 groups
// of five. Digits that look like letters are read as those letters.
var kitEncoding = base32.NewEncoding("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567").WithPadding(base32.NoPadding)

func kitChecksum(secret []byte) []byte {
	h := sha256.Sum256(append([]byte(recoveryLabel+"/check"), secret...))
	return h[:2]
}

// Key renders the secret for writing down: 11 groups of 5.
func (k *RecoveryKit) Key() string {
	s := kitEncoding.EncodeToString(append(append([]byte{}, k.Secret...), kitChecksum(k.Secret)...))
	var groups []string
	for len(s) > 5 {
		groups = append(groups, s[:5])
		s = s[5:]
	}
	return strings.Join(append(groups, s), "-")
}

// ParseRecoveryKey reads a key as written down: any case, any separators.
func ParseRecoveryKey(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r == '0':
			return 'O'
		case r == '1':
			return 'I'
		case r == '8':
			return 'B'
		case r == '-' || r == ' ' || r == '\t' || r == '\n' || r == '\r':
			return -1
		}
		return r
	}, s)
	raw, err := kitEncoding.DecodeString(s)
	if err != nil || len(raw) != pcrypto.KeySize+2 {
		return nil, ErrKitInvalid
	}
	secret := raw[:pcrypto.KeySize]
	if string(raw[pcrypto.KeySize:]) != string(kitChecksum(secret)) {
		return nil, ErrKitInvalid
	}
	return secret, nil
}

// String is the kit as printed.
func (k *RecoveryKit) String() string {
	return fmt.Sprintf(`PORTAL RECOVERY KIT
made     %s
relay    %s
account  %s
key      %s

With this kit you can get your projects back on a new machine when every
other machine is gone:  portal recover --relay %s
Anyone holding it can too. Print it or keep it in a password manager; never
in a repo, a chat, or a notes app that syncs unencrypted.
`, k.Created.Format("2006-01-02"), k.Relay, k.AccountID, k.Key(), k.Relay)
}

func (k *RecoveryKit) device() (*pcrypto.DeviceKeys, error) {
	return pcrypto.DeriveDevice(k.Secret, recoveryLabel, RecoveryKitName)
}

// NewRecoveryKit puts a new recovery kit on the account, gives it every
// project, and removes any older kit (rotating the projects' keys, since the
// old paper may be anywhere). Show the result once; it isn't stored.
func (e *Engine) NewRecoveryKit(ctx context.Context) (*RecoveryKit, error) {
	secret := make([]byte, pcrypto.KeySize)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	kit := &RecoveryKit{AccountID: e.Config.AccountID, Relay: e.Config.Relay, Secret: secret, Created: e.Now()}
	dev, err := kit.device()
	if err != nil {
		return nil, err
	}
	var old []string
	for _, d := range e.Chain.Devices() {
		if IsRecoveryKit(d) {
			old = append(old, d.ID)
		}
	}
	if _, err := e.addDevice(ctx, dev.Public()); err != nil {
		return nil, err
	}
	for _, id := range old {
		if _, err := e.RevokeDevice(ctx, id); err != nil {
			return kit, fmt.Errorf("the new kit works, but removing the old one failed (run `portal device revoke %s`): %w", id[:8], err)
		}
	}
	return kit, nil
}

// Recover adds this machine to an account using a recovery kit: the kit
// approves it, as a trusted machine would, and hands it every project.
func Recover(ctx context.Context, h *home.Home, relayURL, account, key, name string) (*Engine, int, error) {
	if cfg, err := h.LoadConfig(); err == nil {
		return nil, 0, fmt.Errorf("%w to account %s", ErrAlreadyIn, cfg.AccountID)
	}
	if name == RecoveryKitName {
		return nil, 0, fmt.Errorf("%q is reserved for recovery kits: pick another name", name)
	}
	secret, err := ParseRecoveryKey(key)
	if err != nil {
		return nil, 0, err
	}
	kit := &RecoveryKit{AccountID: strings.TrimSpace(account), Relay: relayURL, Secret: secret}
	if raw, err := pcrypto.DecodeID(kit.AccountID); err != nil || len(raw) != 32 {
		return nil, 0, fmt.Errorf("%q is not an account id", account)
	}
	kd, err := kit.device()
	if err != nil {
		return nil, 0, err
	}

	// The kit acts as a machine for a moment, from a scratch home: its
	// caches are of no use afterwards.
	tmp, err := os.MkdirTemp("", "portal-recover-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(tmp)
	kh := home.At(tmp)
	kcfg := &home.Config{Relay: relayURL, AccountID: kit.AccountID, DeviceName: RecoveryKitName, Approved: true, Vaults: map[string]string{}}
	c, err := relayclient.New(relayURL, kd, kit.AccountID)
	if err != nil {
		return nil, 0, err
	}
	ke := &Engine{Home: kh, Config: kcfg, Device: kd, Client: c, Now: time.Now}
	if err := ke.SyncChain(ctx); errors.Is(err, ErrRemoved) {
		return nil, 0, ErrKitRevoked
	} else if err != nil {
		return nil, 0, err
	}

	_, card, err := Join(ctx, h, relayURL, kit.AccountID, name)
	if err != nil {
		return nil, 0, err
	}
	_, n, err := ke.AddDevice(ctx, card)
	if err != nil {
		return nil, 0, err
	}
	e, err := Load(ctx, h)
	return e, n, err
}
