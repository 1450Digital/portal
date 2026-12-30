package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/relay"
)

// EnvRegistrationToken carries the relay's registration token. It is read
// from the environment, never a flag, so it stays out of `ps` and shell history.
const EnvRegistrationToken = "PORTAL_RELAY_REGISTRATION_TOKEN"

func newRelayCommand() *cobra.Command {
	var (
		addr    string
		dataDir string
		openReg bool
		dev     bool
		proxy   bool

		backupDir   string
		backupEvery time.Duration
		backupKeep  int
	)
	cmd := &cobra.Command{
		Use:   "relay",
		Short: "Run a self-hosted relay server",
		Long: `Run a Portal relay. It stores only ciphertext and public keys, and verifies
every device chain link, grant and log entry before accepting it.

Account creation needs a registration token in $` + EnvRegistrationToken + `,
or --open-registration. Serve it behind TLS (e.g. Caddy) for anything but
localhost: clients refuse plain http to non-loopback hosts. Behind a proxy,
pass --trust-proxy, or all your users share one limit on pairing.

  portal relay --dev                                   # local development
  ` + EnvRegistrationToken + `=… portal relay --addr :8740   # self-host`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
			cfg := relay.Config{
				RegistrationToken: os.Getenv(EnvRegistrationToken),
				OpenRegistration:  openReg || dev,
				TrustProxy:        proxy,
				Logger:            logger,
			}
			if dev && !isLoopbackAddr(addr) {
				return fmt.Errorf("--dev only listens on loopback; got %q", addr)
			}
			if !cfg.OpenRegistration && cfg.RegistrationToken == "" {
				return fmt.Errorf("no way to create accounts: set $%s, or pass --open-registration (or --dev locally)", EnvRegistrationToken)
			}
			if cfg.OpenRegistration && !isLoopbackAddr(addr) {
				logger.Warn("open registration on a non-loopback address: anyone who can reach this relay can create accounts", "addr", addr)
			}
			if dataDir == "" {
				d, err := defaultRelayDataDir()
				if err != nil {
					return err
				}
				dataDir = d
			}
			store, err := relay.OpenSQLite(filepath.Join(dataDir, "relay.db"))
			if err != nil {
				return err
			}
			defer store.Close()

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if backupDir != "" {
				if backupEvery < time.Minute {
					return fmt.Errorf("--backup-every %s is too often (a minute at least)", backupEvery)
				}
				go store.RunBackups(ctx, backupDir, backupEvery, backupKeep, logger)
				logger.Info("backups on", "dir", backupDir, "every", backupEvery, "keep", backupKeep)
			}
			return serveRelay(ctx, addr, relay.NewServer(store, cfg), logger, dataDir)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:8740", "address to listen on")
	cmd.Flags().StringVar(&dataDir, "data", "", "data directory (default $XDG_DATA_HOME/portal/relay)")
	cmd.Flags().BoolVar(&openReg, "open-registration", false, "let anyone create an account")
	cmd.Flags().BoolVar(&dev, "dev", false, "local development: open registration, loopback only")
	cmd.Flags().BoolVar(&proxy, "trust-proxy", false, "take clients' addresses from the reverse proxy in front (X-Forwarded-For); only if nothing else can reach this relay")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "back the database up to this directory while serving (off when empty)")
	cmd.Flags().DurationVar(&backupEvery, "backup-every", 6*time.Hour, "how often to back up")
	cmd.Flags().IntVar(&backupKeep, "backup-keep", 28, "how many backups to keep (the newest)")
	return cmd
}

func serveRelay(ctx context.Context, addr string, h http.Handler, logger *slog.Logger, dataDir string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	logger.Info("portal relay listening", "url", "http://"+ln.Addr().String(), "data", dataDir)

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func defaultRelayDataDir() (string, error) {
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "portal", "relay"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "portal", "relay"), nil
}
