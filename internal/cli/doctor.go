package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/daemon"
	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/relayproto"
	"github.com/1450digital/portal/internal/update"
	"github.com/1450digital/portal/internal/version"
)

type checkState int

const (
	checkOK checkState = iota
	checkSkip
	checkWarn
	checkFail
)

type check struct {
	name   string
	state  checkState
	detail string
	fix    string // a command or step to try
}

func (c check) mark() string {
	return [...]string{"✓", "-", "!", "✗"}[c.state]
}

// doctor runs every check, in order, without changing anything: no key is
// created, no config written, nothing pushed. The report holds names,
// counts and versions only, never a secret value, so it can be pasted into
// a bug report.
type doctor struct {
	h      *home.Home
	checks []check
	http   *http.Client
}

func (d *doctor) add(c check) { d.checks = append(d.checks, c) }

func newDoctorCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check this machine's Portal setup and say what to fix",
		Long: `Check the install, keystore, relay, account, projects and daemon, and
suggest a fix for anything wrong. It changes nothing.

The report has names, counts and versions, never a secret value: paste it
when asking for help.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Open()
			if err != nil {
				return err
			}
			d := &doctor{h: h, http: &http.Client{Timeout: 10 * time.Second}}
			d.run(cmd.Context())
			if d.print(cmd.OutOrStdout()) {
				return ErrSilent
			}
			return nil
		},
	}
}

// ErrSilent fails a command without printing an error: its output already
// said what's wrong.
var ErrSilent = errors.New("failed")

func (d *doctor) run(ctx context.Context) {
	d.install(ctx)
	cfg := d.config()
	if cfg == nil {
		return
	}
	if !d.keystore() {
		return
	}
	d.relay(ctx, cfg)
	e := d.account(ctx, cfg)
	if e != nil {
		d.projects(ctx, e)
	} else if d.checks[len(d.checks)-1].state == checkFail {
		return // removed or broken: the daemon's state doesn't matter yet
	}
	d.daemon(ctx)
}

func (d *doctor) install(ctx context.Context) {
	c := check{name: "install", detail: fmt.Sprintf("portal %s, %s/%s", version.Version, runtime.GOOS, runtime.GOARCH)}
	fix := "portal update"
	inApp := false
	if exe, err := update.Executable(); err == nil {
		if app := update.InApp(exe); app != "" {
			// It updates with the app, which only asks: say when it's behind.
			c.detail += ", from " + filepath.Base(app) + " (updates with the app)"
			fix, inApp = "in Portal's menu-bar menu, click Update to …", true
		}
	}
	if _, err := update.ReleaseKey(); err != nil && inApp {
		d.add(c)
		return
	} else if err != nil {
		c.state, c.detail = checkWarn, c.detail+", a build with no release key: it can't update itself"
		c.fix = "install a release: see the README"
		d.add(c)
		return
	}
	// Two downloads from GitHub, each of which can take seconds.
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	m, err := update.New().Latest(ctx)
	switch {
	case err != nil && !update.IsRelease(version.Version):
		c.detail += " (a development build)"
		d.add(c)
		return
	case err != nil:
		c.state, c.detail = checkWarn, c.detail+"; couldn't check for updates ("+shortErr(err)+")"
		d.add(c)
		return
	}
	switch newer, err := update.Newer(m, version.Version); {
	case err != nil:
		c.detail += fmt.Sprintf(" (a development build; latest release is %s)", m.Version)
	case newer:
		c.state, c.detail, c.fix = checkWarn, c.detail+fmt.Sprintf("; %s is out", m.Version), fix
	default:
		c.detail += ", the newest release"
	}
	if cfg, err := d.h.LoadConfig(); err == nil && cfg.NoAutoUpdate && !inApp {
		c.detail += "; automatic updates off"
	}
	d.add(c)
}

func (d *doctor) config() *home.Config {
	cfg, err := d.h.LoadConfig()
	if errors.Is(err, home.ErrNotLoggedIn) {
		d.add(check{name: "machine", state: checkFail, detail: "not logged in (" + d.h.Dir + ")",
			fix: "portal login --relay <url> (first machine) or portal join --relay <url>"})
		return nil
	}
	if err != nil {
		d.add(check{name: "machine", state: checkFail, detail: "can't read the config in " + d.h.Dir + ": " + err.Error()})
		return nil
	}
	c := check{name: "machine", detail: fmt.Sprintf("%s, %s mode", cfg.DeviceName, map[bool]string{true: "inject-only", false: "files"}[cfg.InjectOnly()])}
	if !cfg.Approved {
		c.state, c.detail = checkWarn, c.detail+", waiting for approval"
		c.fix = "approve it from a machine on the account (portal approve <code>), then run portal login here"
	}
	d.add(c)
	return cfg
}

func (d *doctor) keystore() bool {
	ks, err := d.h.Keystore()
	if err != nil {
		d.add(check{name: "keystore", state: checkFail, detail: err.Error()})
		return false
	}
	if _, err := ks.Load(); err != nil {
		c := check{name: "keystore", state: checkFail, detail: ks.Name() + ": can't read this machine's key: " + err.Error()}
		if runtime.GOOS == "linux" {
			c.fix = "on a server with no desktop keyring, the key is in a file: check $PORTAL_KEYSTORE and the file's owner"
		} else {
			c.fix = "unlock the login keychain, or allow portal when macOS asks"
		}
		d.add(c)
		return false
	}
	d.add(check{name: "keystore", detail: ks.Name()})
	return true
}

func (d *doctor) relay(ctx context.Context, cfg *home.Config) {
	c := check{name: "relay", detail: cfg.Relay}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.Relay, "/")+"/healthz", nil)
	if err != nil {
		c.state, c.detail = checkFail, c.detail+": "+err.Error()
		d.add(c)
		return
	}
	start := time.Now()
	res, err := d.http.Do(req)
	if err != nil {
		c.state, c.detail = checkFail, c.detail+": unreachable ("+shortErr(err)+")"
		c.fix = "check the network, DNS and the relay's TLS certificate; the daemon keeps working offline from its cache"
		d.add(c)
		return
	}
	res.Body.Close()
	took := time.Since(start)
	if res.StatusCode != http.StatusOK {
		c.state, c.detail = checkFail, c.detail+": "+res.Status
		d.add(c)
		return
	}
	if took < time.Millisecond {
		c.detail += ", <1 ms"
	} else {
		c.detail += fmt.Sprintf(", %d ms", took.Milliseconds())
	}
	if date, err := http.ParseTime(res.Header.Get("Date")); err == nil {
		skew := time.Since(date) - took/2
		abs := max(skew, -skew).Round(time.Second)
		switch {
		case abs > relayproto.MaxSkew-30*time.Second:
			c.state = checkFail
			c.detail += fmt.Sprintf(", clock off by %s: the relay will refuse requests", abs)
			c.fix = "turn on automatic time (NTP) on this machine"
		case abs > 30*time.Second:
			c.state = checkWarn
			c.detail += fmt.Sprintf(", clock off by %s", abs)
			c.fix = "turn on automatic time (NTP) on this machine"
		default:
			c.detail += ", clock in step"
		}
	}
	d.add(c)
}

func (d *doctor) account(ctx context.Context, cfg *home.Config) *engine.Engine {
	c := check{name: "account", detail: cfg.AccountID[:min(8, len(cfg.AccountID))]}
	if !cfg.Approved {
		c.state, c.detail = checkSkip, c.detail+": not approved yet"
		d.add(c)
		return nil
	}
	e, err := engine.Load(ctx, d.h)
	switch {
	case errors.Is(err, engine.ErrRemoved):
		c.state, c.detail = checkFail, c.detail+": this machine was removed from the account"
		c.fix = "join again from scratch: move " + d.h.Dir + " aside, then portal join --relay " + cfg.Relay
		d.add(c)
		return nil
	case err != nil:
		c.state, c.detail = checkFail, c.detail+": "+err.Error()
		d.add(c)
		return nil
	}
	machines, kit := 0, false
	for _, dev := range e.Chain.Devices() {
		if engine.IsRecoveryKit(dev) {
			kit = true
		} else {
			machines++
		}
	}
	c.detail += fmt.Sprintf(", %s, device list verified", plural(machines, "1 machine", fmt.Sprintf("%d machines", machines)))
	if e.Offline != nil {
		c.state, c.detail = checkWarn, c.detail+" from the offline cache"
	}
	d.add(c)
	if kit {
		d.add(check{name: "recovery", detail: "recovery kit on the account"})
	} else {
		d.add(check{name: "recovery", state: checkWarn, detail: "no recovery kit: if every machine is lost, so are the secrets",
			fix: "portal recovery-kit new"})
	}
	return e
}

func (d *doctor) projects(ctx context.Context, e *engine.Engine) {
	c := check{name: "projects"}
	vs, err := e.ReadableVaults(ctx)
	if err != nil {
		c.state, c.detail = checkWarn, "couldn't list projects: "+err.Error()
		d.add(c)
		return
	}
	cos, err := d.h.Checkouts()
	if err != nil {
		c.state, c.detail = checkWarn, "couldn't list checkouts: "+err.Error()
		d.add(c)
		return
	}
	missing := 0
	for _, co := range cos {
		if _, err := os.Stat(co.Root); err != nil {
			missing++
			continue
		}
		// A repo whose remote changed since it was synced (moved on GitHub).
		if p, err := project.Detect(co.Root, ""); err == nil && p.ID != e.Config.Vaults[co.VaultID] &&
			p.ID != co.ProjectID && e.Config.Aliases[p.ID] != co.VaultID {
			if cur := e.Config.Vaults[co.VaultID]; cur != "" {
				d.add(check{name: "moved", state: checkWarn,
					detail: fmt.Sprintf("%s: git remote is now %s, but it's on Portal as %s", tildify(co.Root), p.ID, cur),
					fix:    fmt.Sprintf("if the repo moved: cd %s && portal move", tildify(co.Root))})
			}
		}
	}
	c.detail = fmt.Sprintf("%s readable, %s on this machine", plural(len(vs), "1 project", fmt.Sprintf("%d projects", len(vs))),
		plural(len(cos)-missing, "1 checkout", fmt.Sprintf("%d checkouts", len(cos)-missing)))
	if missing > 0 {
		c.detail += fmt.Sprintf(" (%d moved or deleted)", missing)
	}
	if len(vs) == 0 {
		c.state = checkWarn
		c.fix = "in a project: portal init (or ask a machine that has it to approve this one with access)"
	}
	d.add(c)
}

func (d *doctor) daemon(ctx context.Context) {
	c := check{name: "daemon"}
	svc, _ := daemon.NewService()
	installed := false
	if svc != nil {
		if p, err := svc.Path(); err == nil {
			_, err := os.Stat(p)
			installed = err == nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := daemon.Dial(d.h).Status(ctx)
	switch {
	case err != nil && installed:
		c.state, c.detail = checkFail, "installed as a service but not answering"
		c.fix = "portal daemon install (restarts it); its log: " + serviceLog(svc)
	case err != nil:
		c.state, c.detail = checkWarn, "not running: files sync only when you run portal pull/push"
		c.fix = "portal daemon install"
	default:
		c.detail = fmt.Sprintf("running %s", map[bool]string{true: "as a service", false: "in the foreground"}[installed])
		conflicts := 0
		for _, co := range st.Checkouts {
			for _, f := range co.Files {
				if f.State == engine.Conflict {
					conflicts++
				}
			}
		}
		switch {
		case st.Offline != "":
			c.state, c.detail = checkWarn, c.detail+", offline: "+st.Offline
		case !st.Live:
			c.state, c.detail = checkWarn, c.detail+", not receiving live changes (polling instead)"
		default:
			c.detail += ", live"
		}
		if !st.LastSync.IsZero() {
			c.detail += fmt.Sprintf(", synced %s ago", time.Since(st.LastSync).Round(time.Second))
		}
		if conflicts > 0 {
			c.state = max(c.state, checkWarn)
			c.detail += fmt.Sprintf(", %s", plural(conflicts, "1 conflict", fmt.Sprintf("%d conflicts", conflicts)))
			c.fix = "portal status, then portal resolve <file>"
		}
	}
	d.add(c)

	// A user service on a Linux server stops at logout unless lingering is on.
	if installed && svc.OS == "linux" && !svc.Root {
		out, err := exec.Command("loginctl", "show-user", svc.User, "-p", "Linger").Output()
		if err == nil && !strings.Contains(string(out), "Linger=yes") {
			d.add(check{name: "linger", state: checkWarn, detail: "the daemon stops when you log out of this server",
				fix: "loginctl enable-linger " + svc.User})
		}
	}
}

func serviceLog(svc *daemon.Service) string {
	if svc == nil {
		return "?"
	}
	if svc.OS == "darwin" {
		return svc.LogPath()
	}
	if svc.Root {
		return "journalctl -u portal"
	}
	return "journalctl --user -u portal"
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s)-i < 80 {
		return s[i+2:]
	}
	return s
}

// print writes the report and reports whether anything failed.
func (d *doctor) print(out io.Writer) bool {
	width := 0
	for _, c := range d.checks {
		width = max(width, len(c.name))
	}
	warns, fails := 0, 0
	for _, c := range d.checks {
		fmt.Fprintf(out, "%s %-*s  %s\n", c.mark(), width, c.name, c.detail)
		if c.fix != "" && c.state >= checkWarn {
			fmt.Fprintf(out, "  %-*s  → %s\n", width, "", c.fix)
		}
		switch c.state {
		case checkWarn:
			warns++
		case checkFail:
			fails++
		}
	}
	fmt.Fprintln(out)
	switch {
	case fails > 0:
		fmt.Fprintf(out, "%s, %s.", plural(fails, "1 problem", fmt.Sprintf("%d problems", fails)), plural(warns, "1 warning", fmt.Sprintf("%d warnings", warns)))
	case warns > 0:
		fmt.Fprintf(out, "No problems, %s.", plural(warns, "1 warning", fmt.Sprintf("%d warnings", warns)))
	default:
		fmt.Fprint(out, "All good.")
	}
	fmt.Fprintln(out, " This report has no secret values: paste it when asking for help.")
	return fails > 0
}
