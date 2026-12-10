package relay

import (
	"sync"

	"github.com/mohamed-aalabou/portal/internal/relayproto"
)

const subscriberBuffer = 64

// subscriber is one open events socket.
type subscriber struct {
	device string
	events chan relayproto.Event
	// done is closed when the hub drops the subscriber: its buffer
	// overflowed (it must reconnect and resync) or its device was revoked.
	done     chan struct{}
	doneOnce sync.Once
}

func (s *subscriber) drop() { s.doneOnce.Do(func() { close(s.done) }) }

// hub fans out events to the sockets of an account.
type hub struct {
	mu   sync.Mutex
	subs map[string]map[*subscriber]struct{}
}

func newHub() *hub { return &hub{subs: map[string]map[*subscriber]struct{}{}} }

func (h *hub) subscribe(account, device string) *subscriber {
	s := &subscriber{device: device, events: make(chan relayproto.Event, subscriberBuffer), done: make(chan struct{})}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[account] == nil {
		h.subs[account] = map[*subscriber]struct{}{}
	}
	h.subs[account][s] = struct{}{}
	return s
}

func (h *hub) unsubscribe(account string, s *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs[account], s)
	if len(h.subs[account]) == 0 {
		delete(h.subs, account)
	}
	s.drop()
}

// publish never blocks: a subscriber that can't keep up is dropped and will
// resync by pulling when it reconnects. Events are hints, not data.
func (h *hub) publish(account string, ev relayproto.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[account] {
		select {
		case s.events <- ev:
		default:
			s.drop()
		}
	}
}

// dropDevices closes the sockets of devices that are no longer active.
func (h *hub) dropDevices(account string, active func(device string) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[account] {
		if !active(s.device) {
			s.drop()
		}
	}
}

func (h *hub) count(account string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[account])
}
