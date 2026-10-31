package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
)

// reconcileLocal reads every session of the box's own tmux: the configured
// one is "main", where projects live and launches go; every other session
// (eg's private viewers excepted) is a workspace of kind "session", read and
// typed into like any other.
func (s *Service) reconcileLocal(ctx context.Context) {
	// Its id stays "main" (what the CLI and Fulla address); its name is the session's own.
	w := &model.Workspace{ID: "main", Name: s.cfg.Tmux.MainSession, Kind: "main", Session: s.cfg.Tmux.MainSession, Location: s.cfg.Paths.Projects}
	// Threads first, so the windows matched below land in them on the same pass.
	s.reconcileThreads(ctx, w)
	s.reconcileWorkspace(ctx, w, s.local)
	sessions, err := s.local.Sessions(ctx)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, name := range sessions {
		if name == s.cfg.Tmux.MainSession || strings.HasPrefix(name, "eg-") {
			continue
		}
		id := "session:" + name
		seen[id] = true
		s.reconcileWorkspace(ctx, &model.Workspace{ID: id, Name: name, Kind: "session", Session: name}, s.local)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, w := range s.workspaces {
		if w.Kind == "session" && !seen[id] {
			for aid, a := range s.agents {
				if a.WorkspaceID == id {
					delete(s.agents, aid)
					s.hub.Publish(proto.Event{Type: "agent.removed", At: s.now(), Agent: &proto.AgentView{Agent: *a, Workspace: w.Name}})
				}
			}
			delete(s.workspaces, id)
			_ = s.store.DeleteWorkspace(ctx, id)
			s.hub.Publish(proto.Event{Type: "workspace.removed", At: s.now(), Workspace: w})
		}
	}
}

// managedRecord is what box/runtime.py writes per workspace. Only these
// fields are read; *.secret and *.compose.json files are never opened.
type managedRecord struct {
	Name      string           `json:"name"`
	ID        string           `json:"id"`
	Container string           `json:"container"`
	State     string           `json:"state"`
	Manifest  *managedManifest `json:"manifest"` // the recipe as created; absent on records from before manifests
}

// managedManifest is the part of the recipe threads need: each component's
// checkout path under /workspace (the component's name when unset).
type managedManifest struct {
	Components map[string]struct {
		Path string `json:"path"`
	} `json:"components"`
}

// managedRecordFor is the record of one managed workspace, by id.
func managedRecordFor(dir, id string) (managedRecord, bool) {
	for _, r := range readManaged(dir) {
		if r.ID == id {
			return r, true
		}
	}
	return managedRecord{}, false
}

func readManaged(dir string) []managedRecord {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []managedRecord
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".json") || strings.HasSuffix(n, ".compose.json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		var r managedRecord
		if json.Unmarshal(data, &r) != nil || r.ID == "" || r.Container == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// reconcileManaged reads every managed workspace's own tmux server through
// docker exec. Records that disappeared take their agents with them.
func (s *Service) reconcileManaged(ctx context.Context) {
	records := readManaged(s.cfg.Paths.Workspaces)
	seen := map[string]bool{}
	for _, r := range records {
		seen[r.ID] = true
		w := &model.Workspace{ID: r.ID, Name: r.Name, Kind: "managed", Container: r.Container, Session: "work", State: r.State}
		if r.State != "ready" {
			s.mu.Lock()
			s.putWorkspace(ctx, w)
			for _, a := range s.agents {
				if a.WorkspaceID == w.ID && a.Lifecycle != model.LifecycleGone {
					a.Lifecycle = model.LifecycleGone
					s.save(ctx, a)
				}
			}
			s.mu.Unlock()
			continue
		}
		s.reconcileThreads(ctx, w)
		s.reconcileWorkspace(ctx, w, s.server(w))
		s.ensureContainerHook(ctx, w.Container)
		s.pollContainerHookFiles(ctx, w)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, w := range s.workspaces {
		if w.Kind == "managed" && !seen[id] {
			for aid, a := range s.agents {
				if a.WorkspaceID == id {
					delete(s.agents, aid)
					s.hub.Publish(proto.Event{Type: "agent.removed", At: s.now(), Agent: &proto.AgentView{Agent: *a, Workspace: w.Name}})
				}
			}
			delete(s.workspaces, id)
			_ = s.store.DeleteWorkspace(ctx, id)
			s.hub.Publish(proto.Event{Type: "workspace.removed", At: s.now(), Workspace: w})
		}
	}
}

// putWorkspace records a workspace, announcing changes. Call with s.mu held.
func (s *Service) putWorkspace(ctx context.Context, w *model.Workspace) {
	old := s.workspaces[w.ID]
	if old != nil && *old == *w {
		return
	}
	s.workspaces[w.ID] = w
	if err := s.store.PutWorkspace(ctx, *w, s.now()); err != nil {
		s.log.Printf("store workspace %s: %v", w.ID, err)
	}
	s.hub.Publish(proto.Event{Type: "workspace.changed", At: s.now(), Workspace: w})
}

// reconcileWorkspace matches the windows of one tmux session to agent
// records: by window id first (same server lifetime), then by window name
// (the server restarted, or the window was recreated with the same name),
// else a new agent. Windows that are gone stay recorded as gone.
func (s *Service) reconcileWorkspace(ctx context.Context, w *model.Workspace, server tmux.Server) {
	panes, ok, err := server.Panes(ctx, w.Session)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if !s.unreachable[w.ID] {
			s.log.Printf("workspace %s unreachable: %v", w.Name, err)
			s.unreachable[w.ID] = true
			if old := s.workspaces[w.ID]; old != nil {
				for _, a := range s.agents {
					if a.WorkspaceID == w.ID {
						s.publishAgent(a)
					}
				}
			}
		}
		if w.Kind == "managed" {
			w.State = "unreachable"
			s.putWorkspace(ctx, w)
		}
		return
	}
	if s.unreachable[w.ID] {
		delete(s.unreachable, w.ID)
	}
	if !ok && (w.Kind == "main" || w.Kind == "session") {
		// No such session: nothing to show, but keep what we know as gone.
		if _, known := s.workspaces[w.ID]; !known {
			return
		}
	}
	s.putWorkspace(ctx, w)
	byWindow, byName := map[string]*model.Agent{}, map[string]*model.Agent{}
	for _, a := range s.agents {
		if a.WorkspaceID != w.ID {
			continue
		}
		if a.WindowID != "" {
			byWindow[a.WindowID] = a
		}
		byName[a.Name] = a
	}
	seen := map[string]bool{}
	for _, p := range tmux.FirstPanes(panes) {
		if p.Command == s.skipCmd {
			continue // the TUI's own window is not an agent
		}
		// A window id names a window only within one server's lifetime; after a
		// restart "@0" is whatever came first. Then only the name can match.
		a := byWindow[p.WindowID]
		if a != nil && a.ServerID != "" && a.ServerID != p.ServerPID {
			a = nil
		}
		if a == nil {
			a = byName[p.WindowName]
		}
		if a != nil && seen[a.ID] {
			a = nil // two windows with one name: the second is its own agent
		}
		created := false
		if a == nil {
			a = &model.Agent{ID: newID("ag"), WorkspaceID: w.ID, Name: p.WindowName, CreatedAt: now, Lifecycle: model.LifecycleUnknown}
			a.Profile = s.profileForPane(p.Command, p.TTY)
			s.agents[a.ID] = a
			created = true
		}
		seen[a.ID] = true
		lifecycle := model.LifecycleLive
		switch {
		case p.Dead:
			lifecycle = model.LifecycleExited
		case model.Shells[p.Command] || p.Command == "":
			lifecycle = model.LifecycleShell
		}
		if a.Index != p.WindowIdx {
			a.Index = p.WindowIdx
			s.hub.Publish(proto.Event{Type: "agent.changed", At: now, Agent: ptr(s.view(a))})
		}
		changed := created || a.WindowID != p.WindowID || a.PaneID != p.PaneID || a.Name != p.WindowName || a.Dir != p.Path ||
			a.Command != p.Command || a.Lifecycle != lifecycle || !a.LastActivityAt.Equal(p.Activity) || a.Dead != p.Dead
		if a.Lifecycle == model.LifecycleLive && lifecycle != model.LifecycleLive {
			s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: w.ID, Window: a.Name, Kind: "pane.exited", Source: model.SourceTmux,
				At: now, ReceivedAt: now, Message: map[bool]string{true: "pane 0's command exited", false: "pane 0 returned to a shell"}[p.Dead]})
		}
		if created && lifecycle == model.LifecycleLive {
			// Seen running: from now on its exit is something to show.
			a.Apply(model.Observation{Activity: model.ActivityUnknown, Source: model.SourceTmux, At: now, Event: "pane.seen"})
		}
		if a.Lifecycle != model.LifecycleLive && lifecycle == model.LifecycleLive && !created {
			s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: w.ID, Window: a.Name, Kind: "pane.started", Source: model.SourceTmux,
				At: now, ReceivedAt: now, Message: p.Command})
			if a.Lifecycle != model.LifecycleUnknown {
				// A fresh process: whatever it last said no longer describes it.
				a.Apply(model.Observation{Activity: model.ActivityUnknown, Source: model.SourceTmux, At: now, Event: "pane.started"})
			}
		}
		if a.ServerID != p.ServerPID && a.ServerID != "" && !created {
			s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: w.ID, Window: a.Name, Kind: "server.restarted", Source: model.SourceTmux, At: now, ReceivedAt: now,
				Message: "matched by window name on a new tmux server"})
			// A new server means a new process behind the same name: its old report does not describe it.
			a.Apply(model.Observation{Activity: model.ActivityUnknown, Source: model.SourceTmux, At: now, Event: "server.restarted"})
			changed = true
		}
		a.WindowID, a.PaneID, a.Name, a.Dir, a.Command, a.Lifecycle, a.LastActivityAt, a.Dead, a.ServerID = p.WindowID, p.PaneID, p.WindowName, p.Path, p.Command, lifecycle, p.Activity, p.Dead, p.ServerPID
		s.panePIDs[a.ID] = p.PID
		if a.Profile == "" && lifecycle == model.LifecycleLive {
			a.Profile = s.profileForPane(p.Command, p.TTY)
		}
		if pr, ok := s.cfg.Profiles[a.Profile]; ok && len(pr.Command) == 0 {
			a.Profile = "" // recorded before shells stopped counting as a profile
			changed = true
		}
		if changed {
			s.save(ctx, a)
		}
	}
	for _, a := range s.agents {
		if a.WorkspaceID == w.ID && !seen[a.ID] && a.Lifecycle != model.LifecycleGone {
			a.Lifecycle = model.LifecycleGone
			s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: w.ID, Window: a.Name, Kind: "window.gone", Source: model.SourceTmux, At: now, ReceivedAt: now})
			s.save(ctx, a)
		}
	}
	// Membership is the directory: a window opened by hand inside a thread's
	// directory is the thread's, and one whose thread closed is nobody's.
	s.assignThreads(ctx, w)
}

// profileFor guesses the launch profile from the running command.
func (s *Service) profileFor(command string) string {
	for name, p := range s.cfg.Profiles {
		if len(p.Command) > 0 && filepath.Base(p.Command[0]) == command {
			return name
		}
	}
	return ""
}

// profileForPane is profileFor plus a look at the processes on the pane's
// tty: tmux names the foreground command from one field (Claude Code's
// native install shows as its version, "2.1.314"), ps from another, and
// either may be what a profile's command is called.
func (s *Service) profileForPane(command string, tty string) string {
	if p := s.profileFor(command); p != "" {
		return p
	}
	if tty == "" {
		return ""
	}
	for _, name := range processNamesOnTTY(tty) {
		if p := s.profileFor(name); p != "" {
			return p
		}
	}
	return ""
}

// processNamesOnTTY lists the base names of the processes attached to a tty.
func processNamesOnTTY(tty string) []string {
	out, err := exec.Command("ps", "-t", strings.TrimPrefix(tty, "/dev/"), "-o", "comm=").Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if n := strings.TrimLeft(filepath.Base(strings.TrimSpace(line)), "-"); n != "" && n != "." {
			names = append(names, n)
		}
	}
	return names
}

func (s *Service) record(ctx context.Context, e store.EventRecord) {
	if err := s.store.AddEvent(ctx, e); err != nil && err != store.ErrDuplicate {
		s.log.Printf("record event: %v", err)
	}
}

// hookFile is what box/egdir-notify writes per window.
type hookFile struct {
	Host             string `json:"host"`
	Window           string `json:"window"`
	At               string `json:"at"`
	Event            string `json:"event"`
	SessionID        string `json:"session_id"`
	Cwd              string `json:"cwd"`
	Message          string `json:"message"`
	NotificationType string `json:"notification_type"`
	State            string `json:"state"`
	TmuxSocket       string `json:"tmux_socket"`
	Thread           string `json:"thread"`     // $EGDIR_THREAD of the window, when a thread opened it
	Tool             string `json:"tool"`       // PermissionRequest: the tool Claude wants to run
	ToolInput        string `json:"tool_input"` // and its argument, shortened to one line
}

func (h hookFile) params(workspace string) (proto.ReportParams, bool) {
	at, err := time.Parse(time.RFC3339, h.At)
	if err != nil || h.Window == "" || h.Event == "" {
		return proto.ReportParams{}, false
	}
	return proto.ReportParams{Workspace: workspace, Window: h.Window, Thread: h.Thread, Event: h.Event, State: h.State, NotificationType: h.NotificationType,
		SessionID: h.SessionID, Message: h.Message, Tool: h.Tool, ToolInput: h.ToolInput, Cwd: h.Cwd, At: at, TmuxSocket: h.TmuxSocket}, true
}

// pollHookFiles re-reads every events/<window>.json. Re-reporting the same
// event is harmless: the dedupe key drops it. This is the fallback path when
// the hook's socket push did not reach us (we were down, or it is a box that
// predates the push).
func (s *Service) pollHookFiles(ctx context.Context) {
	entries, err := os.ReadDir(s.cfg.Paths.Events)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.cfg.Paths.Events, e.Name()))
		if err != nil {
			continue
		}
		var h hookFile
		if json.Unmarshal(data, &h) != nil {
			continue
		}
		if p, ok := h.params("main"); ok {
			_ = s.Report(ctx, p)
		}
	}
}

// pollContainerHookFiles reads the same files inside a managed workspace.
func (s *Service) pollContainerHookFiles(ctx context.Context, w *model.Workspace) {
	out, err := tmux.ExecRunner{}.Run(ctx, []string{"docker", "exec", "-u", "workspace", w.Container, "sh", "-c",
		"cat /home/workspace/.local/state/egdir/events/*.json 2>/dev/null"})
	if err != nil {
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var h hookFile
		if json.Unmarshal([]byte(line), &h) != nil {
			continue
		}
		if p, ok := h.params(w.ID); ok {
			_ = s.Report(ctx, p)
		}
	}
}
