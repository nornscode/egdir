package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/transcript"
)

// Slice B of docs/best-in-breed.md: the supervisor's side of subagents and
// failures. The hook does the arithmetic (internal/hook/subagent_test.go,
// from Claude Code's own payloads); these are the reports it then sends.

func count(n int) *int { return &n }

// subagentFixture is a thread "fix" with one agent whose turn began at now-1h.
func subagentFixture(t *testing.T) (*Service, context.Context, *time.Time) {
	t.Helper()
	_, svc, st, _ := threadFixture(t)
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	// Two hours on, so reports stamped in the last hour are news: opening the thread acknowledged it.
	now := time.Now().Truncate(time.Second).Add(2 * time.Hour)
	svc.now = func() time.Time { return now }
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Thread: v.ID, Event: "UserPromptSubmit", State: "working", At: now.Add(-time.Hour)})
	return svc, ctx, &now
}

func agentOf(t *testing.T, svc *Service) proto.AgentView {
	t.Helper()
	a, perr := svc.Agent("main/fix/agent")
	if perr != nil {
		t.Fatal(perr)
	}
	return a
}

// A Stop that lists a running subagent leaves the agent working, with the
// count, and raises no attention; its thread is working too. The stuck
// clock and the stale mark pause for as long as that Stop is the last word,
// since a child inside a long tool call sends nothing.
func TestAStopWithARunningSubagentIsWorkingAndNeverStuck(t *testing.T) {
	svc, ctx, now := subagentFixture(t)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "SubagentStart", State: "working", AgentID: "a1", AgentType: "general-purpose",
		Subagents: count(1), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-50 * time.Minute)})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "working", Subagents: count(2), SubagentsFailed: count(0), Shells: count(1),
		BackgroundTasks: []proto.BackgroundTask{{ID: "a1", Type: "subagent", Status: "running", AgentType: "general-purpose"}, {ID: "a2", Type: "subagent", Status: "running"}, {ID: "s1", Type: "shell", Status: "running", Command: "npm run dev"}},
		At:              now.Add(-45 * time.Minute)})
	a := agentOf(t, svc)
	if a.Activity != model.ActivityWorking || a.Attention != model.AttentionNone || a.Stale {
		t.Fatalf("held: %s attention %q stale %v", a.Activity, a.Attention, a.Stale)
	}
	if a.Children.Running != 2 || a.Children.Failed != 0 || a.Children.Shells != 1 || a.Children.String() != "2 sub" {
		t.Fatalf("count: %+v %q", a.Children, a.Children)
	}
	if tv := threadNamed(t, svc, "fix"); tv.Activity != model.ActivityWorking || tv.Attention != model.AttentionNone {
		t.Fatalf("thread: %s %q", tv.Activity, tv.Attention)
	}
	*now = now.Add(3 * time.Hour)
	svc.checkStuck(ctx)
	if a = agentOf(t, svc); a.Activity != model.ActivityWorking || a.Stale {
		t.Fatalf("three quiet hours with a child running: %s stale %v %q", a.Activity, a.Stale, a.Observation.Message)
	}

	// The count survives the supervisor: it is stored with the agent.
	stored, err := svc.store.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range stored {
		if s.Name == "fix/agent" {
			found = true
			if s.Children.Running != 2 || s.Children.Shells != 1 || s.Children.At.IsZero() {
				t.Fatalf("stored count: %+v", s.Children)
			}
		}
	}
	if !found {
		t.Fatal("agent not stored")
	}

	// The hand-back is a prompt, and the last Stop has none running: a finished turn.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "UserPromptSubmit", State: "working", Subagents: count(1), SubagentsFailed: count(0), Shells: count(1), At: *now})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "idle", Subagents: count(0), SubagentsFailed: count(0), Shells: count(1), At: now.Add(time.Second)})
	if a = agentOf(t, svc); a.Activity != model.ActivityIdle || a.Attention != model.AttentionCompleted || a.Children.Running != 0 || a.Children.String() != "" {
		t.Fatalf("after the last stop: %s %q %+v", a.Activity, a.Attention, a.Children)
	}
}

// When the last listed child ends and nothing follows, the clock runs again
// from that moment: the stuck rule stays for a hand-back that never comes.
func TestTheStuckClockResumesWhenTheLastChildEnds(t *testing.T) {
	svc, ctx, now := subagentFixture(t)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "working", Subagents: count(1), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-45 * time.Minute)})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "SubagentStop", State: "working", AgentID: "a1", AgentType: "general-purpose",
		Subagents: count(0), SubagentsFailed: count(0), Shells: count(0), At: *now})
	svc.checkStuck(ctx)
	if a := agentOf(t, svc); a.Activity != model.ActivityWorking {
		t.Fatalf("stuck the moment its child ended: %s %q", a.Activity, a.Observation.Message)
	}
	*now = now.Add(21 * time.Minute)
	svc.checkStuck(ctx)
	if a := agentOf(t, svc); a.Activity != model.ActivityFailed || a.Observation.Message != "no event for 21m" {
		t.Fatalf("21 minutes after its last child: %s %q", a.Activity, a.Observation.Message)
	}
}

// A child's event belongs to the child: the agent's own last word, its
// time, and its attention stay, whatever state the report repeats.
func TestAChildsEventNeverMovesItsAgent(t *testing.T) {
	svc, ctx, now := subagentFixture(t)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "idle", At: now.Add(-30 * time.Minute)})
	before := agentOf(t, svc)
	if before.Attention != model.AttentionCompleted {
		t.Fatalf("a finished turn: %q", before.Attention)
	}
	for i, ev := range []string{"SubagentStart", "UserPromptSubmit", "Stop", "SubagentStop", "SessionEnd", "StopFailure", "Notification"} {
		at := now.Add(time.Duration(i-20) * time.Minute)
		// With the hook's state, and as `eg event` would send it, without.
		_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: ev, State: "idle", AgentID: "a1", AgentType: "general-purpose", NotificationType: "idle_prompt", At: at})
		_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: ev, AgentID: "a1", AgentType: "general-purpose", NotificationType: "auth_success", At: at.Add(time.Second)})
		if a := agentOf(t, svc); a.Observation != before.Observation || a.Attention != before.Attention {
			t.Fatalf("a child's %s moved its agent:\n%+v\n%+v", ev, before.Observation, a.Observation)
		}
	}
	// It is still history.
	events, perr := svc.History(ctx, "main/fix/agent", 100)
	if perr != nil {
		t.Fatal(perr)
	}
	seen := false
	for _, e := range events {
		seen = seen || e.Kind == "SubagentStart"
	}
	if !seen {
		t.Fatalf("a child's events left no history: %+v", events)
	}
}

// The exception: a child that asks the person something. The ask shows in
// the agent's own TUI, so the agent is waiting, with the tool the child wants.
func TestAChildsPermissionRequestMakesItsAgentWait(t *testing.T) {
	svc, ctx, now := subagentFixture(t)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "working", Subagents: count(1), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-10 * time.Minute)})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "PermissionRequest", State: "waiting", AgentID: "a1", AgentType: "general-purpose",
		Tool: "Bash", ToolInput: "touch probe2.txt", Subagents: count(1), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-5 * time.Minute)})
	a := agentOf(t, svc)
	if a.Activity != model.ActivityWaiting || a.Attention != model.AttentionWaiting || a.Ask == nil || a.Ask.Tool != "Bash" || a.Ask.Input != "touch probe2.txt" {
		t.Fatalf("a child's ask: %s %q %+v", a.Activity, a.Attention, a.Ask)
	}
	// Without the hook's state the event itself says so.
	svc2, ctx2, now2 := subagentFixture(t)
	_ = svc2.Report(ctx2, proto.ReportParams{Window: "fix/agent", Event: "PermissionRequest", AgentID: "a1", Tool: "Bash", At: *now2})
	if a := agentOf(t, svc2); a.Activity != model.ActivityWaiting {
		t.Fatalf("a child's ask with no state: %s", a.Activity)
	}
}

// StopFailure fails the agent the moment its turn dies, with the reason,
// and raises attention; a child's fails only the child, which is a count.
func TestStopFailure(t *testing.T) {
	svc, ctx, now := subagentFixture(t)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "StopFailure", State: "working", AgentID: "a1", AgentType: "general-purpose", Error: "server_error",
		Message: "server_error: API Error: 529 Overloaded.", Subagents: count(2), SubagentsFailed: count(1), Shells: count(0), At: now.Add(-10 * time.Minute)})
	a := agentOf(t, svc)
	if a.Activity != model.ActivityWorking || a.Attention != model.AttentionNone || a.Children.Failed != 1 || a.Children.String() != "2 sub, 1 failed" {
		t.Fatalf("a failed child: %s %q %+v", a.Activity, a.Attention, a.Children)
	}
	if tv := threadNamed(t, svc, "fix"); tv.Attention != model.AttentionNone {
		t.Fatalf("a failed child raised attention on its thread: %q", tv.Attention)
	}

	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "StopFailure", State: "failed", Error: "server_error",
		Message: "server_error: API Error: 529 Overloaded.", At: now.Add(-5 * time.Minute)})
	a = agentOf(t, svc)
	if a.Activity != model.ActivityFailed || a.Attention != model.AttentionFailed || a.Inferred || a.Observation.Message != "server_error: API Error: 529 Overloaded." {
		t.Fatalf("a failed turn: %s %q %+v", a.Activity, a.Attention, a.Observation)
	}
	if tv := threadNamed(t, svc, "fix"); tv.Activity != model.ActivityFailed || tv.Attention != model.AttentionFailed {
		t.Fatalf("its thread: %s %q", tv.Activity, tv.Attention)
	}
	// The next prompt is the agent's word again.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "UserPromptSubmit", State: "working", At: *now})
	if a = agentOf(t, svc); a.Activity != model.ActivityWorking {
		t.Fatalf("after the next prompt: %s", a.Activity)
	}
	// As `eg event` sends it, with no state.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "StopFailure", At: now.Add(time.Second)})
	if a = agentOf(t, svc); a.Activity != model.ActivityFailed {
		t.Fatalf("StopFailure with no state: %s", a.Activity)
	}
}

// A report with no counts, from a hook of before or from `eg event`, leaves
// the count alone, and a late one never moves it back.
func TestCountsAreOptionalAndNeverMoveBack(t *testing.T) {
	svc, ctx, now := subagentFixture(t)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "working", Subagents: count(2), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-10 * time.Minute)})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Notification", NotificationType: "auth_success", State: "working", At: now.Add(-9 * time.Minute)})
	if a := agentOf(t, svc); a.Children.Running != 2 {
		t.Fatalf("a report with no counts changed them: %+v", a.Children)
	}
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "SubagentStart", State: "working", AgentID: "a0", Subagents: count(1), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-20 * time.Minute)})
	if a := agentOf(t, svc); a.Children.Running != 2 {
		t.Fatalf("a late report moved the count back: %+v", a.Children)
	}
}

// The state file the hook writes carries all of it to the supervisor's
// poll, which is the only path out of a container.
func TestHookFileCarriesTheChildAndTheCounts(t *testing.T) {
	var h hookFile
	file := `{"window":"fix/agent","at":"2026-12-09T14:41:07Z","event":"PermissionRequest","state":"waiting","agent_id":"a1","agent_type":"general-purpose",
		"tool":"Bash","tool_input":"touch probe2.txt","subagents":1,"subagents_failed":0,"shells":2,"children":{"a1":"running"},
		"background_tasks":[{"id":"a1","type":"subagent","status":"running","description":"Touch probe file","agent_type":"general-purpose"}]}`
	if err := json.Unmarshal([]byte(file), &h); err != nil {
		t.Fatal(err)
	}
	p, ok := h.params("main")
	if !ok || p.AgentID != "a1" || p.AgentType != "general-purpose" || p.Subagents == nil || *p.Subagents != 1 || p.Shells == nil || *p.Shells != 2 ||
		p.SubagentsFailed == nil || len(p.BackgroundTasks) != 1 || p.BackgroundTasks[0].Description != "Touch probe file" {
		t.Fatalf("params: %+v", p)
	}
	// A file from a hook of before names none of it.
	h = hookFile{}
	_ = json.Unmarshal([]byte(`{"window":"fix/agent","at":"2026-12-09T14:41:07Z","event":"Stop","state":"idle"}`), &h)
	if p, ok := h.params("main"); !ok || p.Subagents != nil || p.SubagentsFailed != nil || p.Shells != nil || p.AgentID != "" {
		t.Fatalf("an old file: %+v", p)
	}
}

// For an agent whose settings lack StopFailure, the transcript says it: an
// entry with isApiErrorMessage at the end of a working agent's file fails
// it, with the same reason. These are Claude Code's own entries, a 529
// (2.1.337) and a 400 (2.1.340).
func TestTranscriptAPIErrorFailsAWorkingAgent(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{"transcript-fail529.jsonl", "server_error: API Error: 529 Overloaded. This is a server-side issue, usually temporary — try again in a moment. If it persists, check your inference gateway (127.0.0.1:18529)."},
		{"transcript-fail400.jsonl", "unknown: API Error: 400 stub says no"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			ctx := context.Background()
			svc, home := transcriptService(t)
			data, err := os.ReadFile(filepath.Join("..", "hook", "testdata", "spike1", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			lines := splitLines(data)
			if len(lines) != 2 {
				t.Fatalf("fixture: %d lines", len(lines))
			}
			var first struct {
				Timestamp time.Time `json:"timestamp"`
			}
			_ = json.Unmarshal([]byte(lines[0]), &first)
			cwd := "/home/dev/projects/demo"
			path := transcript.Path(home, cwd, "sess-1")
			appendFile(t, path, lines[0])
			svc.now = func() time.Time { return first.Timestamp.Add(10 * time.Minute) }
			if perr := svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "UserPromptSubmit", State: "working", SessionID: "sess-1", Cwd: cwd, At: first.Timestamp.Truncate(time.Second)}); perr != nil {
				t.Fatal(perr)
			}
			a, _ := svc.Agent("main/claude")
			svc.mu.Lock()
			svc.agents[a.ID].Lifecycle = model.LifecycleLive
			svc.mu.Unlock()
			svc.pollTranscripts(ctx)
			if a, _ = svc.Agent("main/claude"); a.Activity != model.ActivityWorking {
				t.Fatalf("before the error: %s", a.Activity)
			}
			appendFile(t, path, lines[1])
			svc.pollTranscripts(ctx)
			a, _ = svc.Agent("main/claude")
			if a.Activity != model.ActivityFailed || a.Attention != model.AttentionFailed || a.Observation.Source != model.SourceTranscript || a.Observation.Message != tc.want {
				t.Fatalf("after the error: %s %q %s %q", a.Activity, a.Attention, a.Observation.Source, a.Observation.Message)
			}
			// The hook, when it does speak, is the agent's word.
			_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "UserPromptSubmit", State: "working", SessionID: "sess-1", At: first.Timestamp.Add(5 * time.Minute)})
			svc.pollTranscripts(ctx)
			if a, _ = svc.Agent("main/claude"); a.Activity != model.ActivityWorking {
				t.Fatalf("after the next prompt: %s", a.Activity)
			}
		})
	}
}

// An error the conversation moved past, or one already in the file of an
// agent that is not working, fails nothing; nor does a subagent's.
func TestTranscriptAPIErrorOnlyAtTheEndOfAWorkingTurn(t *testing.T) {
	ctx := context.Background()
	svc, home := transcriptService(t)
	cwd := "/home/dev/projects/demo"
	path := transcript.Path(home, cwd, "sess-1")
	errLine := func(uuid, at string, side bool) string {
		sidechain := `"isSidechain":false`
		if side {
			sidechain = `"isSidechain":true,"agentId":"a1"`
		}
		return `{` + sidechain + `,"type":"assistant","uuid":"` + uuid + `","timestamp":"` + at + `","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 529"}]},"error":"server_error","isApiErrorMessage":true}` + "\n"
	}
	later := `{"isSidechain":false,"type":"user","message":{"role":"user","content":"try again"},"uuid":"u9","timestamp":"2026-10-30T10:40:00.000Z"}` + "\n"
	at := time.Date(2026, 10, 30, 10, 36, 0, 0, time.UTC)
	svc.now = func() time.Time { return at.Add(10 * time.Minute) }
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "UserPromptSubmit", State: "working", SessionID: "sess-1", Cwd: cwd, At: at})
	a, _ := svc.Agent("main/claude")
	svc.mu.Lock()
	svc.agents[a.ID].Lifecycle = model.LifecycleLive
	svc.mu.Unlock()

	// A subagent's error, and one the conversation moved past.
	appendFile(t, path, userLine+errLine("e1", "2026-10-30T10:37:00.000Z", true))
	svc.pollTranscripts(ctx)
	appendFile(t, path, errLine("e2", "2026-10-30T10:38:00.000Z", false)+later)
	svc.pollTranscripts(ctx)
	if a, _ = svc.Agent("main/claude"); a.Activity != model.ActivityWorking {
		t.Fatalf("a child's error or a passed one failed the agent: %s %q", a.Activity, a.Observation.Message)
	}
	// One from before the turn the agent is in.
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "UserPromptSubmit", State: "working", SessionID: "sess-1", At: at.Add(8 * time.Minute)})
	appendFile(t, path, errLine("e3", "2026-10-30T10:41:00.000Z", false))
	svc.pollTranscripts(ctx)
	if a, _ = svc.Agent("main/claude"); a.Activity != model.ActivityWorking {
		t.Fatalf("an error older than the prompt failed the agent: %s", a.Activity)
	}
	// An idle agent's file is only history.
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "Stop", State: "idle", SessionID: "sess-1", At: at.Add(9 * time.Minute)})
	appendFile(t, path, errLine("e4", "2026-10-30T10:46:00.000Z", false))
	svc.pollTranscripts(ctx)
	if a, _ = svc.Agent("main/claude"); a.Activity != model.ActivityIdle {
		t.Fatalf("an error in an idle agent's file: %s", a.Activity)
	}
}

func splitLines(data []byte) []string {
	var out []string
	start := 0
	for i, b := range data {
		if b == '\n' {
			if i > start {
				out = append(out, string(data[start:i+1]))
			}
			start = i + 1
		}
	}
	return out
}

// The state file holds one event. When a child's has replaced the agent's
// own there before the poll saw it, as inside a container, the file still
// names that event and its time, and the agent catches up; a child's event
// that arrives late with an older word changes nothing.
func TestAChildsEventCarriesTheAgentsOwnLastEvent(t *testing.T) {
	svc, ctx, now := subagentFixture(t)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "idle", At: now.Add(-30 * time.Minute)})
	// Missed: a prompt at -10m. Seen: the SubagentStart after it.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "SubagentStart", State: "working", AgentID: "a1", AgentType: "general-purpose",
		OwnEvent: "UserPromptSubmit", OwnAt: now.Add(-10 * time.Minute), Subagents: count(1), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-9 * time.Minute)})
	a := agentOf(t, svc)
	if a.Activity != model.ActivityWorking || a.Observation.Event != "UserPromptSubmit" || !a.Observation.At.Equal(now.Add(-10*time.Minute)) || a.Children.Running != 1 {
		t.Fatalf("caught up: %s %+v %+v", a.Activity, a.Observation, a.Children)
	}
	// The agent's Stop, then its child's stop from the same second, late, still saying working.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "Stop", State: "idle", Subagents: count(0), SubagentsFailed: count(0), Shells: count(0), At: now.Add(-5 * time.Minute)})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Event: "SubagentStop", State: "working", AgentID: "a1", AgentType: "general-purpose",
		OwnEvent: "UserPromptSubmit", OwnAt: now.Add(-10 * time.Minute), At: now.Add(-5 * time.Minute)})
	if a = agentOf(t, svc); a.Activity != model.ActivityIdle || a.Observation.Event != "Stop" || a.Attention != model.AttentionCompleted {
		t.Fatalf("a late child's event moved its agent back: %s %+v", a.Activity, a.Observation)
	}
}
