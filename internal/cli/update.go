package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/mohamed-aalabou/portal/internal/home"
	"github.com/mohamed-aalabou/portal/internal/update"
	"github.com/mohamed-aalabou/portal/internal/version"
)

func newUpdateCommand() *cobra.Command {
	var check, force bool
	var auto string
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Install the newest signed release of portal",
		Long: `Install the newest release, after checking it is signed with Portal's
release key. The daemon does this by itself every few hours when it runs as
a service; turn that off with ` + "`portal update --auto off`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			if auto != "" {
				return setAutoUpdate(out, auto)
			}
			if exe, err := update.Executable(); err == nil {
				if app := update.InApp(exe); app != "" {
					fmt.Fprintf(out, "This portal came with the Portal app (%s), so it updates with the app: use Update in the app's menu.\n", app)
					return nil
				}
			}
			u := update.New()
			m, err := u.Latest(cmd.Context())
			if err != nil {
				return err
			}
			newer, err := update.Newer(m, version.Version)
			switch {
			case errors.Is(err, update.ErrDevBuild) && !force:
				return fmt.Errorf("%w (%s); `portal update --force` installs %s", update.ErrDevBuild, version.Version, m.Version)
			case err != nil && !errors.Is(err, update.ErrDevBuild):
				return err
			case !newer && !force:
				fmt.Fprintf(out, "portal %s is the newest release.\n", version.Version)
				return nil
			}
			if check {
				fmt.Fprintf(out, "portal %s is out (this is %s). Run `portal update` to install it.\n", m.Version, version.Version)
				return nil
			}
			exe, err := update.Executable()
			if err != nil {
				return err
			}
			if err := u.Install(cmd.Context(), m, exe); err != nil {
				return err
			}
			fmt.Fprintf(out, "Updated portal %s → %s (%s).\n", version.Version, m.Version, exe)
			if _, st, err := dialDaemon(cmd.Context()); err == nil && st.PID != 0 {
				fmt.Fprintln(out, "The daemon is still on the old version: `portal daemon install` restarts it.")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "only say whether there is a newer release")
	cmd.Flags().BoolVar(&force, "force", false, "install the latest release even if it isn't newer (or this is a dev build)")
	cmd.Flags().StringVar(&auto, "auto", "", "on|off: let the daemon install releases by itself")
	return cmd
}

func setAutoUpdate(out io.Writer, v string) error {
	if v != "on" && v != "off" {
		return fmt.Errorf("--auto takes on or off")
	}
	h, err := home.Open()
	if err != nil {
		return err
	}
	cfg, err := h.LoadConfig()
	if err != nil {
		return err
	}
	cfg.NoAutoUpdate = v == "off"
	if err := h.SaveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintf(out, "Automatic updates %s.\n", v)
	return nil
}

// AutoUpdateEvery is how often a daemon running as a service checks for a
// release.
var AutoUpdateEvery = 6 * time.Hour

// autoUpdate installs newer signed releases while the daemon runs as a
// service, then calls restart: the service manager starts the new binary.
// It never runs for dev builds, foreground daemons, binaries this user
// can't replace (a package manager's) or that came with the app, and it is
// off with --auto off.
func autoUpdate(ctx context.Context, h *home.Home, log *slog.Logger, restart func()) {
	if os.Getenv("PORTAL_SERVICE") != "1" {
		return
	}
	if _, err := update.ReleaseKey(); err != nil {
		return
	}
	exe, err := update.Executable()
	if err != nil || update.InApp(exe) != "" || !update.Writable(exe) {
		return
	}
	u := update.New()
	wait := time.Minute // let the daemon settle first
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = AutoUpdateEvery
		if cfg, err := h.LoadConfig(); err != nil || cfg.NoAutoUpdate {
			continue
		}
		m, err := u.Latest(ctx)
		if err != nil {
			log.Warn("update check", "err", err)
			continue
		}
		if newer, err := update.Newer(m, version.Version); err != nil || !newer {
			continue
		}
		if err := u.Install(ctx, m, exe); err != nil {
			log.Warn("installing update", "version", m.Version, "err", err)
			continue
		}
		log.Info("updated; restarting", "from", version.Version, "to", m.Version)
		restart()
		return
	}
}
