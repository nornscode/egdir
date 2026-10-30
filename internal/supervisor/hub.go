package supervisor

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

// Hub fans events out to subscribers without ever waiting for one. Each
// subscriber has a bounded queue; when it fills, the subscriber is marked for
// resync and the event is dropped for it. A ring keeps recent events so a
// reconnecting client can catch up by sequence number.
type Hub struct {
	mu   sync.Mutex
	seq  uint64
	ring []proto.Event
	subs map[*Sub]struct{}
}

const ringSize = 1024
const subQueue = 128

type Sub struct {
	C      chan proto.Event
	resync atomic.Bool
}

// NeedsResync reports and clears the overflow flag.
func (s *Sub) NeedsResync() bool { return s.resync.Swap(false) }

func NewHub() *Hub { return &Hub{subs: map[*Sub]struct{}{}} }

func (h *Hub) Seq() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seq
}

func (h *Hub) Publish(ev proto.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	ev.Seq = h.seq
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	h.ring = append(h.ring, ev)
	if len(h.ring) > ringSize {
		h.ring = h.ring[len(h.ring)-ringSize:]
	}
	for s := range h.subs {
		select {
		case s.C <- ev:
		default:
			s.resync.Store(true)
		}
	}
}

// Subscribe returns the subscription and the events after since that are
// still in the ring. resync is true when since is older than the ring holds,
// in which case the client should reload state.
func (h *Hub) Subscribe(since uint64) (sub *Sub, replay []proto.Event, resync bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sub = &Sub{C: make(chan proto.Event, subQueue)}
	h.subs[sub] = struct{}{}
	if since == 0 || since >= h.seq {
		return sub, nil, false
	}
	if len(h.ring) == 0 || h.ring[0].Seq > since+1 {
		return sub, nil, true
	}
	for _, ev := range h.ring {
		if ev.Seq > since {
			replay = append(replay, ev)
		}
	}
	return sub, replay, false
}

func (h *Hub) Unsubscribe(sub *Sub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, sub)
}
