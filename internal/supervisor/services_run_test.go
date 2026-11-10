package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

func TestSubstituteIsStringTemplate(t *testing.T) {
	vars := map[string]string{"A": "1", "DB_URL_app": "postgresql://x/app"}
	for in, want := range map[string]string{
		"$A":              "1",
		"${A}x":           "1x",
		"$$A":             "$A",
		"u=${DB_URL_app}": "u=postgresql://x/app",
		"plain":           "plain",
	} {
		if got, err := substitute(in, vars); err != nil || got != want {
			t.Errorf("substitute(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := substitute("${NOPE}", vars); err == nil || !strings.Contains(err.Error(), "${NOPE}") {
		t.Errorf("unknown name: %v", err)
	}
	if _, err := substitute("cost $5", vars); err == nil || !strings.Contains(err.Error(), "$$") {
		t.Errorf("malformed: %v", err)
	}
}

// An env error names the component and key and never a value.
func TestComponentEnvErrorsNameNoValue(t *testing.T) {
	c := RecipeComponent{Name: "api", Env: map[string]string{"TOKEN": "${MISSING}", "OK": "${SECRET}"}}
	_, err := componentEnv("ws", c, 4001, nil, nil, map[string]string{"SECRET": "hunter2"})
	if err == nil || !strings.Contains(err.Error(), "api") || !strings.Contains(err.Error(), "TOKEN") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
	pg := &postgres{host: "127.0.0.1", port: 4100, user: "workspace", password: "pw", prefix: "ws_"}
	env, err := componentEnv("ws", RecipeComponent{Name: "api", Env: map[string]string{"DATABASE_URL": "${DB_URL_app}"}}, 4001, pg, []string{"app"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["PORT"] != "4001" || env["DATABASE_URL"] != "postgresql://workspace:pw@127.0.0.1:4100/ws_app" || env["DB_PORT"] != "4100" || env["DB_USER"] != "workspace" {
		t.Fatalf("env = %v", env)
	}
}

// Ports come from the counter, skip what rows hold and what something else
// listens on, survive a restart, and honour a recipe's port in range.
func TestTakePort(t *testing.T) {
	dir := t.TempDir()
	svc, st := testService(t, testServer(t), dir)
	defer st.Close()
	ctx := context.Background()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	busy := l.Addr().(*net.TCPAddr).Port
	// A base just below a port in use, so the counter must step over it.
	svc.cfg.Ports.Base = busy - 1
	if !portFree(busy - 1) {
		t.Skipf("port %d in use", busy-1)
	}
	p1, err := svc.takePort(ctx, 0)
	if err != nil || p1 != busy-1 {
		t.Fatalf("first port %d %v, want %d", p1, err, busy-1)
	}
	if err := st.PutService(ctx, "host:x", model.Service{Component: "a", Port: p1, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	p2, err := svc.takePort(ctx, 0)
	if err != nil || p2 == p1 || p2 == busy || p2 < svc.cfg.Ports.Base {
		t.Fatalf("second port %d %v (base %d, busy %d)", p2, err, svc.cfg.Ports.Base, busy)
	}
	if v, ok, _ := st.Counter(ctx, portCounter); !ok || v != p2 {
		t.Fatalf("counter %d %v, want %d", v, ok, p2)
	}
	// A recipe's port inside the range and free is honoured; one held is not.
	if p, _ := svc.takePort(ctx, p2+5); p != p2+5 {
		t.Fatalf("requested %d, got %d", p2+5, p)
	}
	if p, _ := svc.takePort(ctx, p1); p == p1 {
		t.Fatalf("requested held port %d and got it", p1)
	}
	// Below the base is outside the range.
	if p, _ := svc.takePort(ctx, 80); p == 80 {
		t.Fatal("port 80 handed out")
	}
}

// End to end on a private tmux server and a throwaway labelled Postgres
// container: up opens a window per service on its own port with the
// databases and their templates made, the rows show ready, values stay out
// of the store and the events, and down removes the windows and rows and
// stops the container.
func TestWorkspaceUpDown(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not installed")
	}
	if exec.Command("docker", "image", "inspect", pgImage).Run() != nil {
		t.Skipf("image %s not present; docker pull %s", pgImage, pgImage)
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	srv := testServer(t)
	ctx := context.Background()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	home := filepath.Join(dir, "home")
	oldHome := userHome
	userHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHome = oldHome })
	const secret = "s3cr3t-value-never-stored"
	if err := os.MkdirAll(filepath.Join(home, ".config/egdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config/egdir/env"), []byte("EG_TEST_TOKEN="+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "main", "home", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.cfg.Paths.Database = filepath.Join(dir, "eg.db")
	svc.cfg.Ports.Base = 47100
	name := fmt.Sprintf("egtest-%d", time.Now().UnixNano()%1_000_000)
	db := dbContainer(name)
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", db).Run()
		_ = exec.Command("docker", "volume", "rm", db).Run()
	})
	svc.Reconcile(ctx)
	w, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: name, Dir: filepath.Join(dir, "work", name),
		Repos: []string{bareRepo(t, dir, "api"), bareRepo(t, dir, "web")}})
	if perr != nil {
		t.Fatal(perr)
	}
	recipe := map[string]any{
		"version": 1, "name": name, "image": "unused", "databases": []string{"app", "app_test"},
		"components": map[string]any{
			"api": map[string]any{
				"setup": `printf %s "$TOKEN" > got-token; printf %s "$DATABASE_URL" > got-url`,
				"run":   `exec python3 -m http.server "$PORT" --bind 127.0.0.1`, "ready": "/", "port": 47100,
				"env": map[string]string{"DATABASE_URL": "${DB_URL_app}", "TOKEN": "${EG_TEST_TOKEN}"},
			},
			"web": map[string]any{
				"run": `exec python3 -m http.server "$PORT" --bind 127.0.0.1`, "ready": "/",
				"env": map[string]string{"TEST_URL": "${DB_URL_app_test}"},
			},
		},
	}
	data, _ := json.Marshal(recipe)
	if err := os.WriteFile(filepath.Join(w.Location, RecipeFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	sub, _, _ := svc.hub.Subscribe(0)

	w, perr = svc.UpWorkspace(ctx, proto.WorkspaceUpParams{WorkspaceRef: proto.WorkspaceRef{Workspace: name}, Wait: 60})
	if perr != nil {
		t.Fatal(perr)
	}
	byName := map[string]model.Service{}
	for _, s := range w.Services {
		byName[s.Component] = s
	}
	api, web, pg := byName["api"], byName["web"], byName[dbRow]
	if len(w.Services) != 3 || !api.Ready || !web.Ready || !pg.Ready {
		t.Fatalf("services after up: %+v", w.Services)
	}
	if api.Port == web.Port || api.Port == pg.Port || web.Port == pg.Port || web.Port < 47100 || pg.Port < 47100 {
		t.Fatalf("ports: api %d web %d db %d", api.Port, web.Port, pg.Port)
	}
	// Two windows named after the components, marked as services, not agents.
	out, err := (srv).Display(ctx, "="+name+":api", "#{window_name} #{@eg_service}")
	if err != nil || out != "api api" {
		t.Fatalf("api window: %q %v", out, err)
	}
	svc.Reconcile(ctx)
	for _, n := range []string{"api", "web"} {
		if a, perr := svc.Agent(name + "/" + n); perr == nil {
			t.Fatalf("service window %s listed as an agent: %+v", n, a)
		}
	}
	// The databases and their templates, on the labelled container.
	label, _ := exec.Command("docker", "container", "inspect", "-f", `{{index .Config.Labels "dev.egdir.workspace"}}`, db).Output()
	if strings.TrimSpace(string(label)) != labelValue(name) {
		t.Fatalf("container label %q", label)
	}
	dbs, err := exec.Command("docker", "exec", db, "psql", "-U", pgUser, "-d", "postgres", "-XAtc", "SELECT datname FROM pg_database ORDER BY 1").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"app", "app_test", "app_template", "app_test_template"} {
		if !strings.Contains("\n"+string(dbs), "\n"+want+"\n") {
			t.Fatalf("databases %q lack %s", dbs, want)
		}
	}
	// Setup ran with the env, the secret filled from ~/.config/egdir/env.
	got, _ := os.ReadFile(filepath.Join(w.Location, "api", "got-token"))
	gotURL, _ := os.ReadFile(filepath.Join(w.Location, "api", "got-url"))
	if string(got) != secret || !strings.HasPrefix(string(gotURL), "postgresql://workspace:") || !strings.HasSuffix(string(gotURL), ":"+strconv.Itoa(pg.Port)+"/app") {
		t.Fatalf("setup saw token %q url %q", got, gotURL)
	}
	// Values in neither the store nor the events.
	for _, f := range []string{"eg.db", "eg.db-wal"} {
		if b, _ := os.ReadFile(filepath.Join(dir, f)); strings.Contains(string(b), secret) {
			t.Fatalf("%s holds the secret", f)
		}
	}
	for _, ev := range drain(sub) {
		b, _ := json.Marshal(ev)
		if strings.Contains(string(b), secret) || strings.Contains(string(b), "postgresql://") {
			t.Fatalf("event carries a value: %s", b)
		}
	}
	if fi, err := os.Stat(svc.envPath(name, "api")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("env file: %v %v", fi, err)
	}

	// Up again starts nothing new.
	w2, perr := svc.UpWorkspace(ctx, proto.WorkspaceUpParams{WorkspaceRef: proto.WorkspaceRef{Workspace: name}, Wait: 30})
	if perr != nil {
		t.Fatal(perr)
	}
	for _, s := range w2.Services {
		if s.Port != byName[s.Component].Port || s.Window != byName[s.Component].Window {
			t.Fatalf("second up moved %s: %+v, was %+v", s.Component, s, byName[s.Component])
		}
	}

	// Down one, then all.
	w, perr = svc.DownWorkspace(ctx, proto.WorkspaceDownParams{WorkspaceRef: proto.WorkspaceRef{Workspace: name}, Components: []string{"web"}})
	if perr != nil || len(w.Services) != 2 {
		t.Fatalf("down web: %v %+v", perr, w.Services)
	}
	w, perr = svc.DownWorkspace(ctx, proto.WorkspaceDownParams{WorkspaceRef: proto.WorkspaceRef{Workspace: name}})
	if perr != nil || len(w.Services) != 0 {
		t.Fatalf("down: %v %+v", perr, w.Services)
	}
	if rows, _ := st.Services(ctx); len(rows) != 0 {
		t.Fatalf("rows after down: %+v", rows)
	}
	wins, _ := srv.Display(ctx, "="+name+":", "#{session_windows}")
	if wins != "1" {
		t.Fatalf("windows after down: %s", wins)
	}
	if state, _ := containerState(ctx, db); state == "running" {
		t.Fatalf("container still running after down")
	}
	if _, err := os.Stat(svc.envPath(name, "api")); !os.IsNotExist(err) {
		t.Fatalf("env file kept after down: %v", err)
	}

	// rm removes the container and keeps the volume.
	if rm, perr := svc.RemoveWorkspace(ctx, proto.WorkspaceRef{Workspace: name}); perr != nil || rm.Volume != db {
		t.Fatalf("rm: %v, volume %q", perr, rm.Volume)
	}
	if state, _ := containerState(ctx, db); state != "" {
		t.Fatalf("container after rm: %s", state)
	}
	if exec.Command("docker", "volume", "inspect", db).Run() != nil {
		t.Fatal("volume gone after rm")
	}
}

func drain(sub *Sub) []proto.Event {
	var out []proto.Event
	for {
		select {
		case ev := <-sub.C:
			out = append(out, ev)
		default:
			return out
		}
	}
}
