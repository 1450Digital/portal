package home

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/1450digital/portal/internal/devicechain"
)

// Peer is another account this machine works with: a teammate whose
// machines sign entries in a shared project (PROTOCOL.md §5.7). Its chain is
// kept so the machine can verify their entries offline, and the checkpoint
// so the relay can't roll it back.
type Peer struct {
	Account    string                 `json:"account"`
	Links      []devicechain.Link     `json:"links"`
	Checkpoint devicechain.Checkpoint `json:"checkpoint"`
	// Name is what this account was called when it was pinned: the name
	// the person gave when they invited or accepted.
	Name string `json:"name,omitempty"`
	// Inviter: this machine's account accepted an invite from this one, so
	// a vault it owns and shares is trusted as one of its projects.
	Inviter bool `json:"inviter,omitempty"`
}

func (h *Home) peerPath(account string) string {
	return filepath.Join(h.Dir, "peers", account+".json")
}

// LoadPeer returns a saved peer, or nil if there is none.
func (h *Home) LoadPeer(account string) (*Peer, error) {
	var p Peer
	err := readJSON(h.peerPath(account), &p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// SavePeer stores a peer.
func (h *Home) SavePeer(p *Peer) error {
	if err := os.MkdirAll(filepath.Join(h.Dir, "peers"), 0o700); err != nil {
		return err
	}
	return writeJSON(h.peerPath(p.Account), p)
}

// Peers returns every saved peer.
func (h *Home) Peers() ([]*Peer, error) {
	ents, err := os.ReadDir(filepath.Join(h.Dir, "peers"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Peer
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		p, err := h.LoadPeer(name)
		if err != nil {
			return nil, err
		}
		if p != nil {
			out = append(out, p)
		}
	}
	return out, nil
}
