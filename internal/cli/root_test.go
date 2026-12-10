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
		{"relay", "M2"},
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
