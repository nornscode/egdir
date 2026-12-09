package supervisor

// Threads: one piece of work inside a workspace, with a worktree per
// component on one branch, an agent, and a window group. The plan is in
// docs/threads.md and docs/hosts-and-workspaces.md. The directory is the
// fact: a thread is open while <threads root>/<name> exists, a window
// belongs to the thread whose directory holds its cwd, and the row, the
// state file, and the agents' thread ids follow the directory on every
// reconcile. The threads root is <workspace folder>/threads, except on main,
// where it is [paths] threads.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
)

// managedThreadsRoot is the threads directory inside a workspace container,
// beside the component checkouts under /workspace.
const managedThreadsRoot = "/workspace/threads"

// component is one checkout a thread takes a worktree of.
type component struct {
	name     string
	checkout string // the workspace's checkout the worktree is made from
}

// ThreadNew opens a thread: a worktree on branch p.Name per component, the
// row, the state file, and one window in the first component's worktree:
// with p.Message or p.Profile the agent, <name>/<profile>, given p.Message
// as its first prompt, else the thread's shell, <name>/shell, and no agent. It
// takes as long as the worktrees take. With p.Later it checks the same
// things and records a planned thread instead, which ThreadStart opens.
func (s *Service) ThreadNew(ctx context.Context, p proto.ThreadNewParams) (proto.ThreadView, *proto.Error) {
	return s.openThread(ctx, p, false)
}

// ThreadStart opens a planned thread with the prompt, repositories, and
// profile it recorded.
func (s *Service) ThreadStart(ctx context.Context, p proto.ThreadStartParams) (proto.ThreadView, *proto.Error) {
	s.mu.Lock()
	t, perr := s.resolveThread(p.Thread)
	if perr != nil {
		s.mu.Unlock()
		return proto.ThreadView{}, perr
	}
	if !t.Planned {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is not planned; eg thread resume %s continues it", t.Name, t.Name)}
	}
	np := proto.ThreadNewParams{Workspace: t.WorkspaceID, Name: t.Name, Projects: t.Components, Components: t.Components, Profile: t.Profile, Message: t.Prompt}
	s.mu.Unlock()
	return s.openThread(ctx, np, true)
}

// openThread is ThreadNew; start says a planned thread of this name is the
// one being opened.
func (s *Service) openThread(ctx context.Context, p proto.ThreadNewParams, start bool) (proto.ThreadView, *proto.Error) {
	if p.Later && strings.TrimSpace(p.Message) == "" {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrBadRequest, Message: "a planned thread is a name and a prompt; give it the prompt (-m)"}
	}
	if p.Name == "" || strings.ContainsAny(p.Name, " :./") || strings.HasPrefix(p.Name, "-") {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrBadRequest, Message: "a thread name is a tmux window name and a branch: no spaces, ':', '.', or '/', and not starting with '-'"}
	}
	if p.Profile != "" {
		if _, ok := s.cfg.Profiles[p.Profile]; !ok {
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("no profile %q; profiles: %s", p.Profile, strings.Join(s.cfg.ProfileNames(), ", "))}
		}
	}
	s.mu.Lock()
	w, perr := s.workspace(p.Workspace)
	s.mu.Unlock()
	if perr != nil {
		return proto.ThreadView{}, perr
	}
	comps, perr := s.components(w, p.Projects, p.Components)
	if perr != nil {
		return proto.ThreadView{}, perr
	}
	// A directory someone made by hand is a thread already; see it before judging the name.
	s.reconcileThreads(ctx, w)

	s.mu.Lock()
	var prev *model.Thread
	for _, t := range s.threads {
		if t.WorkspaceID == w.ID && t.Name == p.Name {
			prev = t
		}
	}
	if prev != nil && prev.Planned && !start {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is planned in %s; `eg thread start %s` opens it, `eg thread archive %s` drops it", p.Name, w.Name, p.Name, p.Name)}
	}
	if prev != nil && prev.Open() && !prev.Planned {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is open in %s; `eg thread archive %s` first, or pick another name", p.Name, w.Name, p.Name)}
	}
	var planned *model.Thread // the record to put back if starting fails
	if prev != nil && prev.Planned {
		cp := *prev
		planned = &cp
	}
	for _, a := range s.agents {
		if a.WorkspaceID == w.ID && a.Name == p.Name && a.Lifecycle == model.LifecycleLive {
			s.mu.Unlock()
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("a window named %s is running in %s; pick another name", p.Name, w.Name)}
		}
	}
	s.mu.Unlock()

	// The branch is the thread's. One that exists already belongs to someone
	// else, unless a thread of this name made it: then this is a reopening and
	// the worktree checks it out as it stands.
	exists := map[string]bool{}
	for _, c := range comps {
		out, err := s.gitIn(ctx, w, c.checkout, "branch", "--list", "--", p.Name)
		if err != nil {
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
		}
		// A planned thread was checked the same way when it was planned, so a
		// branch it finds at start is an archived thread's of this name, planned again.
		if out != "" && prev == nil {
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("branch %s already exists in %s and no thread made it; pick another name", p.Name, c.name)}
		}
		exists[c.name] = out != ""
	}
	names := make([]string, len(comps))
	for i, c := range comps {
		names[i] = c.name
	}

	if p.Later {
		// Planned: the record and nothing else. No directory, so no reconcile
		// can take it for a thread that lost its worktrees.
		s.mu.Lock()
		defer s.mu.Unlock()
		t := prev
		if t == nil {
			t = &model.Thread{ID: newID("th"), WorkspaceID: w.ID, Name: p.Name, CreatedAt: s.now()}
			s.threads[t.ID] = t
		}
		t.Branch, t.Dir, t.Components, t.ArchivedAt, t.SettledAt = p.Name, "", names, time.Time{}, time.Time{}
		t.Planned, t.Prompt, t.Profile = true, p.Message, p.Profile
		s.putThread(ctx, t)
		return s.threadView(t), nil
	}

	if w.Kind != "managed" {
		if err := os.MkdirAll(s.threadsRoot(w), 0o755); err != nil {
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
		}
	}
	dir := pathpkg.Join(s.threadsRoot(w), p.Name)
	// The directory and the row appear together, under the lock, so a reconcile
	// in between neither closes the row for want of a directory nor makes a
	// second row for a directory without one.
	s.mu.Lock()
	if err := s.mkdir(ctx, w, dir); err != nil {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	now := s.now()
	t := prev
	if t == nil {
		t = &model.Thread{ID: newID("th"), WorkspaceID: w.ID, Name: p.Name, CreatedAt: now}
		s.threads[t.ID] = t
	}
	t.Branch, t.Dir, t.Components, t.ArchivedAt, t.SettledAt, t.Planned = p.Name, dir, names, time.Time{}, time.Time{}, false
	id := t.ID
	s.opening[id] = true
	s.putThread(ctx, t)
	s.mu.Unlock()
	// However it ends, the thread is no longer opening; the paths below
	// publish it (or its removal) after this.
	defer func() {
		s.mu.Lock()
		delete(s.opening, id)
		s.mu.Unlock()
	}()

	var made []component
	for _, c := range comps {
		wt := pathpkg.Join(dir, c.name)
		// A worktree registered at this path but missing on disk (removed by hand)
		// would block the add; pruning first costs nothing.
		_, _ = s.gitIn(ctx, w, c.checkout, "worktree", "prune")
		args := []string{"worktree", "add", wt}
		if exists[c.name] {
			args = append(args, p.Name)
		} else {
			args = append(args, "-B", p.Name)
		}
		if _, err := s.gitIn(ctx, w, c.checkout, args...); err != nil {
			s.undoThread(ctx, w, id, made, dir, planned)
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("worktree for %s: %v", c.name, err)}
		}
		made = append(made, c)
	}
	// Memory follows the repository: the worktree's agent starts with what the checkout's knows.
	for _, c := range comps {
		if err := s.linkClaudeState(ctx, w, c.checkout, pathpkg.Join(dir, c.name)); err != nil {
			s.log.Printf("thread %s: claude state of %s: %v", p.Name, c.name, err)
		}
	}

	// A brief or a profile asks for an agent; a name alone opens the
	// thread's shell, and its agent comes later with eg launch THREAD.
	first, what := pathpkg.Join(dir, comps[0].name), "agent"
	if p.Message == "" && p.Profile == "" {
		what = "shell"
		_, perr = s.openThreadShell(ctx, w.ID, p.Name, id, first)
	} else {
		var extra []string
		if p.Message != "" {
			extra = []string{p.Message}
		}
		s.mu.Lock()
		name := s.freeAgentName(t, p.Profile)
		s.mu.Unlock()
		_, perr = s.Launch(ctx, proto.LaunchParams{Workspace: w.ID, Name: name, Profile: p.Profile, Model: p.Model, Dir: first,
			Extra: extra, Env: map[string]string{"EGDIR_THREAD": id}})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t = s.threads[id]
	if t == nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: "thread vanished while opening"}
	}
	delete(s.opening, id)
	if perr != nil {
		// The thread is open: its worktrees and row exist. Only the window is missing.
		s.hub.Publish(proto.Event{Type: "thread.changed", At: s.now(), Thread: ptr(s.threadView(t))})
		return s.threadView(t), &proto.Error{Code: perr.Code, Message: fmt.Sprintf("thread %s is open at %s but its %s did not start: %s", p.Name, dir, what, perr.Message)}
	}
	s.hub.Publish(proto.Event{Type: "thread.changed", At: s.now(), Thread: ptr(s.threadView(t))})
	return s.threadView(t), nil
}

// undoThread takes back a thread that failed to open: the worktrees made so
// far, the directory, the row, and the state file. A planned thread that
// failed to start is put back as it was.
func (s *Service) undoThread(ctx context.Context, w *model.Workspace, id string, made []component, dir string, planned *model.Thread) {
	for _, c := range made {
		if _, err := s.gitIn(ctx, w, c.checkout, "worktree", "remove", "--force", pathpkg.Join(dir, c.name)); err != nil {
			s.log.Printf("undo worktree %s: %v", c.name, err)
		}
	}
	s.rmdir(ctx, w, dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.opening, id)
	t := s.threads[id]
	if t == nil {
		return
	}
	if planned != nil {
		*t = *planned
		s.putThread(ctx, t)
		return
	}
	delete(s.threads, id)
	if err := s.store.DeleteThread(ctx, id); err != nil {
		s.log.Printf("delete thread %s: %v", id, err)
	}
	_ = os.Remove(s.threadStatePath(t.Name))
	s.hub.Publish(proto.Event{Type: "thread.removed", At: s.now(), Thread: ptr(s.threadView(t))})
}

// ThreadSettle says a thread's work is done: every window in it closes and
// the services it owns stop, and its worktrees, branch, and cloned
// databases stay, so its diff can still be read, reviewed, and pushed. The
// agents' records stay too, for resume, which unsettles it, as does any
// agent that runs in it again. Settling a settled thread changes nothing.
func (s *Service) ThreadSettle(ctx context.Context, p proto.ThreadSettleParams) (proto.ThreadView, *proto.Error) {
	s.mu.Lock()
	t, perr := s.resolveThread(p.Thread)
	switch {
	case perr != nil:
		s.mu.Unlock()
		return proto.ThreadView{}, perr
	case !t.Open():
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is archived", t.Name)}
	case t.Planned:
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is planned, with nothing to settle; `eg thread archive %s` drops it", t.Name, t.Name)}
	}
	w := s.workspaces[t.WorkspaceID]
	if w == nil {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	ws, id := *w, t.ID
	s.mu.Unlock()
	// Services first, outside s.mu: they take svcMu, which is taken before it.
	s.stopThreadServices(ctx, ws, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	t = s.threads[id]
	if t == nil || !t.Open() {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: "thread archived while settling"}
	}
	if w = s.workspaces[t.WorkspaceID]; w == nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	s.killThreadWindows(ctx, w, t, "settled")
	if t.SettledAt.IsZero() {
		t.SettledAt = s.now()
	}
	s.putThread(ctx, t)
	return s.threadView(t), nil
}

// unsettle wakes a settled thread something runs in again. Call with s.mu held.
func (s *Service) unsettle(ctx context.Context, t *model.Thread) {
	if t == nil || !t.Settled() {
		return
	}
	t.SettledAt = time.Time{}
	s.putThread(ctx, t)
}

// killThreadWindows closes every window in a thread, a pulled one by giving
// its pane back to eg's desk. Call with s.mu held.
func (s *Service) killThreadWindows(ctx context.Context, w *model.Workspace, t *model.Thread, why string) {
	now := s.now()
	server := s.server(w)
	for _, a := range s.agents {
		if a.ThreadID != t.ID || a.WindowID == "" || a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown {
			continue
		}
		var err error
		if a.Desk != "" {
			err = s.vacate(ctx, a.Desk, a.PaneID) // the window is eg's
		} else {
			err = server.KillWindow(ctx, a.WindowID)
		}
		if err != nil {
			s.log.Printf("%s thread %s: kill %s: %v", why, t.Name, a.Name, err)
			continue
		}
		a.Lifecycle, a.WindowID, a.PaneID, a.Desk = model.LifecycleGone, "", "", ""
		s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: w.ID, Window: a.Name, Kind: "window.killed", Source: model.SourceEg, At: now, ReceivedAt: now,
			Message: "thread " + t.Name + " " + why})
		s.save(ctx, a)
	}
}

// ThreadArchive puts a thread away, settled or not: every window in it
// closes, the services it owns stop and the databases it cloned drop, and
// its worktrees go. The branch and the transcript stay; the row says when
// it was archived, and the lists leave it out. A planned thread has
// nothing to put away, and archiving it drops the record.
func (s *Service) ThreadArchive(ctx context.Context, p proto.ThreadArchiveParams) (proto.ThreadView, *proto.Error) {
	s.mu.Lock()
	if t, perr := s.resolveThread(p.Thread); perr == nil && t.Planned {
		defer s.mu.Unlock()
		v := s.threadView(t)
		v.ArchivedAt = s.now()
		delete(s.threads, t.ID)
		if err := s.store.DeleteThread(ctx, t.ID); err != nil {
			s.log.Printf("delete thread %s: %v", t.Name, err)
		}
		s.hub.Publish(proto.Event{Type: "thread.removed", At: s.now(), Thread: &v})
		return v, nil
	}
	s.mu.Unlock()
	// Services first, outside s.mu: they take svcMu, which is taken before it.
	s.mu.Lock()
	if t, perr := s.resolveThread(p.Thread); perr == nil && t.Open() {
		if w := s.workspaces[t.WorkspaceID]; w != nil {
			ws, id := *w, t.ID
			s.mu.Unlock()
			s.archiveThreadServices(ctx, ws, id)
			s.mu.Lock()
		}
	}
	defer s.mu.Unlock()
	t, perr := s.resolveThread(p.Thread)
	if perr != nil {
		return proto.ThreadView{}, perr
	}
	if !t.Open() {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s archived at %s", t.Name, t.ArchivedAt.Format(time.RFC3339))}
	}
	w := s.workspaces[t.WorkspaceID]
	if w == nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	// Everything below happens under the lock so a reconcile cannot read the
	// directory half gone. It is a few git and tmux calls; archiving is rare.
	now := s.now()
	s.killThreadWindows(ctx, w, t, "archived")
	comps, perr := s.components(w, t.Components, t.Components)
	if perr != nil {
		return proto.ThreadView{}, perr
	}
	for _, c := range comps {
		if _, err := s.gitIn(ctx, w, c.checkout, "worktree", "remove", "--force", pathpkg.Join(t.Dir, c.name)); err != nil {
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("worktree of %s: %v", c.name, err)}
		}
	}
	s.rmdir(ctx, w, t.Dir)
	t.ArchivedAt = now
	s.putThread(ctx, t)
	// An archived thread leaves no gone agents behind: the thread record
	// keeps the session id resume needs, and the records would only clutter
	// the list. One still alive (a kill that failed) is detached instead.
	for _, a := range s.agents {
		if a.ThreadID != t.ID {
			continue
		}
		if a.Lifecycle == model.LifecycleGone {
			delete(s.agents, a.ID)
			if err := s.store.DeleteAgent(ctx, a.ID); err != nil {
				s.log.Printf("archive thread %s: forget %s: %v", t.Name, a.Name, err)
			}
			s.removeHookFiles(a, w.Session)
			s.hub.Publish(proto.Event{Type: "agent.removed", At: now, Agent: ptr(s.view(a))})
			continue
		}
		a.ThreadID = ""
		s.save(ctx, a)
	}
	return s.threadView(t), nil
}

// ThreadResume brings a thread's agents back: the workspace's session is
// opened if it is stopped, and every agent the thread had runs again in its
// window, with its profile's resume_session argv and the session it last
// reported, or its plain resume argv when it reported none. A thread whose
// agents left no record resumes the session the thread remembers in a
// window <thread>/<profile>; one that never had an agent gets its shell back.
func (s *Service) ThreadResume(ctx context.Context, p proto.ThreadResumeParams) (proto.ThreadView, *proto.Error) {
	s.mu.Lock()
	t, perr := s.resolveThread(p.Thread)
	if perr != nil {
		s.mu.Unlock()
		return proto.ThreadView{}, perr
	}
	if !t.Open() {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is archived; `eg thread new %s` reopens it", t.Name, t.Name)}
	}
	if t.Planned {
		// Nothing to resume yet: resuming a planned thread is starting it.
		ref := t.ID
		s.mu.Unlock()
		return s.ThreadStart(ctx, proto.ThreadStartParams{ThreadRef: proto.ThreadRef{Thread: ref}})
	}
	w := s.workspaces[t.WorkspaceID]
	if w == nil {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	if len(t.Components) == 0 {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s has no components to run in", t.Name)}
	}
	id, wsID, name, dir, profile := t.ID, w.ID, t.Name, pathpkg.Join(t.Dir, t.Components[0]), t.Profile
	// Each agent of the thread that is not running now, by its own record.
	var launches []proto.LaunchParams
	for _, a := range s.agents {
		if a.WorkspaceID != wsID || a.ThreadID != id || a.Lifecycle == model.LifecycleLive || !s.wasAgent(a) {
			continue
		}
		launches = append(launches, proto.LaunchParams{Workspace: wsID, Name: a.Name, Resume: true, Env: map[string]string{"EGDIR_THREAD": id}})
	}
	sort.Slice(launches, func(i, j int) bool { return launches[i].Name < launches[j].Name })
	shell := false
	if len(launches) == 0 {
		live := false
		for _, a := range s.agents {
			live = live || (a.ThreadID == id && a.Lifecycle == model.LifecycleLive && s.wasAgent(a))
		}
		switch {
		case live:
			s.mu.Unlock()
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s has its agents running; eg ls %s shows them", name, name)}
		case t.Session != "" || t.Profile != "":
			launches = append(launches, proto.LaunchParams{Workspace: wsID, Name: s.freeAgentName(t, profile), Profile: profile, Dir: dir, Resume: true, Session: t.Session, Env: map[string]string{"EGDIR_THREAD": id}})
		default:
			// It never had an agent: its shell comes back, unless it is open.
			shell = true
			for _, a := range s.agents {
				shell = shell && !(a.WorkspaceID == wsID && isThreadShell(a.Name, name) && a.Lifecycle != model.LifecycleGone && a.Lifecycle != model.LifecycleExited)
			}
		}
	}
	stopped := w.Kind == "host" && !w.Running
	s.mu.Unlock()
	if stopped {
		if _, perr := s.StartWorkspace(ctx, proto.WorkspaceRef{Workspace: wsID}); perr != nil {
			return proto.ThreadView{}, perr
		}
	}
	if shell {
		_, perr = s.openThreadShell(ctx, wsID, name, id, dir)
	}
	for _, lp := range launches {
		if _, err := s.Launch(ctx, lp); err != nil && perr == nil {
			perr = err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t = s.threads[id]
	if t == nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: "thread vanished while resuming"}
	}
	if perr != nil {
		return s.threadView(t), perr
	}
	s.hub.Publish(proto.Event{Type: "thread.changed", At: s.now(), Thread: ptr(s.threadView(t))})
	return s.threadView(t), nil
}

// wasAgent says whether a window ran an agent rather than a shell: it
// reported through a hook, or it ran a profile with a command of its own.
// Call with s.mu held.
func (s *Service) wasAgent(a *model.Agent) bool {
	if a.ExternalSession != "" || a.Observation.Source == model.SourceHook {
		return true
	}
	p, ok := s.cfg.Profiles[a.Profile]
	return ok && len(p.Command) > 0
}

// shellProfile is the profile that runs a plain shell: "shell", else any
// profile with no command of its own.
func (s *Service) shellProfile() (string, *proto.Error) {
	if p, ok := s.cfg.Profiles["shell"]; ok && len(p.Command) == 0 {
		return "shell", nil
	}
	for _, n := range s.cfg.ProfileNames() {
		if len(s.cfg.Profiles[n].Command) == 0 {
			return n, nil
		}
	}
	return "", &proto.Error{Code: proto.ErrBadRequest, Message: "no shell profile: add [profiles.shell] with command = [] to eg.toml"}
}

// openThreadShell opens a thread's shell, <thread>/shell, in dir, with the
// env of the services the thread owns (threadShellEnv).
func (s *Service) openThreadShell(ctx context.Context, wsID, thread, threadID, dir string) (proto.AgentView, *proto.Error) {
	profile, perr := s.shellProfile()
	if perr != nil {
		return proto.AgentView{}, perr
	}
	env := map[string]string{}
	s.mu.Lock()
	w, t := s.workspaces[wsID], s.threads[threadID]
	var ws model.Workspace
	var th model.Thread
	if w != nil && t != nil {
		ws, th = *w, *t
	}
	s.mu.Unlock()
	if th.ID != "" {
		env = s.threadShellEnv(ws, th)
	}
	env["EGDIR_THREAD"] = threadID
	return s.Launch(ctx, proto.LaunchParams{Workspace: wsID, Name: threadShellName(thread), Profile: profile, Dir: dir, Env: env})
}

// launchInThread starts an agent in an open thread (agent.launch with a
// thread): in its first worktree unless p.Dir says otherwise, named
// <thread>/<profile> while that window is free, else <thread>/<profile>-2,
// -3, and so on.
func (s *Service) launchInThread(ctx context.Context, p proto.LaunchParams) (proto.AgentView, *proto.Error) {
	s.mu.Lock()
	t, perr := s.resolveThread(p.Thread)
	if perr != nil {
		s.mu.Unlock()
		return proto.AgentView{}, perr
	}
	switch {
	case !t.Open():
		s.mu.Unlock()
		return proto.AgentView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is archived; `eg thread new %s` reopens it", t.Name, t.Name)}
	case t.Planned:
		s.mu.Unlock()
		return proto.AgentView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is planned; `eg thread start %s` opens it with its agent", t.Name, t.Name)}
	case len(t.Components) == 0:
		s.mu.Unlock()
		return proto.AgentView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s has no components to run in", t.Name)}
	}
	p.Workspace = t.WorkspaceID
	if p.Dir == "" {
		p.Dir = pathpkg.Join(t.Dir, t.Components[0])
	}
	if p.Env == nil {
		p.Env = map[string]string{}
	}
	p.Env["EGDIR_THREAD"] = t.ID
	if p.Name == "" {
		p.Name = s.freeAgentName(t, p.Profile)
	}
	p.Thread = ""
	s.mu.Unlock()
	return s.Launch(ctx, p)
}

// Threads lists every thread with its rolled-up state.
func (s *Service) Threads(ctx context.Context) ([]proto.ThreadView, *proto.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadViews(), nil
}

// threadViews derives every thread's view, open ones first, by workspace and
// name. Call with s.mu held.
func (s *Service) threadViews() []proto.ThreadView {
	var out []proto.ThreadView
	for _, t := range s.threads {
		out = append(out, s.threadView(t))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Open() != b.Open() {
			return a.Open()
		}
		if a.Workspace != b.Workspace {
			return a.Workspace < b.Workspace
		}
		return a.Name < b.Name
	})
	return out
}

// threadView is a thread plus what its agents add up to: the most urgent
// state and attention, how many windows it has, and what the waiting one
// waits on. A settled or archived thread is done. Call with s.mu held.
func (s *Service) threadView(t *model.Thread) proto.ThreadView {
	v := proto.ThreadView{Thread: *t, Opening: s.opening[t.ID]}
	if w := s.workspaces[t.WorkspaceID]; w != nil {
		v.Workspace = w.Name
	}
	now, stale := s.now(), s.cfg.Supervisor.StaleAfter.Duration
	var agents []model.Agent
	var waiting *model.Agent
	for _, a := range s.agents {
		if a.ThreadID != t.ID || a.Lifecycle == model.LifecycleGone {
			continue
		}
		agents = append(agents, *a)
		if a.Observation.Activity == model.ActivityWorking {
			v.Children.Running += a.Children.Running
			v.Children.Failed += a.Children.Failed
			v.Children.Shells += a.Children.Shells
		}
		if st := model.Describe(*a, now, stale); st.Activity == model.ActivityWaiting && (waiting == nil || a.Observation.At.After(waiting.Observation.At)) {
			waiting = a
		}
	}
	v.Agents = len(agents)
	v.Activity, v.Attention = model.Rollup(agents, now, stale)
	if !t.Open() || t.Settled() {
		v.Activity, v.Attention = model.ActivityDone, model.AttentionNone
		return v
	}
	// An owned service whose ready stopped answering fails the thread, below
	// only an agent that waits on a person.
	if w := s.workspaces[t.WorkspaceID]; w != nil {
		for _, svc := range w.Services {
			if svc.ThreadID == t.ID && svc.Failed {
				v.FailedServices = append(v.FailedServices, svc.Component)
			}
		}
	}
	if len(v.FailedServices) > 0 {
		if v.Activity != model.ActivityWaiting {
			v.Activity = model.ActivityFailed
		}
		if v.Attention != model.AttentionWaiting {
			v.Attention = model.AttentionFailed
		}
	}
	if waiting != nil {
		v.Waiting = waiting.Observation.Message
		v.Ask = askOf(*waiting, model.ActivityWaiting)
	}
	v.Review = s.inReview(t, v)
	return v
}

// paneTools are tools whose PermissionRequest is not a yes or no: Claude
// shows its own choices, so they are answered in the pane, never with
// allow and deny keys.
var paneTools = map[string]bool{"AskUserQuestion": true, "ExitPlanMode": true}

// askOf describes what a waiting agent waits on, from its last hook report:
// a permission when the report named a tool, a question when the tool asks
// one of its own or a Notification carried a message, otherwise something
// only the pane shows. An agent that is not waiting has no ask.
func askOf(a model.Agent, activity model.Activity) *proto.Ask {
	if activity != model.ActivityWaiting {
		return nil
	}
	o := a.Observation
	ask := &proto.Ask{Kind: "other", Tool: o.Tool, Input: o.ToolInput, Message: o.Message}
	switch {
	case paneTools[o.Tool]:
		ask.Kind = "question"
		if o.ToolInput != "" {
			ask.Message = o.ToolInput
		}
	case o.Tool != "":
		ask.Kind = "permission"
	case o.Event == "Notification" && o.Message != "":
		ask.Kind = "question"
	}
	return ask
}

// resolveThread finds a thread by id, "workspace/name", or bare name. A name
// that matches several resolves to the open one when only one is open. Call
// with s.mu held.
func (s *Service) resolveThread(ref string) (*model.Thread, *proto.Error) {
	if ref == "" {
		return nil, &proto.Error{Code: proto.ErrBadRequest, Message: "no thread given"}
	}
	if t, ok := s.threads[ref]; ok {
		return t, nil
	}
	wsName, name := "", ref
	if i := strings.IndexAny(ref, "/:"); i >= 0 {
		wsName, name = ref[:i], ref[i+1:]
	}
	var found, open []*model.Thread
	for _, t := range s.threads {
		w := s.workspaces[t.WorkspaceID]
		if t.Name != name || (wsName != "" && (w == nil || (w.Name != wsName && w.ID != wsName))) {
			continue
		}
		found = append(found, t)
		if t.Open() {
			open = append(open, t)
		}
	}
	if len(found) > 1 && len(open) == 1 {
		found = open
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return nil, &proto.Error{Code: proto.ErrNotFound, Message: fmt.Sprintf("no thread %q; `eg thread ls` shows them", ref)}
	}
	names := make([]string, len(found))
	for i, t := range found {
		names[i] = t.WorkspaceID + "/" + t.Name
		if w := s.workspaces[t.WorkspaceID]; w != nil {
			names[i] = w.Name + "/" + t.Name
		}
	}
	return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%q matches %s; say which", ref, strings.Join(names, ", "))}
}

// threadOfDir is the open thread of the workspace whose directory holds dir,
// or nil. Call with s.mu held.
func (s *Service) threadOfDir(workspaceID, dir string) *model.Thread {
	if dir == "" {
		return nil
	}
	for _, t := range s.threads {
		if t.WorkspaceID == workspaceID && t.Open() && t.Dir != "" && (dir == t.Dir || strings.HasPrefix(dir, t.Dir+"/")) {
			return t
		}
	}
	return nil
}

// assignThreads sets each agent's thread from its directory: the open thread
// whose directory holds it, else none. Call with s.mu held, after the
// workspace's panes were matched.
func (s *Service) assignThreads(ctx context.Context, w *model.Workspace) {
	for _, a := range s.agents {
		if a.WorkspaceID != w.ID {
			continue
		}
		want := ""
		if t := s.threadOfDir(w.ID, a.Dir); t != nil {
			want = t.ID
		}
		if a.ThreadID != want {
			a.ThreadID = want
			s.save(ctx, a)
		}
	}
}

// components resolves the checkouts a thread takes worktrees of. On a host
// they are the repositories in the workspace folder, all of them unless some
// are named; on main, whose folder is all of [paths] projects, they must be
// named. In a managed workspace they are the recipe's components from the
// workspace record, all of them unless some are named.
func (s *Service) components(w *model.Workspace, projects, named []string) ([]component, *proto.Error) {
	var out []component
	switch w.Kind {
	case "host":
		names := projects
		if len(names) == 0 {
			names = named
		}
		if len(names) == 0 {
			if w.ID == "main" {
				return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("a thread on %s needs a repository: -r NAME, a checkout under %s", w.Name, w.Location)}
			}
			all, err := repositoriesIn(w.Location)
			if err != nil {
				return nil, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("cannot read the folder of %s: %v", w.Name, err)}
			}
			if len(all) == 0 {
				return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%s has no repositories in %s; clone or link a checkout into the folder first", w.Name, w.Location)}
			}
			names = all
		}
		for _, name := range names {
			if name == "" || strings.ContainsAny(name, "/ ") || strings.HasPrefix(name, ".") {
				return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%q is not a repository name", name)}
			}
			dir := filepath.Join(w.Location, name)
			if !isRepository(dir) {
				return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%s is not a git checkout", dir)}
			}
			out = append(out, component{name: name, checkout: dir})
		}
	case "managed":
		rec, ok := managedRecordFor(s.cfg.Paths.Workspaces, w.ID)
		if !ok || rec.Manifest == nil || len(rec.Manifest.Components) == 0 {
			return nil, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("workspace %s has no component manifest in its record; recreate it with the current runtime", w.Name)}
		}
		all := make([]string, 0, len(rec.Manifest.Components))
		for n := range rec.Manifest.Components {
			all = append(all, n)
		}
		sort.Strings(all)
		names := named
		if len(names) == 0 {
			names = all
		}
		for _, name := range names {
			c, ok := rec.Manifest.Components[name]
			if !ok {
				return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("no component %q in %s; components: %s", name, w.Name, strings.Join(all, ", "))}
			}
			path := c.Path
			if path == "" {
				path = name
			}
			out = append(out, component{name: name, checkout: pathpkg.Join("/workspace", path)})
		}
	default:
		return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("workspace %s has no kind threads can live in (%q)", w.Name, w.Kind)}
	}
	return out, nil
}

// repositoriesIn lists the direct children of a workspace folder that are
// git repositories: a directory, or a symlink to one, holding .git. The
// threads directory and dotfiles are not repositories.
func repositoriesIn(folder string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || e.Name() == "threads" {
			continue
		}
		if isRepository(filepath.Join(folder, e.Name())) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// isRepository says whether dir (or what it links to) is a git checkout.
func isRepository(dir string) bool {
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// threadsRoot is where a workspace's thread directories live: the threads
// directory beside the repositories in the workspace folder, or beside the
// component checkouts in a managed container; on main, [paths] threads.
// Host paths are resolved to their real form so they compare with what tmux
// reports as a pane's cwd. Nothing is created: the first thread makes the
// root, and until then there is nothing to read.
func (s *Service) threadsRoot(w *model.Workspace) string {
	switch {
	case w.Kind == "managed":
		return managedThreadsRoot
	case w.ID == "main":
		return realPath(s.cfg.Paths.Threads)
	}
	return filepath.Join(realPath(w.Location), "threads")
}

// gitIn runs a git command in a checkout of the workspace: on this machine,
// or inside the managed workspace's container, whose default user owns
// /workspace. The output is trimmed; the error carries git's own message.
func (s *Service) gitIn(ctx context.Context, w *model.Workspace, dir string, args ...string) (string, error) {
	var argv []string
	if w.Kind == "managed" {
		argv = append(argv, "docker", "exec", w.Container)
	}
	argv = append(argv, "git", "-C", dir)
	argv = append(argv, args...)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := runner.Run(ctx, argv)
	return strings.TrimSpace(out), err
}

// mkdir makes a thread's directory, here or in the container.
func (s *Service) mkdir(ctx context.Context, w *model.Workspace, dir string) error {
	if w.Kind == "managed" {
		_, err := runner.Run(ctx, []string{"docker", "exec", w.Container, "mkdir", "-p", dir})
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

// rmdir removes a thread's directory once its worktrees are gone. Anything
// else left in it is someone's, so only an empty directory goes.
func (s *Service) rmdir(ctx context.Context, w *model.Workspace, dir string) {
	var err error
	if w.Kind == "managed" {
		_, err = runner.Run(ctx, []string{"docker", "exec", w.Container, "rmdir", dir})
	} else {
		err = os.Remove(dir)
	}
	if err != nil && !os.IsNotExist(err) {
		s.log.Printf("thread directory %s left in place: %v", dir, err)
	}
}

// listThreadDirs reads the threads root of a workspace: each directory's
// name and its subdirectories, the components. ok is false when the root
// could not be read at all (a container that is not answering), as opposed
// to being absent or empty, which means no threads.
func (s *Service) listThreadDirs(ctx context.Context, w *model.Workspace) (dirs map[string][]string, ok bool) {
	dirs = map[string][]string{}
	if w.Kind == "managed" {
		out, err := runner.Run(ctx, []string{"docker", "exec", w.Container, "sh", "-c",
			"test -d " + managedThreadsRoot + " || exit 0; find " + managedThreadsRoot + " -mindepth 1 -maxdepth 2 -type d"})
		if err != nil {
			return nil, false
		}
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			name, comp, nested := strings.Cut(strings.TrimPrefix(line, managedThreadsRoot+"/"), "/")
			if !nested {
				if _, seen := dirs[name]; !seen {
					dirs[name] = nil
				}
				continue
			}
			dirs[name] = append(dirs[name], comp)
		}
		for name := range dirs {
			sort.Strings(dirs[name])
		}
		return dirs, true
	}
	root := s.threadsRoot(w)
	entries, err := os.ReadDir(root)
	if err != nil {
		return dirs, os.IsNotExist(err)
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		var comps []string
		if subs, err := os.ReadDir(filepath.Join(root, e.Name())); err == nil {
			for _, sub := range subs {
				if sub.IsDir() && !strings.HasPrefix(sub.Name(), ".") {
					comps = append(comps, sub.Name())
				}
			}
		}
		dirs[e.Name()] = comps
	}
	return dirs, true
}

// reconcileThreads brings the rows in line with the threads root: a
// directory with no row becomes an open thread on branch <name> with its
// subdirectories as components; an archived row whose directory is back is
// open again; an open row with no directory is archived, and its services
// stop and its clones drop as `eg thread archive` would. Call without s.mu
// or svcMu held.
func (s *Service) reconcileThreads(ctx context.Context, w *model.Workspace) {
	dirs, ok := s.listThreadDirs(ctx, w)
	if !ok {
		return
	}
	root := s.threadsRoot(w)
	var closed []string
	s.mu.Lock()
	defer func() {
		ws := *w
		s.mu.Unlock()
		// Outside s.mu: svcMu is taken before it.
		for _, id := range closed {
			if s.ownsServices(ctx, ws, id) {
				s.archiveThreadServices(ctx, ws, id)
			}
		}
	}()
	byName := map[string]*model.Thread{}
	for _, t := range s.threads {
		if t.WorkspaceID == w.ID {
			byName[t.Name] = t
		}
	}
	now := s.now()
	names := make([]string, 0, len(dirs))
	for name := range dirs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		comps := dirs[name]
		t := byName[name]
		switch {
		case t != nil && t.Planned:
			// Its directory was made by hand: it is started.
			t.Planned, t.Dir, t.Components = false, pathpkg.Join(root, name), comps
			s.log.Printf("planned thread %s found started at %s", name, t.Dir)
			s.putThread(ctx, t)
		case t == nil:
			t = &model.Thread{ID: newID("th"), WorkspaceID: w.ID, Name: name, Branch: name, Dir: pathpkg.Join(root, name), Components: comps, CreatedAt: now}
			s.threads[t.ID] = t
			s.log.Printf("thread %s found at %s", name, t.Dir)
			s.putThread(ctx, t)
		case !t.Open():
			t.ArchivedAt, t.SettledAt, t.Dir, t.Components = time.Time{}, time.Time{}, pathpkg.Join(root, name), comps
			s.log.Printf("thread %s is back at %s", name, t.Dir)
			s.putThread(ctx, t)
		case !sameStrings(t.Components, comps):
			t.Components = comps
			s.putThread(ctx, t)
		}
	}
	for _, t := range byName {
		if _, present := dirs[t.Name]; t.Open() && !t.Planned && !present {
			t.ArchivedAt = now
			s.log.Printf("thread %s archived: %s is gone", t.Name, t.Dir)
			s.putThread(ctx, t)
			closed = append(closed, t.ID)
		}
	}
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// putThread writes a thread's row and state file and announces the change.
// The state file, $STATE/threads/<name>.json, exists while the thread is
// open so `egdir status` can read it without eg. Call with s.mu held.
func (s *Service) putThread(ctx context.Context, t *model.Thread) {
	if err := s.store.PutThread(ctx, *t); err != nil {
		s.log.Printf("store thread %s: %v", t.Name, err)
	}
	path := s.threadStatePath(t.Name)
	if t.Open() && !t.Planned {
		if err := writeThreadFile(path, *t); err != nil {
			s.log.Printf("thread file %s: %v", path, err)
		}
	} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		s.log.Printf("thread file %s: %v", path, err)
	}
	s.hub.Publish(proto.Event{Type: "thread.changed", At: s.now(), Thread: ptr(s.threadView(t))})
}

// threadStatePath is the thread's state file, beside the hook's events directory.
func (s *Service) threadStatePath(name string) string {
	return filepath.Join(filepath.Dir(s.cfg.Paths.Events), "threads", name+".json")
}

// threadFile is model.Thread as the state file holds it: RFC3339 times to
// the second, and no archived_at, since an archived thread has no file.
type threadFile struct {
	model.Thread
	CreatedAt  string `json:"created_at"`
	SettledAt  string `json:"settled_at,omitempty"`
	ArchivedAt string `json:"archived_at,omitempty"`
}

func writeThreadFile(path string, t model.Thread) error {
	f := threadFile{Thread: t, CreatedAt: t.CreatedAt.UTC().Format(time.RFC3339)}
	if !t.SettledAt.IsZero() {
		f.SettledAt = t.SettledAt.UTC().Format(time.RFC3339)
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// launchOutsideThread refuses an agent asked for outside any thread in a
// workspace other than main: agents come from threads (docs/desk.md,
// "Making things, in order"). A shell, a resume, and a window opened in a
// thread's directory are not new agents outside one.
func (s *Service) launchOutsideThread(p proto.LaunchParams) *proto.Error {
	if p.Resume {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w, perr := s.workspace(p.Workspace)
	if perr != nil || w.ID == "main" {
		return nil // Launch says what is wrong with the workspace
	}
	if p.Dir != "" && s.threadOfDir(w.ID, p.Dir) != nil {
		return nil
	}
	name := p.Profile
	for _, a := range s.agents {
		if name == "" && a.WorkspaceID == w.ID && a.Name == p.Name {
			if a.Profile != "" {
				name = a.Profile
			} else if a.Command == "" || model.Shells[a.Command] {
				return nil // a shell window reopens as a shell
			}
		}
	}
	if name == "" {
		name = s.cfg.Defaults.Profile
	}
	if prof, ok := s.cfg.Profiles[name]; !ok || len(prof.Command) == 0 {
		return nil // a shell, or no such profile, which Launch reports
	}
	return &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("an agent in %s starts in a thread: `eg thread new NAME -m TEXT` opens one with it, `eg launch THREAD` adds one to a thread", w.Name)}
}
