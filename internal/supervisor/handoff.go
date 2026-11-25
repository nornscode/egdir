package supervisor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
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
	s.log.Printf("focus %s%s%s client=%q overview=%s bare=%v follow=%v", p.Agent, p.Workspace, p.Window, p.Client.TTY, p.Client.Overview, p.Bare, p.Follow)
	if p.Agent == "" && p.Window != "" {
		return s.focusWindow(ctx, p)
	}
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
	// Looking at an agent acknowledges what it was asking; passing it with
	// the cursor does not.
	if !p.Follow {
		a.AckAt = s.now()
		s.save(ctx, a)
	}
	agent := *a
	ws := *w
	s.mu.Unlock()
	return s.handOff(ctx, p, ws, agent)
}

// focusWindow is focus on a window that is no agent: a service's, which is
// its log. It must be one of the host workspace's service windows.
func (s *Service) focusWindow(ctx context.Context, p proto.FocusParams) (proto.FocusResult, *proto.Error) {
	s.mu.Lock()
	w, perr := s.workspace(p.Workspace)
	var ws model.Workspace
	if perr == nil {
		ws = *w
	}
	s.mu.Unlock()
	if perr != nil {
		return proto.FocusResult{}, perr
	}
	if ws.Kind != "host" {
		return proto.FocusResult{}, &proto.Error{Code: proto.ErrBadRequest, Message: ws.Name + " is a managed workspace; its windows are inside the container"}
	}
	name := ""
	for _, svc := range ws.Services {
		if svc.Window == p.Window && svc.Window != "" {
			name = svc.Component
		}
	}
	if name == "" {
		return proto.FocusResult{}, &proto.Error{Code: proto.ErrNotFound, Message: fmt.Sprintf("%s runs no service in window %s", ws.Name, p.Window)}
	}
	if out, err := s.local.Display(ctx, p.Window, "#{window_name}"); err == nil && out != "" {
		name = out
	}
	return s.handOff(ctx, p, ws, model.Agent{Name: name, WindowID: p.Window, WorkspaceID: ws.ID})
}

// handOff moves the client to a window of a workspace: an agent's, or with
// no agent id, a service's.
func (s *Service) handOff(ctx context.Context, p proto.FocusParams, ws model.Workspace, agent model.Agent) (proto.FocusResult, *proto.Error) {
	res := proto.FocusResult{Target: ws.Session + ":" + agent.Name}

	if agent.Desk != "" && p.Client.TTY != "" {
		// On the desk, attach is the pane filling the window; prefix+g unzooms.
		if err := s.local.SelectPane(ctx, agent.PaneID); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		if err := s.local.Zoom(ctx, agent.PaneID); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		res.Switched = true
		return res, nil
	}

	if p.Client.TTY == "" {
		// Ordinary terminal: the client execs tmux itself.
		if ws.Kind == "managed" {
			inner := s.viewerName(newID("v"))
			res.Argv, res.Session = containerArgv(ws.Container, ws.Session, inner, agent.Name), "container:"+ws.Container+":"+inner
			return res, nil
		}
		viewer := s.viewerName(newID("v"))
		if err := s.local.NewGroupedSession(ctx, viewer, ws.Session); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		if p.Bare {
			if err := s.local.BareViewer(ctx, viewer); err != nil {
				s.log.Printf("bare %s: %v", viewer, err)
			}
		} else {
			s.styleViewer(ctx, viewer)
		}
		if err := s.local.SelectWindow(ctx, viewer+":"+agent.WindowID); err != nil {
			_ = s.local.KillSession(ctx, viewer)
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		res.Argv, res.Session = s.local.Argv("-u", "attach-session", "-t", viewer), viewer // -u: UTF-8 even when the ssh brings no locale, or tmux draws _ for every glyph
		return res, nil
	}

	// Inside tmux: move this one client.
	rec, found, err := s.store.Client(ctx, p.Client.TTY)
	if err != nil {
		return res, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	current := s.clientSession(ctx, p.Client.TTY)
	if !found || (current != rec.ViewerSession && current != rec.WrapperSession) {
		// First focus, a client that moved on its own, or a tty reused by a new client after
		// the old one vanished: nothing from the old record applies. Its wrapper goes now.
		if found && rec.WrapperSession != "" {
			s.killWrapper(ctx, rec.WrapperSession, ttyKey(p.Client.TTY))
		}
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
			argv := containerArgv(ws.Container, ws.Session, s.viewerName(key), agent.Name)
			if _, err := s.local.NewSession(ctx, wrapper, ws.Name+"/"+agent.Name, "", quoteArgv(argv)); err != nil {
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
			s.styleViewer(ctx, viewer)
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
	if window, egPane := s.onDesk(ctx, tty); window != "" {
		// On the desk, back is eg's pane: unzoomed, and with the keys.
		_ = s.local.Unzoom(ctx, window)
		if err := s.local.SelectPane(ctx, egPane); err != nil {
			return proto.BackResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		return proto.BackResult{Action: "desk"}, nil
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
	// Not somewhere eg put it: the least surprising thing is tmux's own "last session".
	if err := s.local.SwitchClientLast(ctx, tty); err != nil {
		return proto.BackResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: "this client is not inside an agent eg opened, and has no last session to return to"}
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
				s.styleViewer(ctx, viewer)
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
		s.killWrapper(ctx, rec.WrapperSession, ttyKey(rec.TTY))
		rec.WrapperSession = ""
	}
	return nil
}

// killWrapper ends a host wrapper session and the viewer session it opened
// inside the container.
func (s *Service) killWrapper(ctx context.Context, wrapper, key string) {
	_ = s.local.KillSession(ctx, wrapper)
	s.mu.Lock()
	var container string
	for _, w := range s.workspaces {
		if w.Kind == "managed" && strings.HasPrefix(wrapper, s.viewerName(key)+"-"+sanitize(w.Name)+"-") {
			container = w.Container
		}
	}
	s.mu.Unlock()
	if container != "" {
		_, _ = runner.Run(ctx, []string{"docker", "exec", container, "tmux", "kill-session", "-t", "=" + s.viewerName(key)})
	}
}

// containerArgv attaches a person to one window of a container's tmux
// through a private grouped session inside the container, so two viewers of
// one workspace do not share a current window there either. g detaches, so
// the inner prefix+g behaves like the host's when there is no host tmux.
func containerArgv(container, session, inner, window string) []string {
	script := strings.Join([]string{
		"tmux new-session -d -t " + shq(session) + " -s " + shq(inner) + " 2>/dev/null",
		"tmux select-window -t " + shq(inner+":"+window),
		"tmux bind-key g detach-client",
		"exec tmux attach-session -t " + shq("="+inner),
	}, "; ")
	return []string{"docker", "exec", "-it", container, "sh", "-c", script}
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Leave is called when the TUI exits inside tmux: the client goes back to the
// session it started in and its private sessions are removed.
func (s *Service) Leave(ctx context.Context, tty string) *proto.Error {
	rec, found, _ := s.store.Client(ctx, tty)
	if !found {
		return nil
	}
	if rec.OverviewWindow != "" {
		_ = s.clearDesk(ctx, rec.OverviewWindow, true)
	}
	current := s.clientSession(ctx, tty)
	if current != "" && (current == rec.ViewerSession || current == rec.WrapperSession) && rec.OriginSession != "" {
		_ = s.local.SwitchClient(ctx, tty, rec.OriginSession)
	}
	if rec.WrapperSession != "" {
		s.killWrapper(ctx, rec.WrapperSession, ttyKey(tty))
	}
	if rec.ViewerSession != "" {
		_ = s.local.KillSession(ctx, rec.ViewerSession)
	}
	_ = s.store.DeleteClient(ctx, tty)
	return nil
}

// Release removes a viewer session handed to an ordinary terminal once that
// terminal's tmux client has returned.
func (s *Service) Release(ctx context.Context, session string) *proto.Error {
	if rest, ok := strings.CutPrefix(session, "container:"); ok {
		container, inner, found := strings.Cut(rest, ":")
		if !found || !strings.HasPrefix(inner, "eg-") {
			return &proto.Error{Code: proto.ErrBadRequest, Message: "not a viewer session"}
		}
		_, _ = runner.Run(ctx, []string{"docker", "exec", container, "tmux", "kill-session", "-t", "=" + inner})
		return nil
	}
	if !strings.HasPrefix(session, "eg-") {
		return &proto.Error{Code: proto.ErrBadRequest, Message: "not a viewer session"}
	}
	_ = s.local.KillSession(ctx, session)
	return nil
}

var runner tmux.Runner = tmux.ExecRunner{}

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

// styleViewer gives a handoff session its status line on a server of eg's own.
func (s *Service) styleViewer(ctx context.Context, viewer string) {
	if s.cfg.Tmux.Styled() {
		if err := s.local.StyleViewer(ctx, viewer, s.cfg.Tmux.ReturnKey); err != nil {
			s.log.Printf("style %s: %v", viewer, err)
		}
	}
}
