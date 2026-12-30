package cli

import (
	"encoding/json"
	"io"

	"github.com/1450digital/portal/internal/engine"
)

// The desktop app sets a machine up with the CLI it carries, through --json
// on login, join and recovery-kit new: one JSON object per line on stdout,
// errors on stderr as ever. The registration token comes in the environment.

// setupLine is one line of that. Fields that don't apply are left out.
type setupLine struct {
	Machine string `json:"machine,omitempty"`
	Account string `json:"account,omitempty"`
	Relay   string `json:"relay,omitempty"`
	// Kit is the recovery kit as printed, shown once.
	Kit string `json:"kit,omitempty"`
	// KitError: the account is made, but it has no kit yet.
	KitError string `json:"kit_error,omitempty"`
	// Code is what join shows while it waits for another machine.
	Code     string `json:"code,omitempty"`
	Approver string `json:"approver,omitempty"`
	Projects *int   `json:"projects,omitempty"`
}

func (l setupLine) print(out io.Writer) error { return json.NewEncoder(out).Encode(l) }

func setupIdentity(e *engine.Engine) setupLine {
	return setupLine{Machine: e.Device.Public().Name, Account: e.Config.AccountID, Relay: e.Config.Relay}
}

const jsonUsage = "print JSON lines, for the desktop app"
