package supervisor

import (
	"context"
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
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix", Thread: v.ID, Event: "UserPromptSubmit", At: now.Add(-19 * time.Minute)})
	svc.checkStuck(ctx)
	if a, _ := svc.Agent("main/fix"); a.Activity != model.ActivityWorking {
		t.Fatalf("19 minutes quiet is still working: %s", a.Activity)
	}

	now = now.Add(2 * time.Minute)
	svc.checkStuck(ctx)
	a, _ := svc.Agent("main/fix")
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
	if a, _ = svc.Agent("main/fix"); !a.Observation.At.Equal(at) {
		t.Fatalf("stuck again: %+v", a.Observation)
	}
	// The next event, even one stamped before the failure, is the agent's word.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix", Event: "Stop", At: now.Add(-30 * time.Second)})
	if a, _ = svc.Agent("main/fix"); a.Activity != model.ActivityIdle {
		t.Fatalf("after its next event: %s", a.Activity)
	}

	// stuck_after 0 turns it off.
	svc.cfg.Supervisor.StuckAfter.Duration = 0
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix", Event: "UserPromptSubmit", At: now})
	if a, _ = svc.Agent("main/fix"); a.Activity != model.ActivityWorking {
		t.Fatalf("working again: %s", a.Activity)
	}
	now = now.Add(time.Hour)
	svc.checkStuck(ctx)
	if a, _ = svc.Agent("main/fix"); a.Activity == model.ActivityFailed {
		t.Fatal("stuck_after 0 still fails agents")
	}
}
