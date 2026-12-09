package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/supervisor"
	"github.com/nornscode/egdir/internal/tmux"
)

// t0 is "now" for every listing in these tests, so ages are fixed.
var t0 = time.Date(2026, 10, 30, 10, 40, 0, 0, time.Local)

func pinNow(t *testing.T) {
	t.Helper()
	was := now
	now = func() time.Time { return t0 }
	t.Cleanup(func() { now = was })
}

// fakeState is two workspaces: main with a thread holding two windows and a
// window outside any thread, and a managed one with a thread whose agent
// asks for permission and a window outside it. A closed thread sits in
// main too, to be hidden.
func fakeState() proto.State {
	hook := func(act model.Activity, ago time.Duration) model.Observation {
		return model.Observation{Activity: act, Source: model.SourceHook, At: t0.Add(-ago)}
	}
	ask := &proto.Ask{Kind: "permission", Tool: "Bash", Input: "rm -rf build"}
	return proto.State{
		Host: "box",
		Workspaces: []model.Workspace{
			{ID: "main", Name: "main", Kind: "host", Session: "main", Location: "/home/a/projects", Running: true},
			{ID: "ws1", Name: "norns-dev", Kind: "managed", State: "ready", Session: "work", Container: "egdir-norns-dev"},
		},
		Threads: []proto.ThreadView{
			{Thread: model.Thread{ID: "th_fix", WorkspaceID: "main", Name: "fix-login", Branch: "fix-login", Dir: "/home/a/threads/fix-login", Components: []string{"egdir"}, CreatedAt: t0.Add(-2 * time.Hour)},
				Workspace: "main", Activity: model.ActivityWorking, Agents: 2},
			{Thread: model.Thread{ID: "th_mig", WorkspaceID: "ws1", Name: "migrate", Branch: "migrate", Dir: "/work/threads/migrate", Components: []string{"norns", "web"}, CreatedAt: t0.Add(-30 * time.Minute)},
				Workspace: "norns-dev", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting, Agents: 1, Waiting: "Claude needs your permission to use Bash", Ask: ask},
			{Thread: model.Thread{ID: "th_old", WorkspaceID: "main", Name: "old-work", Branch: "old-work", CreatedAt: t0.Add(-3 * 24 * time.Hour), ArchivedAt: t0.Add(-24 * time.Hour)},
				Workspace: "main", Activity: model.ActivityDone},
		},
		Agents: []proto.AgentView{
			{Agent: model.Agent{ID: "a1", WorkspaceID: "main", Name: "claude", Profile: "claude", Dir: "/home/a/projects/egdir", Lifecycle: model.LifecycleLive, Observation: hook(model.ActivityWorking, 3*time.Minute)},
				Workspace: "main", Activity: model.ActivityWorking},
			{Agent: model.Agent{ID: "a2", WorkspaceID: "main", ThreadID: "th_fix", Name: "fix-login", Profile: "claude", Dir: "/home/a/threads/fix-login/egdir", Lifecycle: model.LifecycleLive, Observation: hook(model.ActivityWorking, 5*time.Minute)},
				Workspace: "main", Activity: model.ActivityWorking},
			{Agent: model.Agent{ID: "a3", WorkspaceID: "main", ThreadID: "th_fix", Name: "fix-login-sh", Dir: "/home/a/threads/fix-login/egdir", Lifecycle: model.LifecycleShell},
				Workspace: "main", Activity: model.ActivityUnknown, Inferred: true},
			{Agent: model.Agent{ID: "a4", WorkspaceID: "ws1", ThreadID: "th_mig", Name: "migrate", Profile: "claude", Dir: "/work/threads/migrate/norns", Lifecycle: model.LifecycleLive, Observation: hook(model.ActivityWaiting, 10*time.Minute)},
				Workspace: "norns-dev", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting, Ask: ask},
			{Agent: model.Agent{ID: "a5", WorkspaceID: "ws1", Name: "norns", Profile: "claude", Dir: "/work/norns", Lifecycle: model.LifecycleLive, Observation: hook(model.ActivityIdle, time.Hour)},
				Workspace: "norns-dev", Activity: model.ActivityIdle},
		},
	}
}

// hosts wraps one state as the single host of a listing.
func hosts(st proto.State) []hostState { return []hostState{{name: st.Host, state: st}} }

// rowNames flattens rows to their first column, for order checks.
func rowNames(rows []lsRow) string {
	var names []string
	for _, r := range rows {
		names = append(names, r.name())
	}
	return strings.Join(names, "|")
}

// Two workspaces draw workspace headings; the one host draws none. Threads
// come first with their windows beneath, then windows outside any thread.
func TestLsGroupsByWorkspaceThreadWindow(t *testing.T) {
	pinNow(t)
	st := fakeState()
	var buf bytes.Buffer
	printHosts(&buf, hosts(st))
	want := strings.Join([]string{
		"NAME              STATE    SINCE  ATTENTION  LIFECYCLE  DIR",
		"main                                         workspace  /home/a/projects",
		"  fix-login       working  2h                thread     /home/a/threads/fix-login",
		"    fix-login     working  5m                live       /home/a/threads/fix-login/egdir",
		"    fix-login-sh  unknown  -                 shell      /home/a/threads/fix-login/egdir",
		"  claude          working  3m                live       /home/a/projects/egdir",
		"norns-dev         ready                      workspace  egdir-norns-dev",
		"  migrate         waiting  30m    waiting    thread     /work/threads/migrate",
		"    migrate       waiting  10m    waiting    live       /work/threads/migrate/norns",
		"  norns           idle     1h                live       /work/norns",
		"5 windows on box, 4 running an agent; ? = reported long ago, ~ = inferred from tmux, not reported",
		"",
	}, "\n")
	if got := buf.String(); got != want {
		t.Fatalf("ls output:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(buf.String(), "old-work") {
		t.Fatal("closed thread listed")
	}
}

// One workspace draws no heading: its threads and windows start at the margin.
func TestLsOneWorkspaceHasNoHeading(t *testing.T) {
	st := fakeState()
	st.Workspaces = st.Workspaces[:1]
	st.Threads = st.Threads[:1]
	st.Agents = st.Agents[:3]
	rows := groupRows(hosts(st))
	if got := rowNames(rows); got != "fix-login|  fix-login|  fix-login-sh|claude" {
		t.Fatalf("rows: %s", got)
	}
	for _, r := range rows {
		if r.workspace != nil || r.host != nil {
			t.Fatalf("heading drawn for the only workspace on the only host: %+v", r)
		}
	}
}

// A stopped workspace keeps its row, saying so, even when it is the only
// one; its open threads list beneath it with no windows.
func TestLsShowsStoppedWorkspace(t *testing.T) {
	pinNow(t)
	st := fakeState()
	st.Workspaces = []model.Workspace{{ID: "host:stack", Name: "stack", Kind: "host", Session: "stack", Location: "/Users/a/work/stack"}}
	st.Threads = nil
	st.Agents = nil
	var buf bytes.Buffer
	printHosts(&buf, hosts(st))
	want := strings.Join([]string{
		"NAME   STATE    SINCE  ATTENTION  LIFECYCLE  DIR",
		"stack  stopped                    workspace  /Users/a/work/stack",
		"0 windows on box, 0 running an agent; ? = reported long ago, ~ = inferred from tmux, not reported",
		"",
	}, "\n")
	if got := buf.String(); got != want {
		t.Fatalf("stopped workspace:\n%s\nwant:\n%s", got, want)
	}
	st.Threads = []proto.ThreadView{{Thread: model.Thread{ID: "th_q", WorkspaceID: "host:stack", Name: "q", Dir: "/Users/a/work/stack/threads/q", CreatedAt: t0.Add(-time.Hour)}, Workspace: "stack"}}
	rows := groupRows(hosts(st))
	if got := rowNames(rows); got != "stack|  q" {
		t.Fatalf("stopped workspace with a thread: %s", got)
	}
	if rows[1].thread == nil || threadState(*rows[1].thread) != "unknown" {
		t.Fatalf("a thread with no windows has no state: %+v", rows[1])
	}
}

// Two hosts draw host headings above the workspace ones, and a host that
// did not answer is one line saying why.
func TestLsGroupsByHost(t *testing.T) {
	pinNow(t)
	st := fakeState()
	st.Workspaces = st.Workspaces[:1]
	st.Threads = st.Threads[:1]
	st.Agents = st.Agents[:3]
	hs := []hostState{{name: "mac", state: st}, {name: "box", err: errors.New("ssh: connection refused")}}
	rows := groupRows(hs)
	if got := rowNames(rows); got != "mac|  fix-login|    fix-login|    fix-login-sh|  claude|box" {
		t.Fatalf("rows: %s", got)
	}
	var buf bytes.Buffer
	printHosts(&buf, hs)
	lines := strings.Split(buf.String(), "\n")
	if got := strings.Fields(lines[1]); strings.Join(got, " ") != "mac host" {
		t.Errorf("host heading: %q", lines[1])
	}
	if got := strings.Fields(lines[6]); strings.Join(got, " ") != "box unreachable host ssh: connection refused" {
		t.Errorf("unreachable host: %q", lines[6])
	}
	if !strings.HasPrefix(lines[7], "3 windows on 2 hosts, 2 running an agent;") {
		t.Errorf("footer: %q", lines[7])
	}
	// Two hosts and two workspaces on one of them: both levels draw headings.
	hs[0].state = fakeState()
	if got := rowNames(groupRows(hs)); !strings.HasPrefix(got, "mac|  main|    fix-login|      fix-login|") || !strings.Contains(got, "|  norns-dev|    migrate|") {
		t.Fatalf("two levels of headings: %s", got)
	}
}

// A workspace a thread or window names that the state does not list still
// gets its place, named as the thread or window names it.
func TestLsUnlistedWorkspace(t *testing.T) {
	st := fakeState()
	st.Workspaces = st.Workspaces[:1]
	if got := rowNames(groupRows(hosts(st))); !strings.Contains(got, "|norns-dev|  migrate|") {
		t.Fatalf("rows: %s", got)
	}
}

func TestLsWindowOfClosedThreadIsLoose(t *testing.T) {
	st := fakeState()
	st.Agents[1].ThreadID = "th_old"
	for _, r := range groupRows(hosts(st)) {
		if r.agent != nil && r.agent.ID == "a2" && r.depth > 1 {
			t.Fatal("window of a closed thread was indented under it")
		}
	}
}

func TestAttentionListsThreadsFirst(t *testing.T) {
	pinNow(t)
	st := fakeState()
	// A second loose window with an older ask than the thread's, to show
	// that threads still come first.
	st.Agents[4].Activity, st.Agents[4].Attention = model.ActivityWaiting, model.AttentionWaiting
	rows := attentionRows(st)
	if got, want := rowNames(rows), "norns-dev/migrate|  migrate|norns-dev/norns"; got != want {
		t.Fatalf("queue %q, want %q", got, want)
	}
	if rows[0].thread == nil {
		t.Fatal("the thread row comes first")
	}
	st = fakeState()
	for i := range st.Agents {
		st.Agents[i].Attention = model.AttentionNone
	}
	st.Threads[1].Attention = model.AttentionNone
	if rows := attentionRows(st); len(rows) != 0 {
		t.Fatalf("quiet state still queues %d rows", len(rows))
	}
}

func TestThreadLs(t *testing.T) {
	pinNow(t)
	st := fakeState()
	var buf bytes.Buffer
	printThreads(&buf, st.Threads, false)
	want := strings.Join([]string{
		"WORKSPACE  THREAD     STATE    ATTENTION  AGENTS  WAITING ON                                AGE",
		"main       fix-login  working             2                                                 2h",
		"norns-dev  migrate    waiting  waiting    1       Claude needs your permission to use Bash  30m",
		"",
	}, "\n")
	if got := buf.String(); got != want {
		t.Fatalf("thread ls:\n%s\nwant:\n%s", got, want)
	}
	buf.Reset()
	printThreads(&buf, st.Threads, true)
	if !strings.Contains(buf.String(), "main       old-work   done") {
		t.Fatalf("-a should list the closed thread as done:\n%s", buf.String())
	}
	buf.Reset()
	printThreads(&buf, nil, false)
	if !strings.HasPrefix(buf.String(), "no open threads") {
		t.Fatalf("empty list: %q", buf.String())
	}
}

func TestThreadShow(t *testing.T) {
	pinNow(t)
	st := fakeState()
	var buf bytes.Buffer
	printThread(&buf, st, st.Threads[1])
	out := buf.String()
	for _, want := range []string{
		"norns-dev/migrate  id th_mig\n",
		"  state      waiting  attention waiting  windows 1\n",
		"  branch     migrate\n",
		"  components norns, web\n",
		"  waiting    Claude needs your permission to use Bash\n",
		"  ask        permission Bash rm -rf build\n",
		"  windows:\n",
		"    migrate  waiting  10m  waiting  live  /work/threads/migrate/norns\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	buf.Reset()
	printThread(&buf, st, st.Threads[2])
	if out := buf.String(); !strings.Contains(out, "  archived   ") || !strings.Contains(out, "  no windows\n") {
		t.Fatalf("archived thread:\n%s", out)
	}
	// A settled thread says so, open and listed.
	settled := st.Threads[0]
	settled.SettledAt = settled.CreatedAt.Add(time.Hour)
	buf.Reset()
	printThread(&buf, st, settled)
	if out := buf.String(); !strings.Contains(out, "  state      settled") || !strings.Contains(out, "  settled    ") {
		t.Fatalf("settled thread:\n%s", out)
	}
}

func TestFindThread(t *testing.T) {
	st := fakeState()
	for ref, want := range map[string]string{"th_mig": "th_mig", "migrate": "th_mig", "norns-dev/migrate": "th_mig", "ws1/migrate": "th_mig", "main/fix-login": "th_fix", "old-work": "th_old"} {
		got, err := findThread(st, ref)
		if err != nil || got.ID != want {
			t.Errorf("%s: %v %v, want %s", ref, got.ID, err, want)
		}
	}
	if _, err := findThread(st, "nothing"); err == nil || !strings.Contains(err.Error(), `no thread "nothing"`) {
		t.Fatalf("unknown ref: %v", err)
	}
	// The open thread wins over a closed one of the same name; two open
	// ones need a workspace.
	st.Threads = append(st.Threads, proto.ThreadView{Thread: model.Thread{ID: "th_fix2", WorkspaceID: "ws1", Name: "fix-login"}, Workspace: "norns-dev"})
	if _, err := findThread(st, "fix-login"); err == nil || !strings.Contains(err.Error(), "2 threads") {
		t.Fatalf("ambiguous ref: %v", err)
	}
	if got, err := findThread(st, "norns-dev/fix-login"); err != nil || got.ID != "th_fix2" {
		t.Fatalf("qualified ref: %v %v", got.ID, err)
	}
	st.Threads[3].ArchivedAt = t0
	if got, err := findThread(st, "fix-login"); err != nil || got.ID != "th_fix" {
		t.Fatalf("open thread should win: %v %v", got.ID, err)
	}
}

func TestThreadAgent(t *testing.T) {
	st := fakeState()
	if a, ok := threadAgent(st, st.Threads[0]); !ok || a.ID != "a2" {
		t.Fatalf("the window named after the thread: %v %v", a.ID, ok)
	}
	st.Agents[1].Name = "fix-login-2"
	if a, ok := threadAgent(st, st.Threads[0]); !ok || a.ID != "a2" {
		t.Fatalf("else the first agent window, not the shell: %v %v", a.ID, ok)
	}
	if _, ok := threadAgent(st, st.Threads[2]); ok {
		t.Fatal("a thread with no windows has no agent")
	}
}

func TestThreadNewParams(t *testing.T) {
	var warn bytes.Buffer
	p, err := threadNewParams([]string{"fix-login", "-w", "norns-dev", "-r", "egdir", "-r", "norns,web", "-c", "api", "-m", "fix the login flow", "--profile", "claude"}, &warn)
	if err != nil {
		t.Fatal(err)
	}
	want := proto.ThreadNewParams{Workspace: "norns-dev", Name: "fix-login", Projects: []string{"egdir", "norns", "web"}, Components: []string{"api"}, Profile: "claude", Message: "fix the login flow"}
	if strings.Join(p.Projects, ",") != strings.Join(want.Projects, ",") || strings.Join(p.Components, ",") != "api" ||
		p.Workspace != want.Workspace || p.Name != want.Name || p.Profile != want.Profile || p.Message != want.Message {
		t.Fatalf("got %+v, want %+v", p, want)
	}
	if warn.Len() != 0 {
		t.Fatalf("-r warned: %q", warn.String())
	}
	// Neither -r nor -c is needed; the supervisor insists only on main.
	if p, err := threadNewParams([]string{"-m", "hello", "quick"}, &warn); err != nil || p.Name != "quick" || p.Message != "hello" || len(p.Projects)+len(p.Components) != 0 {
		t.Fatalf("flags before the name, no repository: %+v %v", p, err)
	}
	// -p still works, says so once, and lands with -r.
	p, err = threadNewParams([]string{"fix", "-p", "egdir", "-r", "norns"}, &warn)
	if err != nil || strings.Join(p.Projects, ",") != "norns,egdir" {
		t.Fatalf("-p: %+v %v", p, err)
	}
	if got := warn.String(); !strings.Contains(got, "-p is now -r") || strings.Count(got, "\n") != 1 {
		t.Fatalf("warning: %q", got)
	}
	for _, args := range [][]string{{}, {"a", "b"}} {
		if _, err := threadNewParams(args, io.Discard); err == nil || !strings.Contains(err.Error(), "usage: eg thread new") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestWorkspaceNewParams(t *testing.T) {
	cwd, _ := os.Getwd()
	p, err := workspaceNewParams([]string{"stack", "--dir", "work/stack", "https://github.com/nornscode/egdir.git", "git@github.com:nornscode/norns.git", "box:repos/web.git", "../elsewhere/gamma", "/abs/delta"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "stack" || p.Dir != filepath.Join(cwd, "work", "stack") {
		t.Fatalf("name and dir: %+v", p)
	}
	want := []string{"https://github.com/nornscode/egdir.git", "git@github.com:nornscode/norns.git", "box:repos/web.git", filepath.Join(filepath.Dir(cwd), "elsewhere", "gamma"), "/abs/delta"}
	if strings.Join(p.Repos, " ") != strings.Join(want, " ") {
		t.Fatalf("repos:\n%v\nwant\n%v", p.Repos, want)
	}
	// Bound for another host, paths go as typed; the flag may follow the name.
	p, err = workspaceNewParams([]string{"stack", "-dir", "work/stack", "../gamma"}, false)
	if err != nil || p.Dir != "work/stack" || p.Repos[0] != "../gamma" {
		t.Fatalf("remote: %+v %v", p, err)
	}
	if p, err := workspaceNewParams([]string{"solo"}, true); err != nil || p.Dir != "" || len(p.Repos) != 0 {
		t.Fatalf("a bare name: %+v %v", p, err)
	}
	if _, err := workspaceNewParams(nil, true); err == nil || !strings.Contains(err.Error(), "usage: eg workspace new") {
		t.Fatalf("no name: %v", err)
	}
	for s, want := range map[string]bool{"https://x/y.git": true, "git@x:y.git": true, "box:y.git": true, "./y.git": false, "/tmp/y.git": false, "y": false, "y.git": false} {
		if isGitURL(s) != want {
			t.Errorf("isGitURL(%q) = %v", s, !want)
		}
	}
}

func TestWorkspaceAdoptParams(t *testing.T) {
	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	projects := filepath.Join(dir, "projects")
	elsewhere := filepath.Join(dir, "elsewhere", "gamma")
	// A bare name goes as it is, for the host to resolve under its own
	// [paths] projects; a path is taken as given. Adopt is set, so the host
	// links and checks, and clones nothing.
	p, err := workspaceAdoptParams([]string{"shop", "web", filepath.Join(projects, "api"), elsewhere}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"web", filepath.Join(projects, "api"), elsewhere}
	if p.Name != "shop" || p.Dir != "" || !p.Adopt || strings.Join(p.Repos, " ") != strings.Join(want, " ") {
		t.Fatalf("params: %+v\nwant repos %v", p, want)
	}
	// On this machine a relative path is made absolute, and ~ expanded, since
	// the supervisor's cwd is not ours.
	t.Setenv("HOME", dir)
	wd, _ := os.Getwd()
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(projects); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	p, err = workspaceAdoptParams([]string{"shop", "./web", "../elsewhere/gamma", "~/projects/api", "nope"}, true)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{filepath.Join(projects, "web"), elsewhere, filepath.Join(projects, "api"), "nope"}
	if strings.Join(p.Repos, " ") != strings.Join(want, " ") {
		t.Fatalf("paths: %v\nwant %v", p.Repos, want)
	}
	// Bound for another host, a path is that host's and nothing is touched;
	// a bare name still resolves there, never against this machine.
	p, err = workspaceAdoptParams([]string{"shop", "nope", "../gamma", "~/x"}, false)
	if err != nil || strings.Join(p.Repos, " ") != "nope ../gamma ~/x" || !p.Adopt {
		t.Fatalf("remote: %+v %v", p, err)
	}
	// A URL is not adopted; new clones.
	if _, err := workspaceAdoptParams([]string{"shop", "https://github.com/nornscode/egdir.git"}, true); err == nil || !strings.Contains(err.Error(), "eg workspace new clones") {
		t.Fatalf("url: %v", err)
	}
	for _, args := range [][]string{nil, {"shop"}, {"-x", "web"}} {
		if _, err := workspaceAdoptParams(args, true); err == nil || !strings.Contains(err.Error(), "usage: eg workspace adopt") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for s, want := range map[string]bool{"web": true, "web.git": true, "./web": false, "../web": false, "/abs/web": false, "~/web": false, "a/b": false, "": false} {
		if isBareName(s) != want {
			t.Errorf("isBareName(%q) = %v", s, !want)
		}
	}
}

func TestWorkspaceLs(t *testing.T) {
	st := fakeState()
	st.Workspaces = append(st.Workspaces, model.Workspace{ID: "host:stack", Name: "stack", Kind: "host", Session: "stack", Location: "/Users/a/work/stack"})
	var buf bytes.Buffer
	printWorkspaces(&buf, st.Workspaces)
	want := strings.Join([]string{
		"NAME       STATE    FOLDER",
		"main       running  /home/a/projects",
		"norns-dev  ready    egdir-norns-dev",
		"stack      stopped  /Users/a/work/stack",
		"",
	}, "\n")
	if got := buf.String(); got != want {
		t.Fatalf("workspace ls:\n%s\nwant:\n%s", got, want)
	}
	buf.Reset()
	printWorkspaces(&buf, nil)
	if !strings.HasPrefix(buf.String(), "no workspaces; eg workspace new") {
		t.Fatalf("empty: %q", buf.String())
	}
}

func TestEntriesOnePerLine(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 10, 30, 10, m, 0, 0, time.Local) }
	entries := []proto.Entry{
		{At: at(36), Role: "assistant", Text: "Hello.\n\nI'm here  to help with\tthe login flow and everything else you might need today."},
		{At: at(37), Role: "tool", Tool: "Bash", Arg: "go test ./..."},
		{At: at(38), Role: "ask", Text: "permission", Tool: "Bash", Arg: "rm -rf build"},
		{Role: "user", Text: "fix it"},
	}
	var buf bytes.Buffer
	printEntries(&buf, entries, 60, false)
	want := strings.Join([]string{
		"10:36 assistant  Hello. I'm here to help with the login flo…",
		"10:37 tool  Bash go test ./...",
		"10:38 ask  permission Bash rm -rf build",
		"--:-- user  fix it",
		"",
	}, "\n")
	if got := buf.String(); got != want {
		t.Fatalf("entries:\n%s\nwant:\n%s", got, want)
	}
	if got := cut("héllo wörld", 6); got != "héllo…" {
		t.Fatalf("cut counts runes: %q", got)
	}
	if got := cut("short", 0); got != "short" {
		t.Fatalf("width 0 leaves it: %q", got)
	}
}

// A subagent's lines fold under the call that started it, in eg log too;
// -a prints them there, set in.
func TestLogFoldsSubagents(t *testing.T) {
	entries := []proto.Entry{
		{Role: "user", Text: "find the key"},
		{Role: "tool", Tool: "Agent", Arg: "find the key", Call: "toolu_a", Subagent: "Explore"},
		{Role: "user", Text: "Search for the dedupe key.", Side: "a1b2", Parent: "toolu_a"},
		{Role: "tool", Tool: "Grep", Arg: "dedupe", Side: "a1b2", Parent: "toolu_a"},
		{Role: "assistant", Text: "It is in store.go."},
		{Role: "assistant", Text: "early", Side: "a9", Parent: "toolu_gone"},
	}
	var buf bytes.Buffer
	printEntries(&buf, entries, 80, false)
	want := strings.Join([]string{
		"--:-- user  find the key",
		"--:-- tool  Agent find the key",
		"      ▸ Explore · 2 entries",
		"--:-- assistant  It is in store.go.",
		"      ▸ subagent · 1 entry",
		"",
	}, "\n")
	if got := buf.String(); got != want {
		t.Fatalf("folded:\n%s\nwant:\n%s", got, want)
	}
	buf.Reset()
	printEntries(&buf, entries, 80, true)
	if got := buf.String(); !strings.Contains(got, "      ▾ Explore\n      │ --:-- user  Search for the dedupe key.\n      │ --:-- tool  Grep dedupe\n") {
		t.Fatalf("open:\n%s", got)
	}
	if args, ok := cutFlag([]string{"-a", "egdir", "5"}, "-a"); !ok || len(args) != 2 {
		t.Fatalf("cutFlag: %v %v", args, ok)
	}
}

func TestLimitArg(t *testing.T) {
	if n, err := limitArg([]string{"egdir"}, 1); err != nil || n != logDefault {
		t.Fatalf("default: %d %v", n, err)
	}
	if n, err := limitArg([]string{"egdir", "7"}, 1); err != nil || n != 7 {
		t.Fatalf("given: %d %v", n, err)
	}
	if _, err := limitArg([]string{"egdir", "lots"}, 1); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestUsageMentionsThreadsAndWorkspaces(t *testing.T) {
	for _, want := range []string{"eg thread new NAME [-w WORKSPACE] [-r REPO]...", "eg thread resume THREAD", "eg thread ls", "eg thread show THREAD", "eg thread log THREAD [N]", "eg thread settle THREAD", "eg thread archive THREAD", "eg log AGENT [N]"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage lacks %q", want)
		}
		if !strings.HasPrefix(want, "eg log") && !strings.Contains(threadUsage, want) {
			t.Errorf("thread usage lacks %q", want)
		}
	}
	for _, want := range []string{"eg workspace new NAME [--dir DIR] [URL|PATH...]", "eg workspace adopt NAME REPO...", "eg workspace ls", "eg workspace start|stop|rm NAME"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
	for _, want := range []string{"eg workspace new NAME [--dir DIR] [URL|PATH...]", "eg workspace adopt NAME REPO...", "eg workspace ls", "eg workspace start NAME", "eg workspace stop NAME", "eg workspace rm NAME"} {
		if !strings.Contains(workspaceUsage, want) {
			t.Errorf("workspace usage lacks %q", want)
		}
	}
	for _, gone := range []string{"-p PROJECT", "GIT_URL", "~/projects/NAME"} {
		if strings.Contains(usage, gone) || strings.Contains(threadUsage, gone) {
			t.Errorf("usage still says %q", gone)
		}
	}
	if !strings.Contains(usage, "eg new is the same") || !strings.Contains(workspaceUsage, "eg new is eg workspace new") {
		t.Error("usage does not say eg new is eg workspace new")
	}
}

func TestCLIHostDefaultsToThisMachine(t *testing.T) {
	cfg := config.Default()
	cfg.Hosts = map[string]config.Host{"local": {}, "box": {SSH: "me@box"}}
	t.Setenv("EG_HOST", "")
	t.Setenv("EG_ENV", "")
	if h, err := cliHost(cfg); err != nil || h.Name != "local" || box(cfg) != nil {
		t.Fatal(h, err)
	}
	t.Setenv("EG_HOST", "box")
	if h, err := cliHost(cfg); err != nil || h.Name != "box" || box(cfg) == nil || box(cfg).Host != "me@box" {
		t.Fatal(h, err)
	}
	t.Setenv("EG_HOST", "other@cloud")
	if h, err := cliHost(cfg); err != nil || h.SSH != "other@cloud" {
		t.Fatal(h, err)
	}
	t.Setenv("EG_HOST", "cloud")
	if _, err := cliHost(cfg); err == nil {
		t.Fatal("an unknown host name should be an error")
	}
	t.Setenv("EG_HOST", "")
	t.Setenv("EG_ENV", "box")
	if h, err := cliHost(cfg); err != nil || h.Name != "box" {
		t.Fatal("EG_ENV should still pick a host:", h, err)
	}
	t.Setenv("EG_ENV", "")
	cfg.Defaults.Host = "box"
	if h, err := cliHost(cfg); err != nil || h.Name != "box" {
		t.Fatal("[defaults] host should pick a host:", h, err)
	}
	cfg.Defaults.Host = ""
	cfg.Hosts = map[string]config.Host{"box": {SSH: "me@box"}}
	if h, err := cliHost(cfg); err != nil || h.Name != "box" {
		t.Fatal("with no local host the first host is the default:", h, err)
	}
}

// The commands against a real supervisor on a private tmux server
// (-L eg-test-cli), as a person would run them, with the daemon in this
// process and the home directory pointed at a temp folder so the thread's
// Claude links land there. Skipped without tmux or git.

func TestCommandsAgainstDaemon(t *testing.T) {
	for _, tool := range []string{"tmux", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := tmux.Server{SocketName: "eg-test-cli"}
	run := func(args ...string) {
		_, _ = (tmux.ExecRunner{}).Run(ctx, srv.Argv(args...))
	}
	run("kill-server")
	t.Cleanup(func() { run("kill-server") })
	// A short path: the socket must stay under the Unix limit.
	dir, err := os.MkdirTemp("", "egcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	dir, _ = filepath.EvalSymlinks(dir)
	t.Setenv("HOME", filepath.Join(dir, "home"))

	cfg := config.Default()
	cfg.Hosts = map[string]config.Host{"here": {}}
	cfg.Tmux.SocketName = srv.SocketName
	cfg.Paths.Socket = filepath.Join(dir, "eg.sock")
	cfg.Paths.Events = filepath.Join(dir, "events")
	cfg.Paths.Workspaces = filepath.Join(dir, "workspaces")
	cfg.Paths.Projects = filepath.Join(dir, "projects")
	cfg.Paths.Threads = filepath.Join(dir, "threads")
	cfg.Paths.Work = filepath.Join(dir, "work")
	cfg.Profiles["sleeper"] = config.Profile{Command: []string{"sleep", "300"}, Resume: []string{"sleep", "300"}, Interrupt: []string{"C-c"}}
	st, err := store.Open(filepath.Join(dir, "eg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := supervisor.New(cfg, st, log.New(io.Discard, "", 0))
	go func() { _ = supervisor.NewDaemon(svc, cfg.Paths.Socket).Serve(ctx) }()
	var c *client.Client
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c, err = client.Dial(cfg.Paths.Socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not listen: %v", err)
		}
	}
	defer c.Close()
	var buf bytes.Buffer
	was := stdout
	stdout = &buf
	t.Cleanup(func() { stdout = was })
	out := func(f func() error) string {
		buf.Reset()
		if err := f(); err != nil {
			t.Fatalf("%v (after %q)", err, buf.String())
		}
		return buf.String()
	}

	alpha := bareRepo(t, dir, "alpha")
	adopted := filepath.Join(dir, "elsewhere", "gamma")
	gitIn(t, dir, "init", "-q", "-b", "main", adopted)
	gitIn(t, adopted, "commit", "-q", "--allow-empty", "-m", "init")
	folder := filepath.Join(dir, "work", "stack")

	// new: the folder, a clone, a link, and a session with one shell.
	got := out(func() error { return cmdWorkspaceNew(ctx, cfg, c, []string{"stack", alpha, adopted}) })
	if !strings.HasPrefix(got, "stack open at "+folder+";") {
		t.Fatalf("new: %q", got)
	}
	if _, err := os.Stat(filepath.Join(folder, "alpha", "README")); err != nil {
		t.Fatalf("alpha not cloned: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(folder, "gamma")); err != nil || target != adopted {
		t.Fatalf("gamma not linked: %q %v", target, err)
	}
	got = out(func() error { return cmdWorkspaceLs(ctx, c, nil) })
	if !strings.Contains(got, "stack  running  "+folder) {
		t.Fatalf("workspace ls: %q", got)
	}
	// A new workspace opens no shell: with nothing under it, the workspace
	// is its own row, and its hold window is not listed.
	got = out(func() error { return cmdLs(ctx, c, nil) })
	if !strings.Contains(got, "stack ") || !strings.Contains(got, "workspace  "+folder) || !strings.Contains(got, "0 windows on ") {
		t.Fatalf("ls with one running workspace:\n%s", got)
	}

	// A thread with no -r takes both repositories.
	got = out(func() error { return cmdThreadNew(ctx, c, []string{"fix", "-w", "stack", "--profile", "sleeper"}) })
	if !strings.HasPrefix(got, "stack/fix open in "+filepath.Join(folder, "threads", "fix")+" (th_") {
		t.Fatalf("thread new: %q", got)
	}
	for _, repo := range []string{"alpha", "gamma"} {
		if _, err := os.Stat(filepath.Join(folder, "threads", "fix", repo, ".git")); err != nil {
			t.Fatalf("worktree of %s: %v", repo, err)
		}
	}
	got = out(func() error { return cmdLs(ctx, c, nil) })
	if !strings.Contains(got, "\nfix  ") || !strings.Contains(got, "\n  fix/sleeper  ") {
		t.Fatalf("ls with a thread:\n%s", got)
	}
	// A second agent comes into the thread as fix/sleeper-2; one outside a thread is refused here.
	got = out(func() error { return cmdLaunch(ctx, c, false, []string{"fix", "-p", "sleeper"}) })
	if !strings.HasPrefix(got, "stack/fix/sleeper-2 running in ") {
		t.Fatalf("launch in a thread: %q", got)
	}
	if err := cmdLaunch(ctx, c, false, []string{"loose", "-w", "stack", "-p", "sleeper"}); err == nil || !strings.Contains(err.Error(), "starts in a thread") {
		t.Fatalf("launch outside a thread off main: %v", err)
	}

	// stop keeps the folder and the record; ls says stopped.
	got = out(func() error { return cmdWorkspace(ctx, cfg, c, []string{"stop", "stack"}) })
	if !strings.HasPrefix(got, "stack stopped; "+folder+" is kept") {
		t.Fatalf("stop: %q", got)
	}
	if _, err := (tmux.ExecRunner{}).Run(ctx, srv.Argv("has-session", "-t", "=stack")); err == nil {
		t.Fatal("session still there after stop")
	}
	got = out(func() error { return cmdLs(ctx, c, nil) })
	if !strings.HasPrefix(strings.Join(strings.Fields(strings.Split(got, "\n")[1]), " "), "stack stopped workspace "+folder) {
		t.Fatalf("ls with a stopped workspace:\n%s", got)
	}

	// resume starts the workspace and the thread's agent again.
	got = out(func() error { return cmdThreadResume(ctx, c, []string{"fix"}) })
	if !strings.HasPrefix(got, "stack/fix resumed in "+filepath.Join(folder, "threads", "fix")+" (th_") {
		t.Fatalf("resume: %q", got)
	}
	if _, err := (tmux.ExecRunner{}).Run(ctx, srv.Argv("has-session", "-t", "=stack")); err != nil {
		t.Fatal("session not back after resume")
	}
	got = out(func() error { return cmdWorkspaceLs(ctx, c, nil) })
	if !strings.Contains(got, "stack  running") {
		t.Fatalf("workspace ls after resume: %q", got)
	}

	// rm forgets the record and kills the session; the folder stays.
	got = out(func() error { return cmdWorkspace(ctx, cfg, c, []string{"rm", "stack"}) })
	if !strings.HasPrefix(got, "stack forgotten; "+folder+" is kept") {
		t.Fatalf("rm: %q", got)
	}
	if _, err := os.Stat(filepath.Join(folder, "alpha", "README")); err != nil {
		t.Fatalf("rm touched the folder: %v", err)
	}
	got = out(func() error { return cmdWorkspaceLs(ctx, c, nil) })
	if !strings.HasPrefix(got, "no workspaces") {
		t.Fatalf("workspace ls after rm: %q", got)
	}
	if err := cmdWorkspace(ctx, cfg, c, []string{"start", "stack"}); err == nil {
		t.Fatal("start of a forgotten workspace succeeded")
	}

	// adopt: checkouts that exist under the host's [paths] projects, by name
	// or path, become links in a new folder under work, with the recipe
	// skeleton; the link targets printed come from that skeleton.
	for _, name := range []string{"web", "api"} {
		checkout := filepath.Join(cfg.Paths.Projects, name)
		gitIn(t, dir, "init", "-q", "-b", "main", checkout)
		gitIn(t, checkout, "commit", "-q", "--allow-empty", "-m", "init")
	}
	shop := filepath.Join(dir, "work", "shop")
	got = out(func() error {
		return cmdWorkspace(ctx, cfg, c, []string{"adopt", "shop", "web", filepath.Join(cfg.Paths.Projects, "api")})
	})
	want := "shop adopted at " + shop + "\n  web -> " + filepath.Join(cfg.Paths.Projects, "web") + "\n  api -> " + filepath.Join(cfg.Paths.Projects, "api") + "\neg thread new NAME -w shop"
	if !strings.HasPrefix(got, want) {
		t.Fatalf("adopt:\n%s\nwant prefix:\n%s", got, want)
	}
	for _, name := range []string{"web", "api"} {
		if target, err := os.Readlink(filepath.Join(shop, name)); err != nil || target != filepath.Join(cfg.Paths.Projects, name) {
			t.Fatalf("%s not linked: %q %v", name, target, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(shop, "egdir.json")); err != nil || !strings.Contains(string(data), `"web"`) || !strings.Contains(string(data), `"api"`) {
		t.Fatalf("recipe skeleton: %v\n%s", err, data)
	}
	got = out(func() error { return cmdWorkspaceLs(ctx, c, nil) })
	if !strings.Contains(got, "shop  running  "+shop) {
		t.Fatalf("workspace ls after adopt: %q", got)
	}
	if err := cmdWorkspace(ctx, cfg, c, []string{"adopt", "shop2", "nope"}); err == nil || !strings.Contains(err.Error(), "no checkout at "+filepath.Join(cfg.Paths.Projects, "nope")) {
		t.Fatalf("adopt of a missing checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "work", "shop2")); err == nil {
		t.Fatal("a failed adopt made a folder")
	}
}

// bareRepo makes a repository with one commit and a bare clone of it, which
// serves as a git URL.
func bareRepo(t *testing.T, dir, name string) string {
	t.Helper()
	src := filepath.Join(dir, "src", name)
	gitIn(t, dir, "init", "-q", "-b", "main", src)
	if err := os.WriteFile(filepath.Join(src, "README"), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, src, "add", "README")
	gitIn(t, src, "commit", "-q", "-m", "init")
	bare := filepath.Join(dir, "remotes", name+".git")
	gitIn(t, dir, "clone", "-q", "--bare", src, bare)
	return bare
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=eg", "GIT_AUTHOR_EMAIL=eg@test", "GIT_COMMITTER_NAME=eg", "GIT_COMMITTER_EMAIL=eg@test", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// workspace rm names the volume its databases were kept in, and the
// command that drops it, when the answer carries one.
func TestWorkspaceRmNamesTheKeptVolume(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var req proto.Request
		if json.NewDecoder(conn).Decode(&req) != nil || req.Method != "workspace.rm" {
			return
		}
		res, _ := json.Marshal(proto.WorkspaceRemoved{Workspace: model.Workspace{Name: "shop", Location: "/w/shop"}, Volume: "egdir-ws-shop-db"})
		_ = json.NewEncoder(conn).Encode(proto.Response{V: 1, ID: req.ID, Result: res})
	}()
	c, err := client.Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var buf bytes.Buffer
	was := stdout
	stdout = &buf
	defer func() { stdout = was }()
	if err := cmdWorkspace(context.Background(), config.Config{}, c, []string{"rm", "shop"}); err != nil {
		t.Fatal(err)
	}
	want := "shop forgotten; /w/shop is kept\nits databases are kept in volume egdir-ws-shop-db; docker volume rm egdir-ws-shop-db drops them\n"
	if buf.String() != want {
		t.Fatalf("rm printed %q", buf.String())
	}
}

// A thread in review leaves the blocked queue for the review queue.
func TestAttentionKeepsReviewApart(t *testing.T) {
	pinNow(t)
	st := fakeState()
	for i := range st.Threads {
		if st.Threads[i].Name == "migrate" {
			st.Threads[i].Review = true
		}
	}
	if got := rowNames(attentionRows(st)); strings.Contains(got, "migrate") {
		t.Fatalf("a thread in review is still blocked: %q", got)
	}
	if got := rowNames(reviewRows(st)); got != "norns-dev/migrate" {
		t.Fatalf("review queue %q", got)
	}
}

func TestCommentParams(t *testing.T) {
	p, err := commentParams([]string{"fix", "demo/a.go:12", "rename", "it"})
	if err != nil || p.Thread != "fix" || p.File != "demo/a.go" || p.Line != 12 || p.Text != "rename it" {
		t.Fatalf("%+v %v", p, err)
	}
	p, _ = commentParams([]string{"fix", "looks", "good"})
	if p.File != "" || p.Text != "looks good" {
		t.Fatalf("%+v", p)
	}
	if _, err := commentParams([]string{"fix"}); err == nil {
		t.Fatal("a comment needs text")
	}
}

func TestThreadNewLater(t *testing.T) {
	p, err := threadNewParams([]string{"tidy", "--later", "-r", "egdir", "-m", "tidy the store"}, io.Discard)
	if err != nil || !p.Later || p.Message != "tidy the store" || p.Name != "tidy" {
		t.Fatalf("%+v %v", p, err)
	}
	if got := threadState(proto.ThreadView{Thread: model.Thread{Planned: true}}); got != "planned" {
		t.Fatalf("state %q", got)
	}
}

// A working agent or thread says the subagents it runs after its state, and
// only then; background shells are never in it.
func TestStateSaysTheSubagentCount(t *testing.T) {
	a := proto.AgentView{Activity: model.ActivityWorking}
	a.Children = model.Children{Running: 2, Shells: 3}
	if got := agentState(a); got != "working · 2 sub" {
		t.Fatalf("agent: %q", got)
	}
	a.Children.Failed = 1
	if got := agentState(a); got != "working · 2 sub, 1 failed" {
		t.Fatalf("agent with a failed child: %q", got)
	}
	a.Activity = model.ActivityIdle
	if got := agentState(a); got != "idle" {
		t.Fatalf("an idle agent: %q", got)
	}
	a.Activity, a.Children = model.ActivityWorking, model.Children{Shells: 2}
	if got := agentState(a); got != "working" {
		t.Fatalf("shells only: %q", got)
	}
	th := proto.ThreadView{Activity: model.ActivityWorking, Children: model.Children{Running: 1}}
	if got := threadState(th); got != "working · 1 sub" {
		t.Fatalf("thread: %q", got)
	}
}
