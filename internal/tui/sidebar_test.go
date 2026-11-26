package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// The list is threads as cards, and a window outside any thread as a row
// of its own only while it needs you or works; an idle thread is in Idle,
// and one you settled in Settled, folded behind its count until it is opened.
func TestSidebarByState(t *testing.T) {
	st := mixedState()
	st.Threads = append(st.Threads,
		proto.ThreadView{Thread: model.Thread{ID: "th2", WorkspaceID: "main", Name: "old", CreatedAt: time.Now().Add(-time.Hour), SettledAt: time.Now()}, Workspace: "main", Activity: model.ActivityDone},
		proto.ThreadView{Thread: model.Thread{ID: "th3", WorkspaceID: "main", Name: "quiet", CreatedAt: time.Now().Add(-time.Minute)}, Workspace: "main", Activity: model.ActivityIdle})
	st.Agents = append(st.Agents, proto.AgentView{Agent: model.Agent{ID: "a9", WorkspaceID: "main", Name: "quiet", Profile: "claude", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityIdle})
	m, _ := testModel(st)
	m.opened = nil
	m.rebuild()
	keys := func() string {
		var out []string
		for _, r := range m.rows {
			k := rowKey(r)
			switch {
			case r.card != nil:
				k = "card:" + r.part
			case r.spacer:
				k = "spacer"
			}
			out = append(out, k)
		}
		return strings.Join(out, " ")
	}
	want := "group:needs you agent:a4 spacer group:working agent:a3 spacer thread:box/th1 card:name card:meta spacer group:idle thread:box/th3 card:name card:meta spacer group:settled"
	if got := keys(); got != want {
		t.Fatalf("rows\n got %s\nwant %s", got, want)
	}
	m.cursor = len(m.rows) - 1
	press(m, "enter")
	if got := keys(); got != want+" thread:box/th2 card:name card:meta spacer" {
		t.Fatalf("settled did not open to its threads alone: %s", got)
	}
}

// The panel shows the selected thread's windows; l moves the cursor into
// it, j moves within it, the selection and the desk follow it there, and h
// comes back to the card.
func TestPanelCursor(t *testing.T) {
	m := mixedModel()
	m.panelPane = "%99" // as if eg panel were up beside the stage
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	m.stats = map[string]statEntry{"box/th1": {at: time.Now(), repos: []proto.RepoStat{{Name: "egdir", Added: 12, Removed: 3}}, ok: true}}
	m.rows[m.cursor].thread.Components = []string{"egdir"}
	text := m.panelText(panelWidth - 1)
	for _, want := range []string{"fix-login", "repositories", "+12", "agents", "shells"} {
		if !strings.Contains(text, want) {
			t.Fatalf("panel has no %q:\n%s", want, text)
		}
	}
	press(m, "l")
	if a := m.target(); a == nil || a.ID != "a1" {
		t.Fatalf("l lands on the thread's agent: %+v", a)
	}
	press(m, "j")
	if a := m.selected(); a == nil || a.ID != "a2" {
		t.Fatalf("j moves to its shell: %+v", a)
	}
	if m.restKey() != "panel:agent:a2" {
		t.Fatalf("the desk follows the panel's cursor: %q", m.restKey())
	}
	press(m, "h")
	if m.inPanel || m.selectedThread() == nil {
		t.Fatal("h goes back to the card")
	}
}

// A question too long for the narrow list wraps above the line the answer
// is typed on, hint and all, instead of running off its edge.
func TestNarrowQuestion(t *testing.T) {
	m := mixedModel()
	m.width, m.height = stateWidth, 30
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	m.openPrompt(promptArchiveThread)
	lines := strings.Split(m.View().Content, "\n")
	text := strings.Join(lines, " ")
	for _, want := range []string{"branch stays", "y to archive"} {
		if !strings.Contains(strings.Join(strings.Fields(ansi.Strip(text)), " "), want) {
			t.Fatalf("no %q in\n%s", want, strings.Join(lines, "\n"))
		}
	}
	for _, l := range lines {
		if ansi.StringWidth(l) > stateWidth {
			t.Fatalf("line wider than %d: %q", stateWidth, ansi.Strip(l))
		}
	}
	if len(lines) != m.height {
		t.Fatalf("%d lines for a height of %d", len(lines), m.height)
	}
}

// A card that needs you reads its state by mark and word, says what it
// waits on, shows how far it moved once read and who works in it, and has
// a rail; the selected card is filled.
func TestWaitingCard(t *testing.T) {
	st := mixedState()
	st.Threads[0].Activity = model.ActivityWaiting
	st.Threads[0].Attention = model.AttentionWaiting
	st.Threads[0].Waiting = "run make migrate?"
	m, _ := testModel(st)
	m.width, m.height = stateWidth, 30
	m.stats = map[string]statEntry{"box/th1": {at: time.Now(), repos: []proto.RepoStat{{Name: "egdir", Added: 12, Removed: 3}}, ok: true}}
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	text := ansi.Strip(m.View().Content)
	for _, want := range []string{"Needs you", "◆ waiting", "fix-login", "⑂ fix-login", "+12 −3", "✳❯", "run make migrate?", "▎"} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in\n%s", want, text)
		}
	}
	lift := strings.TrimSuffix(lipgloss.NewStyle().Background(cLift).Render("x"), "x\x1b[m")
	if !strings.Contains(m.View().Content, lift) {
		t.Fatal("the selected card is not filled")
	}
}

// | folds the panel to a strip of marks and counts, resizing its pane, and
// l opens it again with the cursor inside.
func TestPanelFolds(t *testing.T) {
	m := mixedModel()
	m.prefsPath = t.TempDir() + "/prefs.json"
	m.panelPane = "%99"
	var widths []int
	m.resizePane = func(pane string, w int) error {
		if pane == "%99" {
			widths = append(widths, w)
		}
		return nil
	}
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	run(m, m.togglePanel())
	if !m.panelOff || len(widths) == 0 || widths[len(widths)-1] != panelStrip {
		t.Fatalf("not folded: off %v widths %v", m.panelOff, widths)
	}
	m.stats = map[string]statEntry{"box/th1": {at: time.Now(), repos: []proto.RepoStat{{Name: "egdir", Added: 1534, Removed: 134}}, ok: true}}
	strip := ansi.Strip(m.stripText())
	// the diff in lines, short; the agent by its state; the shells counted
	for _, want := range []string{"‹", "±\n 1k", "✳\n ●", "❯\n 1"} {
		if !strings.Contains(strip, want) {
			t.Fatalf("strip has no %q:\n%s", want, strip)
		}
	}
	press(m, "l")
	if m.panelOff || !m.inPanel || widths[len(widths)-1] != panelWidth {
		t.Fatalf("l did not open it: off %v in %v widths %v", m.panelOff, m.inPanel, widths)
	}
}

// The header's ◉ pings when more need a person than before, and not on
// eg's first look.
func TestTrackerPings(t *testing.T) {
	m := mixedModel()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	if m.pingLeft != 0 || !m.attnKnown {
		t.Fatalf("first look pinged or was not taken: %d %v", m.pingLeft, m.attnKnown)
	}
	st := m.envs[0].state
	st.Threads[0].Attention = model.AttentionWaiting
	st.Threads[0].Activity = model.ActivityWaiting
	m.envs[0].state = st
	m.rebuild()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	if m.pingLeft != pingFrames || !strings.Contains(m.tracker(), ")") {
		t.Fatalf("no ping on a rise: %d %q", m.pingLeft, m.tracker())
	}
}

// The cursor's edge is a coloured first cell that keeps what was in it, so
// a selected row still shows whether its pane is on the desk.
func TestSelectionKeepsTheDeskBar(t *testing.T) {
	for _, lead := range []string{" ", "▌", "▏", "┆"} {
		row := selRow(lead + "! ● fix-login")
		if got := ansi.Strip(row); got != lead+"! ● fix-login" {
			t.Fatalf("lead %q: %q", lead, got)
		}
	}
}

// The panel shows the thread's pull requests as GitHub said: state, checks,
// and review; the repository gets its ↗, and the strip says how the checks
// stand. Pull request lines are not stops for the cursor.
func TestPanelPullRequests(t *testing.T) {
	m := mixedModel()
	m.panelPane = "%99"
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	m.rows[m.cursor].thread.Components = []string{"egdir"}
	n := m.panelCount()
	m.prs = map[string]prEntry{"box/th1": {at: time.Now(), prs: []proto.PRStatus{{Repo: "egdir", Number: 16, State: "open", Review: "approved", Passed: 4, Failed: 1}}}}
	text := ansi.Strip(m.panelText(panelWidth - 1))
	for _, want := range []string{"pull requests", "egdir #16", "open", "✓4 ✗1", "approved", "↗"} {
		if !strings.Contains(text, want) {
			t.Fatalf("panel has no %q:\n%s", want, text)
		}
	}
	for _, l := range strings.Split(text, "\n") {
		if ansi.StringWidth(l) > panelWidth-1 {
			t.Fatalf("line wider than the panel: %q", l)
		}
	}
	if m.panelCount() != n {
		t.Fatal("pull request lines took the cursor")
	}
	if strip := ansi.Strip(m.stripText()); !strings.Contains(strip, "↗\n ✗") {
		t.Fatalf("strip has no failing ↗:\n%s", strip)
	}
}

// A Stop has the thread's diff read again without blanking it, and the
// same Stop sent again (an idle pane's output moving its activity) leaves
// the reading alone.
func TestStopKeepsDiffWhileReread(t *testing.T) {
	m := mixedModel()
	e := m.envs[0]
	m.stats = map[string]statEntry{"box/th1": {at: time.Now(), repos: []proto.RepoStat{{Name: "egdir", Added: 12, Removed: 3}}, ok: true}}
	var ag proto.AgentView
	for _, a := range e.state.Agents {
		if a.ThreadID == "th1" {
			ag = a
		}
	}
	if ag.ID == "" {
		t.Fatal("no agent in th1")
	}
	ag.Observation.Event, ag.Observation.At = "Stop", time.Now()
	m.applyEvent(e, proto.Event{Type: "agent.changed", Agent: &ag})
	st := m.stats["box/th1"]
	if !st.ok || !st.stale || len(st.repos) != 1 {
		t.Fatalf("a new Stop: %+v", st)
	}
	m.stats["box/th1"] = statEntry{at: time.Now(), repos: st.repos, ok: true}
	ag.LastActivityAt = time.Now()
	m.applyEvent(e, proto.Event{Type: "agent.changed", Agent: &ag})
	if st := m.stats["box/th1"]; st.stale {
		t.Fatal("the same Stop again made the reading stale")
	}
	if d := m.cardDiff(e, &e.state.Threads[0]); !strings.Contains(d, "+12") {
		t.Fatalf("card diff %q", d)
	}
}
