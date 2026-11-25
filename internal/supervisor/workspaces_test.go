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
	"github.com/nornscode/egdir/internal/transcript"
)

// Host workspace tests run against the private tmux server with the home
// directory pointed at a temp directory, so the Claude state links land
// there and never in the real ~/.claude.

// bareRepo makes a repository with one commit and a bare clone of it, and
// returns the bare clone's path, which serves as a git URL.
func bareRepo(t *testing.T, dir, name string) string {
	t.Helper()
	src := filepath.Join(dir, "src", name)
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, src, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(src, "README"), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, src, "add", "README")
	gitIn(t, src, "commit", "-q", "-m", "init")
	bare := filepath.Join(dir, "remotes", name+".git")
	gitIn(t, dir, "clone", "-q", "--bare", src, bare)
	return bare
}

func workspaceNamed(t *testing.T, svc *Service, name string) model.Workspace {
	t.Helper()
	for _, w := range svc.State().Workspaces {
		if w.Name == name {
			return w
		}
	}
	t.Fatalf("no workspace %s in %+v", name, svc.State().Workspaces)
	return model.Workspace{}
}

func noWorkspaceNamed(t *testing.T, svc *Service, name string) {
	t.Helper()
	for _, w := range svc.State().Workspaces {
		if w.Name == name {
			t.Fatalf("workspace %s still listed: %+v", name, w)
		}
	}
}

// events drains the subscription and returns the types seen, with the
// workspace name for workspace events.
func events(sub *Sub) []string {
	var out []string
	for {
		select {
		case ev := <-sub.C:
			s := ev.Type
			if ev.Workspace != nil {
				s += ":" + ev.Workspace.Name
			}
			out = append(out, s)
		default:
			return out
		}
	}
}

// A session someone made by hand is a workspace with the session's folder;
// the configured session keeps the id main with [paths] projects as its folder.
func TestHandMadeSessionIsAWorkspace(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	folder := filepath.Join(dir, "stack")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "main", "home", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "stack", "shell", folder, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "eg-viewer-1", "v", folder, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	svc.Reconcile(ctx)
	main := workspaceNamed(t, svc, "main")
	if main.ID != "main" || main.Kind != "host" || main.Location != svc.cfg.Paths.Projects || !main.Running {
		t.Fatalf("main: %+v", main)
	}
	stack := workspaceNamed(t, svc, "stack")
	if stack.ID != "host:stack" || stack.Kind != "host" || stack.Location != folder || stack.Session != "stack" || !stack.Running {
		t.Fatalf("stack: %+v", stack)
	}
	if a, perr := svc.Agent("stack/shell"); perr != nil || a.WorkspaceID != "host:stack" || a.Target != "stack:shell" {
		t.Fatalf("stack's window: %v %+v", perr, a)
	}
	noWorkspaceNamed(t, svc, "eg-viewer-1")
	if len(svc.State().Workspaces) != 2 {
		t.Fatalf("workspaces: %+v", svc.State().Workspaces)
	}

	// A polled hook file names its session, so it lands on that workspace; one
	// without a workspace is main's. The one window name is shared on purpose.
	if _, err := srv.NewWindow(ctx, "main", "shell", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	svc.Reconcile(ctx)
	at := time.Now().Truncate(time.Second).Format(time.RFC3339)
	if err := os.MkdirAll(svc.cfg.Paths.Events, 0o755); err != nil {
		t.Fatal(err)
	}
	hook := `{"window":"shell","event":"Notification","message":"may I?","at":"` + at + `","workspace":"stack","session_id":"s-1"}` + "\n"
	if err := os.WriteFile(filepath.Join(svc.cfg.Paths.Events, "shell.json"), []byte(hook), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.pollHookFiles(ctx)
	if a, _ := svc.Agent("stack/shell"); a.Activity != model.ActivityWaiting || a.ExternalSession != "s-1" {
		t.Fatalf("stack's window after its hook file: %+v", a)
	}
	if a, _ := svc.Agent("main/shell"); a.Activity == model.ActivityWaiting {
		t.Fatalf("main's window took stack's event: %+v", a)
	}
	hook = `{"window":"shell","event":"Stop","at":"` + at + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(svc.cfg.Paths.Events, "shell.json"), []byte(hook), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.pollHookFiles(ctx)
	if a, _ := svc.Agent("main/shell"); a.Activity != model.ActivityIdle {
		t.Fatalf("main's window after a file without a workspace: %+v", a)
	}
	if a, _ := svc.Agent("stack/shell"); a.Activity != model.ActivityWaiting {
		t.Fatalf("stack's window took main's event: %+v", a)
	}
	// A report from a pane on another tmux server is nobody's, whatever session it names.
	_ = svc.Report(ctx, proto.ReportParams{Workspace: "stack", Window: "shell", Event: "SessionEnd", At: time.Now(), TmuxSocket: "/tmp/tmux-0/elsewhere"})
	if a, _ := svc.Agent("stack/shell"); a.Activity != model.ActivityWaiting {
		t.Fatalf("foreign server's report applied: %+v", a)
	}
	if perr := svc.Report(ctx, proto.ReportParams{Workspace: "stack", Window: "shell", Event: "SessionEnd", At: time.Now(), TmuxSocket: svc.socketPath(ctx)}); perr != nil {
		t.Fatal(perr)
	}
	if a, _ := svc.Agent("stack/shell"); a.Activity != model.ActivityDone {
		t.Fatalf("own server's report not applied: %+v", a)
	}

	// The session goes: the workspace is remembered as stopped, its window gone.
	if err := srv.KillSession(ctx, "stack"); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	stack = workspaceNamed(t, svc, "stack")
	if stack.Running || stack.Location != folder {
		t.Fatalf("stopped: %+v", stack)
	}
	if a, _ := svc.Agent("stack/shell"); a.Lifecycle != model.LifecycleGone {
		t.Fatalf("window of a stopped workspace: %+v", a)
	}
	// Still remembered across a restart, still stopped.
	st.Close()
	svc2, st2 := testService(t, srv, dir)
	defer st2.Close()
	loopCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := svc2.Start(loopCtx); err != nil {
		t.Fatal(err)
	}
	if w := workspaceNamed(t, svc2, "stack"); w.Running || w.Location != folder {
		t.Fatalf("after restart: %+v", w)
	}
	// The folder goes too: forgotten on the next reconcile, with an event.
	sub, _, _ := svc2.hub.Subscribe(0)
	defer svc2.hub.Unsubscribe(sub)
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	svc2.Reconcile(ctx)
	noWorkspaceNamed(t, svc2, "stack")
	if evs := events(sub); !containsString(evs, "workspace.removed:stack") {
		t.Fatalf("events: %v", evs)
	}
	if ws, _ := st2.Workspaces(ctx); len(ws) != 1 || ws[0].ID != "main" {
		t.Fatalf("records after forgetting: %+v", ws)
	}
}

func containsString(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// workspace.new clones URLs and links paths into a folder and opens its
// session; a thread in it takes every repository and carries the checkouts'
// Claude memory and local settings; stop, start, resume, and rm do what
// they say and never touch the folder.
func TestWorkspaceLifecycle(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	home := filepath.Join(dir, "home")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	oldHome := userHome
	userHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHome = oldHome })
	if _, err := srv.NewSession(ctx, "main", "home", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.cfg.Paths.Work = filepath.Join(dir, "work")
	svc.cfg.Paths.Events = filepath.Join(dir, "state", "events")
	resumed := filepath.Join(dir, "resumed")
	svc.cfg.Profiles["agent"] = config.Profile{Command: []string{"sleep", "300"},
		ResumeSession: []string{"sh", "-c", "echo {session} > " + resumed + "; exec sleep 300"}}
	svc.Reconcile(ctx)
	sub, _, _ := svc.hub.Subscribe(0)
	defer svc.hub.Unsubscribe(sub)

	alpha, beta := bareRepo(t, dir, "alpha"), bareRepo(t, dir, "beta")
	// An existing checkout joins by link and never moves.
	adopted := filepath.Join(dir, "elsewhere", "gamma")
	if err := os.MkdirAll(adopted, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, adopted, "init", "-q", "-b", "main")
	gitIn(t, adopted, "commit", "-q", "--allow-empty", "-m", "init")

	w, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "stack", Repos: []string{alpha, beta, adopted}})
	if perr != nil {
		t.Fatal(perr)
	}
	folder := filepath.Join(dir, "work", "stack")
	if w.ID != "host:stack" || w.Kind != "host" || w.Location != folder || w.Session != "stack" || !w.Running {
		t.Fatalf("new workspace: %+v", w)
	}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		if !isRepository(filepath.Join(folder, name)) {
			t.Fatalf("%s is not a checkout in the folder", name)
		}
	}
	if target, err := os.Readlink(filepath.Join(folder, "gamma")); err != nil || target != adopted {
		t.Fatalf("gamma should be a link to %s: %q %v", adopted, target, err)
	}
	if _, err := os.Stat(filepath.Join(adopted, ".git")); err != nil {
		t.Fatal("the adopted checkout moved")
	}
	ids, err := srv.WindowIDs(ctx, "stack")
	if err != nil || len(ids) != 1 {
		t.Fatalf("session windows: %v %v", ids, err)
	}
	if path, _ := srv.Display(ctx, "=stack:", "#{session_path}"); path != folder {
		t.Fatalf("session at %q, want %q", path, folder)
	}
	time.Sleep(200 * time.Millisecond)
	svc.Reconcile(ctx)
	if evs := events(sub); !containsString(evs, "workspace.changed:stack") {
		t.Fatalf("events: %v", evs)
	}
	// No shell: the session's one window is its hold, which nothing lists,
	// and it stays when a window comes and a release looks for holds to close.
	for _, a := range svc.State().Agents {
		if a.WorkspaceID == "host:stack" {
			t.Fatalf("a new workspace lists a window: %+v", a)
		}
	}
	if hold, _ := srv.Display(ctx, ids[0], "#{window_name} #{@eg_hold}"); hold != workspaceHold+" 1" {
		t.Fatalf("the session's window is %q, want its hold", hold)
	}
	if _, err := srv.NewWindow(ctx, "stack", "later", folder, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	svc.releaseHold(ctx, "stack")
	if ids, _ := srv.WindowIDs(ctx, "stack"); len(ids) != 2 {
		t.Fatalf("a release closed the workspace's hold: %v", ids)
	}
	// The same name again is refused, and so is main's.
	if _, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "stack"}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("second new: %v", perr)
	}
	if _, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "main"}); perr == nil || perr.Code != proto.ErrBadRequest {
		t.Fatalf("new main: %v", perr)
	}

	// Adopt: a bare name is a checkout under this host's [paths] projects,
	// linked in and never cloned; one that is not there is refused before
	// the folder is made, and so is a folder that is not a checkout.
	svc.cfg.Paths.Projects = filepath.Join(dir, "projects")
	for _, name := range []string{"web", "api"} {
		checkout := filepath.Join(svc.cfg.Paths.Projects, name)
		if err := os.MkdirAll(checkout, 0o755); err != nil {
			t.Fatal(err)
		}
		gitIn(t, checkout, "init", "-q", "-b", "main")
		gitIn(t, checkout, "commit", "-q", "--allow-empty", "-m", "init")
	}
	if err := os.MkdirAll(filepath.Join(svc.cfg.Paths.Projects, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"nope", "notes", alpha} {
		_, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "shop", Repos: []string{"web", repo}, Adopt: true})
		if perr == nil || perr.Code != proto.ErrBadRequest || !strings.Contains(perr.Message, "no checkout at") {
			t.Fatalf("adopt of %s: %v", repo, perr)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "work", "shop")); err == nil {
		t.Fatal("a refused adopt made the folder")
	}
	shop, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "shop", Repos: []string{"web", filepath.Join(svc.cfg.Paths.Projects, "api"), adopted}, Adopt: true})
	if perr != nil {
		t.Fatal(perr)
	}
	for name, src := range map[string]string{"web": filepath.Join(svc.cfg.Paths.Projects, "web"), "api": filepath.Join(svc.cfg.Paths.Projects, "api"), "gamma": adopted} {
		if target, err := os.Readlink(filepath.Join(shop.Location, name)); err != nil || target != src {
			t.Fatalf("adopted %s: %q %v, want a link to %s", name, target, err, src)
		}
	}
	var sources []string
	for _, c := range shop.Components {
		sources = append(sources, c.Path+"="+c.Source)
	}
	if want := []string{"api=" + filepath.Join(svc.cfg.Paths.Projects, "api"), "gamma=" + adopted, "web=" + filepath.Join(svc.cfg.Paths.Projects, "web")}; strings.Join(sources, " ") != strings.Join(want, " ") {
		t.Fatalf("adopted components: %v, want %v", sources, want)
	}
	if _, perr := svc.RemoveWorkspace(ctx, proto.WorkspaceRef{Workspace: "shop"}); perr != nil {
		t.Fatal(perr)
	}

	// Local settings in two checkouts, to be shared with the worktrees.
	if err := os.MkdirAll(filepath.Join(folder, "alpha", ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "alpha", ".claude", "settings.local.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adopted, "CLAUDE.local.md"), []byte("notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Memory the checkout's agent already has.
	alphaMem := filepath.Join(home, ".claude", "projects", transcript.Encode(filepath.Join(folder, "alpha")), "memory")
	if err := os.MkdirAll(alphaMem, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alphaMem, "MEMORY.md"), []byte("learned\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A thread with no repositories named takes all three.
	tv, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Workspace: "stack", Name: "fix", Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	if tv.Dir != filepath.Join(folder, "threads", "fix") || strings.Join(tv.Components, ",") != "alpha,beta,gamma" || tv.Workspace != "stack" {
		t.Fatalf("thread: %+v", tv)
	}
	for _, name := range tv.Components {
		wt := filepath.Join(tv.Dir, name)
		if got := gitIn(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "fix" {
			t.Fatalf("%s worktree on %q", name, got)
		}
		// Each worktree's Claude project folder shares the checkout's memory.
		checkout := realPath(filepath.Join(folder, name))
		link := filepath.Join(home, ".claude", "projects", transcript.Encode(wt), "memory")
		want := filepath.Join(home, ".claude", "projects", transcript.Encode(checkout), "memory")
		if target, err := os.Readlink(link); err != nil || target != want {
			t.Fatalf("%s memory link: %q %v, want %q", name, target, err, want)
		}
		if st, err := os.Stat(want); err != nil || !st.IsDir() {
			t.Fatalf("%s memory target missing: %v", name, err)
		}
	}
	// Each worktree is trusted, so the agent does not stop at Claude Code's dialog.
	cfg := readClaudeConfig(t, filepath.Join(home, ".claude.json"))
	for _, name := range tv.Components {
		if !trusted(cfg, realPath(filepath.Join(tv.Dir, name))) {
			t.Fatalf("%s worktree not trusted: %v", name, cfg["projects"])
		}
	}
	if data, err := os.ReadFile(filepath.Join(home, ".claude", "projects", transcript.Encode(filepath.Join(tv.Dir, "alpha")), "memory", "MEMORY.md")); err != nil || string(data) != "learned\n" {
		t.Fatalf("alpha's memory through the link: %q %v", data, err)
	}
	if target, err := os.Readlink(filepath.Join(tv.Dir, "alpha", ".claude", "settings.local.json")); err != nil || target != filepath.Join(folder, "alpha", ".claude", "settings.local.json") {
		t.Fatalf("settings link: %q %v", target, err)
	}
	if target, err := os.Readlink(filepath.Join(tv.Dir, "gamma", "CLAUDE.local.md")); err != nil || target != filepath.Join(adopted, "CLAUDE.local.md") {
		t.Fatalf("CLAUDE.local.md link: %q %v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(tv.Dir, "beta", "CLAUDE.local.md")); !os.IsNotExist(err) {
		t.Fatal("a link was made for a file the checkout does not have")
	}
	// Nothing was committed or staged by the links.
	if out := gitIn(t, filepath.Join(tv.Dir, "alpha"), "status", "--porcelain", "--ignored=no"); strings.Contains(out, "settings") {
		t.Fatalf("the settings link shows in git status: %q", out)
	}
	a, perr := svc.Agent("stack/fix/agent")
	if perr != nil || a.ThreadID != tv.ID || a.Dir != filepath.Join(tv.Dir, "alpha") || a.Lifecycle != model.LifecycleLive {
		t.Fatalf("thread agent: %v %+v", perr, a)
	}
	// A hook report names the session; the thread remembers it.
	turnAt := time.Now()
	if perr := svc.Report(ctx, proto.ReportParams{Workspace: "stack", Window: "fix/agent", Event: "Stop", SessionID: "sess-42", At: turnAt}); perr != nil {
		t.Fatal(perr)
	}
	// Later turns in the same session move the thread with its agent, and
	// each announces the thread: a card grouped by state reads it there.
	for _, turn := range []struct {
		event string
		want  model.Activity
		att   model.Attention
	}{{"UserPromptSubmit", model.ActivityWorking, model.AttentionNone}, {"Stop", model.ActivityIdle, model.AttentionCompleted}} {
		events(sub)
		turnAt = turnAt.Add(time.Second) // reports are deduplicated to the second
		if perr := svc.Report(ctx, proto.ReportParams{Workspace: "stack", Window: "fix/agent", Event: turn.event, SessionID: "sess-42", At: turnAt}); perr != nil {
			t.Fatal(perr)
		}
		var announced *proto.ThreadView
		for drained := false; !drained; {
			select {
			case ev := <-sub.C:
				if ev.Type == "thread.changed" && ev.Thread != nil && ev.Thread.ID == tv.ID {
					announced = ev.Thread
				}
			default:
				drained = true
			}
		}
		if announced == nil || announced.Activity != turn.want || announced.Attention != turn.att {
			t.Fatalf("%s announces its thread %s/%q: %+v", turn.event, turn.want, turn.att, announced)
		}
	}
	if got := threadNamed(t, svc, "fix"); got.Session != "sess-42" {
		t.Fatalf("thread session: %+v", got)
	}
	if ths, _ := st.Threads(ctx); len(ths) != 1 || ths[0].Session != "sess-42" {
		t.Fatalf("stored thread: %+v", ths)
	}

	// Stop: the session dies, the record and folder stay, the windows are gone.
	w, perr = svc.StopWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"})
	if perr != nil {
		t.Fatal(perr)
	}
	if w.Running || srv.HasSession(ctx, "stack") {
		t.Fatalf("after stop: %+v session %v", w, srv.HasSession(ctx, "stack"))
	}
	if w := workspaceNamed(t, svc, "stack"); w.Running || w.Location != folder {
		t.Fatalf("stopped record: %+v", w)
	}
	if _, err := os.Stat(filepath.Join(folder, "alpha", "README")); err != nil {
		t.Fatal("stop touched the folder")
	}
	if a, _ := svc.Agent("stack/fix/agent"); a.Lifecycle != model.LifecycleGone {
		t.Fatalf("thread agent after stop: %+v", a)
	}
	if got := threadNamed(t, svc, "fix"); !got.Open() || got.Agents != 0 {
		t.Fatalf("thread after stop: %+v", got)
	}
	if _, perr := svc.Launch(ctx, proto.LaunchParams{Workspace: "stack", Name: "x", Profile: "agent"}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("launch into a stopped workspace: %v", perr)
	}
	// Stopping again is nothing.
	if w, perr := svc.StopWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"}); perr != nil || w.Running {
		t.Fatalf("second stop: %v %+v", perr, w)
	}

	// Resume on a stopped workspace starts it and runs the resume argv with the remembered session.
	tv, perr = svc.ThreadResume(ctx, proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: "stack/fix"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if w := workspaceNamed(t, svc, "stack"); !w.Running || !srv.HasSession(ctx, "stack") {
		t.Fatalf("workspace after resume: %+v", w)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if data, err := os.ReadFile(resumed); err == nil {
			if strings.TrimSpace(string(data)) != "sess-42" {
				t.Fatalf("resume ran with %q", data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the resume argv did not run")
		}
		time.Sleep(50 * time.Millisecond)
	}
	svc.Reconcile(ctx)
	a, _ = svc.Agent("stack/fix/agent")
	if a.Lifecycle != model.LifecycleLive || a.ThreadID != tv.ID || a.Dir != filepath.Join(tv.Dir, "alpha") || a.Profile != "agent" {
		t.Fatalf("resumed agent: %+v", a)
	}
	if got := threadNamed(t, svc, "fix"); got.Agents != 1 {
		t.Fatalf("thread after resume: %+v", got)
	}
	// Resuming a running thread is refused: its agent is there.
	if _, perr := svc.ThreadResume(ctx, proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: "fix"}}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("resume while running: %v", perr)
	}

	// Start on a running workspace is nothing; stop, then start brings the session back at the folder.
	if w, perr := svc.StartWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"}); perr != nil || !w.Running {
		t.Fatalf("start while running: %v %+v", perr, w)
	}
	if _, perr := svc.StopWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"}); perr != nil {
		t.Fatal(perr)
	}
	w, perr = svc.StartWorkspace(ctx, proto.WorkspaceRef{Workspace: "host:stack"})
	if perr != nil || !w.Running || !srv.HasSession(ctx, "stack") {
		t.Fatalf("start: %v %+v", perr, w)
	}
	if path, _ := srv.Display(ctx, "=stack:", "#{session_path}"); path != folder {
		t.Fatalf("restarted session at %q", path)
	}
	// Reopening the thread's links finds them in place and changes nothing.
	wtAlpha := filepath.Join(tv.Dir, "alpha")
	if err := linkClaudeState(home, filepath.Join(folder, "alpha"), wtAlpha); err != nil {
		t.Fatal(err)
	}
	// A real file in the way is left alone.
	real := filepath.Join(tv.Dir, "beta", "CLAUDE.local.md")
	if err := os.WriteFile(filepath.Join(folder, "beta", "CLAUDE.local.md"), []byte("checkout\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := linkClaudeState(home, filepath.Join(folder, "beta"), filepath.Join(tv.Dir, "beta")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(real); fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("a real file was replaced by a link")
	}
	// A link pointing elsewhere is made again.
	stale := filepath.Join(home, ".claude", "projects", transcript.Encode(wtAlpha), "memory")
	_ = os.Remove(stale)
	if err := os.Symlink(filepath.Join(dir, "nowhere"), stale); err != nil {
		t.Fatal(err)
	}
	if err := linkClaudeState(home, filepath.Join(folder, "alpha"), wtAlpha); err != nil {
		t.Fatal(err)
	}
	if target, _ := os.Readlink(stale); target != alphaMem {
		t.Fatalf("stale link not repaired: %q", target)
	}

	// Remove: the record goes, the session with it, the folder stays.
	_ = events(sub)
	rm, perr := svc.RemoveWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"})
	if perr != nil || rm.Running || rm.Volume != "" {
		t.Fatalf("rm: %v %+v", perr, rm)
	}
	noWorkspaceNamed(t, svc, "stack")
	if srv.HasSession(ctx, "stack") {
		t.Fatal("rm left the session")
	}
	if _, err := os.Stat(filepath.Join(folder, "threads", "fix", "alpha", "README")); err != nil {
		t.Fatal("rm touched the folder")
	}
	if ws, _ := st.Workspaces(ctx); len(ws) != 1 {
		t.Fatalf("records after rm: %+v", ws)
	}
	if ths, _ := st.Threads(ctx); len(ths) != 0 {
		t.Fatalf("thread rows after rm: %+v", ths)
	}
	if evs := events(sub); !containsString(evs, "workspace.removed:stack") {
		t.Fatalf("events: %v", evs)
	}
	svc.Reconcile(ctx)
	noWorkspaceNamed(t, svc, "stack")
	if _, perr := svc.RemoveWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"}); perr == nil || perr.Code != proto.ErrNotFound {
		t.Fatalf("rm twice: %v", perr)
	}
}

// On main the folder is all of [paths] projects, so a thread there still
// names its repositories; its threads root stays [paths] threads.
func TestMainKeepsProjectsAndThreadsRoot(t *testing.T) {
	_, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "ok", Profile: "agent"}); perr == nil || perr.Code != proto.ErrBadRequest || !strings.Contains(perr.Message, "-r") {
		t.Fatalf("thread on main without a repository: %v", perr)
	}
	tv, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "ok", Components: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	if tv.Dir != filepath.Join(dir, "threads", "ok") {
		t.Fatalf("main thread dir: %s", tv.Dir)
	}
	if w := workspaceNamed(t, svc, "main"); w.Kind != "host" || w.Location != filepath.Join(dir, "projects") || !w.Running {
		t.Fatalf("main: %+v", w)
	}
}

func TestRepoName(t *testing.T) {
	cases := map[string]string{
		"https://github.com/nornscode/egdir.git": "egdir",
		"https://github.com/nornscode/egdir":     "egdir",
		"git@github.com:nornscode/egdir.git":     "egdir",
		"/tmp/remotes/alpha.git":                 "alpha",
		"/tmp/remotes/alpha.git/":                "alpha",
	}
	for in, want := range cases {
		if got := repoName(in); got != want {
			t.Errorf("repoName(%q) = %q, want %q", in, got, want)
		}
	}
}
