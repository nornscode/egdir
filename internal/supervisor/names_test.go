package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
)

func TestValidWindowName(t *testing.T) {
	for name, want := range map[string]bool{
		"claude": true, "fix/claude": true, "fix/claude-2": true, "fix-sh": true,
		"": false, "a b": false, "a:b": false, "a.b": false, "/claude": false, "fix/": false, "a/b/c": false,
	} {
		if got := validWindowName(name); got != want {
			t.Errorf("validWindowName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestHookFileName(t *testing.T) {
	for window, want := range map[string]string{"claude": "claude", "fix/claude": "fix%2Fclaude", "100%/x": "100%25%2Fx"} {
		if got := hookFileName(window); got != want {
			t.Errorf("hookFileName(%q) = %q, want %q", window, got, want)
		}
	}
}

// A thread's windows are named for what they are, in tmux and in eg: the
// agent fix/agent, a second fix/agent-2, the shell fix/shell. Each resolves
// bare, qualified with its workspace by '/' or ':', and the thread's name
// still reaches its agent while it has one.
func TestThreadWindowsAreNamedForWhatTheyAre(t *testing.T) {
	srv, svc, st, _ := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	first := agentNamed(t, svc, "main/fix/agent")
	if first.ThreadID != v.ID || first.Lifecycle != model.LifecycleLive {
		t.Fatalf("thread's agent: %+v", first)
	}
	for _, ref := range []string{"fix/agent", "main/fix/agent", "main:fix/agent", "fix", "main/fix", first.ID} {
		if a, perr := svc.Agent(ref); perr != nil || a.ID != first.ID {
			t.Fatalf("%s resolves to %+v (%v), want %s", ref, a.Agent, perr, first.ID)
		}
	}
	second, perr := svc.launchInThread(ctx, proto.LaunchParams{Thread: "fix", Profile: "agent"})
	if perr != nil || second.Name != "fix/agent-2" {
		t.Fatalf("second agent: %v %+v", perr, second)
	}
	sh, perr := svc.ThreadShell(ctx, proto.ThreadShellParams{ThreadRef: proto.ThreadRef{Thread: "fix"}})
	if perr != nil || sh.Name != "fix/shell" {
		t.Fatalf("shell: %v %+v", perr, sh)
	}
	// Two agents: the thread's name no longer picks one, and says which.
	if _, perr := svc.Agent("fix"); perr == nil || !strings.Contains(perr.Message, "main/fix/agent, main/fix/agent-2") {
		t.Fatalf("fix with two agents: %v", perr)
	}
	// tmux's window list says the same names eg does.
	out, err := tmux.ExecRunner{}.Run(ctx, srv.Argv("list-windows", "-t", "=main:", "-F", "#{window_name}"))
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Fields(out)
	sort.Strings(names)
	if got := strings.Join(names, " "); got != "fix/agent fix/agent-2 fix/shell home" {
		t.Fatalf("tmux windows: %s", got)
	}
	// A name with two slashes is no window's.
	if _, perr := svc.Launch(ctx, proto.LaunchParams{Workspace: "main", Name: "fix/agent/x", Profile: "agent"}); perr == nil || perr.Code != proto.ErrBadRequest {
		t.Fatalf("two slashes: %v", perr)
	}

	// The hook names its files with the slash encoded; a report read back
	// from one lands on the window, and forgetting the window drops it.
	at := time.Now().Truncate(time.Second).UTC()
	file := filepath.Join(svc.cfg.Paths.Events, "fix%2Fagent-2.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"window":"fix/agent-2","workspace":"main","event":"Notification","message":"Which file?","at":"` + at.Format(time.RFC3339) + `"}` + "\n"
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.pollHookFiles(ctx)
	if a := agentNamed(t, svc, "main/fix/agent-2"); a.Activity != model.ActivityWaiting {
		t.Fatalf("after its hook file: %s", a.Activity)
	}
	svc.mu.Lock()
	svc.removeHookFiles(svc.agents[second.ID], "main")
	svc.mu.Unlock()
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("hook file kept: %v", err)
	}
}

// A thread opened before windows were named for what they are keeps its
// names: its agent <thread> and its shell <thread>-sh resolve, s finds the
// old shell rather than opening a second, and a review comment never goes
// to the shell.
func TestOldThreadNamesStillResolve(t *testing.T) {
	srv, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "old", Projects: []string{"demo"}})
	if perr != nil {
		t.Fatal(perr)
	}
	// Rename what it opened to the names it would have had.
	sh := agentNamed(t, svc, "main/old/shell")
	if err := srv.RenameWindow(ctx, sh.WindowID, "old-sh"); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(dir, "threads", "old", "demo")
	if _, err := srv.NewWindow(ctx, "main", "old", wt, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	svc.Reconcile(ctx)
	agent := agentNamed(t, svc, "main/old")
	if agent.ThreadID != v.ID {
		t.Fatalf("old agent: %+v", agent)
	}
	if a := agentNamed(t, svc, "old-sh"); a.ID != sh.ID {
		t.Fatalf("old shell: %+v", a)
	}
	again, perr := svc.ThreadShell(ctx, proto.ThreadShellParams{ThreadRef: proto.ThreadRef{Thread: "old"}})
	if perr != nil || again.ID != sh.ID {
		t.Fatalf("s on an old thread: %v %+v", perr, again)
	}
	svc.mu.Lock()
	to := svc.threadAgent(*svc.threads[v.ID])
	svc.mu.Unlock()
	if to == nil || to.ID != agent.ID {
		t.Fatalf("a comment goes to %+v", to)
	}
}
