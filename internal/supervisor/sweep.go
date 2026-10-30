package supervisor

import (
	"context"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"

	"github.com/nornscode/egdir/internal/tmux"
)

// A tty path is reused: a client that vanished without `client.leave`
// leaves a record and a private session behind, and the next client to get
// that tty must not inherit either. sweep removes records whose tty has no
// tmux client any more and private sessions nobody is attached to, with a
// grace period for a session created for an attach that is still starting.
const sweepGrace = 90 * time.Second

func (s *Service) sweep(ctx context.Context) {
	clients, err := s.local.ClientSessions(ctx)
	if err != nil {
		return
	}
	live := map[string]bool{}
	for _, c := range clients {
		live[c.TTY] = true
	}
	records, err := s.store.Clients(ctx)
	if err == nil {
		for _, r := range records {
			if !live[r.TTY] && s.now().Sub(r.UpdatedAt) > sweepGrace {
				if r.WrapperSession != "" {
					s.killWrapper(ctx, r.WrapperSession, ttyKey(r.TTY))
				}
				_ = s.store.DeleteClient(ctx, r.TTY)
			}
		}
	}
	for _, sess := range s.local.PrivateSessions(ctx, "eg-", sweepGrace, s.now()) {
		_ = s.local.KillSession(ctx, sess)
		s.log.Printf("removed unattended private session %s", sess)
	}
	// Windows that have been gone for a long time stop being worth a row.
	if after := s.cfg.Supervisor.ForgetGoneAfter.Duration; after > 0 {
		s.mu.Lock()
		for id, a := range s.agents {
			if a.Lifecycle == model.LifecycleGone && s.now().Sub(a.UpdatedAt) > after {
				delete(s.agents, id)
				_ = s.store.DeleteAgent(ctx, id)
				s.hub.Publish(proto.Event{Type: "agent.removed", At: s.now(), Agent: ptr(s.view(a))})
				s.log.Printf("forgot %s, gone for %s", a.Name, model.FormatAge(after))
			}
		}
		s.mu.Unlock()
	}
}

// sweepContainers removes unattended viewer sessions inside managed
// containers. Slow path: one docker exec per ready workspace.
func (s *Service) sweepContainers(ctx context.Context) {
	s.mu.Lock()
	var servers []tmux.Server
	for _, w := range s.workspaces {
		if w.Kind == "managed" && w.State == "ready" && !s.unreachable[w.ID] {
			servers = append(servers, s.server(w))
		}
	}
	s.mu.Unlock()
	for _, srv := range servers {
		for _, sess := range srv.PrivateSessions(ctx, "eg-", sweepGrace, s.now()) {
			_ = srv.KillSession(ctx, sess)
		}
	}
}
