package supervisor

// A thread's shell (docs/desk.md, "Shell is a peer of the agent"): one
// window, <thread>-sh, in the thread's first worktree, opened on demand
// and found again after that. When the thread owns services, the shell
// starts with their ports and the thread's database URLs in its
// environment, the values thread serve gave the services themselves.

import (
	"context"
	"fmt"
	pathpkg "path"
	"strconv"
	"strings"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// shellWindow is the name of a thread's shell window.
func shellWindow(thread string) string { return thread + "-sh" }

// ThreadShell opens the thread's shell if it has none running, and returns
// its window either way.
func (s *Service) ThreadShell(ctx context.Context, p proto.ThreadShellParams) (proto.AgentView, *proto.Error) {
	s.mu.Lock()
	t, perr := s.resolveThread(p.Thread)
	if perr != nil {
		s.mu.Unlock()
		return proto.AgentView{}, perr
	}
	switch {
	case !t.Open():
		s.mu.Unlock()
		return proto.AgentView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is closed", t.Name)}
	case t.Planned:
		s.mu.Unlock()
		return proto.AgentView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is planned; eg thread start %s first", t.Name, t.Name)}
	case len(t.Components) == 0:
		s.mu.Unlock()
		return proto.AgentView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s has no worktrees to open a shell in", t.Name)}
	}
	th := *t
	w := s.workspaces[t.WorkspaceID]
	if w == nil {
		s.mu.Unlock()
		return proto.AgentView{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	ws := *w
	name := shellWindow(th.Name)
	for _, a := range s.agents {
		if a.WorkspaceID == ws.ID && a.Name == name && (a.Lifecycle == model.LifecycleLive || a.Lifecycle == model.LifecycleShell) {
			v := s.view(a)
			s.mu.Unlock()
			return v, nil
		}
	}
	s.mu.Unlock()

	profile := "shell"
	if prof, ok := s.cfg.Profiles[profile]; !ok || len(prof.Command) > 0 {
		profile = ""
		for _, n := range s.cfg.ProfileNames() {
			if len(s.cfg.Profiles[n].Command) == 0 {
				profile = n
				break
			}
		}
		if profile == "" {
			return proto.AgentView{}, &proto.Error{Code: proto.ErrBadRequest, Message: "no shell profile: add [profiles.shell] with command = [] to eg.toml"}
		}
	}
	env := s.threadShellEnv(ws, th)
	env["EGDIR_THREAD"] = th.ID
	return s.Launch(ctx, proto.LaunchParams{Workspace: ws.ID, Name: name, Profile: profile, Dir: pathpkg.Join(th.Dir, th.Components[0]), Env: env})
}

// threadShellEnv is what the services a thread owns were started with,
// put together for one shell: PORT_<COMPONENT> for each (and PORT when
// there is one), the database settings, DB_URL_<db> for each database the
// thread cloned, and the components' own env. Nothing when it owns none.
func (s *Service) threadShellEnv(w model.Workspace, t model.Thread) map[string]string {
	env := map[string]string{}
	var owned []model.Service
	for _, svc := range s.workspaceServices(w) {
		if svc.ThreadID == t.ID && svc.Port > 0 {
			owned = append(owned, svc)
		}
	}
	for _, svc := range owned {
		for k, v := range envFile(s.rowEnvPath(w.Name, svc)) {
			if k != "PORT" && k != "EGDIR_THREAD" {
				env[k] = v
			}
		}
		env["PORT_"+envName(svc.Component)] = strconv.Itoa(svc.Port)
	}
	if len(owned) == 1 {
		env["PORT"] = strconv.Itoa(owned[0].Port)
	}
	if env["DB_HOST"] == "" {
		return env
	}
	port, _ := strconv.Atoi(env["DB_PORT"])
	pg := &postgres{host: env["DB_HOST"], port: port, user: env["DB_USER"], password: env["DB_PASSWORD"], thread: t.Name}
	if raw := s.cfg.Defaults.Postgres; raw != "" {
		if srv, perr := postgresServer(raw, w.Name); perr == nil {
			pg.prefix = srv.prefix
		}
	}
	clones := map[string]bool{}
	for _, c := range s.clones(w, t.ID) {
		clones[c] = true
	}
	if r, err := ReadRecipe(w.Location); err == nil && r != nil {
		for _, db := range r.Databases {
			if clones[pg.target(db)] {
				env["DB_URL_"+db] = pg.url(pg.target(db))
			}
		}
	}
	return env
}

// workspaceServices is the workspace's service rows as the supervisor
// last saw them.
func (s *Service) workspaceServices(w model.Workspace) []model.Service {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.workspaces[w.ID]; cur != nil {
		return append([]model.Service{}, cur.Services...)
	}
	return nil
}

// envName is a component's name as an environment variable suffix.
func envName(component string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, component)
}
