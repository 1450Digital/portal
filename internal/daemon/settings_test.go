package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/home"
)

// The app's Settings: what it shows of this machine, and the changes it
// makes, kept in the config on disk.
func TestSettings(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	d := start(t, r.laptop)
	eventually(t, "the first sync", func() bool { return d.Model() != nil })

	s, err := d.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Machine.Name != "macbook-pro" || s.Machine.Mode != "files" || s.Machine.Role != home.RoleSource || s.Machine.Projects != 1 || len(s.Machine.Follows) != 0 {
		t.Fatalf("machine: %+v", s.Machine)
	}
	if s.Account.ID == "" || s.Account.Relay != r.relayURL || s.Account.Machines != 1 || !s.Update.Auto || s.Update.Managed != "dev" || !s.Service.HookSeen.IsZero() {
		t.Fatalf("account %+v, update %+v, service %+v", s.Account, s.Update, s.Service)
	}

	// The shell hook asking is noted.
	h := d.handler()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/status?from=hook", nil))
	if s, _ = d.Settings(ctx); s.Service.HookSeen.IsZero() {
		t.Fatal("the hook's request wasn't noted")
	}

	// Automatic updates off, saved over a change made meanwhile on disk.
	cfg, _ := r.laptop.LoadConfig()
	cfg.Roots = append(cfg.Roots, r.code)
	r.laptop.SaveConfig(cfg)
	off := false
	if err := d.ChangeSettings(ctx, SettingsRequest{AutoUpdate: &off}); err != nil {
		t.Fatal(err)
	}
	cfg, _ = r.laptop.LoadConfig()
	if !cfg.NoAutoUpdate || len(cfg.Roots) != 1 {
		t.Fatalf("config after turning updates off: no_auto_update %v, roots %v", cfg.NoAutoUpdate, cfg.Roots)
	}
	if err := d.RemoveRoot(ctx, r.code); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = r.laptop.LoadConfig(); len(cfg.Roots) != 0 {
		t.Fatalf("roots after removing: %v", cfg.Roots)
	}

	// The only machine that sends can't become a follower: none would be left.
	err = d.ChangeSettings(ctx, SettingsRequest{Role: home.RoleFollower})
	if err == nil || !strings.Contains(err.Error(), "keep one that sends") {
		t.Fatalf("the last source became a follower: %v", err)
	}
	if s, _ = d.Settings(ctx); s.Machine.Role != home.RoleSource {
		t.Fatalf("role after the refusal: %s", s.Machine.Role)
	}
	if err := d.ChangeSettings(ctx, SettingsRequest{Role: "boss"}); err == nil {
		t.Fatal("an unknown role was taken")
	}
	if _, err := d.CheckUpdate(ctx, false); err == nil {
		t.Fatal("a dev build checked for releases")
	}
}

// An open Settings screen asks every few seconds: it's answered while a sync
// is still waiting on the relay, shows changes made here at once, and asks
// the relay nothing.
func TestSettingsDontWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	d := start(t, r.laptop)
	eventually(t, "the first sync", func() bool { return d.Model() != nil })

	busy, free := make(chan struct{}), make(chan struct{})
	go d.do(ctx, func(context.Context) error { close(busy); <-free; return nil })
	<-busy
	soon, stop := context.WithTimeout(ctx, 2*time.Second)
	s, err := d.Settings(soon)
	stop()
	close(free)
	if err != nil || s.Machine.Projects != 1 || !s.Machine.NewProjects || s.Account.Machines != 1 {
		t.Fatalf("while the loop was busy: %+v, %v", s, err)
	}

	off := false
	if err := d.ChangeSettings(ctx, SettingsRequest{AutoUpdate: &off}); err != nil {
		t.Fatal(err)
	}
	if s, _ = d.Settings(ctx); s.Update.Auto {
		t.Fatal("automatic updates still show as on")
	}
	if err := d.AddRoot(ctx, r.code); err != nil {
		t.Fatal(err)
	}
	if s, _ = d.Settings(ctx); len(s.Roots) != 1 {
		t.Fatalf("roots after adding one: %v", s.Roots)
	}
	if err := d.RemoveRoot(ctx, s.Roots[0]); err != nil {
		t.Fatal(err)
	}
	if s, _ = d.Settings(ctx); len(s.Roots) != 0 {
		t.Fatalf("roots after removing it: %v", s.Roots)
	}
}
