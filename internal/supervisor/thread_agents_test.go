package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// A thread made from a name alone opens with its shell and no agent; agents
// come into it one at a time, each named <thread>/<profile>, and its state rolls
// up over all of them. Resume brings every one back; close ends them all.
func TestThreadOpensEmptyAndTakesAgents(t *testing.T) {
	srv, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	wt := filepath.Join(dir, "threads", "tidy", "demo")

	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "tidy", Projects: []string{"demo"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if v.Agents != 1 {
		t.Fatalf("an empty thread has its shell and nothing else: %+v", v)
	}
	sh, perr := svc.Agent("main/tidy/shell")
	if perr != nil || sh.ThreadID != v.ID || sh.Dir != wt || sh.Profile != "" {
		t.Fatalf("shell: %v %+v", perr, sh)
	}
	if a, perr := svc.Agent("main/tidy"); perr == nil && a.Lifecycle != model.LifecycleGone {
		t.Fatalf("an empty thread launched an agent: %+v", a)
	}

	// An agent outside any thread is refused off main; in a thread it is named for it.
	svc.cfg.Defaults.Profile = "agent"
	if perr := svc.launchOutsideThread(proto.LaunchParams{Workspace: "main", Name: "loose"}); perr != nil {
		t.Fatalf("main keeps launching outside threads: %v", perr)
	}
	svc.mu.Lock()
	svc.workspaces["stack"] = &model.Workspace{ID: "stack", Name: "stack", Kind: "host"}
	svc.mu.Unlock()
	if perr := svc.launchOutsideThread(proto.LaunchParams{Workspace: "stack", Name: "loose"}); perr == nil || !strings.Contains(perr.Message, "eg launch THREAD") {
		t.Fatalf("an agent outside a thread off main: %v", perr)
	}
	for _, p := range []proto.LaunchParams{{Workspace: "stack", Name: "sh", Profile: "shell"}, {Workspace: "stack", Name: "loose", Resume: true}} {
		if perr := svc.launchOutsideThread(p); perr != nil {
			t.Fatalf("%+v refused: %v", p, perr)
		}
	}
	svc.mu.Lock()
	delete(svc.workspaces, "stack")
	svc.mu.Unlock()
	first, perr := svc.launchInThread(ctx, proto.LaunchParams{Thread: "tidy", Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	second, perr := svc.launchInThread(ctx, proto.LaunchParams{Thread: "main/tidy", Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	if first.Name != "tidy/agent" || second.Name != "tidy/agent-2" || first.Dir != wt || second.Dir != wt || first.ThreadID != v.ID || second.ThreadID != v.ID {
		t.Fatalf("agents: %+v / %+v", first, second)
	}
	if got := threadNamed(t, svc, "tidy"); got.Agents != 3 {
		t.Fatalf("windows in the thread: %d, want 3", got.Agents)
	}
	// The worst state wins: the second agent asking makes the thread wait.
	at := time.Now().Truncate(time.Second)
	_ = svc.Report(ctx, proto.ReportParams{Window: "tidy/agent", Event: "UserPromptSubmit", At: at})
	_ = svc.Report(ctx, proto.ReportParams{Window: "tidy/agent-2", Event: "Notification", Message: "Which file?", SessionID: "s-2", At: at.Add(time.Second)})
	_ = svc.Report(ctx, proto.ReportParams{Window: "tidy/agent", Event: "Stop", SessionID: "s-1", At: at.Add(2 * time.Second)})
	if got := threadNamed(t, svc, "tidy"); got.Activity != model.ActivityWaiting || got.Attention != model.AttentionWaiting {
		t.Fatalf("rolled up: %s %s", got.Activity, got.Attention)
	}

	// Their windows go (the session ends); resume brings back both agents, not the shell twice.
	resumed := filepath.Join(dir, "resumed")
	p := svc.cfg.Profiles["agent"]
	p.ResumeSession = []string{"sh", "-c", "echo {session} >> " + resumed + "; exec sleep 300"}
	svc.cfg.Profiles["agent"] = p
	for _, name := range []string{"tidy/agent", "tidy/agent-2", "tidy/shell"} {
		a, _ := svc.Agent("main/" + name)
		if err := srv.KillWindow(ctx, a.WindowID); err != nil {
			t.Fatal(err)
		}
	}
	svc.Reconcile(ctx)
	if _, perr := svc.ThreadResume(ctx, proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: "tidy"}}); perr != nil {
		t.Fatal(perr)
	}
	for _, name := range []string{"tidy/agent", "tidy/agent-2"} {
		if a, _ := svc.Agent("main/" + name); a.Lifecycle != model.LifecycleLive || a.ThreadID != v.ID {
			t.Fatalf("%s after resume: %+v", name, a)
		}
	}
	waitFile(t, resumed, "s-1\n", "s-2\n")

	closed, perr := svc.ThreadArchive(ctx, proto.ThreadArchiveParams{ThreadRef: proto.ThreadRef{Thread: "tidy"}})
	if perr != nil || closed.Open() {
		t.Fatalf("close: %v %+v", perr, closed)
	}
	if ids, _ := srv.WindowIDs(ctx, "main"); len(ids) != 1 {
		t.Fatalf("windows left after close: %v", ids)
	}
}

// A thread that never had an agent resumes as its shell.
func TestEmptyThreadResumesItsShell(t *testing.T) {
	srv, svc, st, _ := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "bare", Projects: []string{"demo"}}); perr != nil {
		t.Fatal(perr)
	}
	sh, _ := svc.Agent("main/bare/shell")
	if err := srv.KillWindow(ctx, sh.WindowID); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	if _, perr := svc.ThreadResume(ctx, proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: "bare"}}); perr != nil {
		t.Fatal(perr)
	}
	if sh, _ = svc.Agent("main/bare/shell"); sh.Lifecycle == model.LifecycleGone {
		t.Fatalf("shell after resume: %+v", sh)
	}
	if a, perr := svc.Agent("main/bare"); perr == nil && a.Lifecycle != model.LifecycleGone {
		t.Fatalf("resume launched an agent it never had: %+v", a)
	}
}

// waitFile waits until path holds every line in want, in any order.
func waitFile(t *testing.T, path string, want ...string) {
	t.Helper()
	var got string
	for i := 0; i < 50; i++ {
		got = readFile(path)
		ok := true
		for _, w := range want {
			ok = ok && strings.Contains(got, w)
		}
		if ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s holds %q, want %q", path, got, want)
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// A model chosen in the launcher reaches the agent as --model, before its
// first message, from agent.launch and from thread.new alike; none passes
// nothing.
func TestLaunchPassesTheModel(t *testing.T) {
	_, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	argv := filepath.Join(dir, "argv")
	svc.cfg.Profiles["rec"] = config.Profile{Command: []string{"sh", "-c", `echo "[$*]" >> ` + argv + `; exec sleep 300`, "sh"}}
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "pick", Projects: []string{"demo"}, Profile: "rec", Model: "claude-fable-5-2", Message: "hello there"}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc.launchInThread(ctx, proto.LaunchParams{Thread: "pick", Profile: "rec", Model: "claude-opus-5-5"}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc.launchInThread(ctx, proto.LaunchParams{Thread: "pick", Profile: "rec"}); perr != nil {
		t.Fatal(perr)
	}
	waitFile(t, argv, "[--model claude-fable-5-2 hello there]", "[--model claude-opus-5-5]", "[]")
	if _, perr := svc.launchInThread(ctx, proto.LaunchParams{Thread: "pick", Profile: "shell", Model: "x"}); perr == nil || !strings.Contains(perr.Message, "--model") {
		t.Fatalf("a model for a shell: %v", perr)
	}
}
