package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "eg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestAgentRoundTripAndUpsert(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Unix(1761700000, 0)
	if err := s.PutWorkspace(ctx, model.Workspace{ID: "main", Name: "main", Kind: "main", Session: "main"}, now); err != nil {
		t.Fatal(err)
	}
	a := model.Agent{ID: "ag1", WorkspaceID: "main", Name: "claude", WindowID: "@1", PaneID: "%1", Dir: "/p", Lifecycle: model.LifecycleLive,
		Observation: model.Observation{Activity: model.ActivityWaiting, Source: model.SourceHook, At: now, Event: "Notification", Message: "may I?"},
		CreatedAt:   now, UpdatedAt: now}
	if err := s.PutAgent(ctx, a); err != nil {
		t.Fatal(err)
	}
	a.Lifecycle = model.LifecycleExited
	a.AckAt = now.Add(time.Minute)
	if err := s.PutAgent(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, err := s.Agents(ctx)
	if err != nil || len(got) != 1 {
		t.Fatal(err, got)
	}
	g := got[0]
	if g.Lifecycle != model.LifecycleExited || g.Observation.Message != "may I?" || !g.Observation.At.Equal(now) || !g.AckAt.Equal(now.Add(time.Minute)) || g.PaneID != "%1" {
		t.Fatalf("round trip lost data: %+v", g)
	}
}

func TestEventDedupe(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	e := EventRecord{AgentID: "ag1", Kind: "Stop", Activity: model.ActivityIdle, Source: model.SourceHook, At: time.Now(), ReceivedAt: time.Now(), Dedupe: "main|claude|2026-10-29T12:00:00Z|Stop"}
	if err := s.AddEvent(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := s.AddEvent(ctx, e); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second insert: %v, want ErrDuplicate", err)
	}
	e.Dedupe = ""
	if err := s.AddEvent(ctx, e); err != nil {
		t.Fatalf("events without a dedupe key must always insert: %v", err)
	}
	evs, err := s.Events(ctx, "ag1", 10)
	if err != nil || len(evs) != 2 {
		t.Fatal(err, len(evs))
	}
}

func TestClients(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := ClientRecord{TTY: "/dev/ttys003", OriginSession: "main", OverviewWindow: "@4", ViewerSession: "eg-ttys003", AgentID: "ag1", UpdatedAt: time.Now()}
	if err := s.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Client(ctx, c.TTY)
	if err != nil || !ok || got.OverviewWindow != "@4" || got.ViewerSession != "eg-ttys003" {
		t.Fatal(err, ok, got)
	}
	if _, ok, _ := s.Client(ctx, "/dev/nope"); ok {
		t.Fatal("unknown tty reported present")
	}
	if err := s.DeleteClient(ctx, c.TTY); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Client(ctx, c.TTY); ok {
		t.Fatal("deleted client still present")
	}
}
