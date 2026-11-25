package supervisor

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
)

// The desk is eg's own tmux window with agents' real panes pulled in beside
// it (docs/desk.md). A pull is join-pane: the pane keeps its id, so its hook
// keeps reporting, and two pane options remember where it came from. A
// release is break-pane back into that session under that name. tmux lays
// the panes out; eg only moves them and marks them.
//
// Option names on panes and windows:
//
//	@eg_home   on a pulled pane: its workspace session
//	@eg_name   on a pulled pane: its window name, restored on release
//	@eg_state  on a pulled pane: what the agent last reported, for the border
//	@eg_desk   on eg's own pane
//	@eg_hold   on the window that keeps a session alive while its only agent is away
//	@eg_next   on a pulled pane: the panes of the windows that came after it, to go back before them
//	@eg_remote on a pane running the ssh attach to a box's agent: "HOST AGENT-ID SESSION"
//	@eg_stage  on the blank placeholder beside eg while nothing else is there
//	@eg_staged on eg's window while it keeps a stage
//
// The stage (tmux/stage.go) is the right of eg's window. A pull takes its
// place and size, the last pane to leave gives it back, and eg's width
// never moves with either.

const (
	optHome    = "@eg_home"
	optName    = "@eg_name"
	optState   = "@eg_state"
	optDesk    = tmux.OptDesk
	optStage   = tmux.OptStage
	optStaged  = tmux.OptStaged
	optHold    = "@eg_hold"
	optRemote  = "@eg_remote"
	optNext    = "@eg_next"
	holdWindow = "eg-hold"
	// workspaceHold is the hold a workspace's session opens with in place
	// of a shell: it stays for the session's life, which a release does
	// not end, and the list never shows it.
	workspaceHold = "eg-workspace"
	// borderFormat shows the agent's name and state along the top of its
	// pane, nothing over the stage.
	borderFormat = tmux.DeskBorder
)

// deskOf finds the desk in the caller's window: the pane the TUI named, or
// the one marked @eg_desk when a CLI in another pane of the window asks.
func (s *Service) deskOf(ctx context.Context, c proto.ClientInfo) (window, pane string, perr *proto.Error) {
	if c.Overview == "" {
		return "", "", &proto.Error{Code: proto.ErrUnavailable, Message: "the desk is eg's own tmux window; this is not inside tmux"}
	}
	panes, err := s.local.WindowPanes(ctx, c.Overview)
	if err != nil {
		return "", "", &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	for _, p := range panes {
		if p.IsDesk {
			return c.Overview, p.PaneID, nil
		}
	}
	if c.Pane != "" {
		return c.Overview, c.Pane, nil
	}
	return "", "", &proto.Error{Code: proto.ErrUnavailable, Message: "no desk in this window; run eg here first"}
}

// DeskPull moves the agent's pane onto the caller's desk and, with Select,
// puts the keys in it.
func (s *Service) DeskPull(ctx context.Context, p proto.DeskParams) (proto.DeskResult, *proto.Error) {
	desk, egPane, perr := s.deskOf(ctx, p.Client)
	if p.Remote != nil {
		s.log.Printf("desk.pull remote %s/%s onto %s beside %s select=%v follow=%v", p.Remote.Host, p.Remote.Agent, desk, egPane, p.Select, p.Follow)
	} else {
		s.log.Printf("desk.pull %s onto %s beside %s select=%v follow=%v", p.Agent, desk, egPane, p.Select, p.Follow)
	}
	if perr != nil {
		return proto.DeskResult{}, perr
	}
	if p.Remote != nil {
		return s.pullRemote(ctx, desk, egPane, p)
	}
	s.mu.Lock()
	a, perr := s.resolve(p.Agent)
	if perr != nil {
		s.mu.Unlock()
		return proto.DeskResult{}, perr
	}
	w := s.workspaces[a.WorkspaceID]
	switch {
	case w == nil:
		s.mu.Unlock()
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of " + a.Name + " is gone"}
	case w.Kind == "managed":
		s.mu.Unlock()
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: a.Name + " lives inside a container; its pane cannot cross to the desk. f attaches to it"}
	case a.PaneID == "" || a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown:
		s.mu.Unlock()
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s has no pane to pull (%s)", a.Name, a.Lifecycle)}
	}
	// Looking at an agent acknowledges what it was asking; the desk
	// following the cursor past it does not, or n would lose it.
	if !p.Follow {
		a.AckAt = s.now()
		s.save(ctx, a)
	}
	agent, session := *a, w.Session
	s.mu.Unlock()
	res := proto.DeskResult{Target: session + ":" + agent.Name}

	if agent.Desk == desk {
		if p.Select {
			_ = s.local.SelectPane(ctx, agent.PaneID)
		}
		return res, nil
	}
	if home, _ := s.local.Display(ctx, agent.PaneID, "#{"+optHome+"}"); agent.Desk == "" || home == "" {
		// Leaving its window: keep the session alive, and remember the way
		// back. The marks decide, not the record, which a poll during an
		// earlier move can leave saying it is away.
		if err := s.holdSession(ctx, session, agent.WindowID); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		if roe, _ := s.local.Display(ctx, agent.PaneID, "#{remain-on-exit}"); roe == "on" {
			_ = s.local.SetPaneOption(ctx, agent.PaneID, "remain-on-exit", "on")
		}
		for name, value := range map[string]string{optHome: session, optName: agent.Name, optNext: s.panesAfter(ctx, session, agent.WindowID)} {
			if err := s.local.SetPaneOption(ctx, agent.PaneID, name, value); err != nil {
				return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
			}
		}
	}
	_ = s.local.SetPaneOption(ctx, egPane, optDesk, "1")
	_ = s.local.SetWindowOption(ctx, desk, "pane-border-status", "top")
	_ = s.local.SetWindowOption(ctx, desk, "pane-border-format", borderFormat)
	s.makeRoom(ctx, desk, p.Replace)
	// A zoomed desk would show only the pane that arrives: unzoom first.
	if err := s.local.Unzoom(ctx, desk); err != nil {
		s.log.Printf("desk: unzoom %s: %v", desk, err)
	}
	// In the stage's place when it is there; under the lowest desk pane
	// after that; beside eg in a window that has no stage.
	if stage := s.local.StagePane(ctx, desk); stage != "" {
		// Each takes the other's place, so the agent has the stage's size and
		// eg does not move; the placeholder, in the agent's old window, goes.
		if err := s.local.SwapPane(ctx, agent.PaneID, stage); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		_ = s.local.KillPane(ctx, stage)
	} else if below := s.local.LowestPane(ctx, desk); below != "" && below != agent.PaneID {
		if err := s.local.JoinPane(ctx, agent.PaneID, below, false, 0); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		_ = s.local.SpreadPanes(ctx, agent.PaneID)
	} else {
		size := 0
		ww, pw := s.widths(ctx, desk, egPane)
		switch {
		case pw == ww && ww > s.cfg.Tmux.DeskWidth+10:
			size = ww - s.cfg.Tmux.DeskWidth - 1
		case pw < ww-10:
			// eg is already at its desk width with nothing beside it (the last
			// pane just left): the new one takes the rest, not half of eg.
			size = ww - pw - 1
		}
		s.log.Printf("desk: first pull, window %d, eg pane %d, agent gets %d", ww, pw, size)
		if err := s.local.JoinPane(ctx, agent.PaneID, egPane, true, size); err != nil {
			return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
	}
	if p.Select {
		_ = s.local.SelectPane(ctx, agent.PaneID)
	}
	s.mu.Lock()
	if a = s.agents[agent.ID]; a != nil {
		a.Desk, a.WindowID = desk, desk
		s.save(ctx, a)
	}
	s.mu.Unlock()
	res.Pulled = true
	return res, nil
}

// widths is the window's width and the pane's.
func (s *Service) widths(ctx context.Context, window, pane string) (int, int) {
	ww, _ := s.local.Display(ctx, window, "#{window_width}")
	pw, _ := s.local.Display(ctx, pane, "#{pane_width}")
	w, _ := strconv.Atoi(ww)
	p, _ := strconv.Atoi(pw)
	return w, p
}

// openWorkspaceSession makes a workspace's session at dir holding only its
// hold window: no shell, nothing the list shows. c makes a shell.
func (s *Service) openWorkspaceSession(ctx context.Context, session, dir string) error {
	id, err := s.local.NewSession(ctx, session, workspaceHold, dir, "")
	if err != nil {
		return err
	}
	return s.local.SetWindowOption(ctx, id, optHold, "1")
}

// holdSession opens the hold window when window is the only one in session
// and the pane about to leave is its only pane, so the session outlives
// the pull and the workspace stays running.
func (s *Service) holdSession(ctx context.Context, session, window string) error {
	ids, err := s.local.WindowIDs(ctx, session)
	if err != nil {
		return err
	}
	if len(ids) != 1 {
		return nil
	}
	if panes, err := s.local.WindowPanes(ctx, window); err == nil && len(panes) > 1 {
		return nil
	}
	id, err := s.local.NewWindow(ctx, session, holdWindow, "", "", nil)
	if err != nil {
		return err
	}
	return s.local.SetWindowOption(ctx, id, optHold, "1")
}

// releaseHold closes hold windows in session once something else is there,
// but a workspace's own, which is there for the session's life.
func (s *Service) releaseHold(ctx context.Context, session string) {
	panes, ok, err := s.local.Panes(ctx, session)
	if err != nil || !ok {
		return
	}
	windows, holds := map[string]bool{}, map[string]bool{}
	for _, p := range panes {
		windows[p.WindowID] = true
		if p.Hold && p.WindowName != workspaceHold {
			holds[p.WindowID] = true
		}
	}
	if len(windows) <= len(holds) {
		return
	}
	for id := range holds {
		_ = s.local.KillWindow(ctx, id)
	}
}

// releasePane gives one pulled pane its window back and returns the
// window's id. The session is made again if it went away. With stage, the
// pane is the last beside eg: a new window at home holds the placeholder,
// and the two swap, so the stage is back where the pane was at its size.
func (s *Service) releasePane(ctx context.Context, p tmux.Pane, stage bool) (string, error) {
	if p.Home == "" {
		return "", fmt.Errorf("%s is not on a desk", p.PaneID)
	}
	name := p.Name
	if name == "" {
		name = "agent"
	}
	if !s.local.HasSession(ctx, p.Home) {
		id, err := s.local.NewSession(ctx, p.Home, holdWindow, "", "")
		if err != nil {
			return "", err
		}
		_ = s.local.SetWindowOption(ctx, id, optHold, "1")
	}
	next, _ := s.local.Display(ctx, p.PaneID, "#{"+optNext+"}")
	var window string
	var err error
	if stage {
		window, err = s.swapHome(ctx, p.PaneID, p.Home, name)
	} else {
		window, err = s.local.BreakPane(ctx, p.PaneID, p.Home, name)
	}
	if err != nil {
		return "", err
	}
	s.restorePlace(ctx, p.Home, window, next)
	for _, opt := range []string{optHome, optName, optState, optNext} {
		_ = s.local.UnsetPaneOption(ctx, p.PaneID, opt)
	}
	s.releaseHold(ctx, p.Home)
	return window, nil
}

// swapHome opens a window name at the end of session holding a new stage,
// and swaps pane into it: the pane is home and the stage is where it was.
func (s *Service) swapHome(ctx context.Context, pane, session, name string) (string, error) {
	window, err := s.local.NewWindow(ctx, session, name, "", s.stageCmd(false), nil)
	if err != nil {
		return "", err
	}
	stage, err := s.local.Display(ctx, window, "#{pane_id}")
	if err != nil {
		return "", err
	}
	_ = s.local.SetPaneOption(ctx, stage, optStage, "1")
	if err := s.local.SwapPane(ctx, pane, stage); err != nil {
		_ = s.local.KillWindow(ctx, window)
		return "", err
	}
	return window, nil
}

// lastOnDesk says whether pane is the only one beside eg on a desk that
// keeps a stage, so that when it goes the stage takes its place. Not on a
// desk whose eg is gone, nor while a pane eg did not put there shares the
// window.
func (s *Service) lastOnDesk(ctx context.Context, desk, pane string) bool {
	panes, err := s.local.WindowPanes(ctx, desk)
	if err != nil || len(panes) == 0 || !panes[0].Staged {
		return false
	}
	eg := false
	for _, p := range panes {
		switch {
		case p.IsDesk:
			eg = true
		case p.PaneID != pane:
			return false
		}
	}
	return eg
}

// vacate closes a pane on desk: an agent killed there, a box's attach, a
// diff. The last one beside eg becomes the stage instead, in place.
func (s *Service) vacate(ctx context.Context, desk, pane string) error {
	if !s.lastOnDesk(ctx, desk, pane) {
		return s.local.KillPane(ctx, pane)
	}
	return s.restage(ctx, pane)
}

// makeRoom turns the following pane r names into the stage, in its place
// and at its size, for the pull after it to swap into or run in: a follow
// then changes one pane's content and the column keeps its shape, pins
// and all. A local agent goes home as a release sends it; a box's attach
// becomes the stage where it is, and its viewer is the caller's to drop.
// Quiet when r is no longer on this desk, or a stage is already there.
func (s *Service) makeRoom(ctx context.Context, desk string, r *proto.DeskReplace) {
	if r == nil || s.local.StagePane(ctx, desk) != "" {
		return
	}
	if r.Remote != nil {
		for _, have := range s.remotePanes(ctx, desk) {
			if have.Host == r.Remote.Host && have.Agent == r.Remote.Agent {
				if err := s.restage(ctx, have.Pane); err != nil {
					s.log.Printf("desk: make room at %s: %v", have.Pane, err)
				}
				return
			}
		}
		return
	}
	s.mu.Lock()
	a, perr := s.resolve(r.Agent)
	if perr != nil || a.Desk != desk {
		s.mu.Unlock()
		return
	}
	id, pane := a.ID, a.PaneID
	s.mu.Unlock()
	panes, err := s.local.WindowPanes(ctx, desk)
	if err != nil {
		return
	}
	for _, p := range panes {
		if p.PaneID != pane || p.Home == "" {
			continue
		}
		window, err := s.releasePane(ctx, p, true)
		if err != nil {
			s.log.Printf("desk: make room at %s: %v", pane, err)
			return
		}
		s.mu.Lock()
		if a = s.agents[id]; a != nil {
			a.Desk, a.WindowID = "", window
			s.save(ctx, a)
		}
		s.mu.Unlock()
		return
	}
}

// restage makes pane the stage where it is: what it ran ends, and its
// desk marks go.
func (s *Service) restage(ctx context.Context, pane string) error {
	if err := s.local.RespawnPane(ctx, pane, "", s.stageCmd(false), nil); err != nil {
		return err
	}
	_ = s.local.SetPaneOption(ctx, pane, optStage, "1")
	for _, opt := range []string{optHome, optName, optState, optNext, optRemote, optDiff} {
		_ = s.local.UnsetPaneOption(ctx, pane, opt)
	}
	return nil
}

// panesAfter names the first pane of each window after window in session,
// its own marks on the desk aside. Pane ids survive pulls and releases where
// window ids do not, and the desk following the cursor pulls often.
func (s *Service) panesAfter(ctx context.Context, session, window string) string {
	panes, ok, err := s.local.Panes(ctx, session)
	if err != nil || !ok {
		return ""
	}
	var after []string
	found := false
	for _, p := range tmux.FirstPanes(panes) {
		if found && p.Home == "" && !p.Hold && !p.Stage && p.Diff == "" && p.Remote == "" {
			after = append(after, p.PaneID)
		}
		found = found || p.WindowID == window
	}
	return strings.Join(after, " ")
}

// restorePlace moves a window just released from the end of its session to
// before the first window still there that came after it when it left, so
// the desk following the cursor does not reorder the session.
func (s *Service) restorePlace(ctx context.Context, session, window, next string) {
	if next == "" {
		return
	}
	panes, ok, err := s.local.Panes(ctx, session)
	if err != nil || !ok {
		return
	}
	home := map[string]string{}
	for _, p := range panes {
		if p.Home == "" && p.WindowID != window {
			home[p.PaneID] = p.WindowID
		}
	}
	for _, id := range strings.Fields(next) {
		if dst, ok := home[id]; ok {
			_ = s.local.MoveWindowBefore(ctx, window, dst)
			return
		}
	}
}

// DeskRelease returns the agent's pane to its own window.
func (s *Service) DeskRelease(ctx context.Context, p proto.DeskParams) (proto.DeskResult, *proto.Error) {
	if p.Remote != nil {
		s.log.Printf("desk.release remote %s/%s from %s", p.Remote.Host, p.Remote.Agent, p.Client.Overview)
	} else {
		s.log.Printf("desk.release %s from %s follow=%v", p.Agent, p.Client.Overview, p.Follow)
	}
	if p.Remote != nil {
		return s.releaseRemote(ctx, p)
	}
	s.mu.Lock()
	a, perr := s.resolve(p.Agent)
	if perr != nil {
		s.mu.Unlock()
		return proto.DeskResult{}, perr
	}
	if a.Desk == "" {
		s.mu.Unlock()
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: a.Name + " is not on a desk"}
	}
	agent := *a
	s.mu.Unlock()
	panes, err := s.local.WindowPanes(ctx, agent.Desk)
	if err != nil {
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	for _, pane := range panes {
		if pane.PaneID != agent.PaneID {
			continue
		}
		window, err := s.releasePane(ctx, pane, s.lastOnDesk(ctx, agent.Desk, pane.PaneID))
		if err != nil {
			return proto.DeskResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
		s.mu.Lock()
		if a = s.agents[agent.ID]; a != nil {
			a.Desk, a.WindowID = "", window
			s.save(ctx, a)
		}
		s.mu.Unlock()
		if p.Follow {
			s.spreadDesk(ctx, agent.Desk)
		}
		return proto.DeskResult{Target: pane.Home + ":" + pane.Name}, nil
	}
	return proto.DeskResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: agent.Name + "'s pane is no longer on the desk"}
}

// spreadDesk evens out the panes left beside eg after a following pane
// went, as a pull does. With one pane there is no column: select-layout -E
// would spread that pane against eg itself and undo desk_width.
func (s *Service) spreadDesk(ctx context.Context, desk string) {
	panes, err := s.local.WindowPanes(ctx, desk)
	if err != nil {
		return
	}
	n := 0
	for _, p := range panes {
		if p.Home != "" || p.Remote != "" || p.Diff != "" {
			n++
		}
	}
	if n < 2 {
		return
	}
	if low := s.local.LowestPane(ctx, desk); low != "" {
		_ = s.local.SpreadPanes(ctx, low)
	}
}

// DeskClear releases every pane on the caller's desk: desk.clear, and what
// the TUI does as it quits, when the stage goes with it.
func (s *Service) DeskClear(ctx context.Context, p proto.DeskClearParams) *proto.Error {
	if p.Client.Overview == "" {
		return nil
	}
	if err := s.clearDesk(ctx, p.Client.Overview, p.Quit); err != nil {
		return &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	return nil
}

// clearDesk releases every pane on window. The last leaves the stage in its
// place, unless quit: then eg is leaving, and the stage goes too.
func (s *Service) clearDesk(ctx context.Context, window string, quit bool) error {
	if quit {
		// First, so the sweep does not put back what is about to go.
		s.unstage(ctx, window)
	}
	panes, err := s.local.WindowPanes(ctx, window)
	if err != nil {
		return err
	}
	byPane := map[string]*model.Agent{}
	s.mu.Lock()
	for _, a := range s.agents {
		if a.Desk == window {
			byPane[a.PaneID] = a
		}
	}
	s.mu.Unlock()
	var first error
	for _, pane := range panes {
		last := !quit && s.lastOnDesk(ctx, window, pane.PaneID)
		if pane.Diff != "" || pane.Remote != "" {
			// A diff is eg's own view, and a box's attach is the TUI's: both leave with it.
			if last {
				_ = s.vacate(ctx, window, pane.PaneID)
			} else {
				_ = s.local.KillPane(ctx, pane.PaneID)
			}
			continue
		}
		if pane.Home == "" {
			continue
		}
		newWindow, err := s.releasePane(ctx, pane, last)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		s.mu.Lock()
		if a := byPane[pane.PaneID]; a != nil {
			a.Desk, a.WindowID = "", newWindow
			s.save(ctx, a)
		}
		s.mu.Unlock()
	}
	return first
}

// unstage takes the stage out of window and stops keeping one there.
func (s *Service) unstage(ctx context.Context, window string) {
	_ = s.local.UnsetWindowOption(ctx, window, optStaged)
	if panes, err := s.local.WindowPanes(ctx, window); err == nil {
		for _, p := range panes {
			if p.Stage {
				_ = s.local.KillPane(ctx, p.PaneID)
			}
		}
	}
}

// inFlight says whether a window without eg is an agent's own window at
// home with the pane in it marked for a desk: the moment of a pull after
// the marks are set and before the swap, or of a release after the swap
// and before the marks go. A desk whose eg died is eg's window, not one
// named for the agent in its home session.
func inFlight(window []tmux.Pane) bool {
	var marked []tmux.Pane
	for _, p := range window {
		if !p.Stage {
			marked = append(marked, p)
		}
	}
	if len(marked) != 1 {
		return false
	}
	p := marked[0]
	return p.Home != "" && p.Session == p.Home && p.WindowName == p.Name
}

// sweepDesks releases the panes of a desk whose eg is gone, and takes its
// stage away: the window kept them when eg's pane died, and nobody is there
// to give them back. A desk whose stage went by accident (the last pane on
// it exited) gets it back. Called on every local poll: one list-panes.
func (s *Service) sweepDesks(ctx context.Context) {
	panes, err := s.local.AllPanes(ctx)
	if err != nil || len(panes) == 0 {
		return
	}
	windows := map[string][]tmux.Pane{}
	var order []string
	for _, p := range panes {
		if p.Panel {
			continue // eg's own; it goes when eg does
		}
		if _, ok := windows[p.WindowID]; !ok {
			order = append(order, p.WindowID)
		}
		windows[p.WindowID] = append(windows[p.WindowID], p)
	}
	for _, window := range order {
		all := windows[window]
		eg, desk, stage := "", false, false
		for _, p := range all {
			switch {
			case p.IsDesk:
				eg = p.PaneID
			case p.Stage:
				stage = true
			case p.Home != "" || p.Diff != "" || p.Remote != "":
				desk = true
			}
		}
		staged := all[0].Staged
		switch {
		case eg == "" && desk && inFlight(all):
			// A pull or a release between its steps: the pane is marked but
			// still alone in its own window at home. Releasing it now would
			// race the swap and leave it on the desk with no marks.
		case eg == "" && desk:
			s.log.Printf("desk %s has no eg; releasing its panes", window)
			_ = s.clearDesk(ctx, window, true)
		case eg == "" && stage && staged:
			s.log.Printf("desk %s has no eg; its stage goes", window)
			s.unstage(ctx, window)
		case eg != "" && staged && len(all) == 1:
			s.log.Printf("desk %s lost its stage; it comes back", window)
			// Over the drawer when there is one: the rows the last pane left
			// went to it. Beside eg otherwise.
			if stage, err := s.local.OpenStageOverDrawer(ctx, eg, s.stageCmd(false)); stage != "" || err != nil {
				if err != nil {
					s.log.Printf("desk %s: stage: %v", window, err)
				}
			} else if _, err := s.local.OpenStage(ctx, eg, s.stageCmd(false), s.cfg.Tmux.DeskWidth); err != nil {
				s.log.Printf("desk %s: stage: %v", window, err)
			}
		}
	}
}

// DeskStage makes the stage beside eg when eg's pane is alone in its window:
// what the TUI asks for on its first draw. A window eg shares with panes it
// did not make is left as it is.
func (s *Service) DeskStage(ctx context.Context, p proto.DeskStageParams) (proto.DeskResult, *proto.Error) {
	desk, egPane, perr := s.deskOf(ctx, p.Client)
	if perr != nil {
		return proto.DeskResult{}, perr
	}
	panes, err := s.local.WindowPanes(ctx, desk)
	if err != nil {
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	for _, pane := range panes {
		if pane.Stage {
			return proto.DeskResult{Target: pane.PaneID}, nil
		}
	}
	if len(panes) != 1 {
		return proto.DeskResult{}, nil
	}
	width := p.Width
	if width <= 0 {
		width = s.cfg.Tmux.DeskWidth
	}
	stage, err := s.local.OpenStage(ctx, egPane, s.stageCmd(false), width)
	if err != nil {
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	s.log.Printf("desk.stage %s beside %s in %s", stage, egPane, desk)
	return proto.DeskResult{Target: stage, Pulled: true}, nil
}

// deskLabel is what a pulled pane's border says about the agent.
func deskLabel(st model.Status) string {
	label := string(st.Activity)
	if st.Attention != model.AttentionNone {
		label += " !"
	}
	return label
}

// markDesk writes the agent's state to its pane for the border, when it is
// on a desk and the state changed. Call with s.mu held; the tmux call runs
// off the lock.
func (s *Service) markDesk(a *model.Agent) {
	if a.Desk == "" || a.PaneID == "" {
		return
	}
	label := deskLabel(model.Describe(*a, s.now(), s.cfg.Supervisor.StaleAfter.Duration))
	if s.deskState[a.PaneID] == label {
		return
	}
	s.deskState[a.PaneID] = label
	pane := a.PaneID
	go func() { _ = s.local.SetPaneOption(context.Background(), pane, optState, label) }()
}

// onDesk says whether a client's current window is a desk, and which pane is eg's.
func (s *Service) onDesk(ctx context.Context, tty string) (window, egPane string) {
	window, err := s.local.DisplayClient(ctx, tty, "#{window_id}")
	if err != nil || window == "" {
		return "", ""
	}
	panes, err := s.local.WindowPanes(ctx, window)
	if err != nil {
		return "", ""
	}
	for _, p := range panes {
		if p.IsDesk {
			return window, p.PaneID
		}
	}
	return "", ""
}

// openOnDesk opens a pane on the desk running command in dir: in the
// stage's place, below the lowest pane there, or beside eg, at the width
// beyond desk_width, when eg is alone. When the command ends, the pane is
// the stage again if it is the last beside eg, and closes if not. The
// desk's marks and borders are set.
func (s *Service) openOnDesk(ctx context.Context, desk, egPane, dir, command string) (string, error) {
	command += "; " + s.stageCmd(true)
	var pane string
	var err error
	if stage := s.local.StagePane(ctx, desk); stage != "" {
		// The stage's own pane runs the command: nothing moves.
		pane = stage
		if err = s.local.RespawnPane(ctx, stage, dir, command, nil); err == nil {
			_ = s.local.UnsetPaneOption(ctx, stage, optStage)
		}
	} else if below := s.local.LowestPane(ctx, desk); below != "" {
		pane, err = s.local.SplitPane(ctx, below, dir, command, false, 0)
		if err == nil {
			_ = s.local.SpreadPanes(ctx, pane)
		}
	} else {
		size := 0
		if ww, pw := s.widths(ctx, desk, egPane); pw == ww && ww > s.cfg.Tmux.DeskWidth+10 {
			size = ww - s.cfg.Tmux.DeskWidth - 1
		}
		pane, err = s.local.SplitPane(ctx, egPane, dir, command, true, size)
	}
	if err != nil {
		return "", err
	}
	_ = s.local.SetPaneOption(ctx, egPane, optDesk, "1")
	_ = s.local.SetWindowOption(ctx, desk, "pane-border-status", "top")
	_ = s.local.SetWindowOption(ctx, desk, "pane-border-format", borderFormat)
	return pane, nil
}

// remoteMark is a box agent's @eg_remote value, and parseRemote its reverse.
func remoteMark(r proto.DeskRemote) string { return r.Host + " " + r.Agent + " " + r.Session }

func parseRemote(p tmux.Pane) (proto.DeskRemote, bool) {
	f := strings.Fields(p.Remote)
	if len(f) != 3 {
		return proto.DeskRemote{}, false
	}
	return proto.DeskRemote{Host: f[0], Agent: f[1], Session: f[2], Name: p.Name, Pane: p.PaneID}, true
}

// remotePanes lists the box agents on a desk.
func (s *Service) remotePanes(ctx context.Context, desk string) []proto.DeskRemote {
	panes, err := s.local.WindowPanes(ctx, desk)
	if err != nil {
		return nil
	}
	var out []proto.DeskRemote
	for _, p := range panes {
		if r, ok := parseRemote(p); ok {
			out = append(out, r)
		}
	}
	return out
}

// pullRemote puts a box's agent on the desk: a pane here running the ssh
// attach that f would run in the terminal. The pane closes when the ssh
// ends, so nothing is left to release when the agent's session goes.
func (s *Service) pullRemote(ctx context.Context, desk, egPane string, p proto.DeskParams) (proto.DeskResult, *proto.Error) {
	r := *p.Remote
	if r.Host == "" || r.Agent == "" || r.Session == "" || len(r.Argv) == 0 || strings.ContainsAny(r.Host+r.Agent+r.Session, " \t") {
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrBadRequest, Message: "a box agent on the desk needs its host, agent id, viewer session, and attach command"}
	}
	res := proto.DeskResult{Target: r.Host + ":" + r.Name}
	for _, have := range s.remotePanes(ctx, desk) {
		if have.Host == r.Host && have.Agent == r.Agent {
			// Already here; the viewer just handed out is not needed.
			res.Session = r.Session
			if p.Select {
				_ = s.local.SelectPane(ctx, have.Pane)
			}
			return res, nil
		}
	}
	s.makeRoom(ctx, desk, p.Replace)
	pane, err := s.openOnDesk(ctx, desk, egPane, "", quoteArgv(r.Argv))
	if err != nil {
		return res, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	_ = s.local.SetPaneOption(ctx, pane, "remain-on-exit", "off")
	_ = s.local.SetPaneOption(ctx, pane, optRemote, remoteMark(r))
	_ = s.local.SetPaneOption(ctx, pane, optName, r.Name)
	_ = s.local.SetPaneOption(ctx, pane, optState, r.Host)
	if p.Select {
		_ = s.local.SelectPane(ctx, pane)
	}
	res.Pulled = true
	return res, nil
}

// releaseRemote closes a box agent's pane on the desk and answers with the
// viewer session it held, for the caller to release on the box.
func (s *Service) releaseRemote(ctx context.Context, p proto.DeskParams) (proto.DeskResult, *proto.Error) {
	desk, _, perr := s.deskOf(ctx, p.Client)
	if perr != nil {
		return proto.DeskResult{}, perr
	}
	for _, have := range s.remotePanes(ctx, desk) {
		if have.Host == p.Remote.Host && have.Agent == p.Remote.Agent {
			if err := s.vacate(ctx, desk, have.Pane); err != nil {
				return proto.DeskResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
			}
			if p.Follow {
				s.spreadDesk(ctx, desk)
			}
			return proto.DeskResult{Target: have.Host + ":" + have.Name, Session: have.Session}, nil
		}
	}
	return proto.DeskResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: p.Remote.Host + "'s agent is not on this desk"}
}

// DeskList answers what the caller's desk holds from boxes.
func (s *Service) DeskList(ctx context.Context, c proto.ClientInfo) (proto.DeskListResult, *proto.Error) {
	desk, _, perr := s.deskOf(ctx, c)
	if perr != nil {
		return proto.DeskListResult{}, perr
	}
	return proto.DeskListResult{Remote: s.remotePanes(ctx, desk)}, nil
}
