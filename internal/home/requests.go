package home

import (
	"errors"
	"io/fs"
	"path/filepath"
	"time"
)

// AccessRequest is a teammate asking for a project this account runs
// (SYNC-RULES.md §4.9): kept until someone here approves or declines it.
type AccessRequest struct {
	Account string    `json:"account"`
	Name    string    `json:"name"`
	Device  string    `json:"device"` // the machine they asked from
	Project string    `json:"project"`
	Vault   string    `json:"vault"`
	At      time.Time `json:"at"`
}

// Ask is this account asking for a project: answers are accepted only for
// projects it asked about.
type Ask struct {
	Project string    `json:"project"`
	At      time.Time `json:"at"`
	// Answer is set once someone answered: "approved" or "declined".
	Answer string `json:"answer,omitempty"`
	By     string `json:"by,omitempty"` // who answered
}

type requestsFile struct {
	Requests []AccessRequest `json:"requests"`
	Asks     []Ask           `json:"asks"`
}

func (h *Home) requestsPath() string { return filepath.Join(h.Dir, "requests.json") }

func (h *Home) loadRequests() (requestsFile, error) {
	var f requestsFile
	err := readJSON(h.requestsPath(), &f)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return f, err
}

// Requests returns the access requests waiting for an answer here.
func (h *Home) Requests() ([]AccessRequest, error) {
	f, err := h.loadRequests()
	return f.Requests, err
}

// Asks returns this account's own requests.
func (h *Home) Asks() ([]Ask, error) {
	f, err := h.loadRequests()
	return f.Asks, err
}

// UpdateRequests changes the stored requests and asks.
func (h *Home) UpdateRequests(change func(reqs []AccessRequest, asks []Ask) ([]AccessRequest, []Ask)) error {
	f, err := h.loadRequests()
	if err != nil {
		return err
	}
	f.Requests, f.Asks = change(f.Requests, f.Asks)
	return writeJSON(h.requestsPath(), f)
}
