package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// s on a thread: its shell opens once in the first worktree, and is found
// again after that; it carries the ports and database URLs of the services
// the thread owns, as thread serve wrote them.
func TestThreadShellOpensOnceWithTheThreadsServices(t *testing.T) {
	_, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	sh, perr := svc.ThreadShell(ctx, proto.ThreadShellParams{ThreadRef: proto.ThreadRef{Thread: "fix"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if sh.Name != "fix/shell" || sh.Dir != filepath.Join(dir, "threads", "fix", "demo") || sh.ThreadID != v.ID {
		t.Fatalf("shell: %+v", sh)
	}
	again, perr := svc.ThreadShell(ctx, proto.ThreadShellParams{ThreadRef: proto.ThreadRef{Thread: "main/fix"}})
	if perr != nil || again.ID != sh.ID {
		t.Fatalf("s again should find the same window: %v %+v", perr, again)
	}
	if got := threadNamed(t, svc, "fix"); got.Agents != 2 {
		t.Fatalf("windows in the thread: %d", got.Agents)
	}

	// The thread owns one service with a cloned database: its shell gets
	// what the service got, its port twice over, and the clone's URL.
	w := workspaceNamed(t, svc, "main")
	w.Location = dir
	if err := os.WriteFile(filepath.Join(dir, RecipeFile), []byte(`{"version": 1, "name": "main", "image": "x", "databases": ["app"], "components": {"api": {"run": "serve", "port": 4001}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	row := model.Service{Component: "api", ThreadID: v.ID, Port: 4107}
	svc.mu.Lock()
	svc.workspaces[w.ID].Services = []model.Service{row, {Component: "api", Port: 4001}}
	svc.mu.Unlock()
	if err := os.MkdirAll(svc.servicesDir(w.Name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeEnvFile(svc.rowEnvPath(w.Name, row), map[string]string{"PORT": "4107", "DB_HOST": "127.0.0.1", "DB_PORT": "5544", "DB_USER": "egdir", "DB_PASSWORD": "pw", "DATABASE_URL": "postgresql://x"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(svc.clonesPath(w.Name, v.ID), []byte("app_fix\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := svc.threadShellEnv(w, *svc.threads[v.ID])
	want := map[string]string{"PORT": "4107", "PORT_API": "4107", "DB_HOST": "127.0.0.1", "DATABASE_URL": "postgresql://x",
		"DB_URL_app": "postgresql://egdir:pw@127.0.0.1:5544/app_fix"}
	for k, val := range want {
		if env[k] != val {
			t.Fatalf("%s = %q, want %q (all: %v)", k, env[k], val, env)
		}
	}
	// A thread that owns nothing borrows; its shell gets nothing extra.
	if env := svc.threadShellEnv(w, model.Thread{ID: "th_other", Name: "other"}); len(env) != 0 {
		t.Fatalf("a thread owning no services: %v", env)
	}
}
