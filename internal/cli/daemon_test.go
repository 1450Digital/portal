package cli

import (
	"errors"
	"testing"
)

func TestLaunchdReload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		loaded bool // a service was running, so bootout succeeds
		busy   int  // bootstraps that fail before launchd lets go of it
		tries  int
		ok     bool
	}{
		{"first install", false, 0, 1, true},
		{"first install, really broken", false, 1000, 1, false},
		{"old daemon still exiting", true, 3, 4, true},
		{"never loads", true, 1000, 101, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tries := 0
			err := launchdReload([]string{"bootout"}, []string{"bootstrap"}, func(c []string) ([]byte, error) {
				if c[0] == "bootout" {
					if !tc.loaded {
						return nil, errors.New("exit status 3")
					}
					return nil, nil
				}
				if tries++; tries <= tc.busy {
					return []byte("Bootstrap failed: 5: Input/output error"), errors.New("exit status 5")
				}
				return nil, nil
			}, 0)
			if (err == nil) != tc.ok || tries != tc.tries {
				t.Fatalf("err=%v after %d tries", err, tries)
			}
		})
	}
}
