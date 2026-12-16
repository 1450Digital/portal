package engine

import (
	"os"
	"testing"

	"github.com/1450digital/portal/internal/keystore"
)

// TestMain keeps every test's keys in its own home, off the system's
// keystore. It's set here, not per test, so that tests can run side by side.
func TestMain(m *testing.M) {
	os.Setenv(keystore.EnvBackend, "file")
	os.Exit(m.Run())
}
