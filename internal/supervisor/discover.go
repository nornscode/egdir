package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
)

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
			s.forgetLocked(ctx, w)
		}
	}
}

// putWorkspace records a workspace, announcing changes. Call with s.mu held.
func (s *Service) putWorkspace(ctx context.Context, w *model.Workspace) {
	old := s.workspaces[w.ID]
	if old != nil && reflect.DeepEqual(*old, *w) {
		return
	}
	s.workspaces[w.ID] = w
	if err := s.store.PutWorkspace(ctx, *w, s.now()); err != nil {
		s.log.Printf("store workspace %s: %v", w.ID, err)
	}
	s.hub.Publish(proto.Event{Type: "workspace.changed", At: s.now(), Workspace: w})
	// A thread's rollup counts its own services, so a change in them is the
	// thread's change too.
	owners := map[string]bool{}
	for _, list := range [][]model.Service{w.Services, oldServices(old)} {
		for _, svc := range list {
			if svc.ThreadID != "" {
				owners[svc.ThreadID] = true
			}
		}
	}
	if old != nil && reflect.DeepEqual(old.Services, w.Services) {
		return
	}
	for id := range owners {
		if t := s.threads[id]; t != nil {
			s.hub.Publish(proto.Event{Type: "thread.changed", At: s.now(), Thread: ptr(s.threadView(t))})
		}
	}
}

func oldServices(w *model.Workspace) []model.Service {
	if w == nil {
		return nil
	}
	return w.Services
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
	if w.Kind == "host" {
		// No such session: the workspace is stopped and its windows are gone.
		w.Running = ok
	}
	s.putWorkspace(ctx, w)
	byPane, byWindow, byName := map[string]*model.Agent{}, map[string]*model.Agent{}, map[string]*model.Agent{}
	for _, a := range s.agents {
		if a.WorkspaceID != w.ID {
			continue
		}
		if a.PaneID != "" {
			byPane[a.PaneID] = a
		}
		if a.WindowID != "" {
			byWindow[a.WindowID] = a
		}
		byName[a.Name] = a
	}
	seen := map[string]bool{}
	candidates := s.agentPanes(ctx, w, server, panes)
	places := homePlaces(candidates, byPane)
	for _, c := range candidates {
		p := c.Pane
		// Ids name a pane or window only within one server's lifetime; after a
		// restart "%0" and "@0" are whatever came first. Then only the name can
		// match. The pane comes first: a pane on a desk keeps its id and loses
		// its window.
		a := byPane[p.PaneID]
		if a != nil && a.ServerID != "" && a.ServerID != p.ServerPID {
			a = nil
		}
		if a == nil {
			a = byWindow[p.WindowID]
			if a != nil && (a.ServerID != "" && a.ServerID != p.ServerPID || a.Desk != "") {
				a = nil
			}
		}
		if a == nil {
			a = byName[c.Name]
		}
		if a != nil && seen[a.ID] {
			a = nil // two windows with one name: the second is its own agent
		}
		created := false
		if a == nil {
			a = &model.Agent{ID: newID("ag"), WorkspaceID: w.ID, Name: c.Name, CreatedAt: now, Lifecycle: model.LifecycleUnknown}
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
		// An agent on a desk keeps the place it left; see homePlaces.
		if place, home := places[p.PaneID]; home && a.Index != place {
			a.Index = place
			s.hub.Publish(proto.Event{Type: "agent.changed", At: now, Agent: ptr(s.view(a))})
		}
		changed := created || a.WindowID != p.WindowID || a.PaneID != p.PaneID || a.Name != c.Name || a.Dir != p.Path || a.Desk != c.Desk ||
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
		a.WindowID, a.PaneID, a.Name, a.Dir, a.Command, a.Lifecycle, a.LastActivityAt, a.Dead, a.ServerID, a.Desk = p.WindowID, p.PaneID, c.Name, p.Path, p.Command, lifecycle, p.Activity, p.Dead, p.ServerPID, c.Desk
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

// candidate is a pane that stands for an agent: pane 0 of a window, named
// after the window, or a pane on a desk, named by its @eg_name and belonging
// to the session its @eg_home names.
type candidate struct {
	tmux.Pane
	Name string
	Desk string // the desk window, when the pane is on one
}

// agentPanes picks the candidates of workspace w from its session's panes:
// pane 0 of each window, less the TUI's own, the hold window, and panes that
// are another session's agents visiting a desk here; plus this session's
// agents away on any desk on the local server.
// homePlaces is each home pane's place in the list: its position among the
// session's windows, stepping over the places of agents away on a desk,
// which keep theirs. It is a position and not tmux's index, which has holes
// or renumbers depending on the server, so a window back from the desk
// lands where it left and nothing moves under the cursor.
func homePlaces(candidates []candidate, byPane map[string]*model.Agent) map[string]int {
	taken := map[int]bool{}
	var home []tmux.Pane
	for _, c := range candidates {
		if c.Desk == "" {
			home = append(home, c.Pane)
		} else if a := byPane[c.Pane.PaneID]; a != nil {
			taken[a.Index] = true
		}
	}
	sort.SliceStable(home, func(i, j int) bool { return home[i].WindowIdx < home[j].WindowIdx })
	places := map[string]int{}
	next := 0
	for _, p := range home {
		for taken[next] {
			next++
		}
		places[p.PaneID] = next
		next++
	}
	return places
}

func (s *Service) agentPanes(ctx context.Context, w *model.Workspace, server tmux.Server, panes []tmux.Pane) []candidate {
	var own []tmux.Pane
	var out []candidate
	for _, p := range panes {
		switch {
		case p.Hold || p.IsDesk || p.Stage || p.Panel || p.Service != "" || p.Diff != "" || p.Remote != "" || p.Command == s.skipCmd:
		case p.Home == w.Session:
			// Marked and still in its own window is a pull or a release
			// between its steps: home, not on a desk, or the next pull would
			// take it for one already away and leave it unmarked there.
			desk := p.WindowID
			if p.Session == p.Home && p.WindowName == p.Name {
				desk = ""
			}
			out = append(out, candidate{Pane: p, Name: p.Name, Desk: desk})
		case p.Home != "":
		default:
			own = append(own, p)
		}
	}
	if len(server.Prefix) == 0 {
		away, _ := s.local.DeskPanes(ctx)
		for _, p := range away {
			if p.Home == w.Session && p.Session != w.Session {
				out = append(out, candidate{Pane: p, Name: p.Name, Desk: p.WindowID})
			}
		}
	}
	for _, p := range tmux.FirstPanes(own) {
		out = append(out, candidate{Pane: p, Name: p.WindowName})
	}
	for i := range out {
		if out[i].Name == "" {
			out[i].Name = out[i].WindowName
		}
	}
	return out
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
	Workspace        string `json:"workspace"` // the pane's tmux session, or $EGDIR_WORKSPACE; empty on files from before it was written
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

	// Subagents: the child an event is about, and the hook's counts after it.
	// A file from a hook of before has none of them.
	AgentID         string                 `json:"agent_id"`
	AgentType       string                 `json:"agent_type"`
	OwnEvent        string                 `json:"own_event"` // the agent's own last event, which the state is from
	OwnAt           string                 `json:"own_at"`
	Error           string                 `json:"error"`
	Subagents       *int                   `json:"subagents"`
	SubagentsFailed *int                   `json:"subagents_failed"`
	Shells          *int                   `json:"shells"`
	BackgroundTasks []proto.BackgroundTask `json:"background_tasks"`
}

func (h hookFile) params(workspace string) (proto.ReportParams, bool) {
	at, err := time.Parse(time.RFC3339, h.At)
	if err != nil || h.Window == "" || h.Event == "" {
		return proto.ReportParams{}, false
	}
	ownAt, _ := time.Parse(time.RFC3339, h.OwnAt)
	return proto.ReportParams{Workspace: workspace, Window: h.Window, Thread: h.Thread, Event: h.Event, State: h.State, NotificationType: h.NotificationType,
		SessionID: h.SessionID, Message: h.Message, Tool: h.Tool, ToolInput: h.ToolInput, Cwd: h.Cwd, At: at, TmuxSocket: h.TmuxSocket,
		AgentID: h.AgentID, AgentType: h.AgentType, Error: h.Error, Subagents: h.Subagents, SubagentsFailed: h.SubagentsFailed, Shells: h.Shells,
		BackgroundTasks: h.BackgroundTasks, OwnEvent: h.OwnEvent, OwnAt: ownAt}, true
}

// pollHookFiles re-reads every events/<window>.json. Re-reporting the same
// event is harmless: the dedupe key drops it. This is the fallback path when
// the hook's socket push did not reach us (we were down, or it is a box that
// predates the push). The file names its session as the workspace; a file
// without one is main's, as every file was before the hook wrote it. A
// heartbeat has only this path: <window>.beat, which sets a time and no more.
func (s *Service) pollHookFiles(ctx context.Context) {
	entries, err := os.ReadDir(s.cfg.Paths.Events)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") && !strings.HasSuffix(e.Name(), ".beat") {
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
		p, ok := h.params(h.Workspace)
		if !ok {
			continue
		}
		if !s.hookFileLive(ctx, p) {
			// The window is gone and no agent stands for it: the file would
			// only make a gone agent again on every poll. Drop it.
			_ = os.Remove(filepath.Join(s.cfg.Paths.Events, e.Name()))
			continue
		}
		_ = s.Report(ctx, p)
	}
}

// hookFileLive says whether a hook file still speaks for something: an agent
// of that name in its workspace that is not gone, or a tmux window of that
// name in the workspace's session that discovery has not caught up with.
// A managed workspace's files are read inside its container and left alone.
func (s *Service) hookFileLive(ctx context.Context, p proto.ReportParams) bool {
	s.mu.Lock()
	w, perr := s.workspace(p.Workspace)
	live, session, kind := false, "", ""
	if perr == nil {
		session, kind = w.Session, w.Kind
		for _, a := range s.agents {
			if a.WorkspaceID == w.ID && a.Name == p.Window && a.Lifecycle != model.LifecycleGone {
				live = true
				break
			}
		}
	}
	s.mu.Unlock()
	if perr != nil {
		return false
	}
	if live || kind != "host" || session == "" {
		return true
	}
	return s.local.HasWindow(ctx, session, p.Window)
}

// hookFileName is a window's name as egdir-notify names its files: '%' is
// %25 and '/' is %2F, so a thread's window, THREAD/claude, is one file in
// the events directory and not a path into it. Any other name is itself.
func hookFileName(window string) string {
	return strings.NewReplacer("%", "%25", "/", "%2F").Replace(window)
}

// removeHookFiles drops the hook files of an agent that is being forgotten,
// when they are its own: the file names only the window, so one written
// for a window of that name in another session is left alone.
func (s *Service) removeHookFiles(a *model.Agent, session string) {
	for _, ext := range []string{".json", ".beat"} {
		path := filepath.Join(s.cfg.Paths.Events, hookFileName(a.Name)+ext)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var h hookFile
		if ext == ".json" && json.Unmarshal(data, &h) == nil && h.Workspace != "" && h.Workspace != session {
			continue
		}
		_ = os.Remove(path)
	}
}

// pollContainerHookFiles reads the same files inside a managed workspace.
func (s *Service) pollContainerHookFiles(ctx context.Context, w *model.Workspace) {
	out, err := tmux.ExecRunner{}.Run(ctx, []string{"docker", "exec", "-u", "workspace", w.Container, "sh", "-c",
		"cat /home/workspace/.local/state/egdir/events/*.json /home/workspace/.local/state/egdir/events/*.beat 2>/dev/null; true"})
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
