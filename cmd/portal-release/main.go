// Command portal-release makes and signs Portal releases. It is for the
// maintainer and the release pipeline, not for users.
//
//	go run ./cmd/portal-release keygen | gh secret set PORTAL_RELEASE_KEY
//	PORTAL_RELEASE_KEY=… go run ./cmd/portal-release sign --version v0.7.0 dist
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mohamed-aalabou/portal/internal/update"
)

const envKey = "PORTAL_RELEASE_KEY"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "sign":
		err = sign(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "portal-release:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  portal-release keygen [--force] | gh secret set PORTAL_RELEASE_KEY
  PORTAL_RELEASE_KEY=… portal-release sign --version vX.Y.Z <dist dir>`)
	os.Exit(2)
}

// keygen makes the release key: the public half goes into
// internal/update/key.go (commit it), the private half to stdout only, and
// only when stdout is not a terminal, so it is never on screen.
func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	force := fs.Bool("force", false, "replace an existing key (installed builds will reject releases signed with the new one)")
	file := fs.String("file", "internal/update/key.go", "where the public key goes")
	fs.Parse(args)
	if isTerminal(os.Stdout) {
		return errors.New("refusing to print the private key to a terminal: pipe it, e.g. into `gh secret set " + envKey + "`")
	}
	if _, err := update.ReleaseKey(); err == nil && !*force {
		return errors.New("this tree already has a release key; every installed build trusts it. Use --force only if it was lost or leaked")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*file, []byte(update.KeySource(pub)), 0o644); err != nil {
		return err
	}
	fmt.Print(base64.StdEncoding.EncodeToString(priv.Seed()))
	fmt.Fprintf(os.Stderr, "Wrote the public key to %s: commit it. The private key went to stdout.\n", *file)
	return nil
}

// isTerminal: a tty answers the terminal-size ioctl; pipes, files and
// /dev/null don't.
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	return err == nil
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	ver := fs.String("version", "", "release version, e.g. v0.7.0")
	fs.Parse(args)
	if fs.NArg() != 1 || *ver == "" {
		usage()
	}
	dir := fs.Arg(0)
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv(envKey)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("$%s must hold the base64 key from keygen", envKey)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	if want, err := update.ReleaseKey(); err != nil {
		return fmt.Errorf("%w (run keygen first)", err)
	} else if !bytes.Equal(want, priv.Public().(ed25519.PublicKey)) {
		return errors.New("$" + envKey + " doesn't match the public key in internal/update/key.go: installed builds would reject this release")
	}

	names, err := filepath.Glob(filepath.Join(dir, "portal_*"))
	if err != nil || len(names) == 0 {
		return fmt.Errorf("no portal_* binaries in %s", dir)
	}
	sort.Strings(names)
	m := update.Manifest{Version: *ver, Date: time.Now().UTC().Format(time.RFC3339), Files: map[string]string{}}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		m.Files[filepath.Base(n)] = hex.EncodeToString(sum[:])
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	sig := update.Sign(priv, body)
	if _, err := update.Verify(priv.Public().(ed25519.PublicKey), body, sig); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "release.json"), body, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "release.json.sig"), sig, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Signed %s: %d binaries.\n", *ver, len(m.Files))
	return nil
}
