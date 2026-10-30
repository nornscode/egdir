package supervisor

import (
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

func TestHubReplayAndResync(t *testing.T) {
	h := NewHub()
	for i := 0; i < 5; i++ {
		h.Publish(proto.Event{Type: "agent.changed"})
	}
	sub, replay, resync := h.Subscribe(3)
	if resync || len(replay) != 2 || replay[0].Seq != 4 || replay[1].Seq != 5 {
		t.Fatalf("replay from 3: %v %v", replay, resync)
	}
	h.Unsubscribe(sub)
	for i := 0; i < ringSize+10; i++ {
		h.Publish(proto.Event{Type: "agent.changed"})
	}
	if _, _, resync := h.Subscribe(3); !resync {
		t.Fatal("ancient since should demand a resync")
	}
	if _, replay, resync := h.Subscribe(h.Seq()); resync || len(replay) != 0 {
		t.Fatal("current since replays nothing")
	}
}

func TestSlowSubscriberDoesNotBlock(t *testing.T) {
	h := NewHub()
	sub, _, _ := h.Subscribe(0)
	for i := 0; i < subQueue+50; i++ {
		h.Publish(proto.Event{Type: "agent.changed"}) // must not block
	}
	if len(sub.C) != subQueue || !sub.NeedsResync() || sub.NeedsResync() {
		t.Fatalf("queue %d; resync flag should be set once", len(sub.C))
	}
}
