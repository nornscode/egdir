package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
)

// By state on a desk the drawer opens under the stage and takes the
// prompt from eg's pane; _ opens it to the thread's shell, its last lines
// read by agent.peek, and ` switches to the workspace's numbers.
func TestDrawer(t *testing.T) {
	m, f := deskModel()
	m.prefsPath = t.TempDir() + "/prefs.json"
	m.cfg.Paths.Socket = t.TempDir() + "/eg.sock"
	m.stage = "%50"
	var opened []string
	var heights []int
	m.openDrawer = func(stage, _ string, h int) (string, error) {
		opened = append(opened, stage)
		heights = append(heights, h)
		return "%98", nil
	}
	m.resizeHeight = func(pane string, h int) error {
		if pane == "%98" {
			heights = append(heights, h)
		}
		return nil
	}
	f.replies["agent.peek"] = func(_, out any) error {
		out.(*proto.PeekResult).Text = "$ go test ./...\nok  egdir 0.4s\n"
		return nil
	}
	m.drawerPolling = true // the poll's tick would run for ever here; peekShell is called below
	press(m, "L")
	run(m, m.ensureSides())
	if len(opened) != 1 || opened[0] != "%50" || heights[0] != drawerFolded || m.drawerPane != "%98" {
		t.Fatalf("drawer not opened under the stage: %v %v %q", opened, heights, m.drawerPane)
	}
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	m.focus = focusList
	if strings.Contains(m.View().Content, m.promptText()) {
		t.Fatal("eg's pane still has the prompt line")
	}
	folded := ansi.Strip(m.drawerText(80))
	if !strings.Contains(folded, m.promptText()) || strings.Count(folded, "\n") != 1 {
		t.Fatalf("folded drawer is not the prompt line:\n%s", folded)
	}
	press(m, "_")
	if !m.drawerUp || heights[len(heights)-1] != drawerOpen {
		t.Fatalf("_ did not open it: %v %v", m.drawerUp, heights)
	}
	run(m, m.peekShell())
	open := ansi.Strip(m.drawerText(80))
	for _, want := range []string{"❯ shell", "ok  egdir 0.4s", m.promptText()} {
		if !strings.Contains(open, want) {
			t.Fatalf("no %q in the open drawer:\n%s", want, open)
		}
	}
	press(m, "`")
	stats := ansi.Strip(m.drawerText(80))
	if !strings.Contains(stats, "threads:") || !strings.Contains(stats, "agents") {
		t.Fatalf("no numbers in the stats tab:\n%s", stats)
	}
}
