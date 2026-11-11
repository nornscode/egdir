package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// An agent working with no hook event for stuck_after is failed with the
// silence as its reason, its thread with it; the next event clears it.
func TestWorkingWithNoEventIsStuck(t *testing.T) {
	_, svc, st, _ := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	now := time.Now().Truncate(time.Second)
	svc.now = func() time.Time { return now }
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Thread: v.ID, Event: "UserPromptSubmit", At: now.Add(-19 * time.Minute)})
	svc.checkStuck(ctx)
	if a, _ := svc.Agent("main/fix/agent"); a.Activity != model.ActivityWorking {
		t.Fatalf("19 minutes quiet is still working: %s", a.Activity)
	}

	now = now.Add(2 * time.Minute)
	svc.checkStuck(ctx)
	a, _ := svc.Agent("main/fix/agent")
	if a.Activity != model.ActivityFailed || a.Attention != model.AttentionFailed || a.Observation.Message != "no event for 21m" {
		t.Fatalf("stuck: %s %s %q", a.Activity, a.Attention, a.Observation.Message)
	}
	if tv := threadNamed(t, svc, "fix"); tv.Activity != model.ActivityFailed || tv.Attention != model.AttentionFailed {
		t.Fatalf("thread of a stuck agent: %s %s", tv.Activity, tv.Attention)
	}
	// Once failed it stays one failure, not one a poll.
	at := a.Observation.At
	now = now.Add(time.Minute)
	svc.checkStuck(ctx)
	if a, _ = svc.Agent("main/fix/agent"); !a.Observation.At.Equal(at) {
		t.Fatalf("stuck again: %+v", a.Observation)
	}
	// The next event, even one stamped before the failure, is the agent's word.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", At: now.Add(-30 * time.Second)})
	if a, _ = svc.Agent("main/fix/agent"); a.Activity != model.ActivityIdle {
		t.Fatalf("after its next event: %s", a.Activity)
	}

	// stuck_after 0 turns it off.
	svc.cfg.Supervisor.StuckAfter.Duration = 0
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "UserPromptSubmit", At: now})
	if a, _ = svc.Agent("main/fix/agent"); a.Activity != model.ActivityWorking {
		t.Fatalf("working again: %s", a.Activity)
	}
	now = now.Add(time.Hour)
	svc.checkStuck(ctx)
	if a, _ = svc.Agent("main/fix/agent"); a.Activity == model.ActivityFailed {
		t.Fatal("stuck_after 0 still fails agents")
	}
}

// A heartbeat is "seen now" and nothing else: the agent's state, its
// history, its attention and what subscribers hear are all as they were.
func TestHeartbeatIsOnlyATime(t *testing.T) {
	_, svc, st, _ := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	now := time.Now().Truncate(time.Second)
	svc.now = func() time.Time { return now }
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Thread: v.ID, Event: "PermissionRequest", Tool: "Bash", ToolInput: "go test", At: now.Add(-time.Minute)})
	before, _ := svc.Agent("main/fix/agent")
	history := func() int {
		events, perr := svc.History(ctx, "main/fix/agent", 100)
		if perr != nil {
			t.Fatal(perr)
		}
		return len(events)
	}
	rows := history()
	sub, _, _ := svc.hub.Subscribe(svc.hub.Seq())
	defer svc.hub.Unsubscribe(sub)

	beat := now.Add(-10 * time.Second)
	if perr := svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "PostToolUse", At: beat}); perr != nil {
		t.Fatal(perr)
	}
	after, _ := svc.Agent("main/fix/agent")
	if !after.HeartbeatAt.Equal(beat) {
		t.Fatalf("heartbeat time: %v", after.HeartbeatAt)
	}
	after.HeartbeatAt = before.HeartbeatAt
	if after.Observation != before.Observation || after.Activity != before.Activity || after.Attention != before.Attention || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("a heartbeat changed the agent:\n%+v\n%+v", before, after)
	}
	if got := history(); got != rows {
		t.Fatalf("a heartbeat left history: %d rows, was %d", got, rows)
	}
	select {
	case e := <-sub.C:
		t.Fatalf("a heartbeat was published: %+v", e)
	default:
	}

	// An older beat does not move the time back, and a window nobody has seen gets no agent.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "PostToolUse", At: beat.Add(-time.Minute)})
	if a, _ := svc.Agent("main/fix/agent"); !a.HeartbeatAt.Equal(beat) {
		t.Fatalf("a late heartbeat moved the time: %v", a.HeartbeatAt)
	}
	_ = svc.Report(ctx, proto.ReportParams{Window: "nobody", Event: "PostToolUse", At: now})
	if _, perr := svc.Agent("main/nobody"); perr == nil {
		t.Fatal("a heartbeat made an agent")
	}
}

// A turn that keeps calling tools never trips stuck, however long it runs;
// when the calls stop, stuck times from the last one. The beats come the
// way they do in life, through the hook's file.
func TestHeartbeatsKeepAWorkingAgentFromStuck(t *testing.T) {
	_, svc, st, _ := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	if err := os.MkdirAll(svc.cfg.Paths.Events, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	svc.now = func() time.Time { return now }
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Thread: v.ID, Event: "UserPromptSubmit", At: now})
	start := now
	beat := func() {
		// The hook names the file for fix/agent with its slash encoded.
		body := `{"window":"fix/agent","at":"` + now.UTC().Format(time.RFC3339) + `","event":"PostToolUse"}` + "\n"
		if err := os.WriteFile(filepath.Join(svc.cfg.Paths.Events, "fix%2Fagent.beat"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		svc.pollHookFiles(ctx)
	}
	for i := 0; i < 12; i++ { // an hour, a tool call every five minutes
		now = now.Add(5 * time.Minute)
		beat()
		svc.checkStuck(ctx)
		if a, _ := svc.Agent("main/fix/agent"); a.Activity != model.ActivityWorking {
			t.Fatalf("%s into a busy turn: %s %q", now.Sub(start), a.Activity, a.Observation.Message)
		}
	}
	now = now.Add(19 * time.Minute)
	svc.pollHookFiles(ctx) // the old beat, read again, is not a new one
	svc.checkStuck(ctx)
	if a, _ := svc.Agent("main/fix/agent"); a.Activity != model.ActivityWorking {
		t.Fatalf("19 minutes after the last tool: %s", a.Activity)
	}
	now = now.Add(2 * time.Minute)
	svc.pollHookFiles(ctx)
	svc.checkStuck(ctx)
	if a, _ := svc.Agent("main/fix/agent"); a.Activity != model.ActivityFailed || a.Observation.Message != "no event for 21m" {
		t.Fatalf("after the calls stop: %s %q", a.Activity, a.Observation.Message)
	}
}
