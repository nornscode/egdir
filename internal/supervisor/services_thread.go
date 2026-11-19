package supervisor

// Thread-owned services and the template snapshot (docs/services.md,
// "Thread-owned services" and "Databases on a host"; slice C).
//
// A thread borrows the workspace's services until thread.serve gives it its
// own copy of one: the component's run, not its setup, in the thread's
// worktree, in a window <thread>-<component> of the workspace's session, on
// a port from the counter, with ${DB_URL_<db>} naming <db>_<thread>, cloned
// from <db>_template. Its row is the workspace's service row with ThreadID
// set. The clones a thread made are listed in <thread id>.clones beside the
// env files, so close drops those and nothing else.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// pgMaxIdent is Postgres's NAMEDATALEN-1: longer names are cut, silently.
const pgMaxIdent = 63

// cloneName is a thread's copy of a database.
func cloneName(db, thread string) string { return db + "_" + thread }

func (s *Service) clonesPath(workspace, threadID string) string {
	return filepath.Join(s.servicesDir(workspace), threadID+".clones")
}

// ThreadServe starts the thread's own copies of services. A copy already
// running keeps its window and port; a clone already made keeps its data.
// It returns once each started copy is ready, or p.Wait has passed.
func (s *Service) ThreadServe(ctx context.Context, p proto.ThreadServeParams) (model.Workspace, *proto.Error) {
	svcMu.Lock()
	defer svcMu.Unlock()
	s.mu.Lock()
	tp, perr := s.resolveThread(p.Thread)
	if perr != nil {
		s.mu.Unlock()
		return model.Workspace{}, perr
	}
	t := *tp
	wp := s.workspaces[t.WorkspaceID]
	if wp == nil {
		s.mu.Unlock()
		return model.Workspace{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	w := *wp
	s.mu.Unlock()
	switch {
	case !t.Open():
		return model.Workspace{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is closed", t.Name)}
	case t.Planned:
		return model.Workspace{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is planned; eg thread start %s first", t.Name, t.Name)}
	case w.Kind != "host":
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%s is a managed workspace; its services are the runtime's (egdir-remote)", w.Name)}
	case w.ID == "main":
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: "main has no recipe; services run in workspaces made with eg workspace new"}
	}
	r, err := ReadRecipe(w.Location)
	if err != nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: err.Error()}
	}
	if r == nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%s has no %s; a component with run and port in it is a service", w.Name, filepath.Join(w.Location, RecipeFile))}
	}
	comps, perr := threadServices(r, t, p.Components)
	if perr != nil {
		return model.Workspace{}, perr
	}
	if !w.Running {
		if w, perr = s.StartWorkspace(ctx, proto.WorkspaceRef{Workspace: w.ID}); perr != nil {
			return model.Workspace{}, perr
		}
	}
	if err := os.MkdirAll(s.servicesDir(w.Name), 0o700); err != nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	running := s.liveServices(ctx, w, false)
	var todo []RecipeComponent
	dbs := map[string]bool{}
	for _, c := range comps {
		if _, ok := running[svcKey(c.Name, t.ID)]; ok {
			continue
		}
		todo = append(todo, c)
		for _, db := range componentDatabases(c) {
			dbs[db] = true
		}
	}

	// The clones, from the templates workspace.up made.
	var pg *postgres
	if len(dbs) > 0 {
		if pg, perr = s.postgresUp(ctx, w); perr != nil {
			return model.Workspace{}, perr
		}
		for _, db := range r.Databases {
			if !dbs[db] {
				continue
			}
			if perr := s.cloneForThread(ctx, w, t, pg, db); perr != nil {
				return model.Workspace{}, perr
			}
		}
	}
	var tpg *postgres
	if pg != nil {
		cp := *pg
		cp.thread = t.Name
		tpg = &cp
	}

	secrets := s.hostSecrets()
	var made []model.Service
	fail := func(perr *proto.Error) (model.Workspace, *proto.Error) {
		for _, m := range made {
			s.dropThreadService(ctx, w, m)
		}
		return model.Workspace{}, perr
	}
	for _, c := range todo {
		port, err := s.takePort(ctx, 0)
		if err != nil {
			return fail(&proto.Error{Code: proto.ErrUnavailable, Message: err.Error()})
		}
		env, err := componentEnv(w.Name, c, port, tpg, r.Databases, secrets)
		if err != nil {
			return fail(&proto.Error{Code: proto.ErrBadRequest, Message: err.Error()})
		}
		env["EGDIR_THREAD"] = t.ID
		row := model.Service{Component: c.Name, ThreadID: t.ID, Port: port, StartedAt: s.now()}
		if err := s.store.PutService(ctx, w.ID, row); err != nil {
			return fail(&proto.Error{Code: proto.ErrInternal, Message: err.Error()})
		}
		made = append(made, row)
		envFile := s.rowEnvPath(w.Name, row)
		if err := writeEnvFile(envFile, env); err != nil {
			return fail(&proto.Error{Code: proto.ErrInternal, Message: err.Error()})
		}
		id, err := s.serviceWindow(ctx, w, c, t.Name+"-"+c.Name, filepath.Join(t.Dir, c.Path), envFile)
		if err != nil {
			return fail(&proto.Error{Code: proto.ErrTmux, Message: err.Error()})
		}
		row.Window = id
		made[len(made)-1] = row
		if err := s.store.PutService(ctx, w.ID, row); err != nil {
			return fail(&proto.Error{Code: proto.ErrInternal, Message: err.Error()})
		}
	}
	return s.waitReady(ctx, w.ID, p.Wait, func(svc model.Service) bool { return svc.ThreadID == t.ID }), nil
}

// waitReady refreshes the workspace's services until those mine picks are
// ready or wait seconds (0: two minutes; negative: none) have passed.
func (s *Service) waitReady(ctx context.Context, id string, wait int, mine func(model.Service) bool) model.Workspace {
	d := time.Duration(wait) * time.Second
	if wait == 0 {
		d = 2 * time.Minute
	}
	deadline := time.Now().Add(d)
	for {
		cur := s.refreshServices(ctx, id)
		ready := true
		for _, svc := range cur.Services {
			if mine(svc) && !svc.Ready {
				ready = false
			}
		}
		if ready || wait < 0 || time.Now().After(deadline) {
			return cur
		}
		select {
		case <-ctx.Done():
			return cur
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// threadServices is what serve starts: the named components, each a service
// whose repository the thread holds, or every such service.
func threadServices(r *Recipe, t model.Thread, names []string) ([]RecipeComponent, *proto.Error) {
	holds := func(c RecipeComponent) bool {
		repo, _, _ := strings.Cut(filepath.ToSlash(c.Path), "/")
		return containsStr(t.Components, repo)
	}
	if len(names) == 0 {
		var out []RecipeComponent
		for _, c := range r.Components {
			if c.Run != "" && holds(c) {
				out = append(out, c)
			}
		}
		if len(out) == 0 {
			return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("thread %s holds no repository of a service in the recipe (it has %s)", t.Name, strings.Join(t.Components, ", "))}
		}
		return out, nil
	}
	out, perr := pickServices(r, names)
	if perr != nil {
		return nil, perr
	}
	for _, c := range out {
		if !holds(c) {
			return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("thread %s has no worktree of %s; a thread serves what it checked out", t.Name, c.Path)}
		}
	}
	return out, nil
}

// componentDatabases is the recipe databases a component's env names.
func componentDatabases(c RecipeComponent) []string {
	v := (Recipe{Components: []RecipeComponent{c}}).View()
	return v[0].Databases
}

// cloneForThread makes <db>_<thread> from <db>_template when the thread has
// none, and notes it as the thread's. A workspace that was never up has no
// template; one is made from the database when nothing holds it open.
func (s *Service) cloneForThread(ctx context.Context, w model.Workspace, t model.Thread, pg *postgres, db string) *proto.Error {
	base := pg.name(db)
	clone := cloneName(base, t.Name)
	if len(clone) > pgMaxIdent {
		return &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("database %s would be %d characters, past Postgres's %d; a shorter thread name fits", clone, len(clone), pgMaxIdent)}
	}
	ok, err := pg.exists(ctx, clone)
	if err != nil {
		return &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("database %s: %v", clone, err)}
	}
	if !ok {
		if has, err := pg.exists(ctx, base+"_template"); err != nil || !has {
			if err == nil {
				err = pg.ensure(ctx, base)
			}
			if err == nil {
				err = pg.template(ctx, base)
			}
			if err != nil {
				return &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s has no %s_template (%v); eg workspace up %s makes it after setup", w.Name, db, err, w.Name)}
			}
		}
		if _, err := pg.psql(ctx, "CREATE DATABASE "+quoteIdent(clone)+" TEMPLATE "+quoteIdent(base+"_template")); err != nil {
			return &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("clone %s: %v", clone, err)}
		}
	}
	return s.noteClone(w, t.ID, clone)
}

func (s *Service) noteClone(w model.Workspace, threadID, clone string) *proto.Error {
	path := s.clonesPath(w.Name, threadID)
	for _, have := range s.clones(w, threadID) {
		if have == clone {
			return nil
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err == nil {
		_, err = f.WriteString(clone + "\n")
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	return nil
}

func (s *Service) clones(w model.Workspace, threadID string) []string {
	data, err := os.ReadFile(s.clonesPath(w.Name, threadID))
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// dropThreadService kills a thread's copy's window and forgets its row and
// env file.
func (s *Service) dropThreadService(ctx context.Context, w model.Workspace, row model.Service) {
	if row.Window != "" {
		_ = s.local.KillWindow(ctx, row.Window)
	}
	if err := s.store.DeleteService(ctx, w.ID, row.Component, row.ThreadID); err != nil {
		s.log.Printf("workspace %s: forget %s's service %s: %v", w.Name, row.ThreadID, row.Component, err)
	}
	_ = os.Remove(s.rowEnvPath(w.Name, row))
}

// ownsServices says whether a thread has anything archiveThreadServices
// would stop or drop, without waiting on svcMu: a reconcile that closes a
// thread with nothing to clean up does not queue behind a long up.
func (s *Service) ownsServices(ctx context.Context, w model.Workspace, threadID string) bool {
	if len(s.clones(w, threadID)) > 0 {
		return true
	}
	rows, err := s.store.Services(ctx)
	if err != nil {
		return true
	}
	for _, r := range rows {
		if r.WorkspaceID == w.ID && r.ThreadID == threadID {
			return true
		}
	}
	return false
}

// stopThreadServices is what thread.settle does to services: every copy the
// thread owns stops, and the databases it cloned stay for the next serve.
func (s *Service) stopThreadServices(ctx context.Context, w model.Workspace, threadID string) {
	svcMu.Lock()
	defer svcMu.Unlock()
	rows, err := s.store.Services(ctx)
	if err != nil {
		s.log.Printf("settle thread: services: %v", err)
	}
	for _, r := range rows {
		if r.WorkspaceID == w.ID && r.ThreadID == threadID {
			s.dropThreadService(ctx, w, r.Service)
		}
	}
}

// archiveThreadServices is what thread.archive does to services: every copy
// the thread owns stops, and every database it cloned is dropped. A Postgres
// container that is stopped is started for the drop and stopped again.
func (s *Service) archiveThreadServices(ctx context.Context, w model.Workspace, threadID string) {
	svcMu.Lock()
	defer svcMu.Unlock()
	rows, err := s.store.Services(ctx)
	if err != nil {
		s.log.Printf("archive thread: services: %v", err)
	}
	for _, r := range rows {
		if r.WorkspaceID == w.ID && r.ThreadID == threadID {
			s.dropThreadService(ctx, w, r.Service)
		}
	}
	clones := s.clones(w, threadID)
	if len(clones) == 0 || w.Kind != "host" {
		return
	}
	wasUp := s.cfg.Defaults.Postgres != "" || s.containerRunning(ctx, dbContainer(w.Name))
	pg, perr := s.postgresUp(ctx, w)
	if perr != nil {
		s.log.Printf("archive thread: databases %s kept: %s", strings.Join(clones, ", "), perr.Message)
		return
	}
	var kept []string
	for _, db := range clones {
		// The windows are gone, but a connection may not have closed yet.
		if _, err := pg.psql(ctx, "DROP DATABASE IF EXISTS "+quoteIdent(db)+" WITH (FORCE)"); err != nil {
			s.log.Printf("archive thread: drop %s: %v", db, err)
			kept = append(kept, db)
		}
	}
	if len(kept) == 0 {
		_ = os.Remove(s.clonesPath(w.Name, threadID))
	} else {
		_ = os.WriteFile(s.clonesPath(w.Name, threadID), []byte(strings.Join(kept, "\n")+"\n"), 0o600)
	}
	if !wasUp {
		s.postgresDown(ctx, w, false)
	}
}

// SnapshotWorkspace refreshes each <db>_template from the live database.
// Postgres copies only a database nothing is connected to, so the
// workspace's own services stop for the copy and start again on the same
// ports, without setup; threads' copies use their clones and keep running.
func (s *Service) SnapshotWorkspace(ctx context.Context, p proto.WorkspaceSnapshotParams) (model.Workspace, *proto.Error) {
	svcMu.Lock()
	defer svcMu.Unlock()
	s.mu.Lock()
	w, perr := s.hostWorkspace(p.Workspace)
	s.mu.Unlock()
	if perr != nil {
		return model.Workspace{}, perr
	}
	r, err := ReadRecipe(w.Location)
	if err != nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: err.Error()}
	}
	if r == nil || len(r.Databases) == 0 {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%s's recipe has no databases to snapshot", w.Name)}
	}
	pg, perr := s.postgresUp(ctx, w)
	if perr != nil {
		return model.Workspace{}, perr
	}
	for _, db := range r.Databases {
		if ok, err := pg.exists(ctx, pg.name(db)); err != nil || !ok {
			return model.Workspace{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s has no database %s yet; eg workspace up %s makes it", w.Name, db, w.Name)}
		}
	}

	// Stop the workspace's own services; their rows stay with no window, so
	// their ports stay held (a reconcile sees svcMu held and keeps them).
	live := s.liveServices(ctx, w, false)
	var stopped []model.Service
	for _, c := range r.Components {
		svc, ok := live[svcKey(c.Name, "")]
		if !ok || svc.Window == "" {
			continue
		}
		_ = s.local.KillWindow(ctx, svc.Window)
		svc.Window = ""
		if err := s.store.PutService(ctx, w.ID, svc); err != nil {
			s.log.Printf("snapshot %s: row %s: %v", w.Name, svc.Component, err)
		}
		stopped = append(stopped, svc)
	}
	var snapErr *proto.Error
	for _, db := range r.Databases {
		if err := pg.snapshot(ctx, pg.name(db)); err != nil {
			snapErr = &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("snapshot %s: %v", db, err)}
			break
		}
	}
	// Back on the same ports, whatever the copy did.
	for _, svc := range stopped {
		c, _ := r.Component(svc.Component)
		for i := 0; i < 20 && dialable(svc.Port); i++ {
			time.Sleep(250 * time.Millisecond) // the old process lets go of the port
		}
		id, err := s.serviceWindow(ctx, w, c, c.Name, filepath.Join(w.Location, c.Path), s.envPath(w.Name, c.Name))
		if err != nil {
			s.log.Printf("snapshot %s: restart %s: %v", w.Name, c.Name, err)
			_ = s.store.DeleteService(ctx, w.ID, svc.Component, "")
			if snapErr == nil {
				snapErr = &proto.Error{Code: proto.ErrTmux, Message: fmt.Sprintf("restart %s: %v", c.Name, err)}
			}
			continue
		}
		svc.Window, svc.StartedAt = id, s.now()
		if err := s.store.PutService(ctx, w.ID, svc); err != nil {
			s.log.Printf("snapshot %s: row %s: %v", w.Name, svc.Component, err)
		}
	}
	if snapErr != nil {
		return model.Workspace{}, snapErr
	}
	return s.waitReady(ctx, w.ID, 60, func(svc model.Service) bool { return svc.ThreadID == "" && svc.Component != dbRow }), nil
}

// snapshot replaces <db>_template with a fresh copy of db: the copy is made
// beside it first, so a failed copy leaves the old template in place.
// Connections left on db (the stopped services' last ones, a psql someone
// left open) are ended: the copy cannot start while they hold it.
func (p *postgres) snapshot(ctx context.Context, db string) error {
	tmpl, fresh := db+"_template", db+"_template_new"
	if len(fresh) > pgMaxIdent {
		return fmt.Errorf("%s is past Postgres's %d characters", fresh, pgMaxIdent)
	}
	if _, err := p.psql(ctx, "DROP DATABASE IF EXISTS "+quoteIdent(fresh)); err != nil {
		return err
	}
	var err error
	for i := 0; i < 10; i++ {
		if _, err = p.psql(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = "+quoteLiteral(db)+" AND pid <> pg_backend_pid()"); err != nil {
			return err
		}
		if _, err = p.psql(ctx, "CREATE DATABASE "+quoteIdent(fresh)+" TEMPLATE "+quoteIdent(db)); err == nil {
			break
		}
		time.Sleep(300 * time.Millisecond) // a service reconnecting as it dies
	}
	if err != nil {
		return err
	}
	if _, err := p.psql(ctx, "DROP DATABASE IF EXISTS "+quoteIdent(tmpl)+" WITH (FORCE)"); err != nil {
		return err
	}
	_, err = p.psql(ctx, "ALTER DATABASE "+quoteIdent(fresh)+" RENAME TO "+quoteIdent(tmpl))
	return err
}
