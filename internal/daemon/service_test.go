package daemon

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"

	"github.com/1450digital/portal/internal/engine"
)

func TestLaunchdPlist(t *testing.T) {
	s := &Service{OS: "darwin", Exe: "/Users/mo/bin/portal & co", UserHome: "/Users/mo", Home: "/tmp/portal-b"}
	b, err := s.File()
	if err != nil {
		t.Fatal(err)
	}
	if err := xml.Unmarshal(b, new(struct{})); err != nil {
		t.Fatalf("plist is not valid XML: %v\n%s", err, b)
	}
	for _, want := range []string{"<string>/Users/mo/bin/portal &amp; co</string>", "<string>daemon</string>", "<key>PORTAL_HOME</key>", "<key>KeepAlive</key>"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("plist missing %q", want)
		}
	}
	if !strings.HasPrefix(s.Label(), "dev.portal.daemon.") || (&Service{OS: "darwin"}).Label() != "dev.portal.daemon" {
		t.Fatalf("labels: %q", s.Label())
	}
	p, _ := s.Path()
	if p != "/Users/mo/Library/LaunchAgents/"+s.Label()+".plist" {
		t.Fatal(p)
	}
}

func TestSystemdUnits(t *testing.T) {
	user := &Service{OS: "linux", Exe: "/home/mo/.local/bin/portal", UserHome: "/home/mo"}
	b, _ := user.File()
	if !strings.Contains(string(b), "ExecStart=/home/mo/.local/bin/portal daemon run") || !strings.Contains(string(b), "WantedBy=default.target") || strings.Contains(string(b), "User=") {
		t.Fatalf("user unit:\n%s", b)
	}
	if p, _ := user.Path(); p != "/home/mo/.config/systemd/user/portal.service" {
		t.Fatal(p)
	}
	if c := fmt.Sprint(user.Commands(true)); c != "[[systemctl --user daemon-reload] [systemctl --user enable portal.service] [systemctl --user restart portal.service]]" {
		t.Fatal(c)
	}

	root := &Service{OS: "linux", Exe: "/usr/local/bin/portal", UserHome: "/root", Root: true, Home: "/srv/portal home"}
	b, _ = root.File()
	for _, want := range []string{"User=root", "WantedBy=multi-user.target", `Environment="PORTAL_HOME=/srv/portal home"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("system unit missing %q:\n%s", want, b)
		}
	}
	if p, _ := root.Path(); !strings.HasPrefix(p, "/etc/systemd/system/portal-") {
		t.Fatal(p)
	}
	// Installing over a running daemon must replace it.
	if c := fmt.Sprint(root.Commands(true)); !strings.HasSuffix(c, "[systemctl restart "+root.Label()+"]]") {
		t.Fatal(c)
	}
	if _, err := (&Service{OS: "windows"}).Path(); err == nil {
		t.Fatal("windows should be unsupported")
	}
}

func TestHookScriptsAndAttention(t *testing.T) {
	for _, sh := range []string{"zsh", "bash", "fish"} {
		s, err := HookScript(sh)
		if err != nil || !strings.Contains(s, "portal hook check") {
			t.Fatalf("%s: %v", sh, err)
		}
	}
	if _, err := HookScript("tcsh"); err == nil {
		t.Fatal("tcsh accepted")
	}

	st := Status{Mode: engine.ModeFiles, Checkouts: []Checkout{
		{Root: "/code/api", Files: []engine.FileStatus{{Path: ".env", State: engine.Conflict, Keys: []string{"PORT"}}, {Path: ".env.local", State: engine.Synced}}},
		{Root: "/code/api-2", Files: []engine.FileStatus{{Path: ".env", State: engine.New}}, Warnings: []string{"the relay is holding back 1 change that vps has seen"}},
	}}
	if got := Attention(st, "/code/api/src"); len(got) != 1 || !strings.Contains(got[0], "conflict (PORT) → portal resolve .env") {
		t.Fatalf("api: %q", got)
	}
	if got := Attention(st, "/code/api-2"); len(got) != 2 || !strings.Contains(got[0], "WARNING") || !strings.Contains(got[1], "portal pull") {
		t.Fatalf("api-2: %q", got)
	}
	st.Checkouts = append(st.Checkouts, Checkout{Root: "/code/team", Clashes: []TeamClash{
		{Path: ".env", Key: "PORT", By: "Sara · sara-mbp"},
		{Path: ".env", Key: "DATABASE_URL", By: "Sara · sara-mbp", Machine: "dev1", MachineName: "mo-mbp"},
	}})
	if got := Attention(st, "/code/team"); len(got) != 2 || !strings.Contains(got[0], "Sara · sara-mbp changed PORT for the team; yours isn't shared → portal share --mine PORT") || !strings.Contains(got[1], "portal unkeep DATABASE_URL") {
		t.Fatalf("team: %q", got)
	}
	if got := Attention(st, "/code/api-3"); got != nil {
		t.Fatalf("unrelated dir: %q", got)
	}
	st.Mode = engine.ModeInject
	if got := Attention(st, "/code/api-2"); len(got) != 1 {
		t.Fatalf("inject-only machines don't pull: %q", got)
	}
}
