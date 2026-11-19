package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

// End to end on a private tmux server and a throwaway labelled Postgres
// container: snapshot refreshes the template from live data and brings the
// workspace's service back on its port; two threads on one stack each serve
// the app on their own port with their own clone of the database; a thread
// whose service stops answering is failed; and closing one thread stops its
// services and drops its clone while the other keeps running.
func TestThreadServe(t *testing.T) {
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
	if _, err := srv.NewSession(ctx, "main", "home", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.cfg.Paths.Database = filepath.Join(dir, "eg.db")
	svc.cfg.Ports.Base = 47300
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
	// api writes the URL it was given where it serves, and keeps a shell
	// when its server ends (no exec), so a stopped server leaves the window.
	recipe := map[string]any{
		"version": 1, "name": name, "image": "unused", "databases": []string{"app"},
		"components": map[string]any{
			"api": map[string]any{
				"setup": "touch setup-ran",
				"run":   `printf %s "$DATABASE_URL" > url; python3 -m http.server "$PORT" --bind 127.0.0.1`, "ready": "/url",
				"env": map[string]string{"DATABASE_URL": "${DB_URL_app}"},
			},
			"web": map[string]any{"run": `exec python3 -m http.server "$PORT" --bind 127.0.0.1`, "ready": "/"},
		},
	}
	data, _ := json.Marshal(recipe)
	if err := os.WriteFile(filepath.Join(w.Location, RecipeFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	psql := func(dbname, sql string) string {
		t.Helper()
		out, err := exec.Command("docker", "exec", db, "psql", "-U", pgUser, "-d", dbname, "-XAtqc", sql).CombinedOutput()
		if err != nil {
			t.Fatalf("psql %s %q: %v %s", dbname, sql, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	databases := func() string { return "\n" + psql("postgres", "SELECT datname FROM pg_database ORDER BY 1") + "\n" }
	rows := func(w model.Workspace, threadID string) map[string]model.Service {
		out := map[string]model.Service{}
		for _, s := range w.Services {
			if s.ThreadID == threadID {
				out[s.Component] = s
			}
		}
		return out
	}
	get := func(port int, path string) string {
		resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + path)
		if err != nil {
			return "error: " + err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}

	w, perr = svc.UpWorkspace(ctx, proto.WorkspaceUpParams{WorkspaceRef: proto.WorkspaceRef{Workspace: name}, Wait: 60})
	if perr != nil {
		t.Fatal(perr)
	}
	own := rows(w, "")
	if !own["api"].Ready || !own["web"].Ready {
		t.Fatalf("up: %+v", w.Services)
	}

	// Live data the template lacks, until a snapshot.
	psql("app", "CREATE TABLE seeded(x int); INSERT INTO seeded VALUES (42)")
	if got := psql("app_template", "SELECT count(*) FROM pg_tables WHERE tablename = 'seeded'"); got != "0" {
		t.Fatalf("template has the table before snapshot: %s", got)
	}
	w, perr = svc.SnapshotWorkspace(ctx, proto.WorkspaceSnapshotParams{WorkspaceRef: proto.WorkspaceRef{Workspace: name}})
	if perr != nil {
		t.Fatal(perr)
	}
	if got := psql("app_template", "SELECT x FROM seeded"); got != "42" {
		t.Fatalf("template after snapshot: %q", got)
	}
	after := rows(w, "")
	if after["api"].Port != own["api"].Port || after["api"].Window == own["api"].Window || !after["api"].Ready || !after["web"].Ready {
		t.Fatalf("snapshot: services %+v, before %+v", after, own)
	}
	if strings.Contains(databases(), "\napp_template_new\n") {
		t.Fatal("snapshot left its scratch copy")
	}

	// Two threads on the stack.
	for _, n := range []string{"t1", "t2"} {
		if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Workspace: name, Name: n, Profile: "sleeper"}); perr != nil {
			t.Fatal(perr)
		}
	}
	threadID := func(n string) string {
		ths, _ := svc.Threads(ctx)
		for _, th := range ths {
			if th.Name == n && th.Workspace == name && th.Open() {
				return th.ID
			}
		}
		t.Fatalf("no open thread %s", n)
		return ""
	}
	view := func(n string) proto.ThreadView {
		ths, _ := svc.Threads(ctx)
		for _, th := range ths {
			if th.Name == n && th.Workspace == name && th.Open() {
				return th
			}
		}
		t.Fatalf("no open thread %s", n)
		return proto.ThreadView{}
	}
	t1, t2 := threadID("t1"), threadID("t2")

	if _, perr := svc.ThreadServe(ctx, proto.ThreadServeParams{ThreadRef: proto.ThreadRef{Thread: name + "/t1"}, Components: []string{"nope"}}); perr == nil {
		t.Fatal("serve of an unknown component worked")
	}
	if _, perr = svc.ThreadServe(ctx, proto.ThreadServeParams{ThreadRef: proto.ThreadRef{Thread: name + "/t1"}, Wait: 60}); perr != nil {
		t.Fatal(perr)
	}
	w, perr = svc.ThreadServe(ctx, proto.ThreadServeParams{ThreadRef: proto.ThreadRef{Thread: name + "/t2"}, Components: []string{"api"}, Wait: 60})
	if perr != nil {
		t.Fatal(perr)
	}
	r1, r2, mine := rows(w, t1), rows(w, t2), rows(w, "")
	if len(r1) != 2 || len(r2) != 1 || !r1["api"].Ready || !r1["web"].Ready || !r2["api"].Ready {
		t.Fatalf("thread rows: t1 %+v t2 %+v", r1, r2)
	}
	ports := map[int]string{}
	for label, p := range map[string]int{"ws api": mine["api"].Port, "ws web": mine["web"].Port, "ws db": mine[dbRow].Port,
		"t1 api": r1["api"].Port, "t1 web": r1["web"].Port, "t2 api": r2["api"].Port} {
		if other, dup := ports[p]; dup {
			t.Fatalf("%s and %s share port %d", label, other, p)
		}
		ports[p] = label
	}
	// Each copy runs in its thread's worktree, in its own window, on its own clone.
	for n, r := range map[string]model.Service{"t1": r1["api"], "t2": r2["api"]} {
		out, err := srv.Display(ctx, r.Window, "#{window_name} #{@eg_service} #{pane_current_path}")
		if want := n + "-api api " + filepath.Join(w.Location, "threads", n, "api"); err != nil || out != want {
			t.Fatalf("%s window: %q %v, want %q", n, out, err, want)
		}
		if url := get(r.Port, "/url"); !strings.HasSuffix(url, "/app_"+n) {
			t.Fatalf("%s's api has DATABASE_URL %q", n, url)
		}
		if _, err := os.Stat(filepath.Join(w.Location, "threads", n, "api", "setup-ran")); !os.IsNotExist(err) {
			t.Fatalf("serve ran setup in %s: %v", n, err)
		}
		if got := psql("app_"+n, "SELECT x FROM seeded"); got != "42" {
			t.Fatalf("clone app_%s: %q", n, got)
		}
	}
	if url := get(mine["api"].Port, "/url"); !strings.HasSuffix(url, "/app") {
		t.Fatalf("workspace api moved off app: %q", url)
	}
	// A thread's copy changes its clone and nobody else's.
	psql("app_t1", "INSERT INTO seeded VALUES (1)")
	if got := psql("app_t2", "SELECT count(*) FROM seeded"); got != "1" {
		t.Fatalf("t2's clone saw t1's write: %s", got)
	}
	svc.Reconcile(ctx)
	if a, perr := svc.Agent(name + "/t1-api"); perr == nil {
		t.Fatalf("service window listed as an agent: %+v", a)
	}
	if v := view("t2"); v.Activity == model.ActivityFailed || len(v.FailedServices) > 0 {
		t.Fatalf("t2 failed while serving: %+v", v)
	}
	// Serving again starts nothing new.
	w, perr = svc.ThreadServe(ctx, proto.ThreadServeParams{ThreadRef: proto.ThreadRef{Thread: t1}, Wait: 10})
	if perr != nil || rows(w, t1)["api"].Window != r1["api"].Window {
		t.Fatalf("second serve: %v %+v", perr, rows(w, t1))
	}

	// t2's server stops; its window stays with a shell. The thread is failed.
	if _, err := runner.Run(ctx, srv.Argv("send-keys", "-t", r2["api"].Window, "C-c")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		svc.Reconcile(ctx)
		v := view("t2")
		if v.Activity == model.ActivityFailed && v.Attention == model.AttentionFailed && len(v.FailedServices) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("t2 after its server stopped: %+v; services %+v", v, workspaceNamed(t, svc, name).Services)
		}
		time.Sleep(300 * time.Millisecond)
	}

	// Closing t1 stops its copies and drops its clone; t2 and the workspace keep theirs.
	if _, perr := svc.ThreadArchive(ctx, proto.ThreadArchiveParams{ThreadRef: proto.ThreadRef{Thread: t1}}); perr != nil {
		t.Fatal(perr)
	}
	svc.Reconcile(ctx)
	w = workspaceNamed(t, svc, name)
	if len(rows(w, t1)) != 0 || len(rows(w, t2)) != 1 || !rows(w, "")["api"].Ready {
		t.Fatalf("after close t1: %+v", w.Services)
	}
	for _, win := range []string{r1["api"].Window, r1["web"].Window} {
		if out, _ := srv.Display(ctx, "="+name+":", "#{W:#{window_id} }"); strings.Contains(out, win+" ") {
			t.Fatalf("t1's window %s still open: %s", win, out)
		}
	}
	if dbs := databases(); strings.Contains(dbs, "\napp_t1\n") || !strings.Contains(dbs, "\napp_t2\n") || !strings.Contains(dbs, "\napp\n") {
		t.Fatalf("databases after close t1: %q", dbs)
	}
	if _, err := os.Stat(svc.clonesPath(name, t1)); !os.IsNotExist(err) {
		t.Fatalf("t1's clone list kept: %v", err)
	}
	if out, _ := srv.Display(ctx, r2["api"].Window, "#{window_name}"); out != "t2-api" {
		t.Fatalf("t2's window after close t1: %q", out)
	}

	// down keeps the Postgres while t2 owns a copy. t2's directory then
	// vanishes: the reconcile that closes it stops its copy and drops its
	// clone, as thread archive does.
	if _, perr := svc.DownWorkspace(ctx, proto.WorkspaceDownParams{WorkspaceRef: proto.WorkspaceRef{Workspace: name}}); perr != nil {
		t.Fatal(perr)
	}
	if state, _ := containerState(ctx, db); state != "running" {
		t.Fatalf("Postgres %s while t2 serves", state)
	}
	if err := os.RemoveAll(filepath.Join(w.Location, "threads", "t2")); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	ths, _ := svc.Threads(ctx)
	for _, th := range ths {
		if th.ID == t2 && th.Open() {
			t.Fatal("t2 open after its directory went")
		}
	}
	if strings.Contains(databases(), "\napp_t2\n") {
		t.Fatal("app_t2 kept after t2's directory went")
	}
	if out, _ := srv.Display(ctx, "="+name+":", "#{W:#{window_id} }"); strings.Contains(out, r2["api"].Window+" ") {
		t.Fatalf("t2's window %s still open: %s", r2["api"].Window, out)
	}
	if _, err := os.Stat(svc.clonesPath(name, t2)); !os.IsNotExist(err) {
		t.Fatalf("t2's clone list kept: %v", err)
	}
	if all, _ := st.Services(ctx); len(all) != 1 || all[0].Component != dbRow {
		t.Fatalf("rows at the end: %+v", all)
	}
}

// Enter on a service row: focus on a service's window hands the client to
// it, and a window that is no service of the workspace is refused.
func TestFocusServiceWindow(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	if _, err := srv.NewSession(ctx, "main", "home", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)
	w, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "fx", Dir: filepath.Join(dir, "work", "fx")})
	if perr != nil {
		t.Fatal(perr)
	}
	id, err := srv.NewWindow(ctx, w.Session, "t1-api", dir, "sleep 300", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.SetWindowOption(ctx, id, serviceOpt, "api")
	if err := st.PutService(ctx, w.ID, model.Service{Component: "api", ThreadID: "th-x", Port: 47999, Window: id, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	svc.refreshServices(ctx, w.ID)
	res, perr := svc.Focus(ctx, proto.FocusParams{Workspace: "fx", Window: id})
	if perr != nil {
		t.Fatal(perr)
	}
	if res.Switched || len(res.Argv) == 0 || res.Target != "fx:t1-api" {
		t.Fatalf("focus: %+v", res)
	}
	viewer := res.Session
	if out, err := srv.Display(ctx, viewer+":", "#{window_id}"); err != nil || out != id {
		t.Fatalf("viewer %s is on %q %v, want %s", viewer, out, err, id)
	}
	if _, perr := svc.Focus(ctx, proto.FocusParams{Workspace: "fx", Window: "@99999"}); perr == nil {
		t.Fatal("focus on a window that is no service worked")
	}
}
