package supervisor

// Workspace services: the components of a host workspace's recipe that have
// a run command, run by workspace.up in windows of the workspace's session
// and stopped by workspace.down, with the Postgres their databases live on.
// The plan is docs/services.md (Decided, and slice B).
//
// Where things are:
//   - Ports come from one counter per host in eg's store, from [ports] base
//     upward, skipping every port a service row holds or something else on
//     the host listens on. The recipe's port is a request honoured when it
//     is free and inside that range.
//   - Values never leave this file's processes. A component's env, with
//     ${NAME} filled from ~/.config/egdir/env and ${DB_URL_<db>} from the
//     workspace's Postgres, goes into a 0600 file under eg's state
//     directory that the service's window sources; the store, the events,
//     and the rows carry ports, window ids, and names only.
//   - The Postgres is a container egdir-ws-<name>-db (the runtime's image,
//     user, and label, a named volume of the same name, published on a
//     counter port on 127.0.0.1), or, with [defaults] postgres set, a server
//     the workspace makes its databases on as <name>_<db>. Either way it is
//     a row named "db", which the recipe cannot use as a component.
//   - After setup, each database gets <db>_template when it has none: the
//     known state threads clone from (slice C). Refreshing it is snapshot.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"crypto/rand"
	"encoding/base64"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
)

const (
	portCounter    = "ports"              // the store counter: the last port handed out
	dbRow          = "db"                 // the service row of the workspace's Postgres
	serviceOpt     = "@eg_service"        // window option naming the component a window runs
	pgImage        = "postgres:16-alpine" // the runtime's image
	pgUser         = "workspace"          // and its user
	workspaceLabel = "dev.egdir.workspace"
)

// svcMu serializes up and down: they allocate ports and make windows, and
// two at once would hand one port out twice.
var svcMu sync.Mutex

// dbContainer is the name of a host workspace's Postgres container, and of
// its volume.
func dbContainer(workspace string) string { return "egdir-ws-" + workspace + "-db" }

// labelValue is what the workspace's Docker resources carry under
// dev.egdir.workspace: distinct from the runtime's record ids, which are
// <name>-<hex>.
func labelValue(workspace string) string { return "host-" + workspace }

// servicesDir holds a workspace's env files and its database password,
// beside eg's store and readable by its owner only.
func (s *Service) servicesDir(workspace string) string {
	return filepath.Join(filepath.Dir(s.cfg.Paths.Database), "services", workspace)
}

func (s *Service) envPath(workspace, component string) string {
	return filepath.Join(s.servicesDir(workspace), component+".env")
}

// rowEnvPath is the env file of a service row: the workspace's own, or
// <component>.<thread id>.env for a thread's copy.
func (s *Service) rowEnvPath(workspace string, r model.Service) string {
	if r.ThreadID == "" {
		return s.envPath(workspace, r.Component)
	}
	return filepath.Join(s.servicesDir(workspace), r.Component+"."+r.ThreadID+".env")
}

// svcKey names a service row within its workspace: a component, and the
// thread that owns the copy ("" for the workspace's own).
func svcKey(component, threadID string) string {
	if threadID == "" {
		return component
	}
	return threadID + "/" + component
}

// UpWorkspace starts services: the named components, or every component
// with a run command. A stopped workspace's session is opened first. A
// service already running keeps its window and port. It returns once each
// started service is ready, or p.Wait has passed, with the rows as they are.
func (s *Service) UpWorkspace(ctx context.Context, p proto.WorkspaceUpParams) (model.Workspace, *proto.Error) {
	svcMu.Lock()
	defer svcMu.Unlock()
	s.mu.Lock()
	w, perr := s.hostWorkspace(p.Workspace)
	s.mu.Unlock()
	if perr != nil {
		return model.Workspace{}, perr
	}
	if w.ID == "main" {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: "main has no recipe; services run in workspaces made with eg workspace new"}
	}
	r, err := ReadRecipe(w.Location)
	if err != nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: err.Error()}
	}
	if r == nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("%s has no %s; a component with run and port in it is a service", w.Name, filepath.Join(w.Location, RecipeFile))}
	}
	comps, perr := pickServices(r, p.Components)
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

	// The database first: setup migrates it.
	var pg *postgres
	if len(r.Databases) > 0 {
		if pg, perr = s.postgresUp(ctx, w); perr != nil {
			return model.Workspace{}, perr
		}
		for _, db := range r.Databases {
			if err := pg.ensure(ctx, pg.name(db)); err != nil {
				return model.Workspace{}, &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("database %s: %v", db, err)}
			}
		}
	}
	secrets := s.hostSecrets()
	running := s.liveServices(ctx, w, false)
	type started struct {
		c    RecipeComponent
		port int
		env  map[string]string
	}
	var todo []started
	fail := func(perr *proto.Error) (model.Workspace, *proto.Error) {
		for _, t := range todo {
			s.dropService(ctx, w, t.c.Name)
		}
		return model.Workspace{}, perr
	}
	for _, c := range comps {
		if _, ok := running[svcKey(c.Name, "")]; ok {
			continue
		}
		port, err := s.takePort(ctx, c.Port)
		if err != nil {
			return fail(&proto.Error{Code: proto.ErrUnavailable, Message: err.Error()})
		}
		env, err := componentEnv(w.Name, c, port, pg, r.Databases, secrets)
		if err != nil {
			return fail(&proto.Error{Code: proto.ErrBadRequest, Message: err.Error()})
		}
		// The port is held by a row from here, so the next component's
		// takePort skips it; the window comes after setup.
		if err := s.store.PutService(ctx, w.ID, model.Service{Component: c.Name, Port: port, StartedAt: s.now()}); err != nil {
			return fail(&proto.Error{Code: proto.ErrInternal, Message: err.Error()})
		}
		todo = append(todo, started{c, port, env})
	}
	for _, t := range todo {
		if t.c.Setup == "" {
			continue
		}
		if err := s.runSetup(ctx, w, t.c, t.env); err != nil {
			return fail(&proto.Error{Code: proto.ErrInternal, Message: err.Error()})
		}
	}
	// Setup has migrated and seeded; nothing connects yet unless a service
	// was already running. Make the templates threads clone from.
	if pg != nil {
		for _, db := range r.Databases {
			if err := pg.template(ctx, pg.name(db)); err != nil {
				s.log.Printf("workspace %s: %s_template not made: %v", w.Name, db, err)
			}
		}
	}
	for _, t := range todo {
		if err := writeEnvFile(s.envPath(w.Name, t.c.Name), t.env); err != nil {
			return fail(&proto.Error{Code: proto.ErrInternal, Message: err.Error()})
		}
		id, err := s.serviceWindow(ctx, w, t.c, t.c.Name, filepath.Join(w.Location, t.c.Path), s.envPath(w.Name, t.c.Name))
		if err != nil {
			return fail(&proto.Error{Code: proto.ErrTmux, Message: err.Error()})
		}
		if err := s.store.PutService(ctx, w.ID, model.Service{Component: t.c.Name, Port: t.port, Window: id, StartedAt: s.now()}); err != nil {
			return fail(&proto.Error{Code: proto.ErrInternal, Message: err.Error()})
		}
	}
	wait := time.Duration(p.Wait) * time.Second
	if p.Wait == 0 {
		wait = 2 * time.Minute
	}
	deadline := time.Now().Add(wait)
	for {
		cur := s.refreshServices(ctx, w.ID)
		if allReady(cur.Services) || time.Now().After(deadline) || p.Wait < 0 {
			return cur, nil
		}
		select {
		case <-ctx.Done():
			return cur, nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// DownWorkspace stops services: the named components, or every one the
// workspace runs and its Postgres container. A database server named by
// [defaults] postgres is left as it is. Data stays in the volume.
func (s *Service) DownWorkspace(ctx context.Context, p proto.WorkspaceDownParams) (model.Workspace, *proto.Error) {
	svcMu.Lock()
	defer svcMu.Unlock()
	s.mu.Lock()
	w, perr := s.hostWorkspace(p.Workspace)
	s.mu.Unlock()
	if perr != nil {
		return model.Workspace{}, perr
	}
	rows, err := s.store.Services(ctx)
	if err != nil {
		return model.Workspace{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	named := map[string]bool{}
	for _, c := range p.Components {
		named[c] = true
	}
	for _, row := range rows {
		if row.WorkspaceID != w.ID || row.ThreadID != "" {
			continue
		}
		if len(named) > 0 && !named[row.Component] {
			continue
		}
		delete(named, row.Component)
		if row.Component == dbRow {
			continue
		}
		s.dropService(ctx, w, row.Component)
	}
	if len(named) > 0 {
		var left []string
		for c := range named {
			left = append(left, c)
		}
		return model.Workspace{}, &proto.Error{Code: proto.ErrNotFound, Message: fmt.Sprintf("%s runs no %s", w.Name, strings.Join(left, ", "))}
	}
	if len(p.Components) == 0 {
		// Threads' own copies run on clones in the same Postgres; it stays
		// until they stop.
		owned := 0
		for _, row := range rows {
			if row.WorkspaceID == w.ID && row.ThreadID != "" {
				owned++
			}
		}
		if owned == 0 {
			s.postgresDown(ctx, w, false)
		} else {
			s.log.Printf("workspace %s: Postgres kept for %d service(s) threads own", w.Name, owned)
		}
	}
	return s.refreshServices(ctx, w.ID), nil
}

// pickServices is the components up starts: the named ones, each of which
// must be a service, or every service in the recipe's order.
func pickServices(r *Recipe, names []string) ([]RecipeComponent, *proto.Error) {
	if len(names) == 0 {
		var out []RecipeComponent
		for _, c := range r.Components {
			if c.Run != "" {
				out = append(out, c)
			}
		}
		if len(out) == 0 {
			return nil, &proto.Error{Code: proto.ErrBadRequest, Message: "no component in the recipe has a run command; adding run and port to one makes it a service"}
		}
		return out, nil
	}
	var out []RecipeComponent
	for _, n := range names {
		c, ok := r.Component(n)
		switch {
		case !ok:
			return nil, &proto.Error{Code: proto.ErrNotFound, Message: fmt.Sprintf("the recipe has no component %s", n)}
		case c.Run == "":
			return nil, &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("component %s has no run command; it is a repository and nothing more", n)}
		}
		out = append(out, c)
	}
	return out, nil
}

// serviceWindow opens the window a service runs in: name in the
// workspace's session at dir, sourcing envFile and then running the
// component's run, marked with @eg_service so it is a log and not an agent.
// When run ends, the window keeps a shell, so its last output stays.
func (s *Service) serviceWindow(ctx context.Context, w model.Workspace, c RecipeComponent, name, dir, envFile string) (string, error) {
	script := "set -a; . " + tmux.Quote([]string{envFile}) + "; set +a; " + c.Run + `; exec "${SHELL:-/bin/sh}"`
	id, err := s.local.NewWindow(ctx, w.Session, name, dir, tmux.Quote([]string{"/bin/sh", "-c", script}), nil)
	if err == nil {
		err = s.local.SetWindowOption(ctx, id, serviceOpt, c.Name)
	}
	if err != nil && id != "" {
		_ = s.local.KillWindow(ctx, id)
	}
	return id, err
}

// dropService kills a service's window and forgets its row and env file.
func (s *Service) dropService(ctx context.Context, w model.Workspace, component string) {
	rows, _ := s.store.Services(ctx)
	for _, row := range rows {
		if row.WorkspaceID == w.ID && row.ThreadID == "" && row.Component == component && row.Window != "" {
			_ = s.local.KillWindow(ctx, row.Window)
		}
	}
	if err := s.store.DeleteService(ctx, w.ID, component, ""); err != nil {
		s.log.Printf("workspace %s: forget service %s: %v", w.Name, component, err)
	}
	_ = os.Remove(s.envPath(w.Name, component))
}

// stopServices is what workspace.stop and rm do to services: the windows
// went with the session, so the rows go, and the Postgres container stops
// (rm removes it, keeping the volume).
func (s *Service) stopServices(ctx context.Context, w model.Workspace, remove bool) (volume string) {
	rows, err := s.store.Services(ctx)
	if err != nil {
		return ""
	}
	db := false
	for _, row := range rows {
		switch {
		case row.WorkspaceID != w.ID:
		case row.Component == dbRow:
			db = true
		default:
			_ = s.store.DeleteService(ctx, w.ID, row.Component, row.ThreadID)
			_ = os.Remove(s.rowEnvPath(w.Name, row.Service))
		}
	}
	// A stop with no database row has no container running to stop; rm
	// looks for one either way.
	if db || remove {
		return s.postgresDown(ctx, w, remove)
	}
	return ""
}

// Ports

// takePort hands out a port: want when it is inside the counter's range and
// free, else the next free one after the counter, wrapping at the top. Call
// with svcMu held.
func (s *Service) takePort(ctx context.Context, want int) (int, error) {
	base := s.cfg.Ports.Base
	if base == 0 {
		base = 4000
	}
	rows, err := s.store.Services(ctx)
	if err != nil {
		return 0, err
	}
	held := map[int]bool{}
	for _, r := range rows {
		held[r.Port] = true
	}
	free := func(p int) bool { return !held[p] && portFree(p) }
	if want >= base && want <= 65535 && free(want) {
		return want, nil
	}
	last, ok, err := s.store.Counter(ctx, portCounter)
	if err != nil {
		return 0, err
	}
	next := last + 1
	if !ok || next < base || next > 65535 {
		next = base
	}
	for i := 0; i <= 65535-base; i++ {
		p := next + i
		if p > 65535 {
			p = base + (p - 65536)
		}
		if free(p) {
			if err := s.store.SetCounter(ctx, portCounter, p); err != nil {
				return 0, err
			}
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port from %d up", base)
}

// portFree says whether nothing on this host listens on port.
func portFree(port int) bool {
	p := strconv.Itoa(port)
	// Linux refuses a wildcard bind while loopback holds the port; macOS
	// allows it (SO_REUSEADDR), so loopback is tried too, and then knocked on.
	for _, addr := range []string{":" + p, "127.0.0.1:" + p} {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return false
		}
		l.Close()
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+p, 200*time.Millisecond); err == nil {
		c.Close()
		return false
	}
	return true
}

// Environment

// hostSecrets is ~/.config/egdir/env: what ${NAME} in a component's env is
// filled from. Read on each up, so an edit applies to the next start.
func (s *Service) hostSecrets() map[string]string {
	home, err := userHome()
	if err != nil {
		return map[string]string{}
	}
	return envFile(filepath.Join(home, ".config/egdir/env"))
}

// componentEnv is what a service's process gets, as the runtime's
// common_env and component_env make it: the workspace's name, the database
// settings and a URL per database, PORT, and the component's env with each
// reference substituted. Errors name the key and never a value.
func componentEnv(workspace string, c RecipeComponent, port int, pg *postgres, databases []string, secrets map[string]string) (map[string]string, error) {
	common := map[string]string{}
	for k, v := range secrets {
		common[k] = v
	}
	common["EGDIR_WORKSPACE"] = workspace
	if pg != nil {
		common["DB_HOST"], common["DB_PORT"], common["DB_USER"], common["DB_PASSWORD"] = pg.host, strconv.Itoa(pg.port), pg.user, pg.password
		for _, db := range databases {
			common["DB_URL_"+db] = pg.url(pg.target(db))
		}
	}
	env := map[string]string{"PORT": strconv.Itoa(port), "EGDIR_WORKSPACE": workspace}
	if pg != nil {
		for _, k := range []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD"} {
			env[k] = common[k]
		}
	}
	for k, v := range c.Env {
		out, err := substitute(v, common)
		if err != nil {
			return nil, fmt.Errorf("component %s: env %s %v", c.Name, k, err)
		}
		env[k] = out
	}
	return env, nil
}

var templateRef = regexp.MustCompile(`\$(?:(\$)|([_a-zA-Z][_a-zA-Z0-9]*)|\{([_a-zA-Z][_a-zA-Z0-9]*)\}|())`)

// substitute is Python's string.Template.substitute: $$ is a dollar, $NAME
// and ${NAME} are looked up, and anything else after a $ is malformed.
func substitute(s string, vars map[string]string) (string, error) {
	var err error
	out := templateRef.ReplaceAllStringFunc(s, func(m string) string {
		if err != nil {
			return m
		}
		g := templateRef.FindStringSubmatch(m)
		switch {
		case g[1] != "":
			return "$"
		case g[2] != "" || g[3] != "":
			name := g[2] + g[3]
			v, ok := vars[name]
			if !ok {
				err = fmt.Errorf("references unknown ${%s}; set it in ~/.config/egdir/env", name)
			}
			return v
		}
		err = errors.New("has a malformed $ reference; write $$ for a literal $")
		return m
	})
	return out, err
}

// writeEnvFile writes KEY='value' lines a POSIX shell sources, readable by
// the owner only.
func writeEnvFile(path string, env map[string]string) error {
	var b strings.Builder
	for _, k := range sortedKeys(env) {
		b.WriteString(k + "=" + tmux.Quote([]string{env[k]}) + "\n")
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// runSetup runs a component's setup in its checkout with its env, its
// output in <component>.setup.log beside the env file. A failure names the
// log and shows its last lines.
func (s *Service) runSetup(ctx context.Context, w model.Workspace, c RecipeComponent, env map[string]string) error {
	logPath := filepath.Join(s.servicesDir(w.Name), c.Name+".setup.log")
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", c.Setup)
	cmd.Dir = filepath.Join(w.Location, c.Path)
	cmd.Env = os.Environ()
	for _, k := range sortedKeys(env) {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Run(); err != nil {
		data, _ := os.ReadFile(logPath)
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) > 10 {
			lines = lines[len(lines)-10:]
		}
		return fmt.Errorf("component %s: setup failed (%v); %s:\n%s", c.Name, err, logPath, strings.Join(lines, "\n"))
	}
	return nil
}

// Rows and readiness

// liveServices is the workspace's services whose windows are open, its own
// and its threads', by svcKey, with the rows of the ones that are gone
// dropped. The db row is kept while its server answers or its container
// runs. A row with no window yet is an up (or serve, or snapshot) between
// holding a port and opening the window: kept while pending says one runs,
// dropped otherwise (one that died).
func (s *Service) liveServices(ctx context.Context, w model.Workspace, pending bool) map[string]model.Service {
	rows, err := s.store.Services(ctx)
	if err != nil {
		return nil
	}
	var mine []store.ServiceRow
	for _, r := range rows {
		if r.WorkspaceID == w.ID {
			mine = append(mine, r)
		}
	}
	if len(mine) == 0 {
		return map[string]model.Service{}
	}
	// Rows first, then windows: a window opened after this read has a row
	// written after it, and is seen next pass.
	windows := map[string]string{} // window id -> @eg_service
	if out, err := runner.Run(ctx, s.local.Argv("list-windows", "-t", "="+w.Session+":", "-F", "#{window_id} #{"+serviceOpt+"}")); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			id, svc, _ := strings.Cut(line, " ")
			windows[id] = svc
		}
	}
	out := map[string]model.Service{}
	for _, r := range mine {
		key := svcKey(r.Component, r.ThreadID)
		switch {
		case r.Component == dbRow:
			if dialable(r.Port) || s.containerRunning(ctx, dbContainer(w.Name)) {
				r.Ready = dialable(r.Port)
				out[key] = r.Service
				continue
			}
		case r.Window == "":
			if pending {
				out[key] = r.Service
				continue
			}
		case windows[r.Window] == r.Component:
			out[key] = r.Service
			continue
		}
		_ = s.store.DeleteService(ctx, w.ID, r.Component, r.ThreadID)
		_ = os.Remove(s.rowEnvPath(w.Name, r.Service))
	}
	return out
}

// reconcileServices fills in a workspace's Services from its rows, with
// each one's readiness checked now: the workspace's own in the recipe's
// order, its Postgres, then each thread's copies. A thread's copy that was
// ready and no longer answers is Failed. Called on every pass.
func (s *Service) reconcileServices(ctx context.Context, w *model.Workspace) {
	if w.Kind != "host" {
		return
	}
	// An up or down in progress holds svcMu; its rows are mid-change.
	held := svcMu.TryLock()
	live := s.liveServices(ctx, *w, !held)
	if held {
		svcMu.Unlock()
	}
	comps := map[string]model.Component{}
	var order []string
	for _, c := range w.Components {
		comps[c.Name] = c
		order = append(order, c.Name)
	}
	var svcs []model.Service
	take := func(key string) {
		svc, ok := live[key]
		if !ok {
			return
		}
		delete(live, key)
		if svc.Component != dbRow {
			if c, known := comps[svc.Component]; known {
				svc.Ready = svc.Window != "" && serviceReady(svc.Port, c)
			} else if svc.Window != "" { // a component the recipe no longer names, still running
				svc.Ready = dialable(svc.Port)
			}
		}
		svcs = append(svcs, svc)
	}
	for _, name := range append(order, dbRow) {
		take(svcKey(name, ""))
	}
	rest := make([]string, 0, len(live))
	for k := range live {
		rest = append(rest, k)
	}
	sort.Strings(rest) // a component the recipe dropped, then threads' copies by thread id
	for _, k := range rest {
		if !strings.Contains(k, "/") {
			take(k)
		}
	}
	for _, k := range rest {
		if strings.Contains(k, "/") {
			take(k)
		}
	}
	// Failed is "was ready, is not now": remembered per row while it lives.
	s.mu.Lock()
	seen := map[string]bool{}
	for i := range svcs {
		sv := &svcs[i]
		if sv.ThreadID == "" || sv.Component == dbRow {
			continue
		}
		key := w.ID + "/" + svcKey(sv.Component, sv.ThreadID) + "/" + sv.Window
		seen[key] = true
		if sv.Ready {
			s.wasReady[key] = true
		}
		sv.Failed = !sv.Ready && s.wasReady[key]
	}
	for k := range s.wasReady {
		if strings.HasPrefix(k, w.ID+"/") && !seen[k] {
			delete(s.wasReady, k)
		}
	}
	s.mu.Unlock()
	w.Services = svcs
}

// refreshServices reconciles one workspace's services now and returns it.
func (s *Service) refreshServices(ctx context.Context, id string) model.Workspace {
	w := s.workspaceCopy(id)
	s.readRecipeInto(&w)
	s.reconcileServices(ctx, &w)
	s.mu.Lock()
	s.putWorkspace(ctx, &w)
	s.mu.Unlock()
	return s.workspaceCopy(id)
}

func allReady(svcs []model.Service) bool {
	for _, s := range svcs {
		if !s.Ready {
			return false
		}
	}
	return true
}

var readyClient = &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// serviceReady is the runtime's component_ready on a host: an HTTP GET of
// the ready path (default "/") answers below 500. A component with neither
// ready nor port in the recipe is not HTTP; it is ready when its port
// accepts a connection.
func serviceReady(port int, c model.Component) bool {
	if c.Ready == "" && c.Port == 0 {
		return dialable(port)
	}
	path := c.Ready
	if path == "" {
		path = "/"
	}
	resp, err := readyClient.Get("http://127.0.0.1:" + strconv.Itoa(port) + path)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 500
}

func dialable(port int) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Postgres

// postgres is where a workspace's databases live and how to reach it.
type postgres struct {
	container string // "" for a server named by [defaults] postgres
	prefix    string // "<name>_" on a server, so workspaces sharing it do not collide
	host      string
	port      int
	user      string
	password  string
	admin     string // the database psql connects to, to make others
	thread    string // set on a thread's view of it: URLs name the thread's clones
}

// name is a recipe database's name on this Postgres.
func (p *postgres) name(db string) string { return p.prefix + db }

// target is the database a service's ${DB_URL_<db>} names: the
// workspace's, or on a thread's view, the thread's clone of it.
func (p *postgres) target(db string) string {
	if p.thread != "" {
		return cloneName(p.name(db), p.thread)
	}
	return p.name(db)
}

func (p *postgres) url(db string) string {
	u := url.URL{Scheme: "postgresql", User: url.UserPassword(p.user, p.password), Host: net.JoinHostPort(p.host, strconv.Itoa(p.port)), Path: "/" + db}
	return u.String()
}

// psql runs one statement and returns its unaligned output. The password
// goes in the environment, never on a command line.
func (p *postgres) psql(ctx context.Context, sql string) (string, error) {
	var cmd *exec.Cmd
	if p.container != "" {
		cmd = exec.CommandContext(ctx, "docker", "exec", p.container, "psql", "-U", p.user, "-d", p.admin, "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", sql)
	} else {
		cmd = exec.CommandContext(ctx, "psql", "-h", p.host, "-p", strconv.Itoa(p.port), "-U", p.user, "-d", p.admin, "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", sql)
		cmd.Env = append(os.Environ(), "PGPASSWORD="+p.password)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func (p *postgres) exists(ctx context.Context, db string) (bool, error) {
	out, err := p.psql(ctx, "SELECT 1 FROM pg_database WHERE datname = "+quoteLiteral(db))
	return out == "1", err
}

// ensure makes a database when it is not there.
func (p *postgres) ensure(ctx context.Context, db string) error {
	ok, err := p.exists(ctx, db)
	if err != nil || ok {
		return err
	}
	_, err = p.psql(ctx, "CREATE DATABASE "+quoteIdent(db))
	return err
}

// template makes <db>_template from db when it has none.
func (p *postgres) template(ctx context.Context, db string) error {
	ok, err := p.exists(ctx, db+"_template")
	if err != nil || ok {
		return err
	}
	_, err = p.psql(ctx, "CREATE DATABASE "+quoteIdent(db+"_template")+" TEMPLATE "+quoteIdent(db))
	return err
}

func quoteIdent(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func quoteLiteral(s string) string { return `'` + strings.ReplaceAll(s, `'`, `''`) + `'` }

// dbPrefix makes a workspace name a database name's start.
func dbPrefix(workspace string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(workspace) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	p := b.String()
	if p == "" || p[0] < 'a' || p[0] > 'z' {
		p = "ws_" + p
	}
	return p + "_"
}

// postgresUp makes the workspace's Postgres answer and holds its row: the
// server [defaults] postgres names, or the container, made on first use
// and started after.
func (s *Service) postgresUp(ctx context.Context, w model.Workspace) (*postgres, *proto.Error) {
	if raw := s.cfg.Defaults.Postgres; raw != "" {
		return postgresServer(raw, w.Name)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, &proto.Error{Code: proto.ErrUnavailable, Message: "the recipe has databases and this host has no docker; [defaults] postgres = \"postgres://…\" names a server to make them on"}
	}
	name := dbContainer(w.Name)
	password, err := s.dbPassword(w.Name)
	if err != nil {
		return nil, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	pg := &postgres{container: name, host: "127.0.0.1", user: pgUser, password: password, admin: "postgres"}
	state, err := containerState(ctx, name)
	if err != nil {
		return nil, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	switch state {
	case "":
		port, err := s.takePort(ctx, 0)
		if err != nil {
			return nil, &proto.Error{Code: proto.ErrUnavailable, Message: err.Error()}
		}
		label := workspaceLabel + "=" + labelValue(w.Name)
		if out, err := exec.CommandContext(ctx, "docker", "volume", "create", "--label", label, name).CombinedOutput(); err != nil {
			return nil, &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("docker volume create %s: %s", name, strings.TrimSpace(string(out)))}
		}
		cmd := exec.CommandContext(ctx, "docker", "run", "-d", "--name", name, "--label", label, "--restart", "unless-stopped",
			"-e", "POSTGRES_PASSWORD", "-e", "POSTGRES_USER="+pgUser, "-p", "127.0.0.1:"+strconv.Itoa(port)+":5432",
			"-v", name+":/var/lib/postgresql/data", pgImage)
		cmd.Env = append(os.Environ(), "POSTGRES_PASSWORD="+password)
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("docker run %s: %s", name, strings.TrimSpace(string(out)))}
		}
	case "running":
	default:
		if out, err := exec.CommandContext(ctx, "docker", "start", name).CombinedOutput(); err != nil {
			return nil, &proto.Error{Code: proto.ErrInternal, Message: fmt.Sprintf("docker start %s: %s", name, strings.TrimSpace(string(out)))}
		}
	}
	port, err := publishedPort(ctx, name)
	if err != nil {
		return nil, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	pg.port = port
	if err := s.store.PutService(ctx, w.ID, model.Service{Component: dbRow, Port: port, StartedAt: s.now()}); err != nil {
		return nil, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	// The image's first run serves a temporary server on the socket only;
	// over TCP, twice in a row, is the real one (runtime.py wait_db).
	streak := 0
	for i := 0; i < 240 && streak < 2; i++ {
		if exec.CommandContext(ctx, "docker", "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", pgUser, "-d", "postgres").Run() == nil {
			streak++
		} else {
			streak = 0
		}
		if streak < 2 {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if streak < 2 {
		return nil, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s did not become ready; docker logs %s", name, name)}
	}
	return pg, nil
}

// postgresServer is the server [defaults] postgres names, with the
// workspace's databases prefixed by its name. The URL's database, or
// postgres, is where psql connects to make them.
func postgresServer(raw, workspace string) (*postgres, *proto.Error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, &proto.Error{Code: proto.ErrBadRequest, Message: "[defaults] postgres is not a postgres:// URL with a host"}
	}
	port := 5432
	if ps := u.Port(); ps != "" {
		if port, err = strconv.Atoi(ps); err != nil {
			return nil, &proto.Error{Code: proto.ErrBadRequest, Message: "[defaults] postgres has a bad port"}
		}
	}
	pw, _ := u.User.Password()
	pg := &postgres{prefix: dbPrefix(workspace), host: u.Hostname(), port: port, user: u.User.Username(), password: pw, admin: strings.TrimPrefix(u.Path, "/")}
	if pg.admin == "" {
		pg.admin = "postgres"
	}
	if _, err := exec.LookPath("psql"); err != nil {
		return nil, &proto.Error{Code: proto.ErrUnavailable, Message: "[defaults] postgres is set and psql is not on PATH"}
	}
	return pg, nil
}

// postgresDown stops the workspace's container and forgets its row; with
// remove it also removes the container, keeping the volume, logs the
// command that would drop the data, and returns the volume's name.
func (s *Service) postgresDown(ctx context.Context, w model.Workspace, remove bool) (volume string) {
	_ = s.store.DeleteService(ctx, w.ID, dbRow, "")
	if s.cfg.Defaults.Postgres != "" {
		return ""
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return ""
	}
	name := dbContainer(w.Name)
	state, err := containerState(ctx, name)
	if err != nil || state == "" {
		return ""
	}
	if !remove {
		if state == "running" {
			if out, err := exec.CommandContext(ctx, "docker", "stop", name).CombinedOutput(); err != nil {
				s.log.Printf("docker stop %s: %s", name, strings.TrimSpace(string(out)))
			}
		}
		return ""
	}
	if out, err := exec.CommandContext(ctx, "docker", "rm", "-f", name).CombinedOutput(); err != nil {
		s.log.Printf("docker rm %s: %s", name, strings.TrimSpace(string(out)))
		return ""
	}
	s.log.Printf("workspace %s: its databases are kept in volume %s; docker volume rm %s drops them", w.Name, name, name)
	return name
}

// dbPassword is the workspace's Postgres password, made once and kept in
// db.secret beside its env files: the volume's data is made with it, so it
// outlives the container.
func (s *Service) dbPassword(workspace string) (string, error) {
	path := filepath.Join(s.servicesDir(workspace), "db.secret")
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		return strings.TrimSpace(string(data)), nil
	}
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	pw := base64.RawURLEncoding.EncodeToString(b)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return pw, os.WriteFile(path, []byte(pw+"\n"), 0o600)
}

// containerState is a container's state ("running", "exited", ...), or ""
// when there is none of that name.
func containerState(ctx context.Context, name string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "container", "inspect", "-f", "{{.State.Status}}", name).CombinedOutput()
	if err != nil {
		if strings.Contains(strings.ToLower(string(out)), "no such") {
			return "", nil
		}
		return "", fmt.Errorf("docker inspect %s: %s", name, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func (s *Service) containerRunning(ctx context.Context, name string) bool {
	if _, err := exec.LookPath("docker"); err != nil || s.cfg.Defaults.Postgres != "" {
		return false
	}
	st, _ := containerState(ctx, name)
	return st == "running"
}

// publishedPort is the host port a container's 5432 is published on.
func publishedPort(ctx context.Context, name string) (int, error) {
	out, err := exec.CommandContext(ctx, "docker", "port", name, "5432/tcp").Output()
	if err != nil {
		return 0, fmt.Errorf("docker port %s: %v", name, err)
	}
	line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	i := strings.LastIndex(line, ":")
	port, err := strconv.Atoi(line[i+1:])
	if i < 0 || err != nil {
		return 0, fmt.Errorf("docker port %s: %q", name, line)
	}
	return port, nil
}
