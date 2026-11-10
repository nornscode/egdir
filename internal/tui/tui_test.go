package tui

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
	m := newModel(config.Default())
	m.width, m.height = 120, 24
	f := &fake{replies: map[string]func(params, out any) error{}}
	m.dial = f.dial
	m.envs = []*env{{Host: Host{Name: "box"}}}
	m.envs[0].state = st
	m.rebuild()
	run(m, m.sync())
	return m, f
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

// With rows the footer is still the two keys, and a fresh flash follows them.
func TestFooterIsTwoKeysAndAFlash(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	m.flash = ""
	lines := view(m)
	if got := strings.TrimSpace(lines[len(lines)-2]); got != "? help  q quit" {
		t.Fatalf("footer with rows: %q", got)
	}
	m.Update(flashMsg("opened fix-login"))
	lines = view(m)
	if got := strings.TrimSpace(lines[len(lines)-2]); !strings.HasPrefix(got, "? help  q quit") || !strings.Contains(got, "opened fix-login") {
		t.Fatalf("footer with a flash: %q", got)
	}
}

// A folder or a git URL at the prompt makes a workspace named after its
// last element, on this machine when nothing is selected.
func TestPathAtThePromptMakesAWorkspace(t *testing.T) {
	m, f := testModel(proto.State{})
	typeText(m, "/Users/u/work/norns")
	press(m, "enter")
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
	if !strings.HasPrefix(m.flash, "error") || !strings.Contains(m.flash, "folder or git URL makes a workspace") {
		t.Fatalf("flash %q", m.flash)
	}
	lines := view(m)
	if !strings.Contains(lines[len(lines)-2], "folder or git URL") {
		t.Fatalf("the footer carries the error: %q", lines[len(lines)-2])
	}
}

// A host workspace that is not main needs no project: its thread covers the folder.
func TestTextWithAHostWorkspaceSelectedStartsAThreadThere(t *testing.T) {
	m, f := testModel(proto.State{Workspaces: []model.Workspace{{ID: "host:norns", Name: "norns", Kind: "host", Location: "/Users/u/work/norns", Running: true}}})
	if len(m.rows) != 1 || m.rows[0].wsID != "host:norns" {
		t.Fatalf("a lone empty workspace is one row: %+v", m.rows)
	}
	if line := view(m)[2]; !strings.Contains(line, "norns") || strings.Contains(line, "stopped") {
		t.Fatalf("workspace row: %q", line)
	}
	press(m, "i")
	if !strings.HasPrefix(strings.TrimSpace(view(m)[m.height-1]), "new thread in norns >") {
		t.Fatalf("the prompt says what Enter does: %q", view(m)[m.height-1])
	}
	typeText(m, "Fix the login")
	press(m, "enter")
	c, ok := f.last("thread.new")
	if !ok {
		t.Fatalf("no thread.new among %v", f.methods())
	}
	if p := c.params.(proto.ThreadNewParams); p.Workspace != "host:norns" || p.Name != "fix-the-login" || len(p.Projects) != 0 {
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
	want := "env:box ws:box/main thread:box/th1 agent:a1 agent:a2 agent:a3  ws:box/ws1 agent:a4  env:mac"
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
	if strings.Join(keys, " ") != "ws:box/host:norns  ws:box/host:old" {
		t.Fatalf("a stopped workspace is folded to its row: %v", keys)
	}
	old := m.rows[2]
	if !old.dim || old.state != "stopped" || !strings.HasPrefix(old.header, "▸") {
		t.Fatalf("stopped row: %+v", old)
	}
	if line := view(m)[4]; !strings.Contains(line, "old") || !strings.Contains(line, "stopped") {
		t.Fatalf("stopped row renders its name and state: %q", line)
	}
	m.cursor = 2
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
	if _, ok := f.last("thread.new"); ok || !strings.Contains(m.flash, "stopped") {
		t.Fatalf("no thread in a stopped workspace: %q", m.flash)
	}
	press(m, "esc")
	press(m, "z")
	if len(m.rows) != 4 || m.rows[3].thread == nil || !m.rows[3].dim {
		t.Fatalf("unfolding shows its threads dim: %+v", m.rows)
	}
	if line := ansi.Strip(m.renderThread(m.rows[3], 40, false)); strings.Contains(line, "unknown") || strings.Contains(line, "working") {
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

// C opens the new-workspace prompt: a name, its folder, what goes in it.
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
	if m.mode != modePrompt || m.prompt != promptNew || !strings.Contains(m.input.Prompt, "this machine") {
		t.Fatalf("mode %v prompt %q", m.mode, m.input.Prompt)
	}
	typeText(m, "demo /tmp/demo git@github.com:nornscode/norns.git /Users/u/projects/fulla")
	press(m, "enter")
	c, ok := f.last("workspace.new")
	if !ok {
		t.Fatalf("no workspace.new among %v", f.methods())
	}
	p := c.params.(proto.WorkspaceNewParams)
	if p.Name != "demo" || p.Dir != "/tmp/demo" || len(p.Repos) != 2 || p.Repos[0] != "git@github.com:nornscode/norns.git" || p.Repos[1] != "/Users/u/projects/fulla" {
		t.Fatalf("params %+v", p)
	}
	// With rows, C is the key, through the old action's binding.
	m2, f2 := testModel(mixedState())
	press(m2, "esc")
	press(m2, "C")
	if m2.mode != modePrompt || m2.prompt != promptNew {
		t.Fatalf("C opens the new-workspace prompt: mode %v", m2.mode)
	}
	if m2.keysFor("workspace.new") != "C" {
		t.Fatalf("help shows C for workspace.new, got %q", m2.keysFor("workspace.new"))
	}
	typeText(m2, "solo")
	press(m2, "enter")
	if c, ok := f2.last("workspace.new"); !ok || c.params.(proto.WorkspaceNewParams).Name != "solo" || c.params.(proto.WorkspaceNewParams).Dir != "" {
		t.Fatalf("a name alone: %+v", c)
	}
}

func TestOneThreadRendersItsGroup(t *testing.T) {
	m := mixedModel()
	// One host: no host row. Two workspaces: a heading each, name and rolled-up state.
	want := []string{"ws:box/main", "thread:box/th1", "agent:a1", "agent:a2", "agent:a3", "", "ws:box/ws1", "agent:a4"}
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
	if m.rows[0].state != "working" || m.rows[6].state != "waiting!" {
		t.Fatalf("workspace rows roll up their state: %q %q", m.rows[0].state, m.rows[6].state)
	}
	m.selectID("a1")
	lines := view(m)
	if !strings.Contains(lines[0], "eg") || !strings.Contains(lines[0], "1 need you") {
		t.Fatalf("header: %q", lines[0])
	}
	if ws := strings.TrimSpace(strings.SplitN(lines[2], "│", 2)[0]); !strings.HasPrefix(ws, "▾ main") || !strings.HasSuffix(ws, "working") || strings.ContainsAny(ws, "0123456789") {
		t.Fatalf("workspace row is its name and state and nothing else: %q", ws)
	}
	if !strings.Contains(lines[3], "fix-login") || !strings.Contains(lines[3], "working") || !strings.Contains(lines[3], "3m") {
		t.Fatalf("thread row: %q", lines[3])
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
	if _, ok := f.last("thread.new"); ok {
		t.Fatal("thread.new must wait for the project")
	}
	if m.mode != modePrompt || m.prompt != promptThreadProject {
		t.Fatalf("expected the project prompt, got mode %v prompt %v", m.mode, m.prompt)
	}
	if m.input.Value() != "egdir" {
		t.Fatalf("the last focused window's project should be offered, got %q", m.input.Value())
	}
	m.input.SetValue("")
	typeText(m, "egdir norns")
	press(m, "enter")
	c, ok := f.last("thread.new")
	if !ok {
		t.Fatalf("no thread.new among %v", f.methods())
	}
	p := c.params.(proto.ThreadNewParams)
	if p.Name != "fix-the-login" || p.Message != "Fix the login" || p.Workspace != "main" || len(p.Projects) != 2 || p.Projects[1] != "norns" {
		t.Fatalf("params %+v", p)
	}
	if m.pendingText != "" {
		t.Fatal("the pending text is spent once sent")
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

func TestSelectingAnAgentReadsItsConversation(t *testing.T) {
	m, f := testModel(mixedState())
	f.replies["transcript.read"] = func(params, out any) error {
		*out.(*proto.TranscriptResult) = proto.TranscriptResult{Entries: []proto.Entry{
			{ID: "u1", Role: "user", Text: "fix the login"},
			{ID: "t1", Role: "tool", Tool: "Bash", Arg: "go test ./..."},
			{ID: "r1", Role: "result", Text: "ok\nok\nok\nok"},
			{ID: "s1", Role: "assistant", Text: "Done. The login form now validates."},
		}, Complete: true}
		return nil
	}
	m.selectID("a1")
	run(m, m.sync())
	c, ok := f.last("transcript.read")
	if !ok || c.params.(proto.TranscriptParams).Agent != "a1" || c.params.(proto.TranscriptParams).Limit != 200 {
		t.Fatalf("read: %+v", c)
	}
	if !m.conv.loaded || len(m.conv.entries) != 4 {
		t.Fatalf("conv %+v", m.conv)
	}
	text := ansi.Strip(m.View().Content)
	for _, want := range []string{"> fix the login", "Bash  go test ./...", "Done. The login form"} {
		if !strings.Contains(text, want) {
			t.Fatalf("panel lacks %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "ok") > 2 {
		t.Fatal("a result is cut to two lines")
	}
	// Pushed entries append, once each; another agent's do not.
	m.Update(eventMsg{0, proto.Event{Type: "transcript", Agent: &proto.AgentView{Agent: model.Agent{ID: "a1"}}, Entries: []proto.Entry{{ID: "s2", Role: "assistant", Text: "Anything else?"}, {ID: "s1", Role: "assistant", Text: "dup"}}}})
	m.Update(eventMsg{0, proto.Event{Type: "transcript", Agent: &proto.AgentView{Agent: model.Agent{ID: "a3"}}, Entries: []proto.Entry{{ID: "x", Role: "assistant", Text: "not mine"}}}})
	if len(m.conv.entries) != 5 || m.conv.entries[4].ID != "s2" {
		t.Fatalf("after pushes: %+v", m.conv.entries)
	}
	// The supervisor saying "not implemented" degrades to a line, not a crash.
	f.replies["transcript.read"] = func(params, out any) error {
		return &proto.Error{Code: proto.ErrUnavailable, Message: "not implemented"}
	}
	m.selectID("a3")
	run(m, m.sync())
	if !strings.Contains(ansi.Strip(m.View().Content), "no conversation: unavailable: not implemented") {
		t.Fatal("an unavailable transcript should say so in the panel")
	}
}

func TestConversationScrollBounds(t *testing.T) {
	m, _ := testModel(mixedState())
	m.selectID("a1")
	run(m, m.sync())
	var entries []proto.Entry
	for i := 0; i < 60; i++ {
		entries = append(entries, proto.Entry{Role: "assistant", Text: "line"})
	}
	m.conv.entries, m.conv.loaded = entries, true
	body := m.panelHeight() - 2
	maxStart := 60 - body
	press(m, "l")
	if m.focus != focusPanel {
		t.Fatalf("l focuses the panel, got %v", m.focus)
	}
	if m.convStart(60, body) != maxStart {
		t.Fatal("following means the end is shown")
	}
	before := m.cursor
	press(m, "k")
	if m.cursor != before {
		t.Fatal("k in the panel must not move the list")
	}
	if m.conv.follow || m.conv.scroll != maxStart-1 {
		t.Fatalf("k: follow %v scroll %d", m.conv.follow, m.conv.scroll)
	}
	press(m, "ctrl+u")
	press(m, "g")
	press(m, "g")
	if m.conv.scroll != 0 {
		t.Fatalf("g g should reach the top, got %d", m.conv.scroll)
	}
	press(m, "ctrl+u")
	if m.conv.scroll != 0 {
		t.Fatal("scrolling above the top stays at 0")
	}
	press(m, "G")
	if !m.conv.follow || m.conv.scroll != maxStart {
		t.Fatalf("G follows again: %+v", m.conv)
	}
	press(m, "j")
	if !m.conv.follow {
		t.Fatal("j past the end keeps following")
	}
	press(m, "h")
	if m.focus != focusList {
		t.Fatal("h returns the keys to the list")
	}
	// Moving to a shell drops the conversation; coming back reads it again, following.
	press(m, "l")
	press(m, "k")
	press(m, "h")
	press(m, "j")
	if a := m.selected(); a == nil || a.ID != "a2" || m.conv.key != "" || m.peek.key != "box/a2" {
		t.Fatalf("on the shell: %+v conv %q peek %q", a, m.conv.key, m.peek.key)
	}
	press(m, "k")
	if m.conv.key != "box/a1" || !m.conv.follow {
		t.Fatalf("back on a1: %+v", m.conv)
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
	// Without an ask, Enter on an agent types to it.
	m.envs[0].state.Agents[0].Ask = nil
	m.selectID("a1")
	press(m, "enter")
	if m.focus != focusPrompt {
		t.Fatal("enter on an agent focuses the prompt")
	}
}

func TestShellRowPeeksAndEnterAttaches(t *testing.T) {
	m, f := testModel(mixedState())
	f.replies["agent.peek"] = func(params, out any) error {
		*out.(*proto.PeekResult) = proto.PeekResult{Text: "$ ls\nmain.go  go.mod\n$ \n"}
		return nil
	}
	before := len(f.calls)
	m.selectID("a2")
	run(m, m.sync())
	c, ok := f.last("agent.peek")
	if !ok || c.params.(proto.PeekParams).Agent != "a2" || c.params.(proto.PeekParams).Lines < 5 {
		t.Fatalf("peek: %+v (%v)", c, f.methods())
	}
	for _, c := range f.calls[before:] {
		if c.method == "transcript.read" {
			t.Fatal("a shell has no transcript to read")
		}
	}
	text := ansi.Strip(m.View().Content)
	if !strings.Contains(text, "main.go  go.mod") || !strings.Contains(text, "shell") {
		t.Fatalf("peek not rendered:\n%s", text)
	}
	n := len(f.calls)
	run(m, m.peekIfShell())
	if len(f.calls) != n+1 || f.calls[n].method != "agent.peek" {
		t.Fatal("each tick peeks again while the shell stays selected")
	}
	press(m, "esc")
	press(m, "enter")
	if _, ok := f.last("agent.focus"); !ok {
		t.Fatal("enter on a shell attaches")
	}
	m.selectID("a1")
	run(m, m.sync())
	if m.peek.key != "" {
		t.Fatal("leaving the shell drops the glance")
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
	if m.mode != modePalette || len(m.palette) != len(m.actions()) {
		t.Fatalf("palette: mode %v items %d", m.mode, len(m.palette))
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
	if m.filter != "" || len(m.rows) != 8 {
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
	m.envs[0].state.Agents[2].Lifecycle = model.LifecycleGone
	m.showGone = true
	m.rebuild()
	m.selectID("a3")
	press(m, "x") // interrupt a gone agent
	if m.flash == "" || !strings.Contains(m.flash, "gone") {
		t.Fatalf("flash %q", m.flash)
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

func TestServersAndTunnelsAreRowsAndGoneIsHidden(t *testing.T) {
	m := mixedModel()
	press(m, "esc")
	m.envs[0].state.Extras = map[string]proto.Extras{"ws1": {
		Services: []proto.Service{{Port: 4000, Proc: "python3", PID: 35, HostPort: 32778}},
		Tunnels:  []proto.Tunnel{{PID: 9, Command: "ssh -N -L 4000:localhost:32778 box", Ports: []int{4000, 32778}}},
	}}
	m.envs[0].state.Agents[2].Lifecycle = model.LifecycleGone
	m.rebuild()
	var servers, tunnels, notes int
	for _, r := range m.rows {
		if r.item != nil && r.item.kind == "server" {
			servers++
		}
		if r.item != nil && r.item.kind == "tunnel" {
			tunnels++
		}
		if r.note != "" {
			notes++
		}
		if r.agent != nil && r.agent.ID == "a3" {
			t.Fatal("a gone window must be hidden by default")
		}
	}
	if servers != 1 || tunnels != 1 || notes != 1 {
		t.Fatalf("servers %d tunnels %d notes %d", servers, tunnels, notes)
	}
	press(m, ".")
	found := false
	for _, r := range m.rows {
		if r.agent != nil && r.agent.ID == "a3" {
			found = true
		}
	}
	if !found {
		t.Fatal(". should show gone windows")
	}
	for i, r := range m.rows {
		if r.item != nil && r.item.kind == "server" {
			m.cursor = i
			m.afterMove()
		}
	}
	if m.selected() != nil || m.selectedItem() == nil || !strings.Contains(m.viewPanel(80, 10), "server on :4000") {
		t.Fatal("server item detail")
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
	row := ansi.Strip(m.renderAgent(a, 40, false, false))
	if strings.Contains(row, "unknown") || strings.Contains(row, "2.1.314") || strings.Contains(row, "0s") {
		t.Fatalf("row should be quiet: %q", row)
	}
	a.Name, a.Profile = "2.1.314", "claude"
	if row := ansi.Strip(m.renderAgent(a, 40, false, false)); !strings.Contains(row, "claude") {
		t.Fatalf("a window named after the version should show the agent: %q", row)
	}
	sh := &proto.AgentView{Agent: model.Agent{ID: "s", Name: "shell", Command: "bash", Lifecycle: model.LifecycleShell}, Activity: model.ActivityUnknown}
	if row := ansi.Strip(m.renderAgent(sh, 40, false, true)); !strings.HasPrefix(row, "     $") || strings.Contains(row, "unknown") {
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

func TestServiceRowsUnderTheirWorkspaceAndThread(t *testing.T) {
	m, _, _ := serviceModel(t)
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
	if !strings.Contains(got, "thread:fix-login service:fix-login/app") || !strings.Contains(got, "service:main/app server:main/8080") || strings.Contains(got, "server:main/4000") {
		t.Fatalf("rows: %s", got)
	}
}

func TestTOpensATunnelShowsItsPortAndClosesIt(t *testing.T) {
	m, _, opened := serviceModel(t)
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
	if len(m.tunnels) != 1 || !strings.Contains(m.flash, "Connection reset") {
		t.Fatalf("a dead tunnel should go: %v %q", m.tunnels, m.flash)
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
	if len(opened) != 0 || !strings.Contains(m.flash, "on this machine already: localhost:4000") {
		t.Fatalf("flash %q, opened %v", m.flash, opened)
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

// A subagent's entries show as one line under the call that started it;
// enter in the panel opens it in place, and enter again closes it.
func TestSubagentFoldsUnderItsCall(t *testing.T) {
	m, _ := testModel(mixedState())
	m.selectID("a1")
	run(m, m.sync())
	m.conv.entries = []proto.Entry{
		{ID: "u1", Role: "user", Text: "find the key"},
		{ID: "t1", Role: "tool", Tool: "Agent", Arg: "find the key", Call: "toolu_a", Subagent: "Explore"},
		{ID: "r1", Role: "result", Text: "It is in store.go.", Call: "toolu_a"},
		{ID: "s1", Role: "user", Text: "Search for the dedupe key.", Side: "a1b2", Parent: "toolu_a"},
		{ID: "s2", Role: "tool", Tool: "Grep", Arg: "dedupe", Side: "a1b2", Parent: "toolu_a"},
		{ID: "a2", Role: "assistant", Text: "It is in store.go."},
	}
	m.conv.loaded = true
	view := func() string { return ansi.Strip(m.View().Content) }
	if v := view(); !strings.Contains(v, "▸ Explore · 2 entries") || strings.Contains(v, "Search for the dedupe key.") {
		t.Fatalf("folded:\n%s", v)
	}
	// Enter on the list still does what it did; in the panel it opens the fold.
	press(m, "l")
	if m.panelFold() != "toolu_a" {
		t.Fatalf("marked fold: %q", m.panelFold())
	}
	press(m, "enter")
	v := view()
	if !strings.Contains(v, "▾ Explore · 2 entries") || !strings.Contains(v, "│ > Search for the dedupe key.") || !strings.Contains(v, "│  Grep  dedupe") {
		t.Fatalf("unfolded:\n%s", v)
	}
	if strings.Index(v, "▾ Explore") > strings.Index(v, "Search for the dedupe") {
		t.Fatal("the subagent's lines must sit under its line")
	}
	press(m, "enter")
	if v := view(); !strings.Contains(v, "▸ Explore") || strings.Contains(v, "Search for the dedupe key.") {
		t.Fatalf("folded again:\n%s", v)
	}
}

// Subagent lines whose call is not held, or that name none, still fold.
func TestOrphanSubagentLinesFold(t *testing.T) {
	main, groups, _ := splitSubagents([]proto.Entry{
		{ID: "s1", Role: "assistant", Text: "early", Side: "a9", Parent: "toolu_gone"},
		{ID: "u1", Role: "user", Text: "hi"},
		{ID: "t1", Role: "tool", Tool: "Task", Call: "toolu_b", Subagent: "agent"},
		{ID: "s2", Role: "assistant", Text: "inline", Side: "-"},
	})
	if len(main) != 3 || main[0].Role != "fold" || main[0].Call != "toolu_gone" {
		t.Fatalf("main: %+v", main)
	}
	if len(groups["toolu_gone"]) != 1 || len(groups["toolu_b"]) != 1 || groups["toolu_b"][0].Side != "" {
		t.Fatalf("groups: %+v", groups)
	}
	lines, folds := convLines([]proto.Entry{{Role: "fold", Call: "x"}}, 40, nil)
	if len(lines) != 0 || len(folds) != 0 {
		t.Fatal("an empty fold draws nothing")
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
	if !strings.Contains(v, "1 need you") || !strings.Contains(v, "1 to review") {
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
	m.listPref = 70
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "held: after the design review") {
		t.Fatalf("held row:\n%s", v)
	}
}

// A planned thread's row shows its prompt; enter starts it, and :later plans one.
func TestPlannedThreadRowAndEnter(t *testing.T) {
	st := mixedState()
	st.Threads = append(st.Threads, proto.ThreadView{Thread: model.Thread{ID: "th2", WorkspaceID: "main", Name: "tidy", Planned: true, Prompt: "tidy the store", Components: []string{"egdir"}, CreatedAt: time.Now()}, Workspace: "main"})
	m, f := testModel(st)
	m.listPref = 70
	for i, r := range m.rows {
		if r.thread != nil && r.thread.ID == "th2" {
			m.moveTo(i)
		}
	}
	if th := m.selectedThread(); th == nil || th.ID != "th2" {
		t.Fatalf("selected: %+v", m.rows[m.cursor])
	}
	v := ansi.Strip(m.View().Content)
	if !strings.Contains(v, "◌ tidy") || !strings.Contains(v, "tidy the store") || !strings.Contains(v, "enter starts it") {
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
