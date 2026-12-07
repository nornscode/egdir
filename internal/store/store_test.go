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

func TestThreadRoundTripAndAgentThreadColumns(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Unix(1761700000, 0)
	th := model.Thread{ID: "th1", WorkspaceID: "main", Name: "login-bug", Branch: "login-bug", Dir: "/t/login-bug", Components: []string{"egdir", "norns"}, CreatedAt: now}
	if err := s.PutThread(ctx, th); err != nil {
		t.Fatal(err)
	}
	th.ArchivedAt = now.Add(time.Hour)
	th.Session = "sess-1"
	th.PRs = []model.PR{{Component: "egdir", URL: "https://github.com/nornscode/egdir/pull/7"}}
	th.Opened = []string{"https://github.com/nornscode/egdir/pull/8"}
	if err := s.PutThread(ctx, th); err != nil {
		t.Fatal(err)
	}
	got, err := s.Threads(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("threads: %v %v", got, err)
	}
	if got[0].Name != "login-bug" || len(got[0].Components) != 2 || !got[0].ArchivedAt.Equal(th.ArchivedAt) || got[0].Open() || got[0].Session != "sess-1" {
		t.Fatalf("round trip lost something: %+v", got[0])
	}
	if got[0].PRFor("egdir") != "https://github.com/nornscode/egdir/pull/7" || got[0].PRFor("norns") != "" {
		t.Fatalf("pull requests not kept: %+v", got[0].PRs)
	}
	if len(got[0].Opened) != 1 || got[0].Opened[0] != "https://github.com/nornscode/egdir/pull/8" {
		t.Fatalf("opened pull requests not kept: %+v", got[0].Opened)
	}
	if err := s.PutWorkspace(ctx, model.Workspace{ID: "main", Name: "main", Kind: "main", Session: "main"}, now); err != nil {
		t.Fatal(err)
	}
	a := model.Agent{ID: "ag1", WorkspaceID: "main", ThreadID: "th1", Name: "login-bug", Lifecycle: model.LifecycleLive, CreatedAt: now, UpdatedAt: now,
		Observation: model.Observation{Activity: model.ActivityWaiting, Source: model.SourceHook, At: now, Event: "PermissionRequest", Tool: "Bash", ToolInput: "go test ./..."}}
	if err := s.PutAgent(ctx, a); err != nil {
		t.Fatal(err)
	}
	agents, err := s.Agents(ctx)
	if err != nil || len(agents) != 1 {
		t.Fatalf("agents: %v %v", agents, err)
	}
	if agents[0].ThreadID != "th1" || agents[0].Observation.Tool != "Bash" || agents[0].Observation.ToolInput != "go test ./..." {
		t.Fatalf("thread and ask columns not kept: %+v", agents[0])
	}
	if err := s.DeleteThread(ctx, "th1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Threads(ctx); len(got) != 0 {
		t.Fatalf("thread not deleted: %v", got)
	}
}
