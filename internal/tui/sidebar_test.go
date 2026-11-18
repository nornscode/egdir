package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
)

// By state the list is threads only: a card for the working thread, no
// windows, and settled folded behind its count until it is opened.
func TestSidebarByState(t *testing.T) {
	m := mixedModel()
	press(m, "L")
	var keys []string
	for _, r := range m.rows {
		k := rowKey(r)
		if r.detail != "" {
			k = "detail:" + r.detail
		}
		keys = append(keys, k)
	}
	want := "group:working thread:box/th1 detail:main group:settled"
	if strings.Join(keys, " ") != want {
		t.Fatalf("rows\n got %s\nwant %s", strings.Join(keys, " "), want)
	}
	m.cursor = len(m.rows) - 1
	press(m, "enter")
	if n := len(m.rows); m.rows[n-1].wsID != "ws1" {
		t.Fatalf("settled did not open: %+v", m.rows[n-1])
	}
	press(m, "L")
	if m.rows[0].group != "" {
		t.Fatal("L goes back to the list by place")
	}
}

// The panel shows the selected thread's windows; l moves the cursor into
// it, j moves within it, the selection and the desk follow it there, and h
// comes back to the card.
func TestPanelCursor(t *testing.T) {
	m := mixedModel()
	press(m, "L")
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
	press(m, "L")
	m.width, m.height = stateWidth, 30
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	m.openPrompt(promptCloseThread)
	lines := strings.Split(m.View().Content, "\n")
	text := strings.Join(lines, " ")
	for _, want := range []string{"branch stays", "y to close"} {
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
