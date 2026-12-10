package cli

import (
	"bytes"
	"strings"
	"testing"
)

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestVersionCommand(t *testing.T) {
	out, err := run(t, "version")
	if err != nil {
		t.Fatalf("version: unexpected error: %v", err)
	}
	if !strings.HasPrefix(out, "portal ") {
		t.Fatalf("version: got %q, want it to start with \"portal \"", out)
	}
}

func TestPlannedCommandsReportMilestone(t *testing.T) {
	for _, tc := range []struct{ cmd, milestone string }{
		{"daemon", "M5"},
	} {
		_, err := run(t, tc.cmd)
		if err == nil {
			t.Fatalf("%s: expected a not-implemented error", tc.cmd)
		}
		if !strings.Contains(err.Error(), tc.milestone) {
			t.Fatalf("%s: error %q should name milestone %s", tc.cmd, err, tc.milestone)
		}
	}
}

func TestRelayRefusesUnsafeStarts(t *testing.T) {
	t.Setenv(EnvRegistrationToken, "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	if _, err := run(t, "relay"); err == nil || !strings.Contains(err.Error(), EnvRegistrationToken) {
		t.Fatalf("relay without a registration policy: %v", err)
	}
	if _, err := run(t, "relay", "--dev", "--addr", "0.0.0.0:8740"); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("--dev on a public address: %v", err)
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8740": true, "localhost:1": true, "[::1]:8740": true,
		":8740": false, "0.0.0.0:8740": false, "10.0.0.5:80": false, "junk": false,
	} {
		if got := isLoopbackAddr(addr); got != want {
			t.Errorf("%s: got %v, want %v", addr, got, want)
		}
	}
}
