package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"
)

// Service describes how `portal daemon install` registers the daemon with
// the OS: a launchd agent on macOS, a systemd unit on Linux (a user unit,
// or a system unit when run as root, which is how most VPSs run agents).
type Service struct {
	OS       string // runtime.GOOS
	Exe      string // absolute path of the portal binary
	Home     string // PORTAL_HOME, if set (a non-default home gets its own service)
	UserHome string // $HOME
	Root     bool   // running as root
	User     string // for the system unit
}

// NewService describes the service for this process.
func NewService() (*Service, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, err
	}
	uh, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &Service{OS: runtime.GOOS, Exe: exe, Home: os.Getenv("PORTAL_HOME"), UserHome: uh, Root: os.Getuid() == 0, User: os.Getenv("USER")}, nil
}

// suffix distinguishes services for non-default homes.
func (s *Service) suffix() string {
	if s.Home == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s.Home))
	return "-" + hex.EncodeToString(sum[:4])
}

// Label is the launchd label or systemd unit name.
func (s *Service) Label() string {
	if s.OS == "darwin" {
		return "dev.portal.daemon" + strings.ReplaceAll(s.suffix(), "-", ".")
	}
	return "portal" + s.suffix() + ".service"
}

// Path is where the service file goes.
func (s *Service) Path() (string, error) {
	switch {
	case s.OS == "darwin":
		return filepath.Join(s.UserHome, "Library", "LaunchAgents", s.Label()+".plist"), nil
	case s.OS == "linux" && s.Root:
		return filepath.Join("/etc/systemd/system", s.Label()), nil
	case s.OS == "linux":
		return filepath.Join(s.UserHome, ".config", "systemd", "user", s.Label()), nil
	}
	return "", fmt.Errorf("no background service support on %s yet: run `portal daemon run` under your own supervisor", s.OS)
}

// LogPath is where the daemon's output goes on macOS (journald on Linux).
func (s *Service) LogPath() string {
	return filepath.Join(s.UserHome, "Library", "Logs", "portal", "daemon"+s.suffix()+".log")
}

var plist = template.Must(template.New("plist").Funcs(template.FuncMap{"xml": xmlEscape}).Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{xml .Label}}</string>
	<key>ProgramArguments</key>
	<array>
		<string>{{xml .Exe}}</string>
		<string>daemon</string>
		<string>run</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PORTAL_SERVICE</key>
		<string>1</string>
{{- if .Home}}
		<key>PORTAL_HOME</key>
		<string>{{xml .Home}}</string>
{{- end}}
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ProcessType</key>
	<string>Background</string>
	<key>StandardOutPath</key>
	<string>{{xml .LogPath}}</string>
	<key>StandardErrorPath</key>
	<string>{{xml .LogPath}}</string>
</dict>
</plist>
`))

var unit = template.Must(template.New("unit").Funcs(template.FuncMap{"q": systemdQuote}).Parse(`[Unit]
Description=Portal: keeps env files and secrets in sync
After=network-online.target
Wants=network-online.target

[Service]
ExecStart={{q .Exe}} daemon run
Restart=always
RestartSec=5
Environment=PORTAL_SERVICE=1
{{- if .Home}}
Environment={{q (printf "PORTAL_HOME=%s" .Home)}}
{{- end}}
{{- if .Root}}
User={{.User}}
{{- end}}
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy={{if .Root}}multi-user.target{{else}}default.target{{end}}
`))

// File renders the service file.
func (s *Service) File() ([]byte, error) {
	var b bytes.Buffer
	data := struct {
		*Service
		Label, LogPath string
	}{s, s.Label(), s.LogPath()}
	t := unit
	if s.OS == "darwin" {
		t = plist
	}
	if s.Root && s.User == "" {
		s.User = "root"
	}
	err := t.Execute(&b, data)
	return b.Bytes(), err
}

// Commands are what loads (or unloads) the service, run in order. Installing
// over a running daemon replaces it: that is how a new binary takes over. On
// Linux that takes a restart, because `enable --now` leaves a running unit be.
func (s *Service) Commands(install bool) [][]string {
	path, _ := s.Path()
	uid := fmt.Sprint(os.Getuid())
	switch {
	case s.OS == "darwin" && install:
		return [][]string{{"launchctl", "bootout", "gui/" + uid + "/" + s.Label()}, {"launchctl", "bootstrap", "gui/" + uid, path}}
	case s.OS == "darwin":
		return [][]string{{"launchctl", "bootout", "gui/" + uid + "/" + s.Label()}}
	case s.Root && install:
		return [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "enable", s.Label()}, {"systemctl", "restart", s.Label()}}
	case s.Root:
		return [][]string{{"systemctl", "disable", "--now", s.Label()}}
	case install:
		return [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", s.Label()}, {"systemctl", "--user", "restart", s.Label()}}
	default:
		return [][]string{{"systemctl", "--user", "disable", "--now", s.Label()}}
	}
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// systemdQuote quotes a word for ExecStart/Environment.
func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"'\\$%") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`, `%`, `%%`)
	return `"` + r.Replace(s) + `"`
}
