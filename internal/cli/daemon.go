package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/daemon"
	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

func newDaemonCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Keep this machine in sync in the background",
		Long: `The daemon keeps every checkout on this machine in sync with no commands:
it pulls changes as they happen, pushes your edits once a file settles, and
fills new worktrees and clones of your projects. It never writes a file git
would commit, and it never touches a file with a conflict.

  portal daemon install   start it now and at login (launchd / systemd)
  portal daemon status    what it is doing`,
	}
	cmd.AddCommand(newDaemonRunCommand(), newDaemonStatusCommand(), newDaemonSyncCommand(),
		newDaemonInstallCommand(true), newDaemonInstallCommand(false))
	return cmd
}

func newDaemonRunCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "run",
		Short: "Run the daemon in the foreground",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Open()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
			ctx, restart := context.WithCancel(ctx)
			defer restart()
			d := &daemon.Daemon{Home: h, Log: log}
			if os.Getenv("PORTAL_SERVICE") == "1" {
				// After the app installs an update: the service manager
				// starts the new binary.
				d.Restart = restart
			}
			go autoUpdate(ctx, h, log, restart)
			err = d.Start(ctx)
			if errors.Is(err, engine.ErrPending) {
				return errors.New("this machine is waiting for approval: run `portal login` first")
			}
			return err
		},
	}
}

func dialDaemon(ctx context.Context) (*daemon.Client, daemon.Status, error) {
	h, err := home.Open()
	if err != nil {
		return nil, daemon.Status{}, err
	}
	c := daemon.Dial(h)
	st, err := c.Status(ctx)
	return c, st, err
}

func newDaemonStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show what the daemon is doing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
			defer cancel()
			_, st, err := dialDaemon(ctx)
			if err != nil {
				return err
			}
			printDaemonStatus(cmd.OutOrStdout(), st)
			return nil
		},
	}
}

func printDaemonStatus(out io.Writer, st daemon.Status) {
	conn := "live"
	switch {
	case st.Offline != "":
		conn = "offline: " + st.Offline
	case !st.Live:
		conn = "polling (no live connection to the relay)"
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "daemon\trunning (pid %d) since %s\n", st.PID, st.Started.Local().Format("Jan 2 15:04"))
	fmt.Fprintf(tw, "machine\t%s (%s)\n", st.Machine, st.Mode)
	fmt.Fprintf(tw, "relay\t%s, %s\n", st.Relay, conn)
	if !st.LastSync.IsZero() {
		fmt.Fprintf(tw, "last sync\t%s ago\n", time.Since(st.LastSync).Round(time.Second))
	}
	tw.Flush()
	if len(st.Checkouts) == 0 {
		fmt.Fprintln(out, "\nNo checkouts yet. Run `portal init` or `portal pull` in a project.")
		return
	}
	for _, co := range st.Checkouts {
		fmt.Fprintf(out, "\n%s  %s\n", tildify(co.Root), co.Project)
		tw = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		for _, f := range co.Files {
			fmt.Fprintf(tw, "  %s\t%s\n", f.Path, f.State)
		}
		tw.Flush()
		for _, line := range daemon.Attention(daemon.Status{Mode: st.Mode, Checkouts: []daemon.Checkout{co}}, co.Root) {
			fmt.Fprintf(out, "  %s\n", strings.TrimPrefix(line, "portal: "))
		}
	}
	if n := len(st.Activity); n > 0 {
		fmt.Fprintln(out, "\nRecent")
		for _, a := range st.Activity[max(0, n-8):] {
			fmt.Fprintf(out, "  %s  %s %s  %s %s\n", a.At.Local().Format("15:04:05"), filepath.Base(a.Root), a.Path, a.Action, a.Detail)
		}
	}
}

func tildify(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+string(filepath.Separator)) {
		return "~" + p[len(h):]
	}
	return p
}

func newDaemonSyncCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "sync",
		Short: "Ask the daemon to sync now",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
			defer cancel()
			c, _, err := dialDaemon(ctx)
			if err != nil {
				return err
			}
			return c.Sync(ctx)
		},
	}
}

func newDaemonInstallCommand(install bool) *cobra.Command {
	var printOnly bool
	use, short := "install", "Run the daemon now and at every login/boot"
	if !install {
		use, short = "uninstall", "Stop the daemon and remove its service"
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			svc, err := daemon.NewService()
			if err != nil {
				return err
			}
			path, err := svc.Path()
			if err != nil {
				return err
			}
			cmds := svc.Commands(install)
			if printOnly {
				if install {
					file, err := svc.File()
					if err != nil {
						return err
					}
					fmt.Fprintf(out, "# %s\n%s\n", path, file)
				}
				for _, c := range cmds {
					fmt.Fprintln(out, strings.Join(c, " "))
				}
				return nil
			}
			if install {
				if _, err := loadEngine(cmd.Context()); err != nil {
					return err
				}
				if svc.OS == "linux" && !hasSystemd() {
					return errors.New("this machine doesn't run systemd (a container, or another init system), so Portal can't install itself as a service here.\n" +
						"Run `portal daemon run` under your own supervisor instead: as the container's command, or with OpenRC, runit or supervisord.\n" +
						"With PORTAL_SERVICE=1 in its environment it updates itself and exits, so have the supervisor restart it. `portal daemon install --print` shows the systemd unit for reference")
				}
				file, err := svc.File()
				if err != nil {
					return err
				}
				if svc.OS == "darwin" {
					os.MkdirAll(filepath.Dir(svc.LogPath()), 0o700)
				}
				if err := home.WriteFileAtomic(path, file, 0o644, 0o755); err != nil {
					return err
				}
			}
			switch {
			case svc.OS == "darwin" && install:
				if err := launchdReload(cmds[0], cmds[1], runCommand, 250*time.Millisecond); err != nil {
					return err
				}
			case svc.OS == "darwin":
				runCommand(cmds[0]) // fails when nothing is loaded: already stopped
			default:
				for _, c := range cmds {
					if o, err := runCommand(c); err != nil {
						if install {
							os.Remove(path) // not installed: don't leave a unit that says it is
						}
						return fmt.Errorf("%s: %v\n%s", strings.Join(c, " "), err, o)
					}
				}
			}
			if !install {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				fmt.Fprintln(out, "Stopped the daemon and removed its service.")
				return nil
			}
			fmt.Fprintf(out, "The daemon is running and will start at every %s.\n", map[bool]string{true: "boot", false: "login"}[svc.Root])
			if svc.OS == "linux" && !svc.Root {
				fmt.Fprintln(out, "On a server with no login session, also run: loginctl enable-linger $USER")
			}
			fmt.Fprintln(out, "Check on it with `portal daemon status`.")
			return nil
		},
	}
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the service file and commands instead of running them")
	return cmd
}

func runCommand(c []string) ([]byte, error) { return exec.Command(c[0], c[1:]...).CombinedOutput() }

// launchdReload replaces a loaded service. bootout returns before the old
// daemon has exited, and until it has, bootstrap fails with an I/O error
// and leaves nothing running. So after a bootout that stopped something,
// keep trying for longer than launchd lets a job take to exit (20s, then
// it is killed).
func launchdReload(bootout, bootstrap []string, run func([]string) ([]byte, error), every time.Duration) error {
	_, stopErr := run(bootout) // fails when nothing is loaded yet
	for try := 0; ; try++ {
		o, err := run(bootstrap)
		if err == nil {
			return nil
		}
		if stopErr != nil || try >= 100 {
			return fmt.Errorf("%s: %v\n%s", strings.Join(bootstrap, " "), err, o)
		}
		time.Sleep(every)
	}
}

func newHookCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hook <zsh|bash|fish>",
		Short: "Print a shell hook that flags conflicts when you cd into a project",
		Long: `Print a shell hook. Add it to your shell's rc file:

  zsh:   echo 'eval "$(portal hook zsh)"' >> ~/.zshrc
  bash:  echo 'eval "$(portal hook bash)"' >> ~/.bashrc
  fish:  echo 'portal hook fish | source' >> ~/.config/fish/config.fish

When you enter a project it asks the daemon (never the relay, so it is
instant) and prints a line only if something needs you: a conflict, a file
it didn't write, a warning about the relay.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := daemon.HookScript(args[0])
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), s)
			return nil
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:    "check",
		Short:  "Print what needs attention in this directory (used by the hook)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 300*time.Millisecond)
			defer cancel()
			h, err := home.Open()
			if err != nil {
				return nil
			}
			st, err := daemon.Dial(h).HookStatus(ctx)
			if err != nil {
				return nil // no daemon, no noise
			}
			dir, err := os.Getwd()
			if err != nil {
				return nil
			}
			if real, err := filepath.EvalSymlinks(dir); err == nil {
				dir = real
			}
			for _, line := range daemon.Attention(st, dir) {
				fmt.Fprintln(cmd.ErrOrStderr(), line)
			}
			return nil
		},
	})
	return cmd
}

// hasSystemd reports whether systemd runs this machine: systemctl is
// there and /run/systemd/system exists (sd_booted's test).
func hasSystemd() bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	fi, err := os.Stat("/run/systemd/system")
	return err == nil && fi.IsDir()
}
