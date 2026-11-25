package supervisor

import (
	"context"
	"fmt"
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

// These tests drive a private tmux server (-L eg-test-PID). They never touch
// the user's own sessions. Skipped when tmux is not installed.

func testServer(t *testing.T) tmux.Server {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	// The pid keeps two test runs on one host (two threads' worktrees) off
	// each other's servers: each kills its server before and after.
	srv := tmux.Server{SocketName: fmt.Sprintf("eg-test-%s-%d", strings.ReplaceAll(t.Name(), "/", "-"), os.Getpid())}
	ctx := context.Background()
	_, _ = (tmux.ExecRunner{}).Run(ctx, srv.Argv("kill-server"))
	t.Cleanup(func() { _, _ = (tmux.ExecRunner{}).Run(ctx, srv.Argv("kill-server")) })
	return srv
}

// waitCommand waits until tmux reports cmd as the command of target's
// pane: for the moment after a window opens or respawns, tmux names the
// shell or tmux itself, and a reconcile then reads a shell. Under load
// (go test ./... runs packages at once) that moment is long.
func waitCommand(t *testing.T, srv tmux.Server, target, cmd string) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := srv.Display(ctx, target, "#{pane_current_command}")
		if err == nil && got == cmd {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane %s runs %q (%v), want %q", target, got, err, cmd)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitDead waits until target's pane has exited (remain-on-exit keeps it).
func waitDead(t *testing.T, srv tmux.Server, target string) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if got, _ := srv.Display(ctx, target, "#{pane_dead}"); got == "1" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane %s still alive", target)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func testService(t *testing.T, srv tmux.Server, dir string) (*Service, *store.Store) {
	t.Helper()
	cfg := config.Default()
	cfg.Tmux.SocketName = srv.SocketName
	cfg.Paths.Events = filepath.Join(dir, "events")
	cfg.Paths.Workspaces = filepath.Join(dir, "workspaces")
	cfg.Paths.Projects = filepath.Join(dir, "projects")
	cfg.Paths.Threads = filepath.Join(dir, "threads")
	cfg.Paths.Work = filepath.Join(dir, "work")
	// Nothing a test does reaches ~/.local/state/egdir, which the live
	// daemon and a parallel run in another worktree share.
	cfg.Paths.Database = filepath.Join(dir, "eg.db")
	cfg.Paths.Socket = filepath.Join(dir, "eg.sock")
	cfg.Paths.Log = filepath.Join(dir, "eg.log")
	cfg.Profiles["sleeper"] = config.Profile{Command: []string{"sleep", "300"}, Interrupt: []string{"C-c"}}
	st, err := store.Open(filepath.Join(dir, "eg.db"))
	if err != nil {
		t.Fatal(err)
	}
	svc := New(cfg, st, log.New(os.Stderr, "test ", 0))
	// The stage is eg itself, and eg here is the test binary.
	svc.stageCmd = func(bool) string { return "exec sleep 600" }
	return svc, st
}

func TestLifecycleEndToEnd(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "main", "claude", proj, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	waitCommand(t, srv, "main:claude", "sleep")
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)

	state := svc.State()
	if len(state.Agents) != 1 || state.Agents[0].Name != "claude" || state.Agents[0].Lifecycle != model.LifecycleLive {
		t.Fatalf("discovery: %+v", state.Agents)
	}
	id := state.Agents[0].ID

	// A hook event: the agent asks something.
	at := time.Now().Truncate(time.Second)
	if perr := svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "Notification", Message: "may I?", SessionID: "sess-1", At: at}); perr != nil {
		t.Fatal(perr)
	}
	a, _ := svc.Agent(id)
	if a.Activity != model.ActivityWaiting || a.Attention != model.AttentionWaiting || a.ExternalSession != "sess-1" {
		t.Fatalf("after Notification: %+v", a)
	}
	// The same event again, from the file path: a no-op.
	seq := svc.hub.Seq()
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "Notification", Message: "may I?", SessionID: "sess-1", At: at})
	if svc.hub.Seq() != seq {
		t.Fatal("duplicate event published a change")
	}
	// A late event does not move it backwards.
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "UserPromptSubmit", At: at.Add(-time.Minute)})
	if a, _ = svc.Agent(id); a.Activity != model.ActivityWaiting {
		t.Fatalf("late event applied: %+v", a)
	}
	// An event from a pane on another tmux server is not main's, whatever its window is named.
	seq = svc.hub.Seq()
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "SessionEnd", At: at.Add(time.Second), TmuxSocket: "/tmp/tmux-0/elsewhere"})
	if a, _ = svc.Agent(id); a.Activity != model.ActivityWaiting || svc.hub.Seq() != seq {
		t.Fatalf("foreign server's event applied: %+v", a)
	}
	// Ack clears attention until the next report.
	if _, perr := svc.Ack(ctx, id); perr != nil {
		t.Fatal(perr)
	}
	if a, _ = svc.Agent(id); a.Attention != model.AttentionNone {
		t.Fatalf("ack did not clear: %+v", a)
	}
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "Stop", At: at.Add(2 * time.Second)})
	if a, _ = svc.Agent(id); a.Attention != model.AttentionCompleted || a.Activity != model.ActivityIdle {
		t.Fatalf("after Stop: %+v", a)
	}

	// Launch runs the profile with exec, so tmux reports the agent's own command.
	launched, perr := svc.Launch(ctx, proto.LaunchParams{Name: "demo", Profile: "sleeper"})
	if perr != nil {
		t.Fatal(perr)
	}
	waitCommand(t, srv, launched.WindowID, "sleep")
	svc.Reconcile(ctx)
	if l, _ := svc.Agent(launched.ID); l.Command != "sleep" || l.Lifecycle != model.LifecycleLive {
		t.Fatalf("launched agent: %+v", l)
	}
	// Launching the same name while it runs is refused, with no second window.
	if _, perr := svc.Launch(ctx, proto.LaunchParams{Name: "demo", Profile: "sleeper"}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("second launch: %v", perr)
	}
	// Interrupt goes to that pane only; sleep dies on C-c, the pane stays (remain-on-exit) and reads as exited.
	if perr := svc.Interrupt(ctx, launched.ID); perr != nil {
		t.Fatal(perr)
	}
	if l, _ := svc.Agent(launched.ID); l.Observation.Activity != model.ActivityInterrupted || l.Observation.Source != model.SourceEg {
		t.Fatalf("interrupt should be recorded as eg's own observation: %+v", l.Observation)
	}
	waitDead(t, srv, launched.WindowID)
	svc.Reconcile(ctx)
	l, _ := svc.Agent(launched.ID)
	if l.Lifecycle != model.LifecycleExited || !l.Dead {
		t.Fatalf("after interrupt: %+v", l)
	}
	if other, _ := svc.Agent(id); other.Lifecycle != model.LifecycleLive {
		t.Fatal("interrupt touched another window")
	}
	// Resume respawns in place: same window, same id.
	again, perr := svc.Launch(ctx, proto.LaunchParams{Name: "demo", Profile: "sleeper", Resume: true})
	if perr != nil {
		t.Fatal(perr)
	}
	if again.ID != launched.ID || again.WindowID != launched.WindowID {
		t.Fatalf("resume made a new agent/window: %+v vs %+v", again, launched)
	}
	waitCommand(t, srv, again.WindowID, "sleep")

	// A supervisor restart over the same database rediscovers the same agents without relaunching.
	st.Close()
	st2, err := store.Open(filepath.Join(dir, "eg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := New(svc.cfg, st2, svc.log)
	if err := svc2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	state2 := svc2.State()
	if len(state2.Agents) != 2 {
		t.Fatalf("after restart: %d agents", len(state2.Agents))
	}
	ids := map[string]bool{}
	for _, a := range state2.Agents {
		ids[a.ID] = true
		if a.Lifecycle != model.LifecycleLive {
			t.Fatalf("after restart %s is %s", a.Name, a.Lifecycle)
		}
	}
	if !ids[id] || !ids[launched.ID] {
		t.Fatalf("ids changed across restart: %v", ids)
	}
	panes, _, _ := srv.Panes(ctx, "main")
	if len(tmux.FirstPanes(panes)) != 2 {
		t.Fatalf("restart changed the windows: %d", len(tmux.FirstPanes(panes)))
	}

	// Kill the window: gone, not success.
	if _, err := (tmux.ExecRunner{}).Run(ctx, srv.Argv("kill-window", "-t", launched.WindowID)); err != nil {
		t.Fatal(err)
	}
	svc2.Reconcile(ctx)
	if g, _ := svc2.Agent(launched.ID); g.Lifecycle != model.LifecycleGone || g.Activity != model.ActivityUnknown {
		t.Fatalf("after kill-window: %+v", g)
	}
	// A gone plain-shell window reopens as a shell, never as the default agent.
	if _, err := srv.NewWindow(ctx, "main", "scratch", dir, "", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	svc2.Reconcile(ctx)
	scratch, _ := svc2.Agent("main/scratch")
	if scratch.Lifecycle != model.LifecycleShell {
		t.Fatalf("scratch should be a shell, is %s (%s)", scratch.Lifecycle, scratch.Command)
	}
	if _, err := (tmux.ExecRunner{}).Run(ctx, srv.Argv("kill-window", "-t", scratch.WindowID)); err != nil {
		t.Fatal(err)
	}
	svc2.Reconcile(ctx)
	reopened, perr := svc2.Launch(ctx, proto.LaunchParams{Workspace: "main", Name: "scratch", Resume: true})
	if perr != nil {
		t.Fatal(perr)
	}
	// A shell window reopens as a shell: no agent profile, no command of its own.
	if reopened.Profile != "" || reopened.Command != "" || reopened.ID != scratch.ID {
		t.Fatalf("reopened as %q running %q (id %s vs %s)", reopened.Profile, reopened.Command, reopened.ID, scratch.ID)
	}
	if perr := svc2.Forget(ctx, id); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("forgetting a live agent must be refused: %v", perr)
	}
	if perr := svc2.Forget(ctx, launched.ID); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc2.Agent(launched.ID); perr == nil {
		t.Fatal("forgotten agent still resolves")
	}
}

// TestWindowIDsAreScopedToOneServer: after the tmux server restarts, "@0" is a
// different window; records match by name, not by the recycled id.
func TestWindowIDsAreScopedToOneServer(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := srv.NewSession(ctx, "main", "alpha", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)
	alpha, _ := svc.Agent("main/alpha")
	_ = svc.Report(ctx, proto.ReportParams{Window: "alpha", Event: "Notification", At: time.Now()})
	if _, err := (tmux.ExecRunner{}).Run(ctx, srv.Argv("kill-server")); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "main", "beta", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	beta, perr := svc.Agent("main/beta")
	if perr != nil {
		t.Fatal(perr)
	}
	if beta.ID == alpha.ID {
		t.Fatal("beta inherited alpha's record through the recycled window id")
	}
	if beta.Observation.Activity == model.ActivityWaiting {
		t.Fatal("beta inherited alpha's state")
	}
	if a, _ := svc.Agent(alpha.ID); a.Lifecycle != model.LifecycleGone {
		t.Fatalf("alpha should be gone, is %s", a.Lifecycle)
	}
}

func TestFocusFromOrdinaryTerminalMakesPrivateGroupedSession(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := srv.NewSession(ctx, "main", "claude", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewWindow(ctx, "main", "other", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)
	res, perr := svc.Focus(ctx, proto.FocusParams{AgentRef: proto.AgentRef{Agent: "main/other"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if res.Switched || !strings.HasPrefix(res.Session, "eg-") || len(res.Argv) == 0 || res.Argv[len(res.Argv)-1] != res.Session {
		t.Fatalf("plan: %+v", res)
	}
	// The grouped session shows "other" without touching main's own current window.
	cur, _ := srv.Display(ctx, res.Session+":", "#{window_name}")
	mainCur, _ := srv.Display(ctx, "main:", "#{window_name}")
	if cur != "other" || mainCur != "claude" {
		t.Fatalf("viewer on %q, main on %q", cur, mainCur)
	}
	// A desk pane's viewer carries no status line; a plain attach keeps its bar.
	if on, _ := srv.Display(ctx, res.Session+":", "#{status}"); on != "on" {
		t.Fatalf("a plain viewer's status is %q, want on", on)
	}
	bare, perr := svc.Focus(ctx, proto.FocusParams{AgentRef: proto.AgentRef{Agent: "main/other"}, Bare: true})
	if perr != nil {
		t.Fatal(perr)
	}
	if off, _ := srv.Display(ctx, bare.Session+":", "#{status}"); off != "off" {
		t.Fatalf("a bare viewer's status is %q, want off", off)
	}
	if perr := svc.Release(ctx, bare.Session); perr != nil {
		t.Fatal(perr)
	}
	if perr := svc.Release(ctx, res.Session); perr != nil {
		t.Fatal(perr)
	}
	if srv.HasSession(ctx, res.Session) {
		t.Fatal("viewer session survived release")
	}
}

// TestBackPerClient attaches two real tmux clients (through a pty helper) and
// checks each returns to its own overview. Needs python3 for the pty.
func TestBackPerClient(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := srv.NewSession(ctx, "main", "overview-a", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	ovB, _ := srv.NewWindow(ctx, "main", "overview-b", dir, "sleep 300", nil)
	ovA, _ := srv.Display(ctx, "main:overview-a", "#{window_id}")
	agentWin, _ := srv.NewWindow(ctx, "main", "claude", dir, "sleep 300", nil)
	_ = agentWin
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)

	helper := filepath.Join("..", "..", "tests", "ptyclient.py")
	clients := make([]*exec.Cmd, 2)
	for i := range clients {
		clients[i] = exec.Command("python3", helper, "20", "--", "tmux", "-L", srv.SocketName, "attach", "-t", "main")
		if err := clients[i].Start(); err != nil {
			t.Fatal(err)
		}
		defer func(c *exec.Cmd) { _ = c.Process.Kill(); _ = c.Wait() }(clients[i])
		time.Sleep(600 * time.Millisecond)
	}
	out, err := (tmux.ExecRunner{}).Run(ctx, srv.Argv("list-clients", "-F", "#{client_tty}"))
	if err != nil {
		t.Fatal(err)
	}
	ttys := strings.Fields(out)
	if len(ttys) != 2 {
		t.Fatalf("expected 2 clients, got %v", ttys)
	}
	// Each client focuses the same agent from a different overview window.
	for i, ov := range []string{ovA, ovB} {
		res, perr := svc.Focus(ctx, proto.FocusParams{AgentRef: proto.AgentRef{Agent: "main/claude"}, Client: proto.ClientInfo{TTY: ttys[i], Overview: ov}})
		if perr != nil || !res.Switched {
			t.Fatalf("focus %d: %v %+v", i, perr, res)
		}
	}
	for _, tty := range ttys {
		if sess := srv.ClientSessionOf(ctx, tty); !strings.HasPrefix(sess, "eg-") {
			t.Fatalf("client %s not in a private session: %q", tty, sess)
		}
		if w, _ := srv.DisplayClient(ctx, tty, "#{window_name}"); w != "claude" {
			t.Fatalf("client %s sees %q", tty, w)
		}
	}
	// Back: each returns to its own overview window.
	for i, tty := range ttys {
		res, perr := svc.Back(ctx, tty)
		if perr != nil || res.Action != "switched" {
			t.Fatalf("back %s: %v %+v", tty, perr, res)
		}
		want := []string{"overview-a", "overview-b"}[i]
		if w, _ := srv.DisplayClient(ctx, tty, "#{window_name}"); w != want {
			t.Fatalf("client %d returned to %q, want %q", i, w, want)
		}
	}
	// Each client is in its own viewer, not a shared one.
	if a, b := srv.ClientSessionOf(ctx, ttys[0]), srv.ClientSessionOf(ctx, ttys[1]); a == b || !strings.HasPrefix(a, "eg-") {
		t.Fatalf("clients share a session after back: %q %q", a, b)
	}
	// main's own current window never moved.
	if mainCur, _ := srv.Display(ctx, "main:", "#{window_name}"); mainCur != "overview-a" {
		t.Fatalf("main's current window moved to %q", mainCur)
	}
	// Leave: clients go home, private sessions vanish.
	for _, tty := range ttys {
		if perr := svc.Leave(ctx, tty); perr != nil {
			t.Fatal(perr)
		}
		if sess := srv.ClientSessionOf(ctx, tty); sess != "main" {
			t.Fatalf("after leave client on %q", sess)
		}
	}
	out, _ = (tmux.ExecRunner{}).Run(ctx, srv.Argv("list-sessions", "-F", "#{session_name}"))
	if strings.Contains(out, "eg-") {
		t.Fatalf("private sessions left behind: %s", out)
	}
}

// TestSweepForgetsVanishedClients: a client that disappears without leave
// loses its record and private session once the grace period passes, so a
// later client on the same tty starts clean.
func TestSweepForgetsVanishedClients(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := srv.NewSession(ctx, "main", "overview", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	ov, _ := srv.Display(ctx, "main:overview", "#{window_id}")
	if _, err := srv.NewWindow(ctx, "main", "claude", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)
	client := exec.Command("python3", filepath.Join("..", "..", "tests", "ptyclient.py"), "20", "--", "tmux", "-L", srv.SocketName, "attach", "-t", "main")
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	refs, _ := srv.ClientSessions(ctx)
	if len(refs) != 1 {
		t.Fatalf("clients: %+v", refs)
	}
	tty := refs[0].TTY
	if _, perr := svc.Focus(ctx, proto.FocusParams{AgentRef: proto.AgentRef{Agent: "main/claude"}, Client: proto.ClientInfo{TTY: tty, Overview: ov}}); perr != nil {
		t.Fatal(perr)
	}
	viewer := srv.ClientSessionOf(ctx, tty)
	if !strings.HasPrefix(viewer, "eg-") {
		t.Fatalf("viewer %q", viewer)
	}
	// The terminal dies without leave.
	_ = client.Process.Kill()
	_ = client.Wait()
	time.Sleep(300 * time.Millisecond)
	svc.sweep(ctx) // within grace: nothing happens yet
	if _, found, _ := st.Client(ctx, tty); !found || !srv.HasSession(ctx, viewer) {
		t.Fatal("sweep removed a client inside the grace period")
	}
	svc.now = func() time.Time { return time.Now().Add(2 * sweepGrace) }
	svc.sweep(ctx)
	if _, found, _ := st.Client(ctx, tty); found {
		t.Fatal("record survived the sweep")
	}
	if srv.HasSession(ctx, viewer) {
		t.Fatal("private session survived the sweep")
	}
	if cur, _ := srv.Display(ctx, "main:", "#{window_name}"); cur != "overview" {
		t.Fatalf("main's current window moved to %q", cur)
	}
}

// TestWindowOperations: rename, move, and kill act on the tmux window and
// the record follows.
func TestWindowOperations(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := srv.NewSession(ctx, "main", "one", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewWindow(ctx, "main", "two", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	waitCommand(t, srv, "main:one", "sleep")
	waitCommand(t, srv, "main:two", "sleep")
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)
	one, _ := svc.Agent("main/one")
	two, _ := svc.Agent("main/two")
	if one.Index >= two.Index {
		t.Fatalf("window order: one %d two %d", one.Index, two.Index)
	}
	if _, perr := svc.Rename(ctx, proto.RenameParams{AgentRef: proto.AgentRef{Agent: one.ID}, Name: "uno"}); perr != nil {
		t.Fatal(perr)
	}
	if a, perr := svc.Agent("main/uno"); perr != nil || a.ID != one.ID {
		t.Fatalf("renamed window not found: %v %+v", perr, a)
	}
	if _, perr := svc.Move(ctx, proto.MoveParams{AgentRef: proto.AgentRef{Agent: one.ID}, Delta: 1}); perr != nil {
		t.Fatal(perr)
	}
	one, _ = svc.Agent("main/uno")
	two, _ = svc.Agent("main/two")
	if one.Index <= two.Index {
		t.Fatalf("after move: uno %d two %d", one.Index, two.Index)
	}
	if _, perr := svc.Move(ctx, proto.MoveParams{AgentRef: proto.AgentRef{Agent: one.ID}, Delta: 1}); perr == nil {
		t.Fatal("moving past the end should fail")
	}
	if _, perr := svc.Kill(ctx, two.ID); perr != nil {
		t.Fatal(perr)
	}
	svc.Reconcile(ctx)
	if a, _ := svc.Agent("main/two"); a.Lifecycle != model.LifecycleGone {
		t.Fatalf("killed window: %v", a.Lifecycle)
	}
	if ids, _ := srv.WindowIDs(ctx, "main"); len(ids) != 1 {
		t.Fatalf("windows left: %v", ids)
	}
}

// A launch records the new window's pane at once, even on a record reused
// from an earlier window, and refuses a name a window eg does not list holds.
func TestLaunchRecordsFreshPaneAndRefusesTakenNames(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	// The session's first window runs a sleeper named "hidden", as eg's own window would.
	if _, err := srv.NewSession(ctx, "main", "hidden", proj, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	waitCommand(t, srv, "main:hidden", "sleep")
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.skipCmd = "sleep" // pretend that pane is this program
	svc.Reconcile(ctx)
	if _, perr := svc.Launch(ctx, proto.LaunchParams{Name: "hidden", Profile: "sleeper", Dir: proj}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("launching over a hidden window should be refused, got %v", perr)
	}
	svc.skipCmd = "eg"
	// A record whose pane is stale: launch "demo", lose its window, reuse the record.
	first, perr := svc.Launch(ctx, proto.LaunchParams{Name: "demo", Profile: "sleeper", Dir: proj})
	if perr != nil {
		t.Fatal(perr)
	}
	waitCommand(t, srv, first.WindowID, "sleep")
	svc.Reconcile(ctx)
	if err := srv.KillWindow(ctx, first.WindowID); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	second, perr := svc.Launch(ctx, proto.LaunchParams{Name: "demo", Profile: "sleeper", Dir: proj})
	if perr != nil {
		t.Fatal(perr)
	}
	if second.ID != first.ID {
		t.Fatalf("expected the record to be reused, got %s then %s", first.ID, second.ID)
	}
	if second.PaneID == "" || second.PaneID == first.PaneID {
		t.Fatalf("reused record kept pane %q (first was %q); it must point at the new window's pane", second.PaneID, first.PaneID)
	}
	want, err := srv.Display(ctx, second.WindowID, "#{pane_id}")
	if err != nil || want != second.PaneID {
		t.Fatalf("pane %q recorded, tmux says %q (%v)", second.PaneID, want, err)
	}
}
