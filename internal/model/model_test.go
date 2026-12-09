package model

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func agent(act Activity, event string, at time.Time, lc Lifecycle) Agent {
	return Agent{Lifecycle: lc, Observation: Observation{Activity: act, Source: SourceHook, At: at, Event: event}}
}

func TestDescribeAttention(t *testing.T) {
	cases := []struct {
		name string
		a    Agent
		want Attention
	}{
		{"waiting asks", agent(ActivityWaiting, "Notification", t0, LifecycleLive), AttentionWaiting},
		{"working is quiet", agent(ActivityWorking, "UserPromptSubmit", t0, LifecycleLive), AttentionNone},
		{"stop completes", agent(ActivityIdle, "Stop", t0, LifecycleLive), AttentionCompleted},
		{"session start is just idle", agent(ActivityIdle, "SessionStart", t0, LifecycleLive), AttentionNone},
		{"dead pane after working is failure", agent(ActivityWorking, "UserPromptSubmit", t0, LifecycleExited), AttentionFailed},
		{"dead pane after idle is exited", agent(ActivityIdle, "Stop", t0, LifecycleExited), AttentionExited},
		{"shell after working is failure", agent(ActivityWorking, "UserPromptSubmit", t0, LifecycleShell), AttentionFailed},
		{"shell after a clean end is nothing", agent(ActivityIdle, "Stop", t0, LifecycleShell), AttentionNone},
		{"gone is nothing", agent(ActivityWaiting, "Notification", t0, LifecycleGone), AttentionNone},
		{"a shell window that never ran an agent is nothing", Agent{Lifecycle: LifecycleShell}, AttentionNone},
	}
	for _, c := range cases {
		if got := Describe(c.a, t0.Add(time.Second), 10*time.Minute).Attention; got != c.want {
			t.Errorf("%s: attention %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAckClearsAttentionUntilNextObservation(t *testing.T) {
	a := agent(ActivityWaiting, "Notification", t0, LifecycleLive)
	a.AckAt = t0
	if got := Describe(a, t0, 0).Attention; got != AttentionNone {
		t.Fatalf("acked agent still %q", got)
	}
	if !a.Apply(Observation{Activity: ActivityWaiting, Source: SourceHook, At: t0.Add(time.Minute)}) {
		t.Fatal("newer observation not applied")
	}
	if got := Describe(a, t0.Add(time.Minute), 0).Attention; got != AttentionWaiting {
		t.Fatalf("new ask after ack should need attention, got %q", got)
	}
}

func TestStaleWorking(t *testing.T) {
	a := agent(ActivityWorking, "UserPromptSubmit", t0, LifecycleLive)
	if Describe(a, t0.Add(5*time.Minute), 10*time.Minute).Stale {
		t.Fatal("fresh working marked stale")
	}
	s := Describe(a, t0.Add(15*time.Minute), 10*time.Minute)
	if !s.Stale || s.Activity != ActivityWorking {
		t.Fatalf("old working should be stale working, got %+v", s)
	}
}

func TestLateAndDuplicateObservations(t *testing.T) {
	a := agent(ActivityIdle, "Stop", t0, LifecycleLive)
	if a.Apply(Observation{Activity: ActivityWorking, Source: SourceHook, At: t0.Add(-time.Minute)}) {
		t.Fatal("late observation moved the agent backwards")
	}
	if a.Apply(Observation{Activity: ActivityFailed, Source: SourceTmux, At: t0}) {
		t.Fatal("inference at the same instant beat the hook")
	}
	b := Agent{Observation: Observation{Activity: ActivityUnknown, Source: SourceTmux, At: t0}}
	if !b.Apply(Observation{Activity: ActivityIdle, Source: SourceHook, At: t0.Add(-time.Hour)}) {
		t.Fatal("an older hook report must still replace a tmux inference")
	}
	if !a.Apply(Observation{Activity: ActivityIdle, Source: SourceHook, At: t0}) {
		t.Fatal("same-time hook report should re-apply (idempotent duplicate)")
	}
}

func TestInferredIsVisible(t *testing.T) {
	a := Agent{Lifecycle: LifecycleLive, Observation: Observation{Activity: ActivityIdle, Source: SourceTmux, At: t0}}
	if !Describe(a, t0, 0).Inferred {
		t.Fatal("tmux-sourced state should read as inferred")
	}
}

func TestHookActivity(t *testing.T) {
	if HookActivity("Notification", "idle_prompt", ActivityWorking) != ActivityIdle {
		t.Fatal("idle_prompt")
	}
	if HookActivity("Notification", "something_new", ActivityWorking) != ActivityWorking {
		t.Fatal("unknown notification should keep previous")
	}
	if HookActivity("PostToolUse", "", ActivityWorking) != ActivityWorking {
		t.Fatal("other events keep previous")
	}
}

func TestRollup(t *testing.T) {
	live := func(act Activity, event string) Agent { return agent(act, event, t0, LifecycleLive) }
	cases := []struct {
		name    string
		agents  []Agent
		wantAct Activity
		wantAtt Attention
	}{
		{"no agents is unknown", nil, ActivityUnknown, AttentionNone},
		{"one idle", []Agent{live(ActivityIdle, "SessionStart")}, ActivityIdle, AttentionNone},
		{"waiting beats working", []Agent{live(ActivityWorking, "UserPromptSubmit"), live(ActivityWaiting, "Notification")}, ActivityWaiting, AttentionWaiting},
		{"failed beats working", []Agent{live(ActivityWorking, "UserPromptSubmit"), agent(ActivityWorking, "UserPromptSubmit", t0, LifecycleExited)}, ActivityFailed, AttentionFailed},
		{"working beats idle", []Agent{live(ActivityIdle, "Stop"), live(ActivityWorking, "UserPromptSubmit")}, ActivityWorking, AttentionCompleted},
		{"a shell adds nothing", []Agent{live(ActivityWorking, "UserPromptSubmit"), {Lifecycle: LifecycleShell}}, ActivityWorking, AttentionNone},
	}
	for _, c := range cases {
		act, att := Rollup(c.agents, t0.Add(time.Minute), 10*time.Minute)
		if act != c.wantAct || att != c.wantAtt {
			t.Errorf("%s: got %s/%q, want %s/%q", c.name, act, att, c.wantAct, c.wantAtt)
		}
	}
}

// A heartbeat keeps a long turn from reading working? while tools are
// still being called; without one the stale mark comes as before.
func TestHeartbeatHoldsOffStale(t *testing.T) {
	t0 := time.Now()
	a := Agent{ID: "a", Lifecycle: LifecycleLive, Observation: Observation{Activity: ActivityWorking, Source: SourceHook, At: t0}}
	if !Describe(a, t0.Add(30*time.Minute), 10*time.Minute).Stale {
		t.Fatal("a silent half hour is not stale")
	}
	a.HeartbeatAt = t0.Add(25 * time.Minute)
	if st := Describe(a, t0.Add(30*time.Minute), 10*time.Minute); st.Stale {
		t.Fatal("stale five minutes after a heartbeat")
	} else if st.Age < 29*time.Minute {
		t.Fatalf("age follows the event, got %v", st.Age)
	}
	if !Describe(a, t0.Add(40*time.Minute), 10*time.Minute).Stale {
		t.Fatal("not stale fifteen minutes after the last heartbeat")
	}
}

// A shell window never needs a person, even when an agent once ran in it.
func TestShellNeedsNobody(t *testing.T) {
	t0 := time.Now()
	a := Agent{ID: "sh", Lifecycle: LifecycleShell, Observation: Observation{Activity: ActivityDone, Source: SourceHook, At: t0.Add(-time.Hour)}}
	st := Describe(a, t0, 10*time.Minute)
	if st.Attention != AttentionNone || st.Activity != ActivityUnknown {
		t.Fatalf("shell: %+v", st)
	}
}

// An agent whose own turn ended with a subagent running is held: working,
// never stale, no attention. The count reads "2 sub, 1 failed".
func TestHeldAgentIsWorkingAndNeverStale(t *testing.T) {
	now := time.Now()
	a := Agent{Lifecycle: LifecycleLive, Children: Children{Running: 2, Failed: 1, Shells: 4},
		Observation: Observation{Activity: ActivityWorking, Source: SourceHook, Event: "Stop", At: now.Add(-3 * time.Hour)}}
	if !a.Held() || a.Children.String() != "2 sub, 1 failed" {
		t.Fatalf("held %v, count %q", a.Held(), a.Children)
	}
	if st := Describe(a, now, 10*time.Minute); st.Activity != ActivityWorking || st.Stale || st.Attention != AttentionNone {
		t.Fatalf("held: %+v", st)
	}
	// Shells hold nothing, and a turn that is running is not held.
	a.Children = Children{Shells: 4}
	if a.Held() || a.Children.String() != "" {
		t.Fatalf("shells only: held %v, count %q", a.Held(), a.Children)
	}
	a.Children, a.Observation.Event = Children{Running: 1}, "UserPromptSubmit"
	if st := Describe(a, now, 10*time.Minute); a.Held() || !st.Stale {
		t.Fatalf("a running turn with a child: held %v, %+v", a.Held(), st)
	}
	// What the session file says is the agent's word, not an inference.
	a.Observation = Observation{Activity: ActivityFailed, Source: SourceTranscript, At: now}
	if st := Describe(a, now, 0); st.Inferred || st.Attention != AttentionFailed {
		t.Fatalf("failed from the transcript: %+v", st)
	}
}
