package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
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
			{ID: "main", Name: "main", Kind: "main", Session: "main"},
			{ID: "ws1", Name: "norns-dev", Kind: "managed", State: "ready", Session: "work"},
		},
		Threads: []proto.ThreadView{
			{Thread: model.Thread{ID: "th_fix", WorkspaceID: "main", Name: "fix-login", Branch: "fix-login", Dir: "/home/a/threads/fix-login", Components: []string{"egdir"}, CreatedAt: t0.Add(-2 * time.Hour)},
				Workspace: "main", Activity: model.ActivityWorking, Agents: 2},
			{Thread: model.Thread{ID: "th_mig", WorkspaceID: "ws1", Name: "migrate", Branch: "migrate", Dir: "/work/threads/migrate", Components: []string{"norns", "web"}, CreatedAt: t0.Add(-30 * time.Minute)},
				Workspace: "norns-dev", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting, Agents: 1, Waiting: "Claude needs your permission to use Bash", Ask: ask},
			{Thread: model.Thread{ID: "th_old", WorkspaceID: "main", Name: "old-work", Branch: "old-work", CreatedAt: t0.Add(-3 * 24 * time.Hour), ClosedAt: t0.Add(-24 * time.Hour)},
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

func TestLsGroupsByWorkspaceThreadWindow(t *testing.T) {
	pinNow(t)
	st := fakeState()
	var buf bytes.Buffer
	printAgents(&buf, st, st.Agents)
	want := strings.Join([]string{
		"WORKSPACE  AGENT           STATE    SINCE  ATTENTION  LIFECYCLE  DIR",
		"main       fix-login       working  2h                thread     /home/a/threads/fix-login",
		"             fix-login     working  5m                live       /home/a/threads/fix-login/egdir",
		"             fix-login-sh  unknown  -                 shell      /home/a/threads/fix-login/egdir",
		"main       claude          working  3m                live       /home/a/projects/egdir",
		"norns-dev  migrate         waiting  30m    waiting    thread     /work/threads/migrate",
		"             migrate       waiting  10m    waiting    live       /work/threads/migrate/norns",
		"norns-dev  norns           idle     1h                live       /work/norns",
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

func TestLsWithoutThreadsIsUnchanged(t *testing.T) {
	pinNow(t)
	st := fakeState()
	st.Threads = nil
	for i := range st.Agents {
		st.Agents[i].ThreadID = ""
	}
	rows := groupRows(st, st.Agents)
	var names []string
	for _, r := range rows {
		if r.thread != nil || r.indent {
			t.Fatalf("thread row or indent without threads: %+v", r)
		}
		names = append(names, r.agent.Name)
	}
	if got := strings.Join(names, " "); got != "claude fix-login fix-login-sh migrate norns" {
		t.Fatalf("order changed: %s", got)
	}
}

func TestLsWindowOfClosedThreadIsLoose(t *testing.T) {
	st := fakeState()
	st.Agents[1].ThreadID = "th_old"
	rows := groupRows(st, st.Agents)
	for _, r := range rows {
		if r.agent != nil && r.agent.ID == "a2" && r.indent {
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
	var got []string
	for _, r := range rows {
		switch {
		case r.thread != nil:
			got = append(got, "thread:"+r.thread.Name)
		case r.indent:
			got = append(got, "  "+r.agent.Name)
		default:
			got = append(got, r.agent.Name)
		}
	}
	if want := "thread:migrate|  migrate|norns"; strings.Join(got, "|") != want {
		t.Fatalf("queue %q, want %q", strings.Join(got, "|"), want)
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
	if out := buf.String(); !strings.Contains(out, "  closed     ") || !strings.Contains(out, "  no windows\n") {
		t.Fatalf("closed thread:\n%s", out)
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
	st.Threads[3].ClosedAt = t0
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
	p, err := threadNewParams([]string{"fix-login", "-w", "norns-dev", "-p", "egdir", "-p", "norns,web", "-c", "api", "-m", "fix the login flow", "--profile", "claude"})
	if err != nil {
		t.Fatal(err)
	}
	want := proto.ThreadNewParams{Workspace: "norns-dev", Name: "fix-login", Projects: []string{"egdir", "norns", "web"}, Components: []string{"api"}, Profile: "claude", Message: "fix the login flow"}
	if strings.Join(p.Projects, ",") != strings.Join(want.Projects, ",") || strings.Join(p.Components, ",") != "api" ||
		p.Workspace != want.Workspace || p.Name != want.Name || p.Profile != want.Profile || p.Message != want.Message {
		t.Fatalf("got %+v, want %+v", p, want)
	}
	if p, err := threadNewParams([]string{"-m", "hello", "quick"}); err != nil || p.Name != "quick" || p.Message != "hello" {
		t.Fatalf("flags before the name: %+v %v", p, err)
	}
	for _, args := range [][]string{{}, {"a", "b"}} {
		if _, err := threadNewParams(args); err == nil || !strings.Contains(err.Error(), "usage: eg thread new") {
			t.Fatalf("%v: %v", args, err)
		}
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
	printEntries(&buf, entries, 60)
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

func TestUsageMentionsThreads(t *testing.T) {
	for _, want := range []string{"eg thread new NAME", "eg thread ls", "eg thread show THREAD", "eg thread log THREAD [N]", "eg thread close THREAD", "eg log AGENT [N]"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage lacks %q", want)
		}
		if !strings.HasPrefix(want, "eg log") && !strings.Contains(threadUsage, want) {
			t.Errorf("thread usage lacks %q", want)
		}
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
