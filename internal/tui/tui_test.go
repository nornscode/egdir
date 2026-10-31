package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// call is one method the fake supervisor saw.
type call struct {
	method string
	params any
}

// fake stands in for every environment's supervisor: it records calls and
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

// testModel is a Model on one environment with the given state, 120 by 24.
func testModel(st proto.State) (*Model, *fake) {
	m := newModel(config.Default())
	m.width, m.height = 120, 24
	f := &fake{replies: map[string]func(params, out any) error{}}
	m.dial = f.dial
	m.envs = []*env{{Env: Env{Name: "box"}}}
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
		Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "main"}, {ID: "ws1", Name: "norns-dev", Kind: "managed", State: "ready"}},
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

func TestEmptyStateIsThePromptAlone(t *testing.T) {
	m, _ := testModel(proto.State{Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "main"}}})
	if len(m.rows) != 0 {
		t.Fatalf("an empty main workspace must add no row: %+v", m.rows)
	}
	lines := view(m)
	if len(lines) != m.height {
		t.Fatalf("%d lines for a %d-row screen", len(lines), m.height)
	}
	for i, l := range lines[:len(lines)-1] {
		if strings.TrimSpace(l) != "" {
			t.Fatalf("line %d is not blank: %q", i, l)
		}
	}
	if got := strings.TrimSpace(lines[len(lines)-1]); got != ">" {
		t.Fatalf("the last line should be the bare prompt, got %q", got)
	}
	if m.focus != focusPrompt {
		t.Fatal("with nothing listed the prompt has the keys")
	}
	// A box that is unreachable is news, so it gets a row.
	m.envs[0].Err = "unreachable: no route"
	m.envs[0].state.Workspaces = nil
	m.rebuild()
	if len(m.rows) != 2 || !m.rows[0].envHeader || m.rows[1].note == "" {
		t.Fatalf("an unreachable environment should show as such: %+v", m.rows)
	}
}

func TestOneThreadRendersItsGroup(t *testing.T) {
	m := mixedModel()
	want := []string{"env:box", "ws:box/main", "thread:box/th1", "agent:a1", "agent:a2", "agent:a3", "", "ws:box/ws1", "agent:a4"}
	var got []string
	for _, r := range m.rows {
		got = append(got, rowKey(r))
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("rows\n got %v\nwant %v", got, want)
	}
	if !m.rows[3].indent || !m.rows[4].indent || m.rows[5].indent {
		t.Fatal("a thread's windows are indented beneath it; a loose window is not")
	}
	m.selectID("a1")
	lines := view(m)
	if !strings.Contains(lines[0], "eg") || !strings.Contains(lines[0], "1 need you") {
		t.Fatalf("header: %q", lines[0])
	}
	if !strings.Contains(lines[4], "fix-login") || !strings.Contains(lines[4], "working") || !strings.Contains(lines[4], "3m") {
		t.Fatalf("thread row: %q", lines[4])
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
		Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "main"}},
		Agents:     []proto.AgentView{{Agent: model.Agent{ID: "a1", WorkspaceID: "main", Name: "egdir", Dir: m0projects() + "/egdir/sub", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityIdle}},
	})
	m.lastFocused = "a1"
	m.cursor = 0 // the environment heading: nothing targeted
	for i, r := range m.rows {
		if r.wsID == "main" {
			m.cursor = i
		}
	}
	press(m, "i")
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
	if line := view(m)[4]; !strings.Contains(line, "Allow Bash?") {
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
	if m.cursor != 0 || !m.rows[0].envHeader {
		t.Fatalf("g g should land on the first row, got %d", m.cursor)
	}
	// Folding a thread hides its windows; on one of its windows, tab folds the thread.
	press(m, "j")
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
	if line := view(m)[4]; !strings.Contains(line, "▸ fix-login") || !strings.Contains(line, "2 windows") {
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
	if len(m.rows) != 3 || !m.rows[0].envHeader || m.rows[2].agent == nil || m.rows[2].agent.Name != "norns" {
		t.Fatalf("filter rows: %+v", m.rows)
	}
	press(m, "esc")
	if m.filter != "" || len(m.rows) < 8 {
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
	if strings.Join(keys, " ") != "env:box ws:box/main thread:box/th1 agent:a1 agent:a2" {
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
	press(m, "g") // the environment header
	if !m.rows[m.cursor].envHeader {
		t.Fatal("expected the env header")
	}
	m.applyEvent(m.envs[0], proto.Event{Seq: 12, Type: "agent.changed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a9", WorkspaceID: "main", Name: "zzz", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting}})
	if !m.rows[m.cursor].envHeader {
		t.Fatalf("cursor jumped to row %d: %+v", m.cursor, m.rows[m.cursor])
	}
	// On a header nothing is targeted, so a line at the prompt starts a thread there.
	if m.target() != nil || !strings.HasSuffix(strings.TrimRight(view(m)[m.height-1], " "), ">") {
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
	m, _ := testModel(proto.State{Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "main"}}})
	if m.showHeader() || m.showFooter() {
		t.Fatal("no header or footer before the first row")
	}
	m.Update(stateMsg{0, mixedState()})
	if !m.showHeader() || !m.showFooter() || len(m.rows) == 0 {
		t.Fatal("the first row brings the header and footer")
	}
	press(m, "esc")
	if m.focus != focusList {
		t.Fatal("with rows, esc from the prompt reaches the list")
	}
	m.Update(stateMsg{0, proto.State{Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "main"}}}})
	if len(m.rows) != 0 || m.showHeader() || m.focus != focusPrompt {
		t.Fatalf("the last row leaving leaves the prompt: rows %d focus %v", len(m.rows), m.focus)
	}
	m.flash = ""
	if lines := view(m); strings.TrimSpace(strings.Join(lines[:len(lines)-1], "")) != "" {
		t.Fatal("empty again: only the prompt")
	}
}

// m0projects is the default projects root the test model's config carries.
func m0projects() string { return config.Default().Paths.Projects }

func TestOpensFolded(t *testing.T) {
	m := newModel(config.Default())
	m.width, m.height = 120, 24
	f := &fake{replies: map[string]func(params, out any) error{}}
	m.dial = f.dial
	m.foldNew = true
	m.envs = []*env{{Env: Env{Name: "box"}, collapsed: true}}
	m.Update(stateMsg{0, mixedState()})
	if len(m.rows) != 1 || !m.rows[0].envHeader {
		t.Fatalf("eg opens on environment names alone, got %d rows", len(m.rows))
	}
	press(m, "esc")
	press(m, "z") // unfold the environment: its workspaces, still folded
	for _, r := range m.rows {
		if r.agent != nil || r.thread != nil {
			t.Fatalf("workspaces stay folded under an unfolded environment: %+v", r)
		}
	}
	if !m.folded["box/main"] || !m.folded["box/ws1"] {
		t.Fatalf("workspaces folded on arrival: %v", m.folded)
	}
	press(m, "j")
	press(m, "z") // open main by hand; a later state leaves it open
	m.Update(stateMsg{0, mixedState()})
	if m.folded["box/main"] {
		t.Fatal("a workspace opened by hand is refolded by the next state")
	}
	// A thread just asked for unfolds its path so its row can be selected.
	m.envs[0].collapsed = true
	m.folded["box/main"] = true
	m.pendingThread = "fix-login"
	m.Update(stateMsg{0, mixedState()})
	if th := m.selectedThread(); th == nil || th.ID != "th1" {
		t.Fatalf("a new thread is revealed and selected, got %+v", m.rows[m.cursor])
	}
}
