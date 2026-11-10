package supervisor

// Host workspaces: a folder holding repositories side by side with a
// threads/ directory beside them, and a tmux session of the folder's name.
// The plan is in docs/hosts-and-workspaces.md. The record is remembered
// until it is removed; the session is what makes the workspace running.
// Nothing here deletes the folder.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// hostWorkspaceID is the id of the host workspace behind a tmux session:
// "main" for the configured session, which is what egdir, the hooks, and
// Fulla address; otherwise the name under a prefix, so the id reads as the
// session and cannot collide with a managed workspace's.
func hostWorkspaceID(mainSession, name string) string {
	if name == mainSession {
		return "main"
	}
	return "host:" + name
}

// NewWorkspace makes a host workspace: the folder (p.Dir, default
// <[paths] work>/<name>), each repository cloned or linked into it, and a
// detached tmux session named p.Name at the folder with one shell window.
// No agent starts; a thread does that. A folder or repository that is
// already there is adopted as it stands. With p.Adopt every repository is
// a checkout on this host, a bare name one under [paths] projects, and a
// missing one is refused before the folder is made.
func (s *Service) NewWorkspace(ctx context.Context, p proto.WorkspaceNewParams) (model.Workspace, *proto.Error) {
	if p.Name == "" || strings.ContainsAny(p.Name, " :./") || strings.HasPrefix(p.Name, "-") {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: "a workspace name is a tmux session name and a folder name: no spaces, ':', '.', or '/', and not starting with '-'"}
	}
	if p.Name == s.cfg.Tmux.MainSession {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%s is the main workspace at %s; it is not made with workspace.new", p.Name, s.cfg.Paths.Projects)}
	}
	if strings.HasPrefix(p.Name, "eg-") {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: "names starting with eg- are eg's own sessions"}
	}
	dir := expandHome(p.Dir)
	if dir == "" {
		dir = filepath.Join(s.cfg.Paths.Work, p.Name)
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for i, r := range p.Repos {
		p.Repos[i] = expandHome(r)
		if !p.Adopt {
			continue
		}
		if isBareName(r) {
			p.Repos[i] = filepath.Join(s.cfg.Paths.Projects, r)
		} else if abs, err := filepath.Abs(p.Repos[i]); err == nil {
			p.Repos[i] = abs
		}
		if !isRepository(p.Repos[i]) {
			return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("no checkout at %s", p.Repos[i])}
		}
	}
	s.mu.Lock()
	for _, w := range s.workspaces {
		if w.Name == p.Name {
			s.mu.Unlock()
			return model.Workspace{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("workspace %s exists at %s; `eg workspace start %s` opens it", w.Name, w.Location, w.Name)}
		}
	}
	s.mu.Unlock()
	if s.local.HasSession(ctx, p.Name) {
		return model.Workspace{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("a tmux session named %s exists; it is a workspace already", p.Name)}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	for _, repo := range p.Repos {
		if err := addRepository(ctx, dir, repo); err != nil {
			return model.Workspace{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
		}
	}
	// The recipe skeleton: each repository as a component with no run. A
	// folder that already has an egdir.json keeps it as it is.
	if err := writeSkeleton(ctx, p.Name, dir); err != nil {
		s.log.Printf("workspace %s: %s not written: %v", p.Name, RecipeFile, err)
	}
	if _, err := runner.Run(ctx, s.local.Argv("new-session", "-d", "-s", p.Name, "-n", "shell", "-c", dir)); err != nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	w := &model.Workspace{ID: hostWorkspaceID(s.cfg.Tmux.MainSession, p.Name), Name: p.Name, Kind: "host", Session: p.Name, Location: dir, Running: true}
	s.readRecipeInto(w)
	s.mu.Lock()
	s.putWorkspace(ctx, w)
	s.mu.Unlock()
	// The folder may hold threads/ from an earlier life of the same name.
	s.reconcileThreads(ctx, w)
	s.reconcileWorkspace(ctx, w, s.local)
	return s.workspaceCopy(w.ID), nil
}

// addRepository puts one repository into a workspace folder. A path to an
// existing checkout (a directory holding .git) is linked in under its own
// name and never moved; anything else, a URL or the path of a bare
// repository, is cloned under the repository's name. A child already there
// under that name is kept as it is.
func addRepository(ctx context.Context, folder, repo string) error {
	name, src := repoName(repo), ""
	if isRepository(repo) {
		abs, err := filepath.Abs(repo)
		if err != nil {
			return err
		}
		src, name = abs, filepath.Base(abs)
	}
	if name == "" || name == "." || name == "/" {
		return fmt.Errorf("cannot name a repository from %q", repo)
	}
	child := filepath.Join(folder, name)
	if _, err := os.Lstat(child); err == nil {
		return nil
	}
	if src != "" {
		return os.Symlink(src, child)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	_, err := runner.Run(ctx, []string{"git", "clone", "--", repo, child})
	return err
}

// isBareName is a repository named without a path or a URL: no separator
// or scheme, and not starting with ., /, or ~. Adopt resolves one under
// [paths] projects on this host.
func isBareName(s string) bool {
	return s != "" && !strings.ContainsAny(s, `/\:`) && !strings.HasPrefix(s, ".") && !strings.HasPrefix(s, "~")
}

// repoName is the name git clone gives a URL's checkout: the last path
// element without .git.
func repoName(url string) string {
	u := strings.TrimRight(url, "/")
	u = strings.TrimSuffix(u, ".git")
	u = strings.TrimRight(u, "/")
	if i := strings.LastIndexAny(u, "/:"); i >= 0 {
		u = u[i+1:]
	}
	return u
}

// hostWorkspace resolves a reference to a host workspace and returns a copy
// of it. Call with s.mu held.
func (s *Service) hostWorkspace(ref string) (model.Workspace, *proto.Error) {
	w, perr := s.workspace(ref)
	if perr != nil {
		return model.Workspace{}, perr
	}
	if w.Kind != "host" {
		return model.Workspace{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s is a managed workspace; `egdir workspace` starts and stops it", w.Name)}
	}
	return *w, nil
}

// workspaceCopy is the current record of a workspace by id, or the zero value.
func (s *Service) workspaceCopy(id string) model.Workspace {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.workspaces[id]; w != nil {
		return *w
	}
	return model.Workspace{}
}

// StartWorkspace opens a stopped workspace's session again at its folder.
// A running one is returned as it is.
func (s *Service) StartWorkspace(ctx context.Context, p proto.WorkspaceRef) (model.Workspace, *proto.Error) {
	s.mu.Lock()
	w, perr := s.hostWorkspace(p.Workspace)
	s.mu.Unlock()
	if perr != nil {
		return model.Workspace{}, perr
	}
	if w.Running {
		return w, nil
	}
	if st, err := os.Stat(w.Location); err != nil || !st.IsDir() {
		return model.Workspace{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("the folder of %s, %s, is gone", w.Name, w.Location)}
	}
	if !s.local.HasSession(ctx, w.Session) {
		if _, err := runner.Run(ctx, s.local.Argv("new-session", "-d", "-s", w.Session, "-n", "shell", "-c", w.Location)); err != nil {
			return model.Workspace{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
		}
	}
	w.Running = true
	s.readRecipeInto(&w)
	s.mu.Lock()
	s.putWorkspace(ctx, &w)
	s.mu.Unlock()
	s.reconcileThreads(ctx, &w)
	s.reconcileWorkspace(ctx, &w, s.local)
	return s.workspaceCopy(w.ID), nil
}

// StopWorkspace kills a workspace's session and keeps its record and folder.
// Its windows are gone with the session; a thread's agent comes back with
// thread.resume. A stopped one is returned as it is.
func (s *Service) StopWorkspace(ctx context.Context, p proto.WorkspaceRef) (model.Workspace, *proto.Error) {
	s.mu.Lock()
	w, perr := s.hostWorkspace(p.Workspace)
	s.mu.Unlock()
	if perr != nil {
		return model.Workspace{}, perr
	}
	w, _, perr = s.stopWorkspace(ctx, w, false)
	return w, perr
}

// stopWorkspace kills the session, and with it every service window, and
// stops the workspace's Postgres container; remove removes the container
// too, keeping its volume, whose name it returns.
func (s *Service) stopWorkspace(ctx context.Context, w model.Workspace, remove bool) (model.Workspace, string, *proto.Error) {
	svcMu.Lock()
	volume := s.stopServices(ctx, w, remove)
	svcMu.Unlock()
	if !w.Running {
		if len(w.Services) > 0 {
			w.Services = nil
			s.mu.Lock()
			s.putWorkspace(ctx, &w)
			s.mu.Unlock()
		}
		return s.workspaceCopy(w.ID), volume, nil
	}
	w.Services = nil
	if err := s.local.KillSession(ctx, w.Session); err != nil && s.local.HasSession(ctx, w.Session) {
		return model.Workspace{}, volume, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	w.Running = false
	s.mu.Lock()
	s.putWorkspace(ctx, &w)
	s.mu.Unlock()
	s.reconcileWorkspace(ctx, &w, s.local)
	return s.workspaceCopy(w.ID), volume, nil
}

// RemoveWorkspace stops a workspace and forgets it: the record, its agents'
// records, and its thread rows go; the folder and everything in it stay. A
// session of that name made again is discovered as a new workspace. The
// Postgres container goes too; its volume stays, and the answer names it.
func (s *Service) RemoveWorkspace(ctx context.Context, p proto.WorkspaceRef) (proto.WorkspaceRemoved, *proto.Error) {
	s.mu.Lock()
	w, perr := s.hostWorkspace(p.Workspace)
	s.mu.Unlock()
	if perr != nil {
		return proto.WorkspaceRemoved{}, perr
	}
	w, volume, perr := s.stopWorkspace(ctx, w, true)
	if perr != nil {
		return proto.WorkspaceRemoved{}, perr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.workspaces[w.ID]; cur != nil {
		s.forgetLocked(ctx, cur)
	}
	w.Running = false
	return proto.WorkspaceRemoved{Workspace: w, Volume: volume}, nil
}

// forgetLocked drops a workspace and what hangs off it: its agents' records
// (their windows went with the session or the container), its thread rows
// and state files (the directories, if any, stay in the folder and are
// found again should a workspace of that name come back), and the record
// itself. Call with s.mu held.
func (s *Service) forgetLocked(ctx context.Context, w *model.Workspace) {
	for aid, a := range s.agents {
		if a.WorkspaceID == w.ID {
			delete(s.agents, aid)
			s.hub.Publish(proto.Event{Type: "agent.removed", At: s.now(), Agent: &proto.AgentView{Agent: *a, Workspace: w.Name}})
		}
	}
	for tid, t := range s.threads {
		if t.WorkspaceID != w.ID {
			continue
		}
		delete(s.threads, tid)
		if err := s.store.DeleteThread(ctx, tid); err != nil {
			s.log.Printf("delete thread %s: %v", t.Name, err)
		}
		if t.Open() {
			_ = os.Remove(s.threadStatePath(t.Name))
		}
		s.hub.Publish(proto.Event{Type: "thread.removed", At: s.now(), Thread: &proto.ThreadView{Thread: *t, Workspace: w.Name}})
	}
	delete(s.workspaces, w.ID)
	if err := s.store.DeleteWorkspace(ctx, w.ID); err != nil {
		s.log.Printf("delete workspace %s: %v", w.ID, err)
	}
	s.hub.Publish(proto.Event{Type: "workspace.removed", At: s.now(), Workspace: w})
}

// reconcileLocal reads every session of the host's own tmux. Each one is a
// workspace of kind "host" whose folder is the session's start directory,
// eg's own sessions (eg-*) excepted; the configured session keeps the id
// "main" with [paths] projects as its folder. A remembered workspace whose
// session is gone is listed as not running, and one whose folder is gone
// as well is forgotten.
func (s *Service) reconcileLocal(ctx context.Context) {
	s.sweepDesks(ctx)
	sessions, err := s.local.Sessions(ctx)
	if err != nil {
		return
	}
	paths := map[string]string{}
	for _, name := range sessions {
		if strings.HasPrefix(name, "eg-") {
			continue
		}
		path, _ := s.local.Display(ctx, "="+name+":", "#{session_path}")
		paths[name] = path
	}
	main := s.cfg.Tmux.MainSession
	s.mu.Lock()
	var work []*model.Workspace
	known := map[string]bool{}
	for _, w := range s.workspaces {
		if w.Kind != "host" {
			continue
		}
		c := *w
		path, running := paths[c.Session]
		c.Running = running
		if c.Location == "" {
			c.Location = path
		}
		known[c.ID] = true
		work = append(work, &c)
	}
	for name, path := range paths {
		if id := hostWorkspaceID(main, name); !known[id] {
			work = append(work, &model.Workspace{ID: id, Name: name, Kind: "host", Session: name, Location: path, Running: true})
		}
	}
	s.mu.Unlock()
	sort.Slice(work, func(i, j int) bool {
		if (work[i].ID == "main") != (work[j].ID == "main") {
			return work[i].ID == "main"
		}
		return work[i].Name < work[j].Name
	})
	for _, w := range work {
		if w.ID == "main" {
			w.Location = s.cfg.Paths.Projects
		}
		if !w.Running && w.Location != "" {
			if _, err := os.Stat(w.Location); os.IsNotExist(err) {
				s.mu.Lock()
				if cur := s.workspaces[w.ID]; cur != nil {
					s.log.Printf("workspace %s forgotten: %s is gone", w.Name, w.Location)
					s.forgetLocked(ctx, cur)
				}
				s.mu.Unlock()
				continue
			}
		}
		// The recipe is read every pass, so a hand edit shows up.
		s.readRecipeInto(w)
		s.reconcileServices(ctx, w)
		// Threads first, so the windows matched below land in them on the same pass.
		s.reconcileThreads(ctx, w)
		s.reconcileWorkspace(ctx, w, s.local)
	}
}

// expandHome makes "~" and "~/x" absolute for this daemon's user, so a path
// typed on a laptop means the same folder on the box. Anything else is
// returned as it came.
func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := userHome()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[1:])
}
