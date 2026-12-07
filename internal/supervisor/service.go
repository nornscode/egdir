// Package supervisor owns identities and state: it reads tmux and the hook
// files, keeps SQLite current, and answers clients over the socket. Agents
// run in tmux, not under the supervisor, so it can restart at will.
package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
)

// Service is the supervisor's application core. Every method is safe for
// concurrent use; the socket server calls them from many connections.
type Service struct {
	cfg   config.Config
	store *store.Store
	local tmux.Server
	host  string
	exe   string // this binary, for commands tmux runs on our behalf
	hub   *Hub
	log   *log.Logger

	mu          sync.Mutex
	workspaces  map[string]*model.Workspace
	agents      map[string]*model.Agent
	threads     map[string]*model.Thread
	opening     map[string]bool // threads whose worktrees and first window are still being made
	unreachable map[string]bool // workspace id -> its tmux server could not be read
	now         func() time.Time
	skipCmd     string // pane command that is this program (the TUI's own window)
	// stageCmd is the stage's command line; with then, it follows another
	// command and keeps the pane only as the last one beside eg.
	stageCmd func(then bool) string
	sockOnce sync.Once
	sockPath string

	clients    int           // connections open right now
	lastClient time.Time     // when the last one left
	Idle       time.Duration // exit after this long with no client; 0 never (a service)
	stopCh     chan struct{}
	stopWhy    string // why Stop was called, for the exit line

	procs     map[int]procRow
	panePIDs  map[string]int             // agent id -> pane pid
	git       map[string]*proto.GitStats // agent id -> checkout state
	extras    map[string]proto.Extras    // workspace id -> servers and tunnels
	hooked    map[string]bool            // containers known to carry the hook
	deskState map[string]string          // pane id -> the label last written to its border
	wasReady  map[string]bool            // thread service rows whose ready has answered; one that stops is failed
	forward   *Forwarder                 // posts managed workspaces\' waiting events to Fulla; nil when not configured
}

// ClientOpened and ClientClosed keep the count that decides whether the
// expensive polls (docker stats, git status, screen scans) run at all, and
// when an on-demand daemon may exit.
func (s *Service) ClientOpened() {
	s.mu.Lock()
	s.clients++
	s.mu.Unlock()
}

func (s *Service) ClientClosed() {
	s.mu.Lock()
	s.clients--
	s.lastClient = s.now()
	s.mu.Unlock()
}

// busy says whether anyone is looking.
func (s *Service) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clients > 0
}

// Stop asks the daemon to exit. Done is closed when it should.
func (s *Service) Stop() { s.StopFor("stopped") }

// StopFor is Stop with the reason the log gives as the daemon exits.
func (s *Service) StopFor(why string) {
	s.mu.Lock()
	if s.stopWhy == "" {
		s.stopWhy = why
	}
	s.mu.Unlock()
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

func (s *Service) Done() <-chan struct{} { return s.stopCh }

func (s *Service) stopReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopWhy == "" {
		return "stopped"
	}
	return s.stopWhy
}

func New(cfg config.Config, st *store.Store, logger *log.Logger) *Service {
	host, _ := os.Hostname()
	exe, _ := os.Executable()
	if logger == nil {
		logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	s := &Service{
		cfg: cfg, store: st, host: host, exe: exe, hub: NewHub(), log: logger,
		local:      tmux.Server{SocketName: cfg.Tmux.SocketName},
		workspaces: map[string]*model.Workspace{}, agents: map[string]*model.Agent{}, threads: map[string]*model.Thread{}, opening: map[string]bool{}, unreachable: map[string]bool{},
		panePIDs: map[string]int{}, git: map[string]*proto.GitStats{}, hooked: map[string]bool{}, deskState: map[string]string{}, wasReady: map[string]bool{},
		now: time.Now, skipCmd: filepath.Base(exe), stopCh: make(chan struct{}),
	}
	s.stageCmd = func(then bool) string { return tmux.StageCommand(exe, then) }
	s.forward = NewForwarderFromEnv(logger.Printf)
	return s
}

// socketPath is the local tmux server's socket, learned once.
func (s *Service) socketPath(ctx context.Context) string {
	s.sockOnce.Do(func() {
		out, err := s.local.Display(ctx, "", "#{socket_path}")
		if err == nil {
			s.sockPath = out
		}
	})
	return s.sockPath
}

// maybeIdleExit stops an on-demand daemon that nobody has used for Idle.
func (s *Service) maybeIdleExit() {
	s.mu.Lock()
	idle := s.Idle > 0 && s.clients == 0 && s.now().Sub(s.lastClient) > s.Idle
	s.mu.Unlock()
	if idle {
		s.StopFor(fmt.Sprintf("no client for %s (a client starts a new daemon)", s.Idle))
	}
}

// Hub exposes the event stream to the socket server.
func (s *Service) Hub() *Hub { return s.hub }

// Start loads what the database remembers, reconciles it against tmux once,
// then keeps polling until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	ws, err := s.store.Workspaces(ctx)
	if err != nil {
		return err
	}
	ags, err := s.store.Agents(ctx)
	if err != nil {
		return err
	}
	ths, err := s.store.Threads(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	for i := range ws {
		w := ws[i]
		switch w.Kind {
		case "main":
			w.Kind = "host" // recorded before the kinds became host and managed
		case "session":
			// Its id changed with its kind; discovery records the session again.
			_ = s.store.DeleteWorkspace(ctx, w.ID)
			continue
		}
		s.workspaces[w.ID] = &w
	}
	for i := range ags {
		a := ags[i]
		s.agents[a.ID] = &a
	}
	for i := range ths {
		t := ths[i]
		s.threads[t.ID] = &t
	}
	s.mu.Unlock()
	s.log.Printf("loaded %d workspaces, %d agents, %d threads; reconciling", len(ws), len(ags), len(ths))
	s.Reconcile(ctx)
	s.pollHookFiles(ctx)
	go s.loop(ctx)
	return nil
}

func (s *Service) loop(ctx context.Context) {
	fast := time.NewTicker(s.cfg.Supervisor.Poll.Duration)
	slow := time.NewTicker(s.cfg.Supervisor.Containers.Duration)
	defer fast.Stop()
	defer slow.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-fast.C:
			s.reconcileLocal(ctx)
			s.pollHookFiles(ctx)
			s.checkStuck(ctx)
			s.pollTranscripts(ctx)
			s.sweep(ctx)
			if s.busy() {
				s.pollProcs(ctx)
			}
			s.maybeIdleExit()
		case <-slow.C:
			s.reconcileManaged(ctx)
			s.sweepContainers(ctx)
			s.pollReviews(ctx)
			if s.busy() {
				s.pollSlowStats(ctx)
			}
		}
	}
}

// SetStageCommand replaces the stage's command line, which is eg itself:
// for a test in another package, whose binary is not eg.
func (s *Service) SetStageCommand(cmd func(then bool) string) { s.stageCmd = cmd }

// Reconcile reads every tmux server once.
func (s *Service) Reconcile(ctx context.Context) {
	s.reconcileLocal(ctx)
	s.reconcileManaged(ctx)
}

func newID(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// server returns the tmux server a workspace lives on.
func (s *Service) server(w *model.Workspace) tmux.Server {
	if w.Kind == "managed" {
		return tmux.Server{Prefix: []string{"docker", "exec", w.Container}}
	}
	return s.local
}

// Snapshot: everything a client shows.
func (s *Service) State() proto.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := proto.State{Host: s.host, At: s.now(), Seq: s.hub.Seq(), Extras: s.extras}
	for _, w := range s.workspaces {
		st.Workspaces = append(st.Workspaces, *w)
	}
	sort.Slice(st.Workspaces, func(i, j int) bool {
		a, b := st.Workspaces[i], st.Workspaces[j]
		if (a.ID == "main") != (b.ID == "main") {
			return a.ID == "main"
		}
		return a.Name < b.Name
	})
	order := map[string]int{}
	for i, w := range st.Workspaces {
		order[w.ID] = i
	}
	for _, a := range s.agents {
		st.Agents = append(st.Agents, s.view(a))
	}
	st.Threads = s.threadViews()
	sort.Slice(st.Agents, func(i, j int) bool {
		a, b := st.Agents[i], st.Agents[j]
		if a.WorkspaceID != b.WorkspaceID {
			return order[a.WorkspaceID] < order[b.WorkspaceID]
		}
		if (a.Lifecycle == model.LifecycleGone) != (b.Lifecycle == model.LifecycleGone) {
			return b.Lifecycle == model.LifecycleGone
		}
		return a.Name < b.Name
	})
	return st
}

// view derives the presentation of an agent. Call with s.mu held.
func (s *Service) view(a *model.Agent) proto.AgentView {
	st := model.Describe(*a, s.now(), s.cfg.Supervisor.StaleAfter.Duration)
	v := proto.AgentView{Agent: *a, Activity: st.Activity, Stale: st.Stale, Inferred: st.Inferred, Age: st.Age, Attention: st.Attention}
	if w := s.workspaces[a.WorkspaceID]; w != nil {
		v.Workspace = w.Name
		if w.Kind == "managed" {
			v.Target = w.Name + ":" + a.Name
		} else {
			v.Target = w.Session + ":" + a.Name
		}
		if s.unreachable[w.ID] {
			v.Activity, v.Inferred = model.ActivityUnknown, true
		}
	}
	v.Ask = askOf(*a, v.Activity)
	pid := s.panePIDs[a.ID]
	if w := s.workspaces[a.WorkspaceID]; w != nil && pid > 0 && a.Lifecycle == model.LifecycleLive {
		if w.Kind == "host" {
			v.Proc = treeStats(s.procs, pid)
		}
		// Ports this window serves: listeners owned by its process tree (host) or by its pane process (container).
		tree := map[int]bool{pid: true}
		if w.Kind == "host" {
			for p := range treePIDs(s.procs, pid) {
				tree[p] = true
			}
		}
		for _, svc := range s.extras[w.ID].Services {
			if svc.PID > 0 && tree[svc.PID] {
				v.Serving = append(v.Serving, svc.Port)
			}
		}
	}
	v.Git = s.git[a.ID]
	return v
}

// pollProcs refreshes the process table, which attributes listening ports
// to windows and gives an agent its process line.
func (s *Service) pollProcs(ctx context.Context) {
	procs := readProcs(ctx)
	s.mu.Lock()
	s.procs = procs
	s.mu.Unlock()
}

// pollSlowStats refreshes what costs more: git status and the servers and
// tunnels of every workspace. Subscribers hear when the servers change.
func (s *Service) pollSlowStats(ctx context.Context) {
	s.mu.Lock()
	type job struct{ id, dir string }
	var jobs []job
	for _, a := range s.agents {
		if w := s.workspaces[a.WorkspaceID]; w != nil && w.Kind == "host" && a.Dir != "" && a.Lifecycle != model.LifecycleGone {
			jobs = append(jobs, job{a.ID, a.Dir})
		}
	}
	s.mu.Unlock()
	git := map[string]*proto.GitStats{}
	for _, j := range jobs {
		if g := gitStats(ctx, j.dir); g != nil {
			g.Worktree = worktreeOf(ctx, j.dir)
			git[j.id] = g
		}
	}
	extras := s.gatherExtras(ctx)
	s.mu.Lock()
	s.git = git
	changed := !extrasEqual(s.extras, extras)
	s.extras = extras
	ev := proto.Event{Type: "extras", At: s.now(), Extras: extras}
	s.mu.Unlock()
	if changed {
		s.hub.Publish(ev)
	}
}

func extrasEqual(a, b map[string]proto.Extras) bool {
	if len(a) != len(b) {
		return false
	}
	for k, x := range a {
		y, ok := b[k]
		if !ok || len(x.Services) != len(y.Services) || len(x.Tunnels) != len(y.Tunnels) {
			return false
		}
		for i := range x.Services {
			if x.Services[i] != y.Services[i] {
				return false
			}
		}
		for i := range x.Tunnels {
			if x.Tunnels[i].PID != y.Tunnels[i].PID || x.Tunnels[i].Command != y.Tunnels[i].Command {
				return false
			}
		}
	}
	return true
}

// gatherExtras finds servers and tunnels and attributes them to workspaces:
// a container's listeners to its workspace, the box's own to main, and a
// tunnel to whichever workspace's host port it mentions, else main.
func (s *Service) gatherExtras(ctx context.Context) map[string]proto.Extras {
	s.mu.Lock()
	type ws struct{ id, container string }
	var managed []ws
	for _, w := range s.workspaces {
		if w.Kind == "managed" && w.State == "ready" && !s.unreachable[w.ID] {
			managed = append(managed, ws{w.ID, w.Container})
		}
	}
	s.mu.Unlock()
	out := map[string]proto.Extras{}
	hostPortOwner := map[int]string{}
	for _, w := range managed {
		ports := dockerPorts(ctx, w.container)
		var svcs []proto.Service
		for _, svc := range containerListeners(ctx, w.container) {
			if hp, ok := ports[svc.Port]; ok {
				svc.HostPort = hp
				hostPortOwner[hp] = w.id
			} else if svc.Proc == "" && svc.Port >= 30000 {
				continue // an unnamed high port nobody published: noise
			}
			svcs = append(svcs, svc)
		}
		out[w.id] = proto.Extras{Services: svcs}
	}
	var mainSvcs []proto.Service
	published := allContainerPorts(ctx)
	for _, svc := range hostListeners(ctx) {
		if svc.Proc == "sshd" || hostPortOwner[svc.Port] != "" {
			continue // ssh itself, and a workspace's mapped port is shown with that workspace
		}
		if owner, ok := published[svc.Port]; ok {
			svc.Proc = owner // a port docker publishes for some other container (a project's own services)
			svc.PID = 0
		}
		mainSvcs = append(mainSvcs, svc)
	}
	mainExtras := proto.Extras{Services: mainSvcs}
	for _, t := range tunnelProcesses(ctx) {
		owner := "main"
		for _, p := range t.Ports {
			if id, ok := hostPortOwner[p]; ok {
				owner = id
				break
			}
		}
		if owner == "main" {
			mainExtras.Tunnels = append(mainExtras.Tunnels, t)
		} else {
			e := out[owner]
			e.Tunnels = append(e.Tunnels, t)
			out[owner] = e
		}
	}
	out["main"] = mainExtras
	return out
}

// publishAgent announces an agent and, when it is in a thread, the thread
// too: a thread's state is its agents' rolled up, and a client that groups
// threads by state reads it from the thread. Call with s.mu held.
func (s *Service) publishAgent(a *model.Agent) {
	s.hub.Publish(proto.Event{Type: "agent.changed", At: s.now(), Agent: ptr(s.view(a))})
	if t := s.threads[a.ThreadID]; t != nil {
		s.hub.Publish(proto.Event{Type: "thread.changed", At: s.now(), Thread: ptr(s.threadView(t))})
	}
}

func ptr[T any](v T) *T { return &v }

// save writes an agent and announces it. Call with s.mu held.
func (s *Service) save(ctx context.Context, a *model.Agent) {
	a.UpdatedAt = s.now()
	s.freeName(ctx, a)
	if err := s.store.PutAgent(ctx, *a); err != nil {
		s.log.Printf("store agent %s: %v", a.ID, err)
	}
	s.markDesk(a)
	s.publishAgent(a)
}

// freeName forgets a gone agent that holds a's name in a's workspace: a
// window renamed to, or opened as, the name of one that closed. Its row
// would refuse a's for good. The caller holds s.mu.
func (s *Service) freeName(ctx context.Context, a *model.Agent) {
	for id, b := range s.agents {
		if id == a.ID || b.WorkspaceID != a.WorkspaceID || b.Name != a.Name || b.Lifecycle != model.LifecycleGone {
			continue
		}
		delete(s.agents, id)
		_ = s.store.DeleteAgent(ctx, id)
		s.hub.Publish(proto.Event{Type: "agent.removed", At: s.now(), Agent: ptr(s.view(b))})
	}
}

// resolve finds an agent by id, by name, or by workspace and name joined
// with '/' or ':'. A thread's window has a slash in its name, so THREAD/claude
// is a bare name and WORKSPACE/THREAD/claude a qualified one; both readings
// of a ref are tried. A ref that names no window but a thread with one agent
// is that agent, so a thread's name still reaches the agent once named for
// it. Call with s.mu held.
func (s *Service) resolve(ref string) (*model.Agent, *proto.Error) {
	if ref == "" {
		return nil, &proto.Error{Code: proto.ErrBadRequest, Message: "no agent given"}
	}
	if a, ok := s.agents[ref]; ok {
		return a, nil
	}
	type reading struct{ ws, name string }
	readings := []reading{{"", ref}}
	if i := strings.IndexAny(ref, "/:"); i >= 0 {
		readings = append(readings, reading{ref[:i], ref[i+1:]})
	}
	var found []*model.Agent
	seen := map[string]bool{}
	for _, r := range readings {
		for _, a := range s.agents {
			w := s.workspaces[a.WorkspaceID]
			if a.Name != r.name || w == nil || seen[a.ID] {
				continue
			}
			if r.ws != "" && w.Name != r.ws && w.ID != r.ws {
				continue
			}
			seen[a.ID] = true
			found = append(found, a)
		}
	}
	if len(found) == 0 {
		found = s.agentsOfThread(ref)
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return nil, &proto.Error{Code: proto.ErrNotFound, Message: fmt.Sprintf("no agent %q; `eg ls` shows them", ref)}
	}
	names := make([]string, len(found))
	for i, a := range found {
		names[i] = s.workspaces[a.WorkspaceID].Name + "/" + a.Name
	}
	sort.Strings(names)
	return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%q matches %s; say which", ref, strings.Join(names, ", "))}
}

// agentsOfThread is the agents of the open thread ref names that are not
// shells and not gone: what a thread's name means where an agent is asked
// for. Call with s.mu held.
func (s *Service) agentsOfThread(ref string) []*model.Agent {
	t, perr := s.resolveThread(ref)
	if perr != nil || !t.Open() {
		return nil
	}
	var out []*model.Agent
	for _, a := range s.agents {
		if a.ThreadID == t.ID && a.Lifecycle != model.LifecycleGone && a.Lifecycle != model.LifecycleShell && !isThreadShell(a.Name, t.Name) && s.workspaces[a.WorkspaceID] != nil {
			out = append(out, a)
		}
	}
	return out
}

// workspace finds a workspace by id or name; "" means main. Call with s.mu held.
func (s *Service) workspace(ref string) (*model.Workspace, *proto.Error) {
	if ref == "" || ref == "main" {
		if w, ok := s.workspaces["main"]; ok {
			return w, nil
		}
		return nil, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("tmux session %q is not running", s.cfg.Tmux.MainSession)}
	}
	if w, ok := s.workspaces[ref]; ok {
		return w, nil
	}
	for _, w := range s.workspaces {
		if w.Name == ref {
			return w, nil
		}
	}
	return nil, &proto.Error{Code: proto.ErrNotFound, Message: fmt.Sprintf("no workspace %q", ref)}
}

// Agent returns one agent's view.
func (s *Service) Agent(ref string) (proto.AgentView, *proto.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, perr := s.resolve(ref)
	if perr != nil {
		return proto.AgentView{}, perr
	}
	return s.view(a), nil
}

// History returns recorded events for an agent, newest first.
func (s *Service) History(ctx context.Context, ref string, limit int) ([]store.EventRecord, *proto.Error) {
	s.mu.Lock()
	a, perr := s.resolve(ref)
	s.mu.Unlock()
	if perr != nil {
		return nil, perr
	}
	evs, err := s.store.Events(ctx, a.ID, limit)
	if err != nil {
		return nil, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	return evs, nil
}
