package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

var errAttach = errors.New("no attach today")

// deskModel is one local host inside tmux, every agent with a pane, the
// rest timer at a millisecond so a test's run does not wait on it.
func deskModel() (*Model, *fake) {
	m, f := testModel(mixedState())
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	for i := range m.envs[0].state.Agents {
		m.envs[0].state.Agents[i].PaneID = "%" + m.envs[0].state.Agents[i].ID
	}
	m.settleDelay = time.Millisecond
	m.rebuild()
	return m, f
}

func onDeskAs(m *Model, id, desk string) {
	for i := range m.envs[0].state.Agents {
		if m.envs[0].state.Agents[i].ID == id {
			m.envs[0].state.Agents[i].Desk = desk
		}
	}
	m.rebuild()
}

// rowBefore puts the cursor on the row before name, for one j to reach it.
func rowBefore(t *testing.T, m *Model, name string) {
	t.Helper()
	selectAgent(t, m, name)
	for i := m.cursor - 1; i >= 0; i-- {
		if m.rows[i].selectable() {
			m.cursor = i
			m.afterMove()
			return
		}
	}
	t.Fatalf("no row above %s", name)
}

func moveDown(m *Model) tea.Cmd {
	_, cmd := m.Update(keyMsg("j"))
	return cmd
}

// A cursor that rests brings the pane with the keys staying here; it says
// nothing, marks nothing focused, and acknowledges nothing.
func TestTheDeskFollowsWhenTheCursorRests(t *testing.T) {
	m, f := deskModel()
	rowBefore(t, m, "egdir")
	cmd := moveDown(m)
	if len(f.calls) != 0 {
		t.Fatalf("pulled before the rest: %v", f.methods())
	}
	if cmd == nil {
		t.Fatal("no settle tick")
	}
	run(m, cmd)
	c, ok := f.last("desk.pull")
	if !ok {
		t.Fatalf("no pull after the rest: %v", f.methods())
	}
	p := c.params.(proto.DeskParams)
	if p.Agent != "a3" || p.Select || !p.Follow {
		t.Fatalf("pull: %+v", p)
	}
	if m.flash != "" || m.lastFocused != "" {
		t.Fatalf("a follow showed itself: flash %q, last %q", m.flash, m.lastFocused)
	}
}

// Holding j: only the last tick counts, and it pulls the last row.
func TestNoPullWhileTheCursorKeepsMoving(t *testing.T) {
	m, f := deskModel()
	rowBefore(t, m, "egdir")
	rowBefore(t, m, "egdir")
	for i := m.cursor - 1; i >= 0; i-- { // two rows above it
		if m.rows[i].selectable() {
			m.cursor = i
			break
		}
	}
	first := moveDown(m)
	second := moveDown(m)
	if len(f.calls) != 0 {
		t.Fatalf("pulled while moving: %v", f.methods())
	}
	run(m, first)
	if len(f.calls) != 0 {
		t.Fatalf("a stale tick pulled: %v", f.methods())
	}
	run(m, second)
	c, ok := f.last("desk.pull")
	if !ok || c.params.(proto.DeskParams).Agent != m.selected().ID {
		t.Fatalf("the last row was not pulled: %v", f.methods())
	}
}

// A thread's card follows to its agent; a group's heading has none to
// show, so a rest there sends the following pane back and leaves the pin.
func TestFollowOnACardAndAHeading(t *testing.T) {
	m, f := deskModel()
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	m.afterMove()
	run(m, m.follow())
	if c, ok := f.last("desk.pull"); !ok || c.params.(proto.DeskParams).Agent != "a1" {
		t.Fatalf("thread row: %v", f.methods())
	}
	f.calls = nil
	onDeskAs(m, "a1", "@1")
	onDeskAs(m, "a2", "@1")
	m.pinned = map[string]bool{"a2": true}
	for i, r := range m.rows {
		if r.group != "" {
			m.cursor = i
		}
	}
	m.afterMove()
	run(m, m.follow())
	if got := strings.Join(f.methods(), " "); got != "desk.release" {
		t.Fatalf("a rest on a group's heading: %s", got)
	}
	c, _ := f.last("desk.release")
	if p := c.params.(proto.DeskParams); p.Agent != "a1" || !p.Follow {
		t.Fatalf("release: %+v", p)
	}
}

// Moving onto a group's heading starts the rest timer too, and holding k
// past it does nothing until the cursor stops.
func TestAMoveOntoAHeadingSettles(t *testing.T) {
	m, f := deskModel()
	onDeskAs(m, "a1", "@1")
	g := -1
	for i, r := range m.rows {
		if r.group == groupWorking {
			g = i
		}
	}
	if g < 0 || g+1 >= len(m.rows) {
		t.Fatalf("no heading with a row below it: %v", rowKeys(m))
	}
	m.cursor = g + 1
	m.afterMove()
	_, cmd := m.Update(keyMsg("k"))
	if m.cursor != g {
		t.Fatalf("k did not land on the heading (%d, want %d)", m.cursor, g)
	}
	if cmd == nil {
		t.Fatal("no settle tick on a heading")
	}
	run(m, cmd)
	if c, ok := f.last("desk.release"); !ok || c.params.(proto.DeskParams).Agent != "a1" {
		t.Fatalf("the stage did not empty: %v", f.methods())
	}
}

// Nothing moves without someone moving it: the first load selects a row
// and pulls nothing, and neither does a rebuild under a resting cursor.
// The first load asks for the stage, once, and nothing more.
func TestNoFollowWithoutAMove(t *testing.T) {
	m, f := deskModel()
	for range 2 {
		mm, cmd := m.Update(stateMsg{0, m.envs[0].state})
		run(mm.(*Model), cmd)
	}
	if got := f.methods(); len(got) != 1 || got[0] != "desk.stage" {
		t.Fatalf("a state update moved the desk: %v", got)
	}
	c, _ := f.last("desk.stage")
	if p := c.params.(proto.DeskStageParams); p.Client.Pane != "%1" || p.Width != m.deskWidth() {
		t.Fatalf("stage asked as %+v", p)
	}
}

// The new pane takes the following one's place in one step; a pinned one
// and another desk's stay, and nothing else is sent back.
func TestFollowReplacesOnlyTheUnpinned(t *testing.T) {
	m, f := deskModel()
	onDeskAs(m, "a1", "@1") // following
	onDeskAs(m, "a2", "@1")
	m.pinned = map[string]bool{"a2": true}
	onDeskAs(m, "a4", "@9") // someone else's desk
	rowBefore(t, m, "egdir")
	run(m, moveDown(m))
	if got := strings.Join(f.methods(), " "); got != "desk.pull" {
		t.Fatalf("calls: %s", got)
	}
	c, _ := f.last("desk.pull")
	if p := c.params.(proto.DeskParams); p.Agent != "a3" || p.Replace == nil || p.Replace.Agent != "a1" || p.Replace.Remote != nil {
		t.Fatalf("pull: %+v", p)
	}
}

// With the pane already there, Enter only moves the keys: nothing leaves.
func TestEnterOnlyMovesTheKeys(t *testing.T) {
	m, f := deskModel()
	onDeskAs(m, "a1", "@1")
	m.pinned = map[string]bool{"a1": true}
	onDeskAs(m, "a2", "@1") // following, and not Enter's to move
	onDeskAs(m, "a3", "@1")
	selectAgent(t, m, "egdir")
	press(m, "enter")
	if got := strings.Join(f.methods(), " "); got != "desk.pull" {
		t.Fatalf("calls: %s", got)
	}
	c, _ := f.last("desk.pull")
	if p := c.params.(proto.DeskParams); !p.Select || p.Follow {
		t.Fatalf("enter: %+v", p)
	}
}

// Enter before the rest ended pulls now, in place of the following pane,
// and the tick that was running comes to nothing.
func TestEnterBeforeTheRestPullsAndCancelsTheTick(t *testing.T) {
	m, f := deskModel()
	onDeskAs(m, "a1", "@1")
	rowBefore(t, m, "egdir")
	tick := moveDown(m)
	press(m, "enter")
	if got := strings.Join(f.methods(), " "); got != "desk.pull" {
		t.Fatalf("calls: %s", got)
	}
	if c, _ := f.last("desk.pull"); c.params.(proto.DeskParams).Replace == nil {
		t.Fatalf("Enter did not take the following pane's place: %+v", c.params)
	}
	f.calls = nil
	run(m, tick)
	if len(f.calls) != 0 {
		t.Fatalf("the tick ran after Enter: %v", f.methods())
	}
}

// p pins: a pinned pane stays through selection changes and Enter, and
// only P or desk.clear lets it go. The bar tells them apart.
func TestPinSurvivesSelectionAndEnter(t *testing.T) {
	m, f := deskModel()
	selectAgent(t, m, "fix-login")
	press(m, "p")
	if c, ok := f.last("desk.pull"); !ok || c.params.(proto.DeskParams).Follow {
		t.Fatalf("p: %v", f.methods())
	}
	onDeskAs(m, "a1", "@1")
	onDeskAs(m, "a2", "@1")
	f.calls = nil
	bar := func(name string) string {
		selectAgent(t, m, name)
		return strings.TrimLeft(ansi.Strip(m.renderAgent(m.env(), m.selected(), 40, false, false)), " ")[:3]
	}
	if got := bar("fix-login"); got != "▌" {
		t.Fatalf("pinned bar: %q", got)
	}
	if got := bar("fix-login-sh"); got != "▏" {
		t.Fatalf("following bar: %q", got)
	}
	selectAgent(t, m, "egdir")
	press(m, "enter")
	for _, c := range f.calls {
		if c.method == "desk.release" && c.params.(proto.DeskParams).Agent == "a1" {
			t.Fatalf("Enter released the pin: %v", f.methods())
		}
	}
	selectAgent(t, m, "fix-login")
	f.calls = nil
	press(m, "P")
	if c, ok := f.last("desk.release"); !ok || c.params.(proto.DeskParams).Agent != "a1" {
		t.Fatalf("P: %v", f.methods())
	}
	if _, pinned := m.pinned["a1"]; pinned {
		t.Fatal("P kept the pin")
	}
}

// desk.clear lets the pins go too.
func TestDeskClearForgetsPins(t *testing.T) {
	m, _ := deskModel()
	onDeskAs(m, "a1", "@1")
	m.pinned = map[string]bool{"a1": true}
	m.clearDeskCmds("")
	if len(m.pinned) != 0 {
		t.Fatalf("pins after clear: %v", m.pinned)
	}
}

// A pin goes when its pane left the desk by another road.
func TestPinIsForgottenWithItsPane(t *testing.T) {
	m, _ := deskModel()
	m.pinned = map[string]bool{"a1": false}
	m.rebuild()
	if _, ok := m.pinned["a1"]; !ok {
		t.Fatal("a pin on its way was dropped before its pane arrived")
	}
	onDeskAs(m, "a1", "@1")
	if !m.pinned["a1"] {
		t.Fatal("the pin did not see its pane")
	}
	onDeskAs(m, "a1", "")
	if _, ok := m.pinned["a1"]; ok {
		t.Fatal("the pin outlived its pane")
	}
}

// followBox rests on the box's egdir and returns the pull, not yet run.
func followBox(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	m.settleDelay = time.Millisecond
	selectAgent(t, m, "egdir")
	cmd := m.follow()
	if cmd == nil {
		t.Fatal("no pull for a box agent")
	}
	if _, coming := m.coming["a3"]; !coming {
		t.Fatal("the row does not say it is coming")
	}
	if !strings.Contains(ansi.Strip(m.renderAgent(m.env(), m.selected(), 40, false, false)), "┆") {
		t.Fatal("no coming mark on the row")
	}
	return cmd
}

// A cursor that moved on before the box answered: no pane, the viewer goes.
func TestABoxPullIsCancelledWhenTheCursorMoves(t *testing.T) {
	m, f := boxDeskModel()
	pull := followBox(t, m)
	moveDown(m)
	if _, coming := m.coming["a3"]; coming {
		t.Fatal("still marked coming after the cursor moved on")
	}
	run(m, pull)
	if _, ok := f.last("desk.pull"); ok {
		t.Fatalf("a cancelled pull opened a pane: %v", f.methods())
	}
	if c, ok := f.last("focus.release"); !ok || c.params.(proto.ReleaseParams).Session != "eg-v1" {
		t.Fatalf("the viewer was not released: %v", f.methods())
	}
	c, _ := f.last("agent.focus")
	if p := c.params.(proto.FocusParams); !p.Follow || !p.Bare {
		t.Fatalf("a following pull asks for a bare viewer and no acknowledgement: %+v", p)
	}
}

// A pane that arrives after the cursor moved on closes as it opens.
func TestALateBoxPaneIsReleased(t *testing.T) {
	m, f := boxDeskModel()
	pull := followBox(t, m)
	arrived := pull() // the box answered, the pane is open
	if _, ok := f.last("desk.pull"); !ok {
		t.Fatalf("no pane: %v", f.methods())
	}
	moveDown(m)
	f.replies["desk.release"] = func(_, out any) error {
		*out.(*proto.DeskResult) = proto.DeskResult{Session: "eg-v1"}
		return nil
	}
	_, cmd := m.Update(arrived)
	run(m, cmd)
	c, ok := f.last("desk.release")
	if !ok || c.params.(proto.DeskParams).Remote == nil || c.params.(proto.DeskParams).Remote.Agent != "a3" {
		t.Fatalf("the late pane stayed: %v", f.methods())
	}
	if c, ok := f.last("focus.release"); !ok || c.params.(proto.ReleaseParams).Session != "eg-v1" {
		t.Fatalf("the viewer stayed: %v", f.methods())
	}
	if len(m.remoteDesk) != 0 {
		t.Fatalf("still recorded: %v", m.remoteDesk)
	}
}

// A box pane that arrives with the cursor still on it replaces the local
// pane that was following, and only then.
func TestABoxPaneReplacesTheFollowingPaneWhenItIsUp(t *testing.T) {
	m, f := boxDeskModel()
	m.envs[0].state.Agents = []proto.AgentView{m.envs[1].state.Agents[0]}
	m.envs[0].state.Agents[0].ID, m.envs[0].state.Agents[0].Desk = "here", "@1"
	m.rebuild()
	pull := followBox(t, m)
	arrived := pull()
	if _, ok := f.last("desk.release"); ok {
		t.Fatalf("the desk emptied before the pane was up: %v", f.methods())
	}
	c, ok := f.last("desk.pull")
	if p := c.params.(proto.DeskParams); !ok || p.Replace == nil || p.Replace.Agent != "here" {
		t.Fatalf("the box pane did not take the following pane's place: %v", f.methods())
	}
	_, cmd := m.Update(arrived)
	run(m, cmd)
	if _, ok := f.last("desk.release"); ok {
		t.Fatalf("the replaced pane was released again: %v", f.methods())
	}
	if _, coming := m.coming["a3"]; coming {
		t.Fatal("still coming after it arrived")
	}
}

// A follow past a box's pane takes its place, and its viewer on the box
// goes: the supervisor made the pane the stage, so no release is left.
func TestAFollowPastABoxPaneDropsItsViewer(t *testing.T) {
	m, f := boxDeskModel()
	m.remoteDesk = map[string]proto.DeskRemote{remoteKey("box", "a9"): {Host: "box", Agent: "a9", Session: "eg-v9"}}
	run(m, followBox(t, m))
	c, ok := f.last("desk.pull")
	if p := c.params.(proto.DeskParams); !ok || p.Replace == nil || p.Replace.Remote == nil || p.Replace.Remote.Agent != "a9" || !p.Follow {
		t.Fatalf("pull: %v", f.methods())
	}
	if c, ok := f.last("focus.release"); !ok || c.params.(proto.ReleaseParams).Session != "eg-v9" {
		t.Fatalf("the box's viewer stayed: %v", f.methods())
	}
	if _, ok := f.last("desk.release"); ok {
		t.Fatalf("the replaced pane was released again: %v", f.methods())
	}
	if _, ok := m.remoteDesk[remoteKey("box", "a9")]; ok {
		t.Fatalf("still recorded: %v", m.remoteDesk)
	}
}

// A box pull that fails says so while the cursor is on it, and clears.
func TestABoxPullThatFailsEndsTheComingMark(t *testing.T) {
	m, f := boxDeskModel()
	f.replies["agent.focus"] = func(_, _ any) error { return errAttach }
	pull := followBox(t, m)
	_, cmd := m.Update(pull())
	run(m, cmd)
	if _, coming := m.coming["a3"]; coming {
		t.Fatal("still coming after it failed")
	}
	if !strings.Contains(m.lastError(), "no attach") {
		t.Fatalf("no error shown: %q", m.lastError())
	}
}

// A shell the desk follows stays where it was in its open fold: the row
// must not jump out from under the cursor.
func TestAFollowedShellStaysInItsOpenFold(t *testing.T) {
	m, _ := deskModel()
	st := &m.envs[0].state
	st.Agents = append(st.Agents, st.Agents[1])
	st.Agents[len(st.Agents)-1].ID, st.Agents[len(st.Agents)-1].Name, st.Agents[len(st.Agents)-1].Index = "a5", "fix-login-sh2", 4
	key := "box/shells:th1"
	m.opened = map[string]bool{key: true}
	m.rebuild()
	order := func() string {
		var names []string
		for _, r := range m.rows {
			if r.agent != nil {
				names = append(names, r.agent.Name)
			}
		}
		return strings.Join(names, " ")
	}
	before := order()
	onDeskAs(m, "a2", "@1")
	if got := order(); got != before {
		t.Fatalf("rows after following: %q, was %q", got, before)
	}
}

// In a thread's panel: its agents, then its shells, each in the order they
// were made, never folded, and a pull or a release, which gives a pane a
// new tmux window, moves no line even when the records' ages tie to the
// second.
func TestThreadRowsAreAgentsThenShellsAndHoldStill(t *testing.T) {
	at := time.Now().Truncate(time.Second)
	st := proto.State{
		Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "host", Location: "/p", Running: true}},
		Threads:    []proto.ThreadView{{Thread: model.Thread{ID: "th1", WorkspaceID: "main", Name: "t", Dir: "/t"}, Workspace: "main"}},
	}
	add := func(id, name, profile string, life model.Lifecycle, win int) {
		st.Agents = append(st.Agents, proto.AgentView{Agent: model.Agent{ID: id, WorkspaceID: "main", ThreadID: "th1", Name: "t/" + name, Profile: profile,
			Lifecycle: life, CreatedAt: at, WindowID: fmt.Sprintf("@%d", win), PaneID: "%" + id}, Workspace: "main"})
	}
	add("s1", "shell", "", model.LifecycleShell, 3)
	add("c1", "claude", "claude", model.LifecycleLive, 4)
	add("s2", "shell-2", "shell", model.LifecycleShell, 5)
	add("c2", "codex", "codex", model.LifecycleLive, 6)
	add("s3", "shell-3", "shell", model.LifecycleShell, 7)
	m, _ := testModel(st)
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	selectRow(t, m, "thread:box/th1")
	order := func() string {
		var names []string
		for _, p := range m.panelEntries() {
			if p.agent != nil {
				names = append(names, p.agent.Name)
			}
			if p.item != nil {
				t.Fatalf("a fold in a thread's panel: %+v", p.item)
			}
		}
		return strings.Join(names, " ")
	}
	want := "t/claude t/codex t/shell t/shell-2 t/shell-3"
	if got := order(); got != want {
		t.Fatalf("rows %q, want %q", got, want)
	}
	// Each in turn goes to the desk and comes home in a window newer than
	// all the others, as a real pull and release do.
	win := 10
	for _, id := range []string{"s3", "c1", "s1", "c2", "s2", "c1"} {
		for i := range m.envs[0].state.Agents {
			a := &m.envs[0].state.Agents[i]
			if a.ID == id {
				a.Desk, a.WindowID = "@1", "@1"
			}
		}
		m.rebuild()
		if got := order(); got != want {
			t.Fatalf("with %s on the desk: %q", id, got)
		}
		for i := range m.envs[0].state.Agents {
			a := &m.envs[0].state.Agents[i]
			if a.ID == id {
				win++
				a.Desk, a.WindowID = "", fmt.Sprintf("@%d", win)
			}
		}
		m.rebuild()
		if got := order(); got != want {
			t.Fatalf("with %s back home: %q", id, got)
		}
	}
}

// eg starting on a thread brings its agent onto the stage once the stage is
// there, as a rest would; it happens once, not on every stage answer.
func TestBootBringsTheFirstSelectionOntoTheStage(t *testing.T) {
	m, f := deskModel()
	m.moveTo(indexOfThread(m, "th1"))
	run(m, func() tea.Msg { return stagedMsg{pane: "%50"} })
	c, ok := f.last("desk.pull")
	if !ok || c.params.(proto.DeskParams).Agent != "a1" || !c.params.(proto.DeskParams).Follow {
		t.Fatalf("the thread eg starts on was not brought onto the stage: %v", f.methods())
	}
	n := len(f.calls)
	run(m, func() tea.Msg { return stagedMsg{pane: "%50"} })
	for _, c := range f.calls[n:] {
		if c.method == "desk.pull" {
			t.Fatal("a second stage answer pulled again")
		}
	}
}

// Closing the thread under the cursor lands it on another row with no key
// pressed; the desk follows there instead of keeping the empty stage. A
// state that only adds a row leaves the desk alone.
func TestTheDeskFollowsWhenTheSelectedThreadCloses(t *testing.T) {
	m, f := deskModel()
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	m.afterMove()
	onDeskAs(m, "a1", "@1")
	st := m.envs[0].state
	st.Workspaces = append([]model.Workspace{}, st.Workspaces...)
	st.Workspaces[1].Kind = "host" // its agent can come onto the desk
	st.Agents = append([]proto.AgentView{}, st.Agents...)
	st.Agents = append(st.Agents, proto.AgentView{Agent: model.Agent{ID: "a6", WorkspaceID: "main", Name: "extra", Profile: "claude", Lifecycle: model.LifecycleLive, PaneID: "%a6"}, Workspace: "main"})
	_, cmd := m.Update(stateMsg{0, st})
	run(m, cmd)
	if _, ok := f.last("desk.pull"); ok {
		t.Fatalf("a new row moved the desk: %v", f.methods())
	}

	st.Threads = nil
	for i := range st.Agents {
		if st.Agents[i].ThreadID == "th1" {
			st.Agents[i].Lifecycle = model.LifecycleGone
		}
	}
	_, cmd = m.Update(stateMsg{0, st})
	run(m, cmd)
	c, ok := f.last("desk.pull")
	if !ok {
		t.Fatalf("no pull after the thread closed: %v", f.methods())
	}
	if a := m.target(); a == nil || c.params.(proto.DeskParams).Agent != a.ID || !c.params.(proto.DeskParams).Follow {
		t.Fatalf("pull %+v, cursor on %v", c.params, a)
	}
}

// withThreadAgents is st with th1's agents in lc, copied so the model's own
// state is not changed under it.
func withThreadAgents(st proto.State, lc model.Lifecycle) proto.State {
	st.Agents = append([]proto.AgentView{}, st.Agents...)
	for i := range st.Agents {
		if st.Agents[i].ThreadID == "th1" {
			st.Agents[i].Lifecycle = lc
		}
	}
	return st
}

// Enter on a thread whose agents are gone resumes it; when the agent comes
// back up, it comes onto the desk with the keys, with no second Enter.
func TestEnterOnASleepingThreadBringsItsAgentWhenItIsUp(t *testing.T) {
	m, f := deskModel()
	m.envs[0].state = withThreadAgents(m.envs[0].state, model.LifecycleGone)
	m.rebuild()
	for i, r := range m.rows {
		if r.thread != nil && r.thread.Name == "fix-login" {
			m.cursor = i
		}
	}
	m.afterMove()
	run(m, m.enter())
	if got := strings.Join(f.methods(), " "); got != "thread.resume" {
		t.Fatalf("enter: %v", got)
	}
	_, cmd := m.Update(stateMsg{0, m.envs[0].state}) // the row is already there; its agent is not
	run(m, cmd)
	if _, ok := f.last("desk.pull"); ok {
		t.Fatalf("pulled before the agent was up: %v", f.methods())
	}
	_, cmd = m.Update(stateMsg{0, withThreadAgents(m.envs[0].state, model.LifecycleLive)})
	run(m, cmd)
	c, ok := f.last("desk.pull")
	if !ok {
		t.Fatalf("no pull once the agent was up: %v", f.methods())
	}
	if p := c.params.(proto.DeskParams); p.Agent != "a1" || !p.Select {
		t.Fatalf("pull: %+v", p)
	}
	if m.arriving != nil {
		t.Fatal("still waiting after the pull")
	}
}

// A new thread's row comes before its agent: the cursor lands on it, and
// the desk follows when the agent is up, not before and not never.
func TestANewThreadsAgentFollowsOntoTheDesk(t *testing.T) {
	m, f := deskModel()
	m.pendingThread, m.arriving = "fix-login", &arrival{thread: "fix-login"}
	_, cmd := m.Update(stateMsg{0, withThreadAgents(m.envs[0].state, model.LifecycleGone)})
	run(m, cmd)
	if th := m.selectedThread(); th == nil || th.Name != "fix-login" {
		t.Fatalf("cursor not on the new thread: %v", th)
	}
	if _, ok := f.last("desk.pull"); ok {
		t.Fatalf("pulled before the agent was up: %v", f.methods())
	}
	_, cmd = m.Update(stateMsg{0, withThreadAgents(m.envs[0].state, model.LifecycleLive)})
	run(m, cmd)
	c, ok := f.last("desk.pull")
	if !ok {
		t.Fatalf("no pull once the agent was up: %v", f.methods())
	}
	if p := c.params.(proto.DeskParams); p.Agent != "a1" || p.Select || !p.Follow {
		t.Fatalf("pull: %+v", p)
	}
}

// Moving off a thread that is still coming up drops the wait: its agent
// arriving later does not pull the desk away from where the cursor went.
func TestMovingAwayDropsTheArrival(t *testing.T) {
	m, f := deskModel()
	m.pendingThread, m.arriving = "fix-login", &arrival{thread: "fix-login"}
	_, cmd := m.Update(stateMsg{0, withThreadAgents(m.envs[0].state, model.LifecycleGone)})
	run(m, cmd)
	rowBefore(t, m, "egdir")
	moveDown(m) // onto egdir, by a key
	if m.arriving != nil {
		t.Fatal("a move kept the arrival")
	}
	f.calls = nil
	_, cmd = m.Update(stateMsg{0, withThreadAgents(m.envs[0].state, model.LifecycleLive)})
	run(m, cmd)
	if c, ok := f.last("desk.pull"); ok && c.params.(proto.DeskParams).Agent == "a1" {
		t.Fatalf("the thread's agent took the desk after the cursor left: %+v", c.params)
	}
}

// A thread still being made says so on its card, among the working.
func TestAnOpeningThreadSaysSo(t *testing.T) {
	th := &proto.ThreadView{Opening: true, Activity: model.ActivityIdle}
	if s, _ := cardState(th); s != markOpening+" opening" {
		t.Fatalf("card state %q", s)
	}
	if g := threadGroup(th); g != groupWorking {
		t.Fatalf("group %q", g)
	}
}

// A working thread's card says the subagents its agents run.
func TestCardStateSaysTheSubagentCount(t *testing.T) {
	th := &proto.ThreadView{Activity: model.ActivityWorking, Children: model.Children{Running: 2, Failed: 1}}
	if s, _ := cardState(th); s != glyphs[model.ActivityWorking]+" working · 2 sub, 1 failed" {
		t.Fatalf("card: %q", s)
	}
	th.Activity = model.ActivityIdle
	if s, _ := cardState(th); s != glyphs[model.ActivityIdle]+" idle" {
		t.Fatalf("idle card: %q", s)
	}
}
