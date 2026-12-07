package supervisor

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
)

// Thread tests run against the private tmux server and a real git repository
// in a temporary directory. The directory is resolved through its symlinks
// first, because tmux reports a pane's cwd as the real path and a thread's
// membership is that path.

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// threadFixture is a main session with one window, a project "demo" with one
// commit, and a service whose threads root and state live under dir.
func threadFixture(t *testing.T) (tmux.Server, *Service, *store.Store, string) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	srv := testServer(t)
	ctx := context.Background()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(dir, "projects", "demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, proj, "init", "-q", "-b", "main")
	gitIn(t, proj, "commit", "-q", "--allow-empty", "-m", "init")
	if _, err := srv.NewSession(ctx, "main", "home", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	svc.cfg.Paths.Threads = filepath.Join(dir, "threads")
	svc.cfg.Paths.Events = filepath.Join(dir, "state", "events")
	// An agent that stays up and ignores the first prompt handed to it as an argument.
	svc.cfg.Profiles["agent"] = config.Profile{Command: []string{"python3", "-c", "import time; time.sleep(300)"}}
	svc.Reconcile(ctx)
	return srv, svc, st, dir
}

func threadNamed(t *testing.T, svc *Service, name string) proto.ThreadView {
	t.Helper()
	for _, v := range svc.State().Threads {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("no thread %s in %+v", name, svc.State().Threads)
	return proto.ThreadView{}
}

func TestThreadOpensJoinsSettlesAndArchives(t *testing.T) {
	srv, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	proj := filepath.Join(dir, "projects", "demo")

	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix-login", Projects: []string{"demo"}, Profile: "agent", Message: "fix the login"})
	if perr != nil {
		t.Fatal(perr)
	}
	wt := filepath.Join(dir, "threads", "fix-login", "demo")
	if got := gitIn(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "fix-login" {
		t.Fatalf("worktree on %q, want fix-login", got)
	}
	if v.Dir != filepath.Join(dir, "threads", "fix-login") || len(v.Components) != 1 || v.Components[0] != "demo" || v.Branch != "fix-login" || v.Workspace != "main" {
		t.Fatalf("thread view: %+v", v)
	}
	if v.Agents != 1 {
		t.Fatalf("thread should have its agent at once, has %d", v.Agents)
	}
	statePath := filepath.Join(dir, "state", "threads", "fix-login.json")
	if data, err := os.ReadFile(statePath); err != nil || !strings.Contains(string(data), `"id":"`+v.ID+`"`) || strings.Contains(string(data), "closed_at") {
		t.Fatalf("state file: %v %s", err, data)
	}
	// The window runs in the worktree and belongs to the thread.
	a, perr := svc.Agent("main/fix-login")
	if perr != nil || a.ThreadID != v.ID || a.Dir != wt || a.Lifecycle != model.LifecycleLive {
		t.Fatalf("agent: %v %+v", perr, a)
	}
	// tmux names the pane's command from its foreground process, which is
	// the shell or tmux itself for the moment before the exec lands.
	for i := 0; i < 30; i++ {
		svc.Reconcile(ctx)
		if a, _ = svc.Agent("main/fix-login"); strings.HasPrefix(a.Command, "python3") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if a, _ = svc.Agent("main/fix-login"); a.ThreadID != v.ID || a.Dir != wt || a.Lifecycle != model.LifecycleLive || !strings.HasPrefix(a.Command, "python3") {
		t.Fatalf("agent after reconcile: %+v", a)
	}
	if home, _ := svc.Agent("main/home"); home.ThreadID != "" {
		t.Fatalf("a window outside the directory joined the thread: %+v", home)
	}

	// A permission ask: the PermissionRequest names the tool, the Notification that
	// follows carries the message, and the ask keeps both.
	at := time.Now().Truncate(time.Second)
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix-login/agent", Thread: v.ID, Event: "PermissionRequest", Tool: "Bash", ToolInput: "go test ./...", At: at})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix-login/agent", Event: "Notification", NotificationType: "permission_prompt", Message: "Claude needs your permission to use Bash", At: at.Add(time.Second)})
	a, _ = svc.Agent("main/fix-login/agent")
	if a.Ask == nil || a.Ask.Kind != "permission" || a.Ask.Tool != "Bash" || a.Ask.Input != "go test ./..." || a.Ask.Message != "Claude needs your permission to use Bash" {
		t.Fatalf("agent ask: %+v", a.Ask)
	}
	tv := threadNamed(t, svc, "fix-login")
	if tv.Activity != model.ActivityWaiting || tv.Attention != model.AttentionWaiting || tv.Waiting != "Claude needs your permission to use Bash" || tv.Ask == nil || tv.Ask.Kind != "permission" {
		t.Fatalf("thread while waiting: %+v ask %+v", tv, tv.Ask)
	}
	// A question with no tool is answered in the pane; a non-waiting report clears the ask.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix-login/agent", Event: "Stop", At: at.Add(2 * time.Second)})
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix-login/agent", Event: "Notification", Message: "Which approach?", At: at.Add(3 * time.Second)})
	if a, _ = svc.Agent("main/fix-login/agent"); a.Ask == nil || a.Ask.Kind != "question" || a.Ask.Tool != "" {
		t.Fatalf("question ask: %+v", a.Ask)
	}
	// AskUserQuestion comes as a PermissionRequest, but its answers are Claude's
	// own choices, so it is a question with the question as its message.
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix-login/agent", Event: "PermissionRequest", Tool: "AskUserQuestion", ToolInput: "Which kind of cleanup?", At: at.Add(3500 * time.Millisecond)})
	if a, _ = svc.Agent("main/fix-login/agent"); a.Ask == nil || a.Ask.Kind != "question" || a.Ask.Message != "Which kind of cleanup?" {
		t.Fatalf("AskUserQuestion ask: %+v", a.Ask)
	}
	_ = svc.Report(ctx, proto.ReportParams{Window: "fix-login/agent", Event: "Stop", At: at.Add(4 * time.Second)})
	a, _ = svc.Agent("main/fix-login/agent")
	tv = threadNamed(t, svc, "fix-login")
	if a.Ask != nil || tv.Ask != nil || tv.Waiting != "" || tv.Activity != model.ActivityIdle {
		t.Fatalf("after Stop: agent ask %+v thread %+v", a.Ask, tv)
	}

	// A window someone opens by hand inside the directory joins the thread.
	if _, err := srv.NewWindow(ctx, "main", "fix-login-sh", wt, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	svc.Reconcile(ctx)
	if sh, perr := svc.Agent("main/fix-login-sh"); perr != nil || sh.ThreadID != v.ID {
		t.Fatalf("hand-opened window: %v %+v", perr, sh)
	}
	if tv = threadNamed(t, svc, "fix-login"); tv.Agents != 2 {
		t.Fatalf("thread should count both windows, has %d", tv.Agents)
	}
	// Work on the branch survives the close.
	if err := os.WriteFile(filepath.Join(wt, "note.txt"), []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, wt, "add", "note.txt")
	gitIn(t, wt, "commit", "-q", "-m", "note")
	// Opening it again while open is refused; so is a second window of that name.
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix-login", Projects: []string{"demo"}, Profile: "agent"}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("reopening an open thread: %v", perr)
	}

	// Settling stops its windows and keeps its worktrees and state file.
	settled, perr := svc.ThreadSettle(ctx, proto.ThreadSettleParams{ThreadRef: proto.ThreadRef{Thread: "main/fix-login"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if !settled.Settled() || !settled.Open() || settled.Activity != model.ActivityDone || settled.Attention != model.AttentionNone || settled.Review {
		t.Fatalf("settled view: %+v", settled)
	}
	if ids, _ := srv.WindowIDs(ctx, "main"); len(ids) != 1 {
		t.Fatalf("thread windows left after settle: %v", ids)
	}
	if _, err := os.Stat(filepath.Join(wt, "note.txt")); err != nil {
		t.Fatalf("settle took the worktree: %v", err)
	}
	if data, err := os.ReadFile(statePath); err != nil || !strings.Contains(string(data), `"settled_at"`) {
		t.Fatalf("state file of a settled thread: %v %s", err, data)
	}
	if again, perr := svc.ThreadSettle(ctx, proto.ThreadSettleParams{ThreadRef: proto.ThreadRef{Thread: "fix-login"}}); perr != nil || !again.SettledAt.Equal(settled.SettledAt) {
		t.Fatalf("settling twice: %v %+v", perr, again)
	}
	// Resuming wakes it; settling again puts it back.
	if _, perr := svc.ThreadResume(ctx, proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: "fix-login"}}); perr != nil {
		t.Fatal(perr)
	}
	if tv = threadNamed(t, svc, "fix-login"); tv.Settled() {
		t.Fatalf("resume left it settled: %+v", tv)
	}
	if _, perr := svc.ThreadSettle(ctx, proto.ThreadSettleParams{ThreadRef: proto.ThreadRef{Thread: "fix-login"}}); perr != nil {
		t.Fatal(perr)
	}

	closed, perr := svc.ThreadArchive(ctx, proto.ThreadArchiveParams{ThreadRef: proto.ThreadRef{Thread: "main/fix-login"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if closed.ArchivedAt.IsZero() || closed.Open() || closed.Activity != model.ActivityDone || closed.Attention != model.AttentionNone {
		t.Fatalf("closed view: %+v", closed)
	}
	if _, err := os.Stat(filepath.Join(dir, "threads", "fix-login")); !os.IsNotExist(err) {
		t.Fatalf("thread directory still there: %v", err)
	}
	if out := gitIn(t, proj, "branch", "--list", "fix-login"); out == "" {
		t.Fatal("close deleted the branch")
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("state file still there: %v", err)
	}
	if ids, _ := srv.WindowIDs(ctx, "main"); len(ids) != 1 {
		t.Fatalf("thread windows left after close: %v", ids)
	}
	svc.Reconcile(ctx)
	// A closed thread leaves no gone agents behind; the thread keeps the session id.
	for _, name := range []string{"main/fix-login/agent", "main/fix-login-sh"} {
		if a, perr := svc.Agent(name); perr == nil {
			t.Fatalf("%s still recorded after close: %+v", name, a)
		}
	}
	if _, perr := svc.ThreadArchive(ctx, proto.ThreadArchiveParams{ThreadRef: proto.ThreadRef{Thread: "fix-login"}}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("closing twice: %v", perr)
	}

	// Reopening checks the branch out as it stands, in the same record.
	again, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix-login", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	if again.ID != v.ID || !again.Open() {
		t.Fatalf("reopened as %+v, want record %s open", again, v.ID)
	}
	if _, err := os.Stat(filepath.Join(wt, "note.txt")); err != nil {
		t.Fatalf("reopened worktree lacks the branch's work: %v", err)
	}
	if a, _ := svc.Agent("main/fix-login"); a.ThreadID != v.ID || a.Lifecycle != model.LifecycleLive {
		t.Fatalf("reopened agent: %+v", a)
	}
}

func TestThreadNewRefusals(t *testing.T) {
	_, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	proj := filepath.Join(dir, "projects", "demo")
	gitIn(t, proj, "branch", "taken")

	cases := []struct {
		p    proto.ThreadNewParams
		code string
	}{
		{proto.ThreadNewParams{Name: "a.b", Projects: []string{"demo"}}, proto.ErrBadRequest},
		{proto.ThreadNewParams{Name: "ok"}, proto.ErrBadRequest},                             // no project on main
		{proto.ThreadNewParams{Name: "ok", Projects: []string{"nope"}}, proto.ErrBadRequest}, // not a checkout
		{proto.ThreadNewParams{Name: "ok", Projects: []string{"demo"}, Profile: "x"}, proto.ErrBadRequest},
		{proto.ThreadNewParams{Name: "taken", Projects: []string{"demo"}}, proto.ErrUnavailable}, // someone else's branch
	}
	for _, c := range cases {
		if _, perr := svc.ThreadNew(ctx, c.p); perr == nil || perr.Code != c.code {
			t.Errorf("%+v: got %v, want %s", c.p, perr, c.code)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "threads")); len(entries) != 0 {
		t.Fatalf("refusals left directories: %v", entries)
	}
	if len(svc.State().Threads) != 0 {
		t.Fatalf("refusals left rows: %+v", svc.State().Threads)
	}
}

// A directory under the threads root is a thread whether or not eg made it,
// and a row whose directory is gone is closed: a restart reads both from disk.
func TestThreadsReconcileWithDirectories(t *testing.T) {
	srv, svc, st, dir := threadFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proj := filepath.Join(dir, "projects", "demo")

	gone, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "gone-soon", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	// By hand: a worktree in a new thread directory, and a window in it.
	byHand := filepath.Join(dir, "threads", "by-hand", "demo")
	gitIn(t, proj, "worktree", "add", byHand, "-B", "by-hand")
	if _, err := srv.NewWindow(ctx, "main", "by-hand", byHand, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	// By hand: the other thread's directory removed behind eg's back.
	gitIn(t, proj, "worktree", "remove", "--force", filepath.Join(gone.Dir, "demo"))
	if err := os.Remove(gone.Dir); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	st.Close()
	st2, err := store.Open(filepath.Join(dir, "eg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := New(svc.cfg, st2, log.New(os.Stderr, "test2 ", 0))
	svc2.cfg.Profiles["agent"] = svc.cfg.Profiles["agent"]
	if err := svc2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	found := threadNamed(t, svc2, "by-hand")
	if !found.Open() || found.Branch != "by-hand" || found.Dir != filepath.Dir(byHand) || len(found.Components) != 1 || found.Components[0] != "demo" || found.Agents != 1 {
		t.Fatalf("hand-made thread: %+v", found)
	}
	if a, perr := svc2.Agent("main/by-hand"); perr != nil || a.ThreadID != found.ID {
		t.Fatalf("window in the hand-made thread: %v %+v", perr, a)
	}
	if _, err := os.Stat(filepath.Join(dir, "state", "threads", "by-hand.json")); err != nil {
		t.Fatalf("state file for the found thread: %v", err)
	}
	closed := threadNamed(t, svc2, "gone-soon")
	if closed.Open() || closed.ID != gone.ID {
		t.Fatalf("thread without a directory should be closed: %+v", closed)
	}
	if _, err := os.Stat(filepath.Join(dir, "state", "threads", "gone-soon.json")); !os.IsNotExist(err) {
		t.Fatalf("state file of the closed thread: %v", err)
	}
	// Its window, still running in a deleted directory, is nobody's now.
	if a, _ := svc2.Agent("main/gone-soon"); a.ThreadID != "" {
		t.Fatalf("agent of the closed thread: %+v", a)
	}
	// The found thread archives like any other, and the branch stays.
	if _, perr := svc2.ThreadArchive(ctx, proto.ThreadArchiveParams{ThreadRef: proto.ThreadRef{Thread: found.ID}}); perr != nil {
		t.Fatal(perr)
	}
	if _, err := os.Stat(byHand); !os.IsNotExist(err) {
		t.Fatalf("worktree still there: %v", err)
	}
	if gitIn(t, proj, "branch", "--list", "by-hand") == "" {
		t.Fatal("branch lost on close")
	}
}

// A hook in a pane pulled onto a desk names eg's session as its workspace;
// the thread id it also sends decides, so the report reaches the agent and
// no stray record is made in the desk's session.
func TestReportFollowsTheThreadOverTheSession(t *testing.T) {
	srv, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix-login", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	if _, err := srv.NewSession(ctx, "desk", "eg", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	if perr := svc.Report(ctx, proto.ReportParams{Workspace: "desk", Window: "fix-login", Thread: v.ID, Event: "UserPromptSubmit", At: time.Now()}); perr != nil {
		t.Fatal(perr)
	}
	a, perr := svc.Agent("main/fix-login")
	if perr != nil || a.Activity != model.ActivityWorking {
		t.Fatalf("the thread's agent did not hear it: %v %+v", perr, a)
	}
	if _, perr := svc.Agent("desk/fix-login"); perr == nil {
		t.Fatal("a stray record was made in the desk's session")
	}
}
