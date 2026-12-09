package supervisor

// Stuck (docs/desk.md, "Process management"): an API error ends a Claude
// Code turn with no Stop hook, so the agent's last word stays "working"
// for as long as nobody looks. An agent working with no hook event or
// heartbeat for [supervisor] stuck_after is failed, with the silence as
// its reason; its next event, whatever it is, replaces that. Since
// StopFailure (docs/best-in-breed.md, slice B) an API error is reported the
// moment the turn dies, so this is for a crash or a hang. The clock pauses
// while the agent's last Stop listed a running subagent: a child inside a
// long tool call sends nothing. It starts again when that count changes.

import (
	"context"
	"fmt"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
)

// stuckEvent is the event a stuck agent's observation names.
const stuckEvent = "stuck"

// checkStuck fails every live agent whose last hook report is a working
// one, with neither it nor a heartbeat newer than stuck_after.
func (s *Service) checkStuck(ctx context.Context) {
	after := s.cfg.Supervisor.StuckAfter.Duration
	if after <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, a := range s.agents {
		o := a.Observation
		last := o.At
		if a.HeartbeatAt.After(last) {
			last = a.HeartbeatAt
		}
		if a.Children.At.After(last) {
			last = a.Children.At
		}
		if a.Held() {
			continue
		}
		if a.Lifecycle != model.LifecycleLive || o.Source != model.SourceHook || o.Activity != model.ActivityWorking || now.Sub(last) < after {
			continue
		}
		reason := "no event for " + quiet(now.Sub(last))
		a.Observation = model.Observation{Activity: model.ActivityFailed, Source: model.SourceEg, At: now, Event: stuckEvent, Message: reason}
		s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: a.WorkspaceID, Window: a.Name, Kind: stuckEvent, Activity: model.ActivityFailed,
			Source: model.SourceEg, At: now, ReceivedAt: now, Message: reason})
		s.log.Printf("%s/%s stuck: %s", a.WorkspaceID, a.Name, reason)
		s.save(ctx, a)
		if t := s.threads[a.ThreadID]; t != nil {
			s.hub.Publish(proto.Event{Type: "thread.changed", At: now, Thread: ptr(s.threadView(t))})
		}
	}
}

// quiet says how long, in whole minutes once it is a minute or more.
func quiet(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	return fmt.Sprintf("%dm", int(d/time.Minute))
}
