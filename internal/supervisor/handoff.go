package supervisor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
)

// The handoff puts a person in front of an agent's real pane and brings them
// back, per tmux client. tmux keeps one current window per session, so two
// clients in one session always see the same window; to give each client its
// own view, eg moves it into a private session grouped with the agent's
// session (same windows, own current window). Container agents are reached
// through a private session whose one window runs `docker exec ... tmux
// attach`. `eg back TTY`, bound to prefix+g in tmux.conf, undoes exactly what
// was done for that client.

// ttyKey turns /dev/pts/4 into pts4, for session names.
func ttyKey(tty string) string {
	return strings.NewReplacer("/dev/", "", "/", "").Replace(tty)
}

func (s *Service) viewerName(key string) string { return "eg-" + key }

// Focus is the handoff. Inside tmux (Client.TTY set) the supervisor moves the
// client itself. From an ordinary terminal it returns argv for the client to
// exec, and the session to release afterwards.
func (s *Service) Focus(ctx context.Context, p proto.FocusParams) (proto.FocusResult, *proto.Error) {
	s.mu.Lock()
	a, perr := s.resolve(p.Agent)
	if perr != nil {
		s.mu.Unlock()
		return proto.FocusResult{}, perr
	}
	w := s.workspaces[a.WorkspaceID]
	if a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown || a.WindowID == "" {
		s.mu.Unlock()
		return proto.FocusResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s has no window to show (%s)", a.Name, a.Lifecycle)}
	}
	// Looking at an agent acknowledges what it was asking.
	a.AckAt = s.now()
	s.save(ctx, a)
	agent := *a
	ws := *w
	s.mu.Unlock()

	res := proto.FocusResult{Target: ws.Session + ":" + agent.Name}
	containerArgv := []string{"docker", "exec", "-it", ws.Container, "tmux", "bind-key", "g", "detach-client", ";", "attach-session", "-t", "work:" + agent.Name}

	if p.Client.TTY == "" {
		// Ordinary terminal: the client execs tmux itself.
		if ws.Kind == "managed" {
			res.Argv = containerArgv
			return res, nil
		}
		viewer := s.viewerName(newID("v"))
		if err := s.local.NewGroupedSession(ctx, viewer, ws.Session); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		if err := s.local.SelectWindow(ctx, viewer+":"+agent.WindowID); err != nil {
			_ = s.local.KillSession(ctx, viewer)
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		res.Argv, res.Session = s.local.Argv("attach-session", "-t", viewer), viewer
		return res, nil
	}

	// Inside tmux: move this one client.
	rec, found, err := s.store.Client(ctx, p.Client.TTY)
	if err != nil {
		return res, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	current := s.clientSession(ctx, p.Client.TTY)
	if !found || (current != rec.ViewerSession && current != rec.WrapperSession) {
		// First focus, or the client went somewhere on its own since: remember where it is now.
		rec = store.ClientRecord{TTY: p.Client.TTY, OriginSession: current}
	}
	if p.Client.Overview != "" {
		rec.OverviewWindow = p.Client.Overview
	}
	key := ttyKey(p.Client.TTY)
	if ws.Kind == "managed" {
		wrapper := s.viewerName(key) + "-" + sanitize(ws.Name) + "-" + sanitize(agent.Name)
		if rec.WrapperSession != "" && rec.WrapperSession != wrapper {
			_ = s.local.KillSession(ctx, rec.WrapperSession)
		}
		if !s.local.HasSession(ctx, wrapper) {
			if _, err := s.local.NewSession(ctx, wrapper, ws.Name+"/"+agent.Name, "", quoteArgv(containerArgv)); err != nil {
				return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
			}
		}
		if err := s.local.SwitchClient(ctx, p.Client.TTY, wrapper); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		rec.WrapperSession = wrapper
	} else {
		viewer := s.viewerName(key)
		if !s.local.HasSession(ctx, viewer) {
			if err := s.local.NewGroupedSession(ctx, viewer, ws.Session); err != nil {
				return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
			}
		}
		if err := s.local.SelectWindow(ctx, viewer+":"+agent.WindowID); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		if current != viewer {
			if err := s.local.SwitchClient(ctx, p.Client.TTY, viewer); err != nil {
				return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
			}
		}
		rec.ViewerSession = viewer
	}
	rec.AgentID, rec.UpdatedAt = agent.ID, s.now()
	if err := s.store.PutClient(ctx, rec); err != nil {
		return res, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	res.Switched = true
	return res, nil
}

// Back returns the client at tty to its overview. It is what prefix+g runs.
func (s *Service) Back(ctx context.Context, tty string) (proto.BackResult, *proto.Error) {
	if tty == "" {
		return proto.BackResult{}, &proto.Error{Code: proto.ErrBadRequest, Message: "tty is required: eg back '#{client_tty}'"}
	}
	current := s.clientSession(ctx, tty)
	if current == "" {
		return proto.BackResult{}, &proto.Error{Code: proto.ErrNotFound, Message: "no tmux client on " + tty}
	}
	rec, found, _ := s.store.Client(ctx, tty)
	if found && (current == rec.ViewerSession || current == rec.WrapperSession) {
		if err := s.returnClient(ctx, &rec); err != nil {
			return proto.BackResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		rec.UpdatedAt = s.now()
		_ = s.store.PutClient(ctx, rec)
		return proto.BackResult{Action: "switched"}, nil
	}
	if strings.HasPrefix(current, "eg-") {
		// A viewer attached from an ordinary terminal: ending its session detaches it, and the TUI resumes.
		if err := s.local.KillSession(ctx, current); err != nil {
			return proto.BackResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		return proto.BackResult{Action: "detached"}, nil
	}
	// Not somewhere eg put it: the least surprising thing is tmux's own "last window".
	if _, err := s.local.Display(ctx, "", "#{client_tty}"); err != nil {
		return proto.BackResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	if err := s.local.SwitchClientLast(ctx, tty); err != nil {
		return proto.BackResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	return proto.BackResult{Action: "last"}, nil
}

// returnClient shows the overview to one client and cleans up a wrapper.
// The overview window is selected only ever inside this client's private
// viewer session: a bare window-id target is ambiguous once grouped sessions
// share the window, and selecting it in a shared session would move others.
func (s *Service) returnClient(ctx context.Context, rec *store.ClientRecord) error {
	switched := false
	if rec.OverviewWindow != "" {
		if ovSession, err := s.local.Display(ctx, rec.OverviewWindow, "#{session_name}"); err == nil {
			if strings.HasPrefix(ovSession, "eg-") {
				ovSession = s.cfg.Tmux.MainSession
			}
			viewer := rec.ViewerSession
			if viewer == "" {
				viewer = s.viewerName(ttyKey(rec.TTY))
			}
			if !s.local.HasSession(ctx, viewer) {
				if err := s.local.NewGroupedSession(ctx, viewer, ovSession); err != nil {
					return err
				}
			}
			if err := s.local.SelectWindow(ctx, viewer+":"+rec.OverviewWindow); err != nil {
				return err
			}
			if err := s.local.SwitchClient(ctx, rec.TTY, viewer); err != nil {
				return err
			}
			rec.ViewerSession = viewer
			switched = true
		}
	}
	if !switched {
		origin := rec.OriginSession
		if origin == "" || strings.HasPrefix(origin, "eg-") {
			origin = s.cfg.Tmux.MainSession
		}
		if err := s.local.SwitchClient(ctx, rec.TTY, origin); err != nil {
			return err
		}
	}
	if rec.WrapperSession != "" {
		_ = s.local.KillSession(ctx, rec.WrapperSession)
		rec.WrapperSession = ""
	}
	return nil
}

// Leave is called when the TUI exits inside tmux: the client goes back to the
// session it started in and its private sessions are removed.
func (s *Service) Leave(ctx context.Context, tty string) *proto.Error {
	rec, found, _ := s.store.Client(ctx, tty)
	if !found {
		return nil
	}
	current := s.clientSession(ctx, tty)
	if current != "" && (current == rec.ViewerSession || current == rec.WrapperSession) && rec.OriginSession != "" {
		_ = s.local.SwitchClient(ctx, tty, rec.OriginSession)
	}
	for _, sess := range []string{rec.WrapperSession, rec.ViewerSession} {
		if sess != "" {
			_ = s.local.KillSession(ctx, sess)
		}
	}
	_ = s.store.DeleteClient(ctx, tty)
	return nil
}

// Release removes a viewer session handed to an ordinary terminal once that
// terminal's tmux client has returned.
func (s *Service) Release(ctx context.Context, session string) *proto.Error {
	if !strings.HasPrefix(session, "eg-") {
		return &proto.Error{Code: proto.ErrBadRequest, Message: "not a viewer session"}
	}
	_ = s.local.KillSession(ctx, session)
	return nil
}

// clientSession is the session the tmux client at tty is attached to.
func (s *Service) clientSession(ctx context.Context, tty string) string {
	return s.local.ClientSessionOf(ctx, tty)
}

func sanitize(name string) string {
	return strings.Map(func(r rune) rune {
		if r == ':' || r == '.' || r == '/' || r == ' ' {
			return '_'
		}
		return r
	}, name)
}

func quoteArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a == ";" {
			parts[i] = `\;`
			continue
		}
		parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}

var _ = filepath.Base
