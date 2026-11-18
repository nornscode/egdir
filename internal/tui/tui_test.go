package tui

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/remote"
)

// call is one method the fake supervisor saw.
type call struct {
	method string
	params any
}

// fake stands in for every host's supervisor: it records calls and
// answers the ones a test gave a reply for.
type fake struct {
	calls   []call
	replies map[string]func(params, out any) error
}

func (f *fake) dial(*env) caller {
	return func(method string, params, out any) error {
		f.calls = append(f.calls, call{method, params})
		if r, ok := f.replies[method]; ok {
			return r(params, out)
		}
		return nil
	}
}

func (f *fake) methods() []string {
	var out []string
	for _, c := range f.calls {
		out = append(out, c.method)
	}
	return out
}

func (f *fake) last(method string) (call, bool) {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].method == method {
			return f.calls[i], true
		}
	}
	return call{}, false
}

// testModel is a Model on one host with the given state, 120 by 24.
func testModel(st proto.State) (*Model, *fake) {
	m := newModel(testConfig())
	m.width, m.height = 120, 24
	f := &fake{replies: map[string]func(params, out any) error{}}
	m.dial = f.dial
	m.envs = []*env{{Host: Host{Name: "box"}}}
	m.envs[0].state = st
	m.rebuild()
	return m, f
}

// testConfig is the default config with keys on the actions that are only
// in the palette by default, so tests can reach them by key as before.
func testConfig() config.Config {
	cfg := config.Default()
	for id, keys := range map[string][]string{
		"agent.focus": {"f"}, "agent.last": {"'"}, "agent.interrupt": {"X"}, "agent.ack": {"a"},
		"desk.pull": {"p"}, "desk.release": {"P"}, "agent.resume": {"R"}, "workspace.new": {"C"},
		"thread.launch": {"A"}, "window.close": {"D"}, "window.rename": {"e"}, "window.move_up": {"["},
		"window.move_down": {"]"}, "view.column": {"w"}, "view.refresh": {"ctrl+r"}, "host.toggle": {"tab", "z"},
		"open.dir": {"o"}, "service.tunnel": {"t"},
	} {
		cfg.Keys[id] = keys
	}
	return cfg
}

// mixedState is the fixture most tests share: a workspace, a thread with an
// agent and a shell, a window outside any thread, and a managed workspace
// with a waiting agent.
func mixedState() proto.State {
	return proto.State{
		Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "host", Location: "/home/u/projects", Running: true}, {ID: "ws1", Name: "norns-dev", Kind: "managed", State: "ready"}},
		Threads: []proto.ThreadView{{
			Thread:    model.Thread{ID: "th1", WorkspaceID: "main", Name: "fix-login", Branch: "fix-login", Dir: "/home/u/threads/fix-login", CreatedAt: time.Now().Add(-3 * time.Minute)},
			Workspace: "main", Activity: model.ActivityWorking, Agents: 2,
		}},
		Agents: []proto.AgentView{
			{Agent: model.Agent{ID: "a1", WorkspaceID: "main", ThreadID: "th1", Name: "fix-login", Profile: "claude", Lifecycle: model.LifecycleLive, Index: 2}, Workspace: "main", Activity: model.ActivityWorking},
			{Agent: model.Agent{ID: "a2", WorkspaceID: "main", ThreadID: "th1", Name: "fix-login-sh", Lifecycle: model.LifecycleShell, Command: "zsh", Index: 3}, Workspace: "main", Activity: model.ActivityUnknown},
			{Agent: model.Agent{ID: "a3", WorkspaceID: "main", Name: "egdir", Profile: "claude", Lifecycle: model.LifecycleLive, Index: 1}, Workspace: "main", Activity: model.ActivityIdle},
			{Agent: model.Agent{ID: "a4", WorkspaceID: "ws1", Name: "norns", Profile: "claude", Lifecycle: model.LifecycleLive}, Workspace: "norns-dev", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting},
		},
	}
}

func mixedModel() *Model {
	m, _ := testModel(mixedState())
	return m
}

// run executes a command the way the program would, feeding its messages back.
func run(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			run(m, c)
		}
	default:
		// tea.Sequence's message is an unexported slice of commands: run them in order.
		if v := reflect.ValueOf(msg); v.Kind() == reflect.Slice && v.Type().Elem() == reflect.TypeOf(tea.Cmd(nil)) {
			for i := 0; i < v.Len(); i++ {
				run(m, v.Index(i).Interface().(tea.Cmd))
			}
			return
		}
		_, next := m.Update(msg)
		run(m, next)
	}
}

func keyMsg(k string) tea.KeyPressMsg {
	named := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight, "space": tea.KeySpace}
	if r, ok := named[k]; ok {
		return tea.KeyPressMsg{Code: r}
	}
	if rest, ok := strings.CutPrefix(k, "ctrl+"); ok {
		return tea.KeyPressMsg{Code: rune(rest[0]), Mod: tea.ModCtrl}
	}
	return tea.KeyPressMsg{Code: rune(k[0]), Text: k}
}

func press(m *Model, k string) {
	_, cmd := m.Update(keyMsg(k))
	run(m, cmd)
}

func typeText(m *Model, s string) {
	for _, r := range s {
		if r == ' ' {
			m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			continue
		}
		press(m, string(r))
	}
}

func view(m *Model) []string { return strings.Split(ansi.Strip(m.View().Content), "\n") }

// A host with no workspaces is two lines: the footer naming ? and q, and
// the prompt. Nothing else is printed for a new user.
func TestEmptyStateIsThePromptAndTwoKeys(t *testing.T) {
	m, _ := testModel(proto.State{})
	if len(m.rows) != 0 {
		t.Fatalf("no workspace, no row: %+v", m.rows)
	}
	lines := view(m)
	if len(lines) != m.height {
		t.Fatalf("%d lines for a %d-row screen", len(lines), m.height)
	}
	for i, l := range lines[:len(lines)-2] {
		if strings.TrimSpace(l) != "" {
			t.Fatalf("line %d is not blank: %q", i, l)
		}
	}
	if got := strings.TrimSpace(lines[len(lines)-2]); got != "? help  q quit" {
		t.Fatalf("the footer is ? and q and nothing else, got %q", got)
	}
	if got := strings.TrimSpace(lines[len(lines)-1]); got != ">" {
		t.Fatalf("the last line should be the bare prompt, got %q", got)
	}
	if m.focus != focusPrompt {
		t.Fatal("with nothing listed the prompt has the keys")
	}
	// The two keys the footer names work from the empty prompt.
	press(m, "?")
	if m.mode != modeHelp {
		t.Fatal("? at the empty prompt opens help")
	}
	press(m, "esc")
	_, cmd := m.Update(keyMsg("q"))
	if cmd == nil {
		t.Fatal("q at the empty prompt quits")
	}
	// A box that is unreachable is news, so it gets a row that names it.
	m.envs[0].Err = "unreachable: no route"
	m.rebuild()
	if len(m.rows) != 1 || !strings.Contains(m.rows[0].note, "box: unreachable") {
		t.Fatalf("an unreachable host should show as such: %+v", m.rows)
	}
}

// A fresh flash takes the room of the row's keys; ? and q stay.
func TestFooterKeepsTwoKeysBesideAFlash(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	m.flash = ""
	m.Update(flashMsg("opened fix-login"))
	lines := view(m)
	if got := strings.TrimSpace(lines[len(lines)-2]); got != "? help  q quit   opened fix-login" {
		t.Fatalf("footer with a flash: %q", got)
	}
}

// A folder or a git URL at the prompt makes a workspace named after its
// last element, on this machine when nothing is selected.
func TestPathAtThePromptMakesAWorkspace(t *testing.T) {
	m, f := testModel(proto.State{})
	typeText(m, "/Users/u/work/norns")
	press(m, "enter")
	if _, ok := f.last("workspace.new"); ok || m.launch == nil || m.input.Value() != "norns" {
		t.Fatalf("a path opens the launcher with its name: %v %q", f.methods(), m.input.Value())
	}
	finishLauncher(t, m)
	c, ok := f.last("workspace.new")
	if !ok {
		t.Fatalf("no workspace.new among %v", f.methods())
	}
	p := c.params.(proto.WorkspaceNewParams)
	if p.Name != "norns" || p.Dir != "/Users/u/work/norns" || len(p.Repos) != 0 {
		t.Fatalf("params %+v", p)
	}
	// ~ is this machine's home when the host is this machine.
	typeText(m, "~/work/egdir/")
	press(m, "enter")
	finishLauncher(t, m)
	c, _ = f.last("workspace.new")
	home, _ := os.UserHomeDir()
	if p := c.params.(proto.WorkspaceNewParams); p.Name != "egdir" || p.Dir != filepath.Join(home, "work/egdir") {
		t.Fatalf("params %+v", p)
	}
	// A checkout on this machine is linked into a workspace of its name,
	// never made the workspace folder itself.
	repo := filepath.Join(t.TempDir(), "fulla")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	typeText(m, repo)
	press(m, "enter")
	finishLauncher(t, m)
	c, _ = f.last("workspace.new")
	if p := c.params.(proto.WorkspaceNewParams); p.Name != "fulla" || p.Dir != "" || len(p.Repos) != 1 || p.Repos[0] != repo {
		t.Fatalf("a checkout becomes a repo of the workspace: %+v", p)
	}
	if m.line.Value() != "" {
		t.Fatal("the line is cleared once sent")
	}
}

func TestURLAtThePromptMakesAWorkspaceNamedAfterTheRepository(t *testing.T) {
	m, f := testModel(proto.State{})
	for url, name := range map[string]string{
		"git@github.com:nornscode/egdir.git":  "egdir",
		"https://github.com/nornscode/norns":  "norns",
		"https://example.com/x/fulla.git":     "fulla",
		"/srv/git/bare.git":                   "bare",
		"https://github.com/nornscode/egdir/": "egdir",
	} {
		typeText(m, url)
		press(m, "enter")
		finishLauncher(t, m)
		c, ok := f.last("workspace.new")
		if !ok {
			t.Fatalf("%s: no workspace.new among %v", url, f.methods())
		}
		p := c.params.(proto.WorkspaceNewParams)
		if p.Name != name || len(p.Repos) != 1 || p.Repos[0] != url {
			t.Fatalf("%s: params %+v", url, p)
		}
		if url == "/srv/git/bare.git" && p.Dir != "" {
			t.Fatalf("a path ending in .git is a repository to clone, not a folder: %+v", p)
		}
	}
}

// Text that is neither a path nor a URL, with no workspace to put a thread
// in, is an error line that says what would work.
func TestTextWithNoWorkspaceIsAnError(t *testing.T) {
	m, f := testModel(proto.State{})
	typeText(m, "fix the login")
	press(m, "enter")
	if len(f.calls) != 0 {
		t.Fatalf("nothing should be called: %v", f.methods())
	}
	if m.flash != "" || !strings.Contains(m.errText, "folder or git URL makes a workspace") {
		t.Fatalf("flash %q, error %q", m.flash, m.errText)
	}
	if lines := view(m); !strings.Contains(lines[len(lines)-3], "folder or git URL") {
		t.Fatalf("the error sits above the footer: %q", lines)
	}
}

// A host workspace that is not main needs no project: its thread covers the folder.
func TestTextWithAHostWorkspaceSelectedStartsAThreadThere(t *testing.T) {
	m, f := testModel(proto.State{Workspaces: []model.Workspace{{ID: "host:norns", Name: "norns", Kind: "host", Location: "/Users/u/work/norns", Running: true}}})
	if len(m.rows) != 1 || m.rows[0].wsID != "host:norns" {
		t.Fatalf("a lone empty workspace is one row: %+v", m.rows)
	}
	if line := view(m)[0]; !strings.Contains(line, "norns") || strings.Contains(line, "stopped") {
		t.Fatalf("workspace row: %q", line)
	}
	press(m, "i")
	if !strings.HasPrefix(strings.TrimSpace(view(m)[m.height-1]), "new thread in norns >") {
		t.Fatalf("the prompt says what Enter does: %q", view(m)[m.height-1])
	}
	typeText(m, "Fix the login")
	press(m, "enter")
	if _, ok := f.last("thread.new"); ok || m.launch == nil {
		t.Fatalf("a sentence on a workspace opens the launcher first: %v", f.methods())
	}
	finishLauncher(t, m)
	c, ok := f.last("thread.new")
	if !ok {
		t.Fatalf("no thread.new among %v", f.methods())
	}
	if p := c.params.(proto.ThreadNewParams); p.Workspace != "host:norns" || p.Name != "fix-the-login" || len(p.Projects) != 0 ||
		p.Profile != "claude" || p.Model != "claude-opus-5-5" || p.Message != "Fix the login" {
		t.Fatalf("params %+v", p)
	}
	if m.mode != modeNav {
		t.Fatal("no project prompt off main")
	}
	// Once the thread exists it stands for the workspace: no heading, and
	// the thread's row selected. Up from the prompt selects nothing, and a
	// line then starts another thread in the only workspace.
	th := proto.ThreadView{Thread: model.Thread{ID: "th1", WorkspaceID: "host:norns", Name: "fix-the-login"}, Workspace: "norns", Activity: model.ActivityWorking}
	a := proto.AgentView{Agent: model.Agent{ID: "a1", WorkspaceID: "host:norns", ThreadID: "th1", Name: "fix-the-login", Profile: "claude", Lifecycle: model.LifecycleLive}, Workspace: "norns", Activity: model.ActivityWorking}
	m.applyEvent(m.envs[0], proto.Event{Seq: 1, Type: "thread.changed", Thread: &th})
	m.applyEvent(m.envs[0], proto.Event{Seq: 2, Type: "agent.changed", Agent: &a})
	var keys []string
	for _, r := range m.rows {
		keys = append(keys, rowKey(r))
	}
	if strings.Join(keys, " ") != "thread:box/th1 agent:a1" {
		t.Fatalf("one workspace draws no heading: %v", keys)
	}
	if m.selectedThread() == nil {
		t.Fatalf("the new thread is selected: %+v", m.rows[m.cursor])
	}
	press(m, "up")
	if m.cursor != -1 || m.target() != nil || strings.TrimSpace(view(m)[m.height-1]) != ">" {
		t.Fatalf("up past the first row selects nothing: cursor %d prompt %q", m.cursor, view(m)[m.height-1])
	}
	typeText(m, "Add a test")
	press(m, "enter")
	finishLauncher(t, m)
	if c, _ := f.last("thread.new"); c.params.(proto.ThreadNewParams).Name != "add-a-test" {
		t.Fatalf("a line with nothing selected starts a thread in the only workspace: %+v", c)
	}
	press(m, "down")
	if m.selectedThread() == nil {
		t.Fatal("down from nothing reaches the first row")
	}
}

// One host draws no host row; two hosts draw one each, an empty one too,
// so a workspace can be made on it.
func TestOneHostDrawsNoHostRowAndTwoDo(t *testing.T) {
	m := mixedModel()
	for _, r := range m.rows {
		if r.envHeader {
			t.Fatalf("one host, no host row: %+v", m.rows)
		}
	}
	m.envs = append(m.envs, &env{Host: Host{Name: "mac"}, idx: 1})
	m.rebuild()
	var keys []string
	for _, r := range m.rows {
		keys = append(keys, rowKey(r))
	}
	want := "env:box ws:box/main thread:box/th1 agent:a1 agent:a2 agent:a3 ws:box/ws1 agent:a4  env:mac"
	if strings.Join(keys, " ") != want {
		t.Fatalf("rows\n got %v\nwant %s", keys, want)
	}
	// A path with the empty host's row selected makes the workspace there.
	m.cursor = len(m.rows) - 1
	m.afterMove()
	f := &fake{replies: map[string]func(params, out any) error{}}
	var on *env
	m.dial = func(e *env) caller {
		on = e
		return f.dial(e)
	}
	press(m, "i")
	typeText(m, "/Users/u/work/norns")
	press(m, "enter")
	finishLauncher(t, m)
	if _, ok := f.last("workspace.new"); !ok || on == nil || on.Name != "mac" {
		t.Fatalf("workspace.new on the selected row's host: %v on %v", f.methods(), on)
	}
}

// A stopped workspace is one dim folded row; Enter starts it. Unfolded, its
// threads are dim with no state, and Enter on one resumes it.
func TestStoppedWorkspaceRowAndEnter(t *testing.T) {
	m, f := testModel(proto.State{
		Workspaces: []model.Workspace{
			{ID: "host:norns", Name: "norns", Kind: "host", Location: "/Users/u/work/norns", Running: true},
			{ID: "host:old", Name: "old", Kind: "host", Location: "/Users/u/work/old", Running: false},
		},
		Threads: []proto.ThreadView{{
			Thread:    model.Thread{ID: "th1", WorkspaceID: "host:old", Name: "fix-login", Branch: "fix-login", Session: "sess-1", CreatedAt: time.Now().Add(-time.Hour)},
			Workspace: "old", Activity: model.ActivityUnknown,
		}},
	})
	var keys []string
	for _, r := range m.rows {
		keys = append(keys, rowKey(r))
	}
	if strings.Join(keys, " ") != "ws:box/host:norns ws:box/host:old" {
		t.Fatalf("a stopped workspace is folded to its row: %v", keys)
	}
	old := m.rows[1]
	if !old.dim || old.state != "stopped" || !strings.HasPrefix(old.header, "▸") {
		t.Fatalf("stopped row: %+v", old)
	}
	if line := view(m)[1]; !strings.Contains(line, "old") || !strings.Contains(line, "stopped") {
		t.Fatalf("stopped row renders its name and state: %q", line)
	}
	m.cursor = 1
	m.afterMove()
	press(m, "esc")
	press(m, "enter")
	c, ok := f.last("workspace.start")
	if !ok || c.params.(proto.WorkspaceRef).Workspace != "host:old" {
		t.Fatalf("enter on a stopped workspace starts it: %+v (%v)", c, f.methods())
	}
	typeText(m, "hello")
	press(m, "i")
	typeText(m, "hello")
	press(m, "enter")
	if _, ok := f.last("thread.new"); ok || !strings.Contains(m.errText, "stopped") {
		t.Fatalf("no thread in a stopped workspace: %q", m.errText)
	}
	press(m, "esc")
	press(m, "z")
	if len(m.rows) != 3 || m.rows[2].thread == nil || !m.rows[2].dim {
		t.Fatalf("unfolding shows its threads dim: %+v", m.rows)
	}
	if line := ansi.Strip(m.renderThread(m.rows[2], 40, false)); strings.Contains(line, "unknown") || strings.Contains(line, "working") {
		t.Fatalf("a stopped thread shows no state: %q", line)
	}
	press(m, "j")
	press(m, "enter")
	c, ok = f.last("thread.resume")
	if !ok || c.params.(proto.ThreadResumeParams).Thread != "th1" {
		t.Fatalf("enter on a stopped thread resumes it: %+v (%v)", c, f.methods())
	}
	// D on the running workspace's row stops it, after a y.
	m.cursor = 0
	m.afterMove()
	press(m, "D")
	if m.mode != modePrompt || m.prompt != promptStopWorkspace || !strings.Contains(m.input.Prompt, "norns") {
		t.Fatalf("D on a workspace asks to stop it: mode %v prompt %q", m.mode, m.input.Prompt)
	}
	press(m, "n")
	press(m, "enter")
	if _, ok := f.last("workspace.stop"); ok {
		t.Fatal("anything but y keeps it running")
	}
	press(m, "D")
	press(m, "y")
	press(m, "enter")
	if c, ok := f.last("workspace.stop"); !ok || c.params.(proto.WorkspaceRef).Workspace != "host:norns" {
		t.Fatalf("stop: %+v (%v)", c, f.methods())
	}
	// workspace.rm is in the palette only, and asks.
	if m.keysFor("workspace.rm") != "" {
		t.Fatal("workspace.rm has no key")
	}
	press(m, ":")
	typeText(m, "forget")
	if len(m.palette) == 0 || m.palette[0].ID != "workspace.rm" {
		t.Fatalf("palette: %+v", m.palette)
	}
	press(m, "enter")
	press(m, "y")
	press(m, "enter")
	if c, ok := f.last("workspace.rm"); !ok || c.params.(proto.WorkspaceRef).Workspace != "host:norns" {
		t.Fatalf("rm: %+v (%v)", c, f.methods())
	}
}

// C opens the new-workspace prompt: a name, then what goes in it.
func TestNewWorkspacePrompt(t *testing.T) {
	m, f := testModel(proto.State{})
	press(m, "esc") // nothing listed: the prompt keeps the keys, so C is text
	m.line.SetValue("")
	press(m, ":")
	typeText(m, "workspace.new")
	if len(m.palette) == 0 || m.palette[0].ID != "workspace.new" {
		t.Fatalf("palette: %+v", m.palette)
	}
	press(m, "enter")
	if m.mode != modePrompt || m.prompt != promptLaunch || !strings.Contains(m.input.Prompt, "this machine") {
		t.Fatalf("mode %v prompt %q", m.mode, m.input.Prompt)
	}
	typeText(m, "demo")
	press(m, "enter")
	if m.mode != modePrompt || m.prompt != promptLaunch || !strings.Contains(m.input.Prompt, "its repositories") {
		t.Fatalf("the second question: mode %v prompt %q", m.mode, m.input.Prompt)
	}
	if _, ok := f.last("workspace.new"); ok {
		t.Fatal("a name alone made the workspace before its repositories were asked for")
	}
	typeText(m, "git@github.com:nornscode/norns.git /Users/u/projects/fulla")
	press(m, "enter")
	c, ok := f.last("workspace.new")
	if !ok {
		t.Fatalf("no workspace.new among %v", f.methods())
	}
	p := c.params.(proto.WorkspaceNewParams)
	if p.Name != "demo" || p.Dir != "" || len(p.Repos) != 2 || p.Repos[0] != "git@github.com:nornscode/norns.git" || p.Repos[1] != "/Users/u/projects/fulla" {
		t.Fatalf("params %+v", p)
	}
	// With rows, C is the key, through the old action's binding.
	m2, f2 := testModel(mixedState())
	press(m2, "esc")
	press(m2, "C")
	if m2.mode != modePrompt || m2.prompt != promptLaunch {
		t.Fatalf("C opens the new-workspace prompt: mode %v", m2.mode)
	}
	if m2.keysFor("workspace.new") != "C" {
		t.Fatalf("help shows C for workspace.new, got %q", m2.keysFor("workspace.new"))
	}
	typeText(m2, "solo")
	press(m2, "enter")
	press(m2, "enter")
	if c, ok := f2.last("workspace.new"); !ok || c.params.(proto.WorkspaceNewParams).Name != "solo" || len(c.params.(proto.WorkspaceNewParams).Repos) != 0 {
		t.Fatalf("a name and no repositories: %+v", c)
	}
}

func TestOneThreadRendersItsGroup(t *testing.T) {
	m := mixedModel()
	// One host: no host row. Two workspaces: a heading each, one block with
	// no blank line between them.
	want := []string{"ws:box/main", "thread:box/th1", "agent:a1", "agent:a2", "agent:a3", "ws:box/ws1", "agent:a4"}
	var got []string
	for _, r := range m.rows {
		got = append(got, rowKey(r))
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("rows\n got %v\nwant %v", got, want)
	}
	if !m.rows[2].indent || !m.rows[3].indent || m.rows[4].indent {
		t.Fatal("a thread's windows are indented beneath it; a loose window is not")
	}
	m.selectID("a1")
	lines := view(m)
	// The header is what needs you and nothing else.
	if strings.TrimSpace(lines[0]) != "◉ 1 needs you" {
		t.Fatalf("header: %q", lines[0])
	}
	// Working and idle are the glyph's; waiting is a word.
	if ws := strings.TrimSpace(lines[2]); ws != "▾ main" {
		t.Fatalf("workspace row is its name: %q", ws)
	}
	if ws := strings.TrimSpace(lines[7]); !strings.HasPrefix(ws, "▾ norns-dev") || !strings.HasSuffix(ws, "waiting") || strings.HasSuffix(ws, "!") {
		t.Fatalf("a waiting workspace says so: %q", ws)
	}
	if l := strings.TrimRight(lines[3], " "); !strings.Contains(l, "▾ fix-login") || strings.Contains(l, "working") || !strings.HasSuffix(l, "3m") || len([]rune(l)) != m.width-2 {
		t.Fatalf("thread row, its age at the right edge: %q", lines[3])
	}
	if l := strings.TrimRight(lines[8], " "); !strings.Contains(l, "norns") || !strings.Contains(l, "waiting") {
		t.Fatalf("a waiting agent says so: %q", l)
	}
	if l := lines[5]; strings.Contains(l, "idle") || strings.Contains(l, "claude") {
		t.Fatalf("an idle agent is its glyph: %q", l)
	}
	if !strings.HasPrefix(strings.TrimRight(lines[len(lines)-1], " "), "fix-login >") {
		t.Fatalf("the prompt names its target: %q", lines[len(lines)-1])
	}
	// A closed thread is not shown, and its windows fall back to the workspace.
	m.envs[0].state.Threads[0].ClosedAt = time.Now()
	m.rebuild()
	for _, r := range m.rows {
		if r.thread != nil {
			t.Fatal("closed thread listed")
		}
		if r.agent != nil && r.indent {
			t.Fatal("a window of a closed thread must not be indented under it")
		}
	}
}

func TestPromptStartsAThreadWithADerivedName(t *testing.T) {
	// A managed workspace's thread covers its recipe, so the line opens it at once.
	m, f := testModel(proto.State{Workspaces: []model.Workspace{{ID: "ws1", Name: "norns-dev", Kind: "managed", State: "ready"}}})
	press(m, "i") // the workspace row took the focus on load; i brings it to the prompt
	typeText(m, "Fix the login, please!")
	if m.line.Value() != "Fix the login, please!" {
		t.Fatalf("the line should hold what was typed: %q", m.line.Value())
	}
	press(m, "enter")
	finishLauncher(t, m)
	c, ok := f.last("thread.new")
	if !ok {
		t.Fatalf("no thread.new among %v", f.methods())
	}
	p := c.params.(proto.ThreadNewParams)
	if p.Name != "fix-the-login" || p.Message != "Fix the login, please!" || p.Workspace != "ws1" || len(p.Projects) != 0 {
		t.Fatalf("params %+v", p)
	}
	if m.line.Value() != "" {
		t.Fatal("the line is cleared once sent; it is never echoed")
	}
}

// On main a thread needs a checkout under ~/projects, so the line asks for
// it first and offers the project of the last focused window.
func TestPromptOnMainAsksForTheProject(t *testing.T) {
	m, f := testModel(proto.State{
		Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "host", Location: m0projects(), Running: true}},
		Agents:     []proto.AgentView{{Agent: model.Agent{ID: "a1", WorkspaceID: "main", Name: "egdir", Dir: m0projects() + "/egdir/sub", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityIdle}},
	})
	m.lastFocused = "a1"
	press(m, "i")
	press(m, "up") // above the only row: nothing targeted, and main is the only workspace
	if m.target() != nil {
		t.Fatalf("expected nothing selected, got %+v", m.rows[m.cursor])
	}
	typeText(m, "Fix the login")
	press(m, "enter")
	press(m, "enter") // the name, as derived
	if _, ok := f.last("thread.new"); ok {
		t.Fatal("thread.new must wait for the project")
	}
	if m.mode != modePrompt || m.prompt != promptLaunch || !strings.Contains(m.input.Prompt, "projects") {
		t.Fatalf("expected the project step, got mode %v prompt %q", m.mode, m.input.Prompt)
	}
	if m.input.Value() != "egdir" {
		t.Fatalf("the last focused window's project should be offered, got %q", m.input.Value())
	}
	m.input.SetValue("")
	typeText(m, "egdir norns")
	press(m, "enter")
	finishLauncher(t, m)
	c, ok := f.last("thread.new")
	if !ok {
		t.Fatalf("no thread.new among %v", f.methods())
	}
	p := c.params.(proto.ThreadNewParams)
	if p.Name != "fix-the-login" || p.Message != "Fix the login" || p.Workspace != "main" || len(p.Projects) != 2 || p.Projects[1] != "norns" {
		t.Fatalf("params %+v", p)
	}
	if m.launch != nil {
		t.Fatal("the launcher is spent once sent")
	}
	// When the thread arrives its row is selected, so the next line goes to it.
	th := proto.ThreadView{Thread: model.Thread{ID: "th9", WorkspaceID: "main", Name: "fix-the-login"}, Workspace: "main", Activity: model.ActivityWorking}
	m.applyEvent(m.envs[0], proto.Event{Seq: 1, Type: "thread.changed", Thread: &th})
	if sel := m.selectedThread(); sel == nil || sel.ID != "th9" {
		t.Fatalf("the new thread should be selected, cursor on %+v", m.rows[m.cursor])
	}
	if m.focus != focusPrompt {
		t.Fatal("the prompt keeps the keys after a line")
	}
	// A second thread from the same words gets a number.
	if got := m.threadName(m.envs[0], "fix the login again"); got != "fix-the-login-2" {
		t.Fatalf("name %q", got)
	}
	if deriveName("!!! ???") != "thread" || deriveName("A") != "a" {
		t.Fatal("deriveName edge cases")
	}
}

func TestPromptSendsToTheSelectedAgentOrThread(t *testing.T) {
	m, f := testModel(mixedState())
	m.selectID("a3")
	press(m, "i")
	if m.focus != focusPrompt {
		t.Fatalf("i focuses the prompt, got %v", m.focus)
	}
	typeText(m, "hello there")
	press(m, "enter")
	c, ok := f.last("agent.send")
	if !ok || c.params.(proto.SendParams).Agent != "a3" || c.params.(proto.SendParams).Text != "hello there" {
		t.Fatalf("send: %+v (%v)", c, f.methods())
	}
	// Up and down pick another target without leaving the line.
	press(m, "up")
	if m.selected() == nil || m.selected().ID != "a2" {
		t.Fatalf("up from a3 should reach a2, got %+v", m.rows[m.cursor])
	}
	press(m, "up")
	press(m, "up")
	if m.selectedThread() == nil {
		t.Fatalf("expected the thread row, got %+v", m.rows[m.cursor])
	}
	typeText(m, "ship it")
	press(m, "enter")
	c, _ = f.last("agent.send")
	if c.params.(proto.SendParams).Agent != "a1" {
		t.Fatalf("a line to a thread goes to its agent: %+v", c.params)
	}
	// Esc clears a line, then leaves the prompt; : on an empty line is the palette.
	typeText(m, "draft")
	press(m, "esc")
	if m.line.Value() != "" || m.focus != focusPrompt {
		t.Fatalf("first esc clears: %q %v", m.line.Value(), m.focus)
	}
	press(m, "esc")
	if m.focus != focusList {
		t.Fatal("second esc returns to the list")
	}
	press(m, "i")
	press(m, ":")
	if m.mode != modePalette {
		t.Fatal(": at an empty prompt opens the palette")
	}
	press(m, "esc")
	// A line beginning with : is a palette query.
	m.line.SetValue(":interr")
	press(m, "enter")
	if m.mode != modePalette || len(m.palette) == 0 || m.palette[0].ID != "agent.interrupt" {
		t.Fatalf("palette from the prompt: mode %v %+v", m.mode, m.palette)
	}
}

func TestNextAttentionVisitsThreadsThenLooseAgents(t *testing.T) {
	st := mixedState()
	st.Threads[0].Activity, st.Threads[0].Attention, st.Threads[0].Waiting = model.ActivityWaiting, model.AttentionWaiting, "Allow Bash?"
	st.Agents[0].Activity, st.Agents[0].Attention = model.ActivityWaiting, model.AttentionWaiting
	st.Agents[2].Activity, st.Agents[2].Attention = model.ActivityWaiting, model.AttentionWaiting
	m, _ := testModel(st)
	if m.attentionCount() != 3 {
		t.Fatalf("thread, egdir, norns need you: %d", m.attentionCount())
	}
	m.folded = map[string]bool{"box/ws1": true}
	press(m, "esc")
	press(m, "g")
	press(m, "g")
	var visited []string
	for i := 0; i < 4; i++ {
		press(m, "n")
		visited = append(visited, rowKey(m.rows[m.cursor]))
	}
	want := "thread:box/th1 agent:a3 agent:a4 thread:box/th1"
	if strings.Join(visited, " ") != want {
		t.Fatalf("n visited %v, want %s", visited, want)
	}
	if m.folded["box/ws1"] {
		t.Fatal("n unfolds the workspace it lands in")
	}
	if line := view(m)[3]; !strings.Contains(line, "Allow Bash?") {
		t.Fatalf("a waiting thread's row says what it waits on: %q", line)
	}
}

func TestPermissionAskRendersAndTheKeysAnswer(t *testing.T) {
	st := mixedState()
	ask := &proto.Ask{Kind: "permission", Tool: "Bash", Input: "go test ./..."}
	st.Agents[0].Ask, st.Agents[0].Activity, st.Agents[0].Attention = ask, model.ActivityWaiting, model.AttentionWaiting
	st.Threads[0].Ask, st.Threads[0].Attention = ask, model.AttentionWaiting
	m, f := testModel(st)
	m.selectID("a1")
	press(m, "esc")
	text := ansi.Strip(m.View().Content)
	if !strings.Contains(text, "fix-login asks to run Bash") || !strings.Contains(text, "go test ./...") || !strings.Contains(text, "1 allow") || !strings.Contains(text, "3 deny") {
		t.Fatalf("card missing:\n%s", text)
	}
	lines := view(m)
	if !strings.Contains(lines[len(lines)-5], "asks to run") {
		t.Fatalf("the card sits above the footer and prompt: %q", lines[len(lines)-5:])
	}
	press(m, "1")
	c, ok := f.last("agent.send")
	if !ok || c.params.(proto.SendParams).Agent != "a1" || c.params.(proto.SendParams).Text != "1" {
		t.Fatalf("1 should answer: %+v", c)
	}
	press(m, "n")
	if c, _ = f.last("agent.send"); c.params.(proto.SendParams).Text != "3" {
		t.Fatalf("n denies while the card is up: %+v", c)
	}
	// From the thread's row the answer goes to its agent too, and at an empty prompt a digit answers.
	press(m, "k")
	if m.selectedThread() == nil {
		t.Fatalf("expected the thread row, got %+v", m.rows[m.cursor])
	}
	press(m, "y")
	if c, _ = f.last("agent.send"); c.params.(proto.SendParams).Agent != "a1" || c.params.(proto.SendParams).Text != "1" {
		t.Fatalf("y from the thread: %+v", c)
	}
	n := len(f.calls)
	press(m, "i")
	press(m, "2")
	if c, _ = f.last("agent.send"); len(f.calls) != n+1 || c.params.(proto.SendParams).Text != "2" || m.line.Value() != "" {
		t.Fatalf("a digit at an empty prompt answers: %+v %q", c, m.line.Value())
	}
	typeText(m, "no wait")
	if m.line.Value() != "no wait" {
		t.Fatalf("letters at the prompt are text even with a card up: %q", m.line.Value())
	}
	// The card leaves with the ask.
	m.envs[0].state.Agents[0].Ask, m.envs[0].state.Threads[0].Ask = nil, nil
	if strings.Contains(ansi.Strip(m.View().Content), "asks to run") {
		t.Fatal("card should be gone")
	}
}

func TestQuestionAskSaysEnterAndEnterAttaches(t *testing.T) {
	st := mixedState()
	st.Agents[0].Ask = &proto.Ask{Kind: "question", Message: "Which approach do you prefer?"}
	m, f := testModel(st)
	m.selectID("a1")
	press(m, "esc")
	text := ansi.Strip(m.View().Content)
	if !strings.Contains(text, "Which approach do you prefer?") || !strings.Contains(text, "enter to answer in the pane") {
		t.Fatalf("question line missing:\n%s", text)
	}
	press(m, "enter")
	if _, ok := f.last("agent.focus"); !ok {
		t.Fatalf("enter on a question attaches; calls %v", f.methods())
	}
	press(m, "1")
	if _, ok := f.last("agent.send"); ok {
		t.Fatal("digits answer only permission asks")
	}
}

// The desk is the only mode: Enter on any agent or shell pulls its real
// pane beside eg with the keys; with no desk (outside tmux) it attaches.
// Nothing reads a conversation or peeks at a pane.
func TestEnterPullsAnyAgentOntoTheDesk(t *testing.T) {
	m, f := testModel(mixedState())
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	for _, id := range []string{"a1", "a2", "a3"} {
		for i := range m.envs[0].state.Agents {
			m.envs[0].state.Agents[i].PaneID = "%" + m.envs[0].state.Agents[i].ID
		}
		m.rebuild()
		m.selectID(id)
		f.calls = nil
		press(m, "esc")
		press(m, "enter")
		c, ok := f.last("desk.pull")
		if !ok || c.params.(proto.DeskParams).Agent != id || !c.params.(proto.DeskParams).Select {
			t.Fatalf("enter on %s: %v", id, f.methods())
		}
		for _, c := range f.calls {
			if c.method == "transcript.read" || c.method == "agent.peek" {
				t.Fatalf("enter on %s asked for %s", id, c.method)
			}
		}
	}
	// A container agent on this machine cannot come; enter attaches.
	m.selectID("a4")
	press(m, "enter")
	if _, ok := f.last("agent.focus"); !ok {
		t.Fatalf("enter on a container agent: %v", f.methods())
	}
	// eg's pane is the list, the prompt, and the footer: one column, no divider.
	for _, l := range view(m) {
		if strings.Contains(l, "│") {
			t.Fatalf("a panel divider is drawn: %q", l)
		}
	}
}

func TestCloseThreadAsksFirst(t *testing.T) {
	m, f := testModel(mixedState())
	press(m, "esc")
	press(m, "g")
	press(m, "g")
	press(m, "j")
	if m.selectedThread() == nil {
		t.Fatalf("expected the thread row, got %+v", m.rows[m.cursor])
	}
	press(m, "x")
	if m.mode != modePrompt || !strings.Contains(m.input.Prompt, "fix-login") {
		t.Fatalf("x on a thread asks, naming it: mode %v prompt %q", m.mode, m.input.Prompt)
	}
	press(m, "n")
	press(m, "enter")
	if _, ok := f.last("thread.close"); ok {
		t.Fatal("anything but y keeps the thread")
	}
	press(m, "x")
	press(m, "y")
	press(m, "enter")
	c, ok := f.last("thread.close")
	if !ok || c.params.(proto.ThreadCloseParams).Thread != "th1" {
		t.Fatalf("close: %+v", c)
	}
	// f attaches to the thread's agent.
	press(m, "f")
	if c, ok := f.last("agent.focus"); !ok || c.params.(proto.FocusParams).Agent != "a1" {
		t.Fatalf("f on a thread attaches to its agent: %+v", c)
	}
}

func TestKeysDispatchToActions(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	m.selectID("a1")
	press(m, "j")
	if m.selected() == nil || m.selected().Name != "fix-login-sh" {
		t.Fatalf("j moved to %+v", m.rows[m.cursor])
	}
	press(m, "j")
	press(m, "j") // the norns-dev workspace header, which is selectable
	if m.selected() != nil || m.rows[m.cursor].wsID != "ws1" {
		t.Fatalf("j should land on the workspace header, got row %+v", m.rows[m.cursor])
	}
	press(m, "z") // fold it: its agent disappears from the list
	for _, r := range m.rows {
		if r.agent != nil && r.agent.ID == "a4" {
			t.Fatal("folded workspace still lists its agent")
		}
	}
	press(m, "z")
	press(m, "j")
	if m.selected() == nil || m.selected().Name != "norns" {
		t.Fatalf("j after unfolding should reach norns, got %+v", m.selected())
	}
	press(m, "g")
	press(m, "g")
	if m.cursor != 0 || m.rows[0].wsID != "main" {
		t.Fatalf("g g should land on the first row, got %d", m.cursor)
	}
	// Folding a thread hides its windows; on one of its windows, tab folds the thread.
	press(m, "j")
	press(m, "j")
	if a := m.selected(); a == nil || a.ID != "a1" {
		t.Fatalf("expected a1, got %+v", m.rows[m.cursor])
	}
	press(m, "tab")
	if th := m.selectedThread(); th == nil || !m.folded["box/th:th1"] {
		t.Fatalf("tab on a thread's window folds the thread and lands on it: %+v", m.rows[m.cursor])
	}
	for _, r := range m.rows {
		if r.agent != nil && r.indent {
			t.Fatal("a folded thread lists no windows")
		}
	}
	if line := view(m)[3]; !strings.Contains(line, "▸ fix-login") || !strings.Contains(line, "2 windows") {
		t.Fatalf("a folded thread shows its count: %q", line)
	}
}

func TestModesAndPalette(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	press(m, ":")
	applicable := 0
	for _, a := range m.actions() {
		if ok, _ := a.Enabled(m); ok {
			applicable++
		}
	}
	if m.mode != modePalette || len(m.palette) != applicable {
		t.Fatalf("palette: mode %v items %d, want the %d that apply", m.mode, len(m.palette), applicable)
	}
	for _, r := range "interr" {
		press(m, string(r))
	}
	if len(m.palette) == 0 || m.palette[0].ID != "agent.interrupt" {
		t.Fatalf("palette ranking: %+v", m.palette)
	}
	press(m, "esc")
	if m.mode != modeNav {
		t.Fatal("esc did not close the palette")
	}
	press(m, "?")
	if m.mode != modeHelp {
		t.Fatal("help did not open")
	}
	press(m, "esc")
	press(m, "/")
	for _, r := range "norns" {
		press(m, string(r))
	}
	// One workspace left by the filter stands as its rows alone: no heading.
	if len(m.rows) != 1 || m.rows[0].agent == nil || m.rows[0].agent.Name != "norns" {
		t.Fatalf("filter rows: %+v", m.rows)
	}
	press(m, "esc")
	if m.filter != "" || len(m.rows) != 7 {
		t.Fatalf("esc should clear the filter: %q %d", m.filter, len(m.rows))
	}
	// The filter keeps a thread whose name matches, with its windows.
	press(m, "/")
	for _, r := range "fix" {
		press(m, string(r))
	}
	var keys []string
	for _, r := range m.rows {
		keys = append(keys, rowKey(r))
	}
	if strings.Join(keys, " ") != "thread:box/th1 agent:a1 agent:a2" {
		t.Fatalf("filtered: %v", keys)
	}
}

func TestUnavailableActionExplains(t *testing.T) {
	m := mixedModel()
	m.envs[0].state.Agents[2].Lifecycle = model.LifecycleExited
	m.rebuild()
	m.selectID("a3")
	press(m, "X") // interrupt an exited agent
	if !strings.Contains(m.errText, "exited") {
		t.Fatalf("error %q", m.errText)
	}
}

func TestSelectionSurvivesEvents(t *testing.T) {
	m := mixedModel()
	m.selectID("a3")
	ev := proto.Event{Seq: 9, Type: "agent.changed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a0", WorkspaceID: "main", Name: "aaa", Lifecycle: model.LifecycleLive, Index: 0}, Workspace: "main", Activity: model.ActivityWorking}}
	m.applyEvent(m.envs[0], ev)
	if m.selected().ID != "a3" {
		t.Fatalf("selection jumped to %s", m.selected().Name)
	}
	m.applyEvent(m.envs[0], proto.Event{Seq: 10, Type: "agent.changed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a3", WorkspaceID: "main", Name: "egdir", Lifecycle: model.LifecycleLive, Index: 1}, Workspace: "main", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting}})
	if m.selected().Activity != model.ActivityWaiting || m.envs[0].state.Seq != 10 {
		t.Fatalf("event not applied in place: %+v seq %d", m.selected(), m.envs[0].state.Seq)
	}
	m.applyEvent(m.envs[0], proto.Event{Seq: 11, Type: "agent.removed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a3"}}})
	if a := m.selected(); a != nil && a.ID == "a3" {
		t.Fatal("removed agent still selected")
	}
	// Threads change and go the same way.
	m.applyEvent(m.envs[0], proto.Event{Seq: 12, Type: "thread.changed", Thread: &proto.ThreadView{Thread: model.Thread{ID: "th1", WorkspaceID: "main", Name: "fix-login"}, Activity: model.ActivityIdle}})
	if m.envs[0].state.Threads[0].Activity != model.ActivityIdle || len(m.envs[0].state.Threads) != 1 {
		t.Fatalf("thread.changed: %+v", m.envs[0].state.Threads)
	}
	m.applyEvent(m.envs[0], proto.Event{Seq: 13, Type: "thread.removed", Thread: &proto.ThreadView{Thread: model.Thread{ID: "th1"}}})
	if len(m.envs[0].state.Threads) != 0 {
		t.Fatal("thread.removed")
	}
	for _, r := range m.rows {
		if r.thread != nil {
			t.Fatal("removed thread still listed")
		}
	}
}

func TestViewRendersEveryMode(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	for _, k := range []string{"", "?", "esc", ":", "esc", "/", "esc", "c", "esc", "i", "esc", "l"} {
		if k != "" {
			press(m, k)
		}
		if v := m.View(); v.Content == "" || len(strings.Split(v.Content, "\n")) != m.height {
			t.Fatalf("view after %q: %d lines", k, len(strings.Split(v.Content, "\n")))
		}
	}
	m.width = 80 // no panel: the list alone
	if v := m.View(); len(strings.Split(v.Content, "\n")) != m.height {
		t.Fatal("narrow view")
	}
}

func TestFirstLoadSelectsWhoNeedsYouElseAThread(t *testing.T) {
	m := mixedModel()
	m.selKey, m.rows = "", nil // as on first load
	m.rebuild()
	if m.selected() == nil || m.selected().Name != "norns" {
		t.Fatalf("first load should land on the waiting agent, got %+v", m.rows[m.cursor])
	}
	m2 := mixedModel()
	m2.selKey, m2.rows = "", nil
	m2.envs[0].state.Agents[3].Attention = model.AttentionNone
	m2.rebuild()
	if m2.selectedThread() == nil {
		t.Fatalf("with nobody waiting, the first thread: got %+v", m2.rows[m2.cursor])
	}
}

// Listeners nobody declared fold into one dim line that Enter unfolds;
// tunnels are rows; gone windows are not listed at all, attention or not.
func TestListenersFoldAndGoneIsNotListed(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	m.envs[0].state.Extras = map[string]proto.Extras{"ws1": {
		Services: []proto.Service{{Port: 4000, Proc: "python3", PID: 35, HostPort: 32778}, {Port: 4001, Proc: "node", PID: 36}},
		Tunnels:  []proto.Tunnel{{PID: 9, Command: "ssh -N -L 4000:localhost:32778 box", Ports: []int{4000, 32778}}},
	}}
	m.envs[0].state.Agents[2].Lifecycle = model.LifecycleGone
	m.envs[0].state.Agents[2].Attention = model.AttentionExited
	m.rebuild()
	count := func(kind string) (n int) {
		for _, r := range m.rows {
			if r.item != nil && r.item.kind == kind {
				n++
			}
			if r.agent != nil && r.agent.ID == "a3" {
				t.Fatal("a gone window is listed")
			}
			if r.note != "" {
				t.Fatalf("a note: %q", r.note)
			}
		}
		return n
	}
	if count("server") != 0 || count("listening") != 1 || count("tunnel") != 1 {
		t.Fatalf("rows: %d servers, %d folds, %d tunnels", count("server"), count("listening"), count("tunnel"))
	}
	if v := strings.Join(view(m), "\n"); !strings.Contains(v, "▸ 2 listening") || strings.Contains(v, "python3") {
		t.Fatalf("folded:\n%s", v)
	}
	for i, r := range m.rows {
		if r.item != nil && r.item.kind == "listening" {
			m.moveTo(i)
		}
	}
	press(m, "enter")
	if count("server") != 2 || !strings.Contains(strings.Join(view(m), "\n"), "▾ 2 listening") {
		t.Fatalf("unfolded: %d servers\n%s", count("server"), strings.Join(view(m), "\n"))
	}
	if it := m.selectedItem(); it == nil || it.kind != "listening" {
		t.Fatalf("the cursor left the fold: %+v", m.rows[m.cursor])
	}
	press(m, "enter")
	if count("server") != 0 {
		t.Fatal("enter again folds")
	}
}

// Two or more shells in one place fold into "2 shells"; one shell is a row.
func TestShellsFold(t *testing.T) {
	st := mixedState()
	st.Agents[1].Name = "fix-login/shell"
	st.Agents = append(st.Agents, proto.AgentView{Agent: model.Agent{ID: "a6", WorkspaceID: "main", Name: "shell", Lifecycle: model.LifecycleShell, Index: 4}, Workspace: "main"})
	m, _ := testModel(st)
	press(m, "esc")
	v := strings.Join(view(m), "\n")
	// The thread's shell reads "shell" under its thread, not "fix-login/shell".
	if strings.Count(v, "$ shell") != 2 || strings.Contains(v, "fix-login/shell") || strings.Contains(v, "shells") {
		t.Fatalf("one shell in each place is a row:\n%s", v)
	}
	m.envs[0].state.Agents = append(m.envs[0].state.Agents, proto.AgentView{Agent: model.Agent{ID: "a7", WorkspaceID: "main", Name: "shell2", Lifecycle: model.LifecycleShell, Index: 5}, Workspace: "main"})
	m.rebuild()
	v = strings.Join(view(m), "\n")
	if !strings.Contains(v, "▸ 2 shells") || strings.Contains(v, "shell2") || !strings.Contains(v, "$ shell") {
		t.Fatalf("two loose shells fold, the thread's shell stays a row:\n%s", v)
	}
	for i, r := range m.rows {
		if r.item != nil && r.item.kind == "shells" {
			m.moveTo(i)
		}
	}
	press(m, "enter")
	if v = strings.Join(view(m), "\n"); !strings.Contains(v, "▾ 2 shells") || !strings.Contains(v, "shell2") {
		t.Fatalf("unfolded:\n%s", v)
	}
}

func TestRebuildKeepsTheCursorOnAHeader(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	press(m, "g")
	press(m, "g") // the main workspace's header
	if m.rows[m.cursor].wsID != "main" {
		t.Fatal("expected the workspace header")
	}
	m.applyEvent(m.envs[0], proto.Event{Seq: 12, Type: "agent.changed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a9", WorkspaceID: "main", Name: "zzz", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting}})
	if m.rows[m.cursor].wsID != "main" {
		t.Fatalf("cursor jumped to row %d: %+v", m.cursor, m.rows[m.cursor])
	}
	// On a header nothing is targeted, and the prompt says a line starts a thread there.
	if m.target() != nil || !strings.HasSuffix(strings.TrimRight(view(m)[m.height-1], " "), "new thread in main >") {
		t.Fatalf("prompt on a header: %q", view(m)[m.height-1])
	}
}

func TestRowsSayNothingWithoutEvidence(t *testing.T) {
	m := mixedModel()
	a := &proto.AgentView{Agent: model.Agent{ID: "x", Name: "claude", Command: "2.1.314", Profile: "claude", Lifecycle: model.LifecycleLive,
		Observation: model.Observation{Activity: model.ActivityUnknown, Source: model.SourceTmux, At: time.Now()}}, Activity: model.ActivityUnknown, Inferred: true}
	row := ansi.Strip(m.renderAgent(m.env(), a, 40, false, false))
	if strings.Contains(row, "unknown") || strings.Contains(row, "2.1.314") || strings.Contains(row, "0s") {
		t.Fatalf("row should be quiet: %q", row)
	}
	sh := &proto.AgentView{Agent: model.Agent{ID: "s", Name: "shell", Command: "bash", Lifecycle: model.LifecycleShell}, Activity: model.ActivityUnknown}
	if row := ansi.Strip(m.renderAgent(m.env(), sh, 40, false, true)); !strings.HasPrefix(row, "     $") || strings.Contains(row, "unknown") {
		t.Fatalf("shell row under a thread: %q", row)
	}
}

func TestEmptyThenGrowsThenEmptyAgain(t *testing.T) {
	m, _ := testModel(proto.State{})
	if m.showHeader() {
		t.Fatal("no header before the first row")
	}
	m.Update(stateMsg{0, mixedState()})
	if !m.showHeader() || len(m.rows) == 0 {
		t.Fatal("the first row brings the header")
	}
	press(m, "esc")
	if m.focus != focusList {
		t.Fatal("with rows, esc from the prompt reaches the list")
	}
	m.Update(stateMsg{0, proto.State{}})
	if len(m.rows) != 0 || m.showHeader() || m.focus != focusPrompt {
		t.Fatalf("the last row leaving leaves the prompt: rows %d focus %v", len(m.rows), m.focus)
	}
	m.flash = ""
	if lines := view(m); strings.TrimSpace(strings.Join(lines[:len(lines)-2], "")) != "" {
		t.Fatal("empty again: only the footer and the prompt")
	}
}

// m0projects is the default projects root the test model's config carries.
func m0projects() string { return config.Default().Paths.Projects }

// A box with no connection yet is dialed from Init, the screen is not held
// up, a failed dial shows on the row and is retried quietly, and a dial that
// answers reports "connected" rather than "reconnected".
func TestBoxDialsAfterOpen(t *testing.T) {
	m, _ := testModel(proto.State{})
	calls := 0
	m.envs = append(m.envs, &env{Host: Host{Name: "box", Err: "connecting", Redial: func() (*client.Client, error) {
		calls++
		return nil, errors.New("ssh: no route to host")
	}}, idx: 1})
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init returned no command")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("Init did not return a batch")
	}
	var dial tea.Cmd
	for _, c := range batch {
		if c == nil {
			continue
		}
		if rn, ok := c().(redialNow); ok && rn.env == 1 {
			_, dial = m.Update(rn)
		}
	}
	if dial == nil {
		t.Fatal("Init did not ask to dial the box")
	}
	if calls != 0 {
		t.Fatal("the box was dialed before the screen opened")
	}
	res := dial()
	if calls != 1 {
		t.Fatalf("redial called %d times, want 1", calls)
	}
	_, retry := m.Update(res)
	if got := m.envs[1].Err; got != "unreachable: ssh: no route to host" {
		t.Fatalf("Err = %q", got)
	}
	if retry == nil {
		t.Fatal("a failed dial scheduled no retry")
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "box: unreachable") {
		t.Fatal("the failed dial did not reach the box's row")
	}
	if m.flash != "" {
		t.Fatalf("a failed first dial flashed %q", m.flash)
	}
	m.envs[1].Err = "connecting"
	m.Update(redialed{env: 1, c: &client.Client{}})
	if m.flash != "box: connected" {
		t.Fatalf("flash = %q, want box: connected", m.flash)
	}
	if m.envs[1].Err != "" {
		t.Fatalf("Err after connect = %q", m.envs[1].Err)
	}
}

// serviceModel is mixedState on a box, with main running app and the
// fix-login thread its own app, and an undeclared listener beside them.
func serviceModel(t *testing.T) (*Model, *fake, map[int]*fakeTunnel) {
	t.Helper()
	st := mixedState()
	st.Workspaces[0].Services = []model.Service{
		{Component: "app", Port: 4000, Window: "app", Ready: true},
		{Component: "app", ThreadID: "th1", Port: 4001, Window: "fix-login-app"},
	}
	st.Extras = map[string]proto.Extras{"main": {Services: []proto.Service{{Port: 4000, Proc: "node"}, {Port: 8080, Proc: "python3"}}}}
	m, f := testModel(st)
	m.envs[0].Box = &remote.Target{Host: "me@box"}
	opened := map[int]*fakeTunnel{}
	m.forward = func(box *remote.Target, port int) (*liveTunnel, error) {
		if box.Host != "me@box" {
			t.Fatalf("tunnel to %s", box.Host)
		}
		ft := &fakeTunnel{done: make(chan struct{})}
		opened[port] = ft
		return &liveTunnel{local: 50000 + port, done: ft.done, err: func() error { return ft.err }, close: func() { ft.closed++ }}, nil
	}
	press(m, "esc")
	m.rebuild()
	return m, f, opened
}

type fakeTunnel struct {
	done   chan struct{}
	err    error
	closed int
}

func selectItem(t *testing.T, m *Model, want func(*item) bool) {
	t.Helper()
	for i, r := range m.rows {
		if r.item != nil && want(r.item) {
			m.cursor = i
			m.afterMove()
			return
		}
	}
	t.Fatalf("no such item in %d rows", len(m.rows))
}

// openFolds opens every fold row, as Enter on each would.
func openFolds(m *Model) {
	m.opened = map[string]bool{}
	for _, r := range m.rows {
		if r.item != nil && r.item.fold != "" {
			m.opened[r.item.fold] = true
		}
	}
	m.rebuild()
}

func TestServiceRowsUnderTheirWorkspaceAndThread(t *testing.T) {
	m, _, _ := serviceModel(t)
	openFolds(m)
	var order []string
	for _, r := range m.rows {
		switch {
		case r.thread != nil:
			order = append(order, "thread:"+r.thread.Name)
		case r.item != nil && r.item.kind == "service":
			order = append(order, "service:"+itemLabel(r.item))
		case r.item != nil:
			order = append(order, r.item.kind+":"+itemLabel(r.item))
		}
	}
	got := strings.Join(order, " ")
	if !strings.Contains(got, "thread:fix-login service:fix-login/app") || !strings.Contains(got, "service:main/app listening:main/0 server:main/8080") || strings.Contains(got, "server:main/4000") {
		t.Fatalf("rows: %s", got)
	}
}

func TestTOpensATunnelShowsItsPortAndClosesIt(t *testing.T) {
	m, _, opened := serviceModel(t)
	openFolds(m)
	selectItem(t, m, func(it *item) bool { return it.kind == "service" && it.thread == "" })
	press(m, "t")
	ft := opened[4000]
	if ft == nil {
		t.Fatalf("t should open a tunnel to 4000; flash %q", m.flash)
	}
	if !strings.Contains(m.flash, "main/app on localhost:54000") {
		t.Fatalf("flash: %q", m.flash)
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, ":4000 ● ⇢:54000") {
		t.Fatalf("the row should show the local port:\n%s", view)
	}
	// The thread's own copy and an undeclared listener tunnel too, each on its own port.
	selectItem(t, m, func(it *item) bool { return it.kind == "service" && it.thread == "fix-login" })
	press(m, "t")
	selectItem(t, m, func(it *item) bool { return it.kind == "server" && it.service.Port == 8080 })
	press(m, "t")
	if opened[4001] == nil || opened[8080] == nil || len(m.tunnels) != 3 {
		t.Fatalf("tunnels: %v", m.tunnels)
	}
	// t again closes the one under the cursor.
	press(m, "t")
	if opened[8080].closed != 1 || len(m.tunnels) != 2 {
		t.Fatalf("t again should close it: closed %d, %d open", opened[8080].closed, len(m.tunnels))
	}
	// One whose ssh dies leaves on the next tick, saying why.
	opened[4001].err = errors.New("tunnel to me@box:4001: Connection reset")
	close(opened[4001].done)
	m.Update(tickMsg(time.Now()))
	if len(m.tunnels) != 1 || !strings.Contains(m.errText, "Connection reset") {
		t.Fatalf("a dead tunnel should go: %v %q", m.tunnels, m.errText)
	}
	// Quitting closes the rest.
	m.quit()
	if ft.closed != 1 || len(m.tunnels) != 0 {
		t.Fatalf("quit should close every tunnel: %d %v", ft.closed, m.tunnels)
	}
}

func TestTOnThisMachineSaysThePortIsHere(t *testing.T) {
	m, _, opened := serviceModel(t)
	m.envs[0].Box = nil
	selectItem(t, m, func(it *item) bool { return it.kind == "service" && it.thread == "" })
	press(m, "t")
	if len(opened) != 0 || !strings.Contains(m.errText, "on this machine already: localhost:4000") {
		t.Fatalf("error %q, opened %v", m.errText, opened)
	}
}

func TestThreadPRActionAndTheArrow(t *testing.T) {
	m, f, _ := serviceModel(t)
	f.replies["thread.pr"] = func(params, out any) error {
		v := out.(*proto.ThreadView)
		v.PRs = []model.PR{{Component: "egdir", URL: "https://github.com/x/egdir/pull/1"}}
		return nil
	}
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
			m.afterMove()
		}
	}
	for _, a := range m.actions() {
		if a.ID == "thread.pr" {
			run(m, a.Run(m))
		}
	}
	c, ok := f.last("thread.pr")
	if !ok || c.params.(proto.ThreadPRParams).Thread != "th1" || !strings.Contains(m.flash, "fix-login ↗ https://github.com/x/egdir/pull/1") {
		t.Fatalf("thread.pr: %v %+v %q", ok, c, m.flash)
	}
	m.envs[0].state.Threads[0].PRs = []model.PR{{Component: "egdir", URL: "https://github.com/x/egdir/pull/1"}}
	m.rebuild()
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "fix-login ↗") {
		t.Fatalf("the thread's row should carry ↗:\n%s", view)
	}
}

func TestEnterOnAServiceRowAttachesToItsWindow(t *testing.T) {
	m, f, _ := serviceModel(t)
	f.replies["agent.focus"] = func(params, out any) error {
		out.(*proto.FocusResult).Switched, out.(*proto.FocusResult).Target = true, "main:fix-login-app"
		return nil
	}
	selectItem(t, m, func(it *item) bool { return it.kind == "service" && it.thread == "fix-login" })
	press(m, "enter")
	c, ok := f.last("agent.focus")
	if !ok {
		t.Fatalf("enter on a service row: calls %v", f.methods())
	}
	p := c.params.(proto.FocusParams)
	if p.Agent != "" || p.Workspace != "main" || p.Window != "fix-login-app" || !strings.Contains(m.flash, "in main:fix-login-app") {
		t.Fatalf("focus %+v, flash %q", p, m.flash)
	}
}

// A thread owning a service that stopped answering shows it on the row.
func TestThreadServeActionAndTheFailedMark(t *testing.T) {
	m, f, _ := serviceModel(t)
	ws := &m.envs[0].state.Workspaces
	(*ws)[0] = model.Workspace{ID: "stack", Name: "stack", Kind: "host", Location: "/w/stack", Running: true,
		Components: []model.Component{{Name: "app", Path: "app", Run: "npm start"}}, Databases: []string{"app"},
		Services: []model.Service{{Component: "app", ThreadID: "th1", Port: 4001, Window: "@7", Failed: true}}}
	m.envs[0].state.Threads[0].WorkspaceID, m.envs[0].state.Threads[0].Workspace = "stack", "stack"
	for i := range m.envs[0].state.Agents {
		if m.envs[0].state.Agents[i].WorkspaceID == "main" {
			m.envs[0].state.Agents[i].WorkspaceID = "stack"
		}
	}
	m.rebuild()
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, ":4001 ✗") {
		t.Fatalf("a failed service should carry ✗:\n%s", view)
	}
	f.replies["thread.serve"] = func(params, out any) error {
		out.(*model.Workspace).Services = []model.Service{{Component: "app", ThreadID: "th1", Port: 4001}}
		return nil
	}
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
			m.afterMove()
		}
	}
	for _, a := range m.actions() {
		if a.ID == "thread.serve" {
			if ok, why := a.Enabled(m); !ok {
				t.Fatalf("thread.serve disabled: %s", why)
			}
			run(m, a.Run(m))
		}
	}
	c, ok := f.last("thread.serve")
	if !ok || c.params.(proto.ThreadServeParams).Thread != "th1" || !strings.Contains(m.flash, "fix-login serves app :4001") {
		t.Fatalf("thread.serve: %v %+v %q", ok, c, m.flash)
	}
}

// reviewState is mixedState with fix-login stopped and in review, and a
// second thread that is blocked.
func reviewState() proto.State {
	st := mixedState()
	st.Threads[0].Activity, st.Threads[0].Review, st.Threads[0].Attention = model.ActivityIdle, true, model.AttentionCompleted
	st.Agents[0].Activity, st.Agents[0].PaneID = model.ActivityIdle, "%5"
	return st
}

// Review is its own queue: counted apart in the header, skipped by n,
// cycled by r, and shown on the thread's row.
func TestReviewQueueKeys(t *testing.T) {
	m, f := testModel(reviewState())
	v := ansi.Strip(m.View().Content)
	if !strings.Contains(v, "1 needs you · 1 to review") {
		t.Fatalf("header:\n%s", v)
	}
	if !strings.Contains(v, "» ") || !strings.Contains(v, "review") {
		t.Fatalf("the thread's row says review:\n%s", v)
	}
	// n goes to the blocked agent, not the thread in review.
	press(m, "n")
	if a := m.selected(); a == nil || a.ID != "a4" {
		t.Fatalf("n: %+v", m.selected())
	}
	// r goes to the thread in review; outside tmux it says why there is no pane.
	press(m, "r")
	if th := m.selectedThread(); th == nil || th.ID != "th1" {
		t.Fatalf("r: %+v", m.rows[m.cursor])
	}
	if !strings.Contains(m.flash, "fix-login is in review") || !strings.Contains(m.flash, "eg thread diff") {
		t.Fatalf("flash: %q", m.flash)
	}
	if _, ok := f.last("desk.diff"); ok {
		t.Fatal("no desk, no diff pane")
	}
	// Inside tmux, r pulls the agent and then opens the diff.
	m.envs[0].client = proto.ClientInfo{Overview: "@1", Pane: "%0"}
	m.moveTo(0)
	f.calls = nil
	press(m, "r")
	if got := strings.Join(f.methods(), " "); !strings.Contains(got, "desk.pull desk.diff") {
		t.Fatalf("calls: %s", got)
	}
	c, _ := f.last("desk.diff")
	if p := c.params.(proto.DeskDiffParams); p.Thread != "th1" || p.Client.Overview != "@1" {
		t.Fatalf("desk.diff: %+v", p)
	}
	f.calls = nil
	press(m, "d")
	if _, ok := f.last("desk.diff"); !ok {
		t.Fatalf("d opens the diff: %v", f.methods())
	}
}

// From the prompt: a line to a thread in review is a comment, file and line
// first when given; :hold holds with a note.
func TestReviewCommentAndHoldFromPrompt(t *testing.T) {
	m, f := testModel(reviewState())
	m.selectID("a1")
	m.line.SetValue("demo/store.go:42 keep the old name")
	run(m, m.submitLine())
	c, ok := f.last("thread.comment")
	if !ok {
		t.Fatalf("no comment: %v", f.methods())
	}
	if p := c.params.(proto.ThreadCommentParams); p.Thread != "th1" || p.File != "demo/store.go" || p.Line != 42 || p.Text != "keep the old name" {
		t.Fatalf("comment: %+v", p)
	}
	if _, ok := f.last("agent.send"); ok {
		t.Fatal("a comment is not also a send")
	}
	m.line.SetValue(":hold waiting on the design")
	run(m, m.submitLine())
	c, ok = f.last("thread.hold")
	if p, _ := c.params.(proto.ThreadHoldParams); !ok || p.Thread != "th1" || p.Note != "waiting on the design" {
		t.Fatalf("hold: %+v %v", c, f.methods())
	}
	// A thread not in review gets the line as before.
	m2, f2 := testModel(mixedState())
	m2.selectID("a1")
	m2.line.SetValue("carry on")
	run(m2, m2.submitLine())
	if _, ok := f2.last("thread.comment"); ok {
		t.Fatal("a thread not in review got a comment")
	}
	if _, ok := f2.last("agent.send"); !ok {
		t.Fatal("the line was not sent")
	}
}

func TestParseComment(t *testing.T) {
	cases := []struct {
		in, file string
		line     int
		rest     string
	}{
		{"demo/a.go:12 rename it", "demo/a.go", 12, "rename it"},
		{"README.md: say why", "README.md", 0, "say why"},
		{"note: this is prose", "", 0, "note: this is prose"},
		{"https://x.io:443 see", "", 0, "https://x.io:443 see"},
		{"a.go:x nope", "", 0, "a.go:x nope"},
		{"a.go:3", "", 0, "a.go:3"},
		{"just words", "", 0, "just words"},
	}
	for _, c := range cases {
		file, line, rest := parseComment(c.in)
		if file != c.file || line != c.line || rest != c.rest {
			t.Errorf("parseComment(%q) = %q %d %q", c.in, file, line, rest)
		}
	}
}

// A held thread's row shows its note.
func TestHeldThreadShowsNote(t *testing.T) {
	st := reviewState()
	st.Threads[0].Held, st.Threads[0].Note = true, "after the design review"
	m, _ := testModel(st)
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "held: after the design review") {
		t.Fatalf("held row:\n%s", v)
	}
}

// A planned thread's row shows its prompt; enter starts it, and :later plans one.
func TestPlannedThreadRowAndEnter(t *testing.T) {
	st := mixedState()
	st.Threads = append(st.Threads, proto.ThreadView{Thread: model.Thread{ID: "th2", WorkspaceID: "main", Name: "tidy", Planned: true, Prompt: "tidy the store", Components: []string{"egdir"}, CreatedAt: time.Now()}, Workspace: "main"})
	m, f := testModel(st)
	for i, r := range m.rows {
		if r.thread != nil && r.thread.ID == "th2" {
			m.moveTo(i)
		}
	}
	if th := m.selectedThread(); th == nil || th.ID != "th2" {
		t.Fatalf("selected: %+v", m.rows[m.cursor])
	}
	v := ansi.Strip(m.View().Content)
	if !strings.Contains(v, "◌ tidy") || !strings.Contains(v, "tidy the store") {
		t.Fatalf("planned row and panel:\n%s", v)
	}
	press(m, "enter")
	c, ok := f.last("thread.start")
	if p, _ := c.params.(proto.ThreadStartParams); !ok || p.Thread != "th2" {
		t.Fatalf("enter: %v %v", c, f.methods())
	}
	if _, ok := f.last("thread.resume"); ok {
		t.Fatal("a planned thread is started, not resumed")
	}
	// :later on main asks for the repository, then plans.
	m.line.SetValue(":later rename the config keys")
	run(m, m.submitLine())
	if m.mode != modePrompt || m.prompt != promptThreadProject {
		t.Fatalf("main asks for a project: mode %v prompt %v", m.mode, m.prompt)
	}
	run(m, m.submitPrompt("egdir"))
	c, ok = f.last("thread.new")
	if p, _ := c.params.(proto.ThreadNewParams); !ok || !p.Later || p.Message != "rename the config keys" || strings.Join(p.Projects, ",") != "egdir" {
		t.Fatalf(":later: %+v", c)
	}
}

// boxDeskModel is this machine inside tmux, with a desk and nothing on it,
// and a box holding mixedState's agents.
func boxDeskModel() (*Model, *fake) {
	m, f := testModel(proto.State{})
	local := &env{Host: Host{Name: "local"}, idx: 0, client: proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}}
	box := &env{Host: Host{Name: "box", Box: &remote.Target{Host: "me@box"}}, idx: 1, state: mixedState()}
	m.envs = []*env{local, box}
	m.rebuild()
	f.replies["agent.focus"] = func(_, out any) error {
		*out.(*proto.FocusResult) = proto.FocusResult{Argv: []string{"tmux", "attach-session", "-t", "eg-v1"}, Session: "eg-v1", Target: "main:egdir"}
		return nil
	}
	return m, f
}

func selectAgent(t *testing.T, m *Model, name string) {
	t.Helper()
	for i, r := range m.rows {
		if r.agent != nil && r.agent.Name == name {
			m.cursor = i
			m.afterMove()
			return
		}
	}
	t.Fatalf("no row for %s", name)
}

// p on a box's agent asks the box for the attach f would run and has this
// machine's supervisor open it as a pane on the desk; when the ssh ends,
// the box's viewer is released.
func TestPullABoxAgentOntoTheDesk(t *testing.T) {
	m, f := boxDeskModel()
	selectAgent(t, m, "egdir")
	press(m, "p")
	c, ok := f.last("desk.pull")
	if !ok {
		t.Fatalf("no desk.pull: %v", f.methods())
	}
	p := c.params.(proto.DeskParams)
	if p.Remote == nil || p.Remote.Host != "box" || p.Remote.Agent != "a3" || p.Remote.Session != "eg-v1" || p.Client.Overview != "@1" {
		t.Fatalf("pull params: %+v %+v", p, p.Remote)
	}
	if argv := p.Remote.Argv; argv[0] != "ssh" || !strings.Contains(argv[len(argv)-1], "eg-v1") {
		t.Fatalf("attach: %v", argv)
	}
	if _, ok := f.last("agent.focus"); !ok {
		t.Fatal("the box was not asked for the attach")
	}
	selectAgent(t, m, "egdir")
	if !m.atDesk(m.selected()) {
		t.Fatal("the box's agent is not marked on the desk")
	}
	// Pulling it again asks the box for nothing.
	f.calls = nil
	press(m, "p")
	if len(f.calls) != 0 {
		t.Fatalf("second pull: %v", f.methods())
	}
	// The ssh ended by itself: the next look at the desk lets the viewer go.
	f.replies["desk.list"] = func(_, out any) error { return nil }
	run(m, m.syncRemoteDesk())
	if c, ok := f.last("focus.release"); !ok || c.params.(proto.ReleaseParams).Session != "eg-v1" {
		t.Fatalf("viewer not released: %v", f.methods())
	}
	if m.atDesk(m.selected()) {
		t.Fatal("still marked on the desk")
	}
}

// P on a box's agent closes its desk pane and the box's viewer.
func TestReleaseABoxAgent(t *testing.T) {
	m, f := boxDeskModel()
	selectAgent(t, m, "egdir")
	press(m, "p")
	f.replies["desk.release"] = func(_, out any) error {
		*out.(*proto.DeskResult) = proto.DeskResult{Session: "eg-v1"}
		return nil
	}
	press(m, "P")
	c, ok := f.last("desk.release")
	if !ok || c.params.(proto.DeskParams).Remote == nil || c.params.(proto.DeskParams).Remote.Agent != "a3" {
		t.Fatalf("release: %v", f.methods())
	}
	if c, ok := f.last("focus.release"); !ok || c.params.(proto.ReleaseParams).Session != "eg-v1" {
		t.Fatalf("viewer not released: %v", f.methods())
	}
	if m.atDesk(m.selected()) {
		t.Fatal("still on the desk")
	}
}

// c opens a shell named shell, asking nothing: in the selected thread's
// worktree, else in the workspace's folder, with the next number when the
// name is taken. Agents do not come from c, and the palette has no launch.
func TestCOpensAShellAskingNothing(t *testing.T) {
	m, f := testModel(mixedState())
	press(m, "esc")
	for i, r := range m.rows {
		if r.thread != nil {
			m.moveTo(i)
		}
	}
	// In a thread it is a second shell beside the thread's own: <thread>/shell-2.
	press(m, "c")
	if m.mode != modeNav {
		t.Fatalf("c asked something: mode %v %q", m.mode, m.input.Prompt)
	}
	c, ok := f.last("agent.launch")
	p, _ := c.params.(proto.LaunchParams)
	if !ok || p.Name != "fix-login/shell-2" || p.Profile != "shell" || p.Workspace != "main" || p.Dir != "/home/u/threads/fix-login" {
		t.Fatalf("c on a thread: %+v %v", p, f.methods())
	}
	// On the workspace, with shell taken, it is shell2 at the workspace's folder.
	m.envs[0].state.Agents = append(m.envs[0].state.Agents, proto.AgentView{Agent: model.Agent{ID: "a5", WorkspaceID: "main", Name: "shell", Lifecycle: model.LifecycleShell}, Workspace: "main"})
	m.rebuild()
	m.selectID("a3")
	press(m, "c")
	c, _ = f.last("agent.launch")
	if p = c.params.(proto.LaunchParams); p.Name != "shell2" || p.Dir != "/home/u/projects" {
		t.Fatalf("c on a loose window: %+v", p)
	}
	for _, a := range m.actions() {
		if a.ID == "agent.launch" || a.ID == "window.shell" {
			t.Fatalf("%s is still a TUI action", a.ID)
		}
	}
}

// The header is what needs you and nothing when nothing does; a host is
// one word, shown only when there are two.
func TestHeaderAndHostRowSayOnlyWhatMatters(t *testing.T) {
	st := mixedState()
	st.Agents[3].Activity, st.Agents[3].Attention = model.ActivityIdle, model.AttentionNone
	m, _ := testModel(st)
	lines := view(m)
	if !strings.HasPrefix(strings.TrimSpace(lines[0]), "▾ main") {
		t.Fatalf("with nothing needing you there is no header: %q", lines[0])
	}
	m.envs[0].state.Host = "box.lan"
	m.envs = append(m.envs, &env{Host: Host{Name: "mac"}, idx: 1})
	m.rebuild()
	if l := strings.TrimSpace(view(m)[0]); l != "▾ box" {
		t.Fatalf("a host row is its name: %q", l)
	}
}

// Help and the blank palette show only the keys that apply to the
// selection; typing in the palette still finds the rest.
func TestHelpAndPaletteAreContextual(t *testing.T) {
	m, _ := testModel(mixedState())
	press(m, "esc")
	var on, off string
	for _, a := range m.actions() {
		ok, _ := a.Enabled(m)
		if ok && on == "" && m.keysFor(a.ID) != "" {
			on = a.ID
		}
		if !ok && off == "" {
			off = a.ID
		}
	}
	if on == "" || off == "" {
		t.Skipf("need one enabled and one disabled action, got %q %q", on, off)
	}
	press(m, "?")
	text := ansi.Strip(m.viewHelp(400)) // the whole page, not the screenful
	if !strings.Contains(text, on) {
		t.Fatalf("help lacks the applicable %s", on)
	}
	if strings.Contains(text, off) {
		t.Fatalf("help lists %s, which does not apply here", off)
	}
	if !strings.Contains(text, "more apply to other rows") {
		t.Fatal("help does not say that other keys exist")
	}
	press(m, "esc")
	for _, a := range m.paletteItems("") {
		if a.ID == off {
			t.Fatalf("the blank palette lists %s", off)
		}
	}
	found := false
	for _, a := range m.paletteItems(off) {
		found = found || a.ID == off
	}
	if !found {
		t.Fatalf("typing %q in the palette does not find it", off)
	}
}

// makingState is a host workspace with a thread that has only its shell.
func makingState() proto.State {
	st := mixedState()
	st.Workspaces = append(st.Workspaces, model.Workspace{ID: "host:norns", Name: "norns", Kind: "host", Location: "/home/u/work/norns", Running: true})
	st.Threads = append(st.Threads, proto.ThreadView{Thread: model.Thread{ID: "th2", WorkspaceID: "host:norns", Name: "tidy", Branch: "tidy", Dir: "/home/u/work/norns/threads/tidy", Components: []string{"api"}},
		Workspace: "norns", Activity: model.ActivityUnknown, Agents: 1})
	st.Agents = append(st.Agents, proto.AgentView{Agent: model.Agent{ID: "a5", WorkspaceID: "host:norns", ThreadID: "th2", Name: "tidy-sh", Lifecycle: model.LifecycleShell, Command: "zsh"}, Workspace: "norns"})
	return st
}

func selectRow(t *testing.T, m *Model, key string) {
	t.Helper()
	for i, r := range m.rows {
		if rowKey(r) == key {
			m.cursor = i
			m.afterMove()
			return
		}
	}
	t.Fatalf("no row %s in %v", key, rowKeys(m))
}

// finishLauncher answers every step the launcher in eg's pane still asks
// with what it offers: the text it opens with, the first of a list.
func finishLauncher(t *testing.T, m *Model) {
	t.Helper()
	for i := 0; m.launch != nil; i++ {
		if i > 10 {
			t.Fatalf("the launcher does not finish: mode %v", m.mode)
		}
		press(m, "enter")
	}
}

func rowKeys(m *Model) []string {
	var out []string
	for _, r := range m.rows {
		out = append(out, rowKey(r))
	}
	return out
}

// t makes a thread from a name; A makes an agent in it, from a list of
// profiles when there are several; a line on a thread with no agent
// launches one with it.
func TestMakingThingsInOrder(t *testing.T) {
	m, f := testModel(makingState())
	press(m, "esc")
	selectRow(t, m, "ws:box/host:norns")
	press(m, "t")
	if m.mode != modePrompt || m.prompt != promptLaunch || !strings.Contains(m.input.Prompt, "new thread in norns") {
		t.Fatalf("t: mode %v prompt %q", m.mode, m.input.Prompt)
	}
	typeText(m, "fix-api")
	press(m, "enter")
	c, ok := f.last("thread.new")
	if p, _ := c.params.(proto.ThreadNewParams); !ok || p.Workspace != "host:norns" || p.Name != "fix-api" || p.Message != "" || p.Profile != "" {
		t.Fatalf("t's thread: %+v (%v)", c, f.methods())
	}

	// On main the thread asks which checkout first.
	selectRow(t, m, "ws:box/main")
	press(m, "t")
	typeText(m, "chore")
	press(m, "enter")
	if m.prompt != promptLaunch || !strings.Contains(m.input.Prompt, "projects") {
		t.Fatalf("t on main asks for the project: %q", m.input.Prompt)
	}
	m.input.SetValue("egdir")
	press(m, "enter")
	c, _ = f.last("thread.new")
	if p := c.params.(proto.ThreadNewParams); p.Workspace != "main" || p.Name != "chore" || len(p.Projects) != 1 || p.Projects[0] != "egdir" || p.Message != "" {
		t.Fatalf("t on main: %+v", p)
	}

	// The thread with only its shell: the prompt says a line makes an agent, and it does.
	selectRow(t, m, "thread:box/th2")
	if !strings.Contains(m.viewPrompt(), "new agent in tidy") {
		t.Fatalf("prompt: %q", m.viewPrompt())
	}
	press(m, "enter")
	if m.focus != focusPrompt {
		t.Fatal("enter on a thread with a shell and no agent goes to the prompt")
	}
	typeText(m, "tidy the store")
	n := len(f.calls)
	press(m, "enter")
	if len(f.calls) != n || m.launch == nil || m.mode != modePalette {
		t.Fatalf("a line on a thread with no agent opens the launcher: %v mode %v", f.methods(), m.mode)
	}
	finishLauncher(t, m)
	c, _ = f.last("agent.launch")
	if p := c.params.(proto.LaunchParams); p.Thread != "th2" || p.Profile != "claude" || p.Model != "claude-opus-5-5" || len(p.Extra) != 1 || p.Extra[0] != "tidy the store" {
		t.Fatalf("a line on a thread with no agent: %+v", p)
	}

	// A with claude and codex configured asks which, in a list; codex
	// names no models, so it goes straight to the first message.
	press(m, "esc")
	press(m, "esc")
	n = len(f.calls)
	press(m, "A")
	if m.mode != modePalette || len(m.palette) != 2 || m.palette[0].ID != "claude" || m.palette[1].ID != "codex" || len(f.calls) != n {
		t.Fatalf("A: mode %v %+v", m.mode, m.palette)
	}
	typeText(m, "codex")
	press(m, "enter")
	if m.mode != modePrompt || !strings.Contains(m.input.Prompt, "first message") {
		t.Fatalf("after codex, the first message: mode %v %q", m.mode, m.input.Prompt)
	}
	press(m, "enter")
	c, _ = f.last("agent.launch")
	if p := c.params.(proto.LaunchParams); p.Thread != "th2" || p.Profile != "codex" || p.Model != "" || len(p.Extra) != 0 || m.choices != nil {
		t.Fatalf("A, codex: %+v", p)
	}
	// With one agent profile it is not asked; its models still are, the
	// default first, and the message is typed, never a name.
	delete(m.cfg.Profiles, "codex")
	press(m, "A")
	if m.mode != modePalette || len(m.palette) != 2 || m.palette[0].ID != "claude-opus-5-5" || m.palette[1].ID != "claude-fable-5-2" {
		t.Fatalf("one profile asks its model: %v %+v", m.mode, m.palette)
	}
	press(m, "down")
	press(m, "enter")
	typeText(m, "look at the store")
	press(m, "enter")
	if c, _ = f.last("agent.launch"); c.params.(proto.LaunchParams).Profile != "claude" || c.params.(proto.LaunchParams).Model != "claude-fable-5-2" || c.params.(proto.LaunchParams).Extra[0] != "look at the store" {
		t.Fatalf("one profile: %+v", c.params)
	}
	// A off a thread says why.
	selectRow(t, m, "ws:box/host:norns")
	if ok, why := actionNamed(m, "thread.launch").Enabled(m); ok || why != "no thread selected" {
		t.Fatalf("A on a workspace: %v %q", ok, why)
	}
}

// t on a service row is the tunnel, on a workspace the thread: one key,
// one thing per row.
func TestTIsTheThreadOnAWorkspaceAndTheTunnelOnAService(t *testing.T) {
	m, _, opened := serviceModel(t)
	selectItem(t, m, func(it *item) bool { return it.kind == "service" && it.thread == "" })
	press(m, "t")
	if opened[4000] == nil || m.mode == modePrompt {
		t.Fatalf("t on a service: opened %v mode %v", opened, m.mode)
	}
	for i, r := range m.rows {
		if r.wsID != "" {
			m.cursor = i
			m.afterMove()
			break
		}
	}
	press(m, "t")
	if m.mode != modePrompt || m.prompt != promptLaunch {
		t.Fatalf("t on a workspace: mode %v prompt %v", m.mode, m.prompt)
	}
}

// s on a thread opens its shell, or finds it, and pulls it onto the desk
// with the keys; c stays a new shell named shell.
func TestSOpensTheThreadsShellOnTheDesk(t *testing.T) {
	m, f := testModel(mixedState())
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	f.replies["thread.shell"] = func(params, out any) error {
		*out.(*proto.AgentView) = proto.AgentView{Agent: model.Agent{ID: "a9", WorkspaceID: "main", ThreadID: "th1", Name: "fix-login-sh", PaneID: "%9", Lifecycle: model.LifecycleShell}, Workspace: "main"}
		return nil
	}
	press(m, "esc")
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
			m.afterMove()
		}
	}
	press(m, "s")
	c, ok := f.last("thread.shell")
	if !ok || c.params.(proto.ThreadShellParams).Thread != "th1" {
		t.Fatalf("s on a thread: %v", f.methods())
	}
	if c, ok = f.last("desk.pull"); !ok || c.params.(proto.DeskParams).Agent != "a9" || !c.params.(proto.DeskParams).Select {
		t.Fatalf("the shell comes onto the desk with the keys: %v", f.methods())
	}
	// Not on a thread, s says so and does nothing.
	m.selectID("a3")
	f.calls = nil
	press(m, "s")
	if len(f.calls) != 0 || !strings.Contains(m.errText, "no thread selected") {
		t.Fatalf("s off a thread: %v %q", f.methods(), m.errText)
	}
	if m.keysFor("shell.new") != "c" || m.keysFor("thread.shell") != "s" {
		t.Fatalf("keys: shell.new %q thread.shell %q", m.keysFor("shell.new"), m.keysFor("thread.shell"))
	}
}

// A key that waits for a second one says in the footer what may follow.
func TestAPrefixShowsWhatComesNext(t *testing.T) {
	m, _ := testModel(mixedState())
	press(m, "esc")
	press(m, "g")
	foot := ansi.Strip(m.viewFooter())
	if !strings.Contains(foot, "g … g go to top") {
		t.Fatalf("footer after g: %q", foot)
	}
	press(m, "g")
	if m.pendingKey != "" || strings.Contains(ansi.Strip(m.viewFooter()), "…") {
		t.Fatalf("the chord is done: %q", m.viewFooter())
	}
}

// w folds eg's pane on the desk to a column as wide as its names, and back
// to the width it had; the choice is remembered, and comes back with the
// desk's first pane.
func TestWFoldsEgToAColumn(t *testing.T) {
	m, _ := testModel(mixedState())
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	m.prefsPath = filepath.Join(t.TempDir(), "tui.json")
	var widths []int
	m.resizePane = func(pane string, w int) error {
		if pane != "%1" {
			t.Fatalf("resized %s", pane)
		}
		widths = append(widths, w)
		return nil
	}
	press(m, "esc")
	// Alone in its window there is nothing to narrow against: remembered only.
	press(m, "w")
	if !m.column || len(widths) != 0 || !strings.Contains(m.flash, "once a pane is beside it") {
		t.Fatalf("w alone: column %v widths %v flash %q", m.column, widths, m.flash)
	}
	if p := readPrefs(m.prefsPath); !p.Column || p.Wide != 120 {
		t.Fatalf("prefs: %+v", p)
	}
	// The first pane on the desk folds it; "fix-login-sh" indented is the widest name.
	a := m.envs[0].state.Agents[0]
	a.Desk = "@1"
	m2, cmd := m.Update(eventMsg{0, proto.Event{Type: "agent.changed", Agent: &a}})
	run(m2.(*Model), cmd)
	want := 5 + len("  fix-login-sh") + 4 + 1 + 2
	if len(widths) != 1 || widths[0] != want {
		t.Fatalf("first pull: widths %v, want %d", widths, want)
	}
	// w again goes back to the width it had.
	m.width = want
	press(m, "w")
	if m.column || len(widths) != 2 || widths[1] != 120 {
		t.Fatalf("w back: column %v widths %v", m.column, widths)
	}
}

// Inside tmux, ? opens help in a popup over the whole window, laid out for
// the popup's width; where the popup fails, and outside tmux, help is drawn
// in eg's pane.
func TestHelpIsAPopupInsideTmux(t *testing.T) {
	m, _ := testModel(mixedState())
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	m.windowWidth = func(proto.ClientInfo) int { return 200 }
	m.width = 48 // eg's pane on the desk
	var got []string
	m.popup = func(c proto.ClientInfo, lines []string) error {
		if c.Pane != "%1" {
			t.Fatalf("popup on %+v", c)
		}
		got = lines
		return nil
	}
	press(m, "esc")
	press(m, "?")
	if m.mode != modeNav || len(got) == 0 {
		t.Fatalf("? inside tmux: mode %v, %d lines", m.mode, len(got))
	}
	wide := 0
	for _, l := range got {
		wide = max(wide, ansi.StringWidth(l))
	}
	if wide <= 60 || wide > popupWidth(200)-2 {
		t.Fatalf("help laid out %d wide for a %d-column popup", wide, popupWidth(200))
	}
	m.popup = func(proto.ClientInfo, []string) error { return errors.New("no popups here") }
	press(m, "?")
	if m.mode != modeHelp {
		t.Fatalf("a failed popup draws help in eg's pane: %v", m.mode)
	}
	press(m, "esc")
	m.envs[0].client = proto.ClientInfo{}
	press(m, "?")
	if m.mode != modeHelp {
		t.Fatalf("outside tmux help is in eg's pane: %v", m.mode)
	}
}

func TestPagerScrollsAndCloses(t *testing.T) {
	lines := make([]string, 30)
	for i := range lines {
		lines[i] = "line " + strconv.Itoa(i)
	}
	p := &pager{lines: lines}
	p.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	p.Update(keyMsg("G"))
	if p.top != 30-9 {
		t.Fatalf("G: top %d", p.top)
	}
	if v := ansi.Strip(p.View().Content); !strings.Contains(v, "line 29") || !strings.Contains(v, "22–30 of 30") {
		t.Fatalf("view at the end:\n%s", v)
	}
	p.Update(keyMsg("g"))
	if _, cmd := p.Update(keyMsg("q")); p.top != 0 || cmd == nil {
		t.Fatalf("g then q: top %d, quit %v", p.top, cmd != nil)
	}
}

// Enter on a box agent while the desk's own supervisor is away says so,
// instead of attaching full screen.
func TestEnterWithoutDeskSupervisorDoesNotAttach(t *testing.T) {
	m, f := boxDeskModel()
	selectAgent(t, m, "egdir")
	old := m.dial
	m.dial = func(e *env) caller {
		if e.Box == nil {
			return nil
		}
		return old(e)
	}
	f.calls = nil
	press(m, "enter")
	for _, mth := range f.methods() {
		if mth == "agent.focus" || mth == "desk.pull" {
			t.Fatalf("enter reached the box: %v", f.methods())
		}
	}
	if !strings.Contains(m.errText, "supervisor is unreachable") {
		t.Fatalf("no word about the supervisor: %q", m.errText)
	}
}

// With the stage beside eg, w folds at once: there is always something to
// narrow against. A stage made at desk_width by a plain terminal's open
// folds a folded eg once it is known; one made at the column's width does not.
func TestWFoldsAgainstTheStage(t *testing.T) {
	m, _ := testModel(mixedState())
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	var widths []int
	m.resizePane = func(pane string, w int) error {
		widths = append(widths, w)
		return nil
	}
	press(m, "esc")
	m.width = m.cfg.Tmux.DeskWidth
	m2, cmd := m.Update(stagedMsg{pane: "%2", made: true})
	run(m2.(*Model), cmd)
	if len(widths) != 0 {
		t.Fatalf("an unfolded eg resized for the stage: %v", widths)
	}
	press(m, "w")
	if !m.column || len(widths) != 1 {
		t.Fatalf("w beside the stage: column %v widths %v flash %q", m.column, widths, m.flash)
	}
	m.stage = ""
	m2, cmd = m.Update(stagedMsg{pane: "%2"})
	run(m2.(*Model), cmd)
	if len(widths) != 2 || widths[1] != widths[0] {
		t.Fatalf("a stage already there did not fold eg again: %v", widths)
	}
}

// eg's window can open smaller than the client that attaches to it, and
// grow before the stage's answer comes: eg, handed a share of the growth,
// takes its width again once it knows the stage is there.
func TestStageAfterGrowth(t *testing.T) {
	m, _ := testModel(mixedState())
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	var widths []int
	m.resizePane = func(pane string, w int) error {
		widths = append(widths, w)
		return nil
	}
	m2, cmd := m.Update(tea.WindowSizeMsg{Width: 121, Height: 60})
	run(m2.(*Model), cmd)
	m2, cmd = m.Update(stagedMsg{pane: "%2", made: true})
	run(m2.(*Model), cmd)
	if len(widths) == 0 || widths[len(widths)-1] != m.cfg.Tmux.DeskWidth {
		t.Fatalf("eg at 121 beside a new stage: widths %v", widths)
	}
}
