package tui

import (
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

// The drawer is the selected thread's shell and nothing else: folded there
// is no pane; _ opens the shell, live, under the stage's column at
// drawerOpen rows, s puts the keys there, and _ folds it again, closing the
// shell and giving its viewer back. Opened on a thread with no shell it
// says so and stays open.
func TestDrawer(t *testing.T) {
	m, f := deskModel()
	m.prefsPath = t.TempDir() + "/prefs.json"
	m.stage = "%50"
	var opened, commands, killed, selected, released []string
	var heights []int
	m.openShell = func(egPane, command string, h int) (string, error) {
		opened = append(opened, egPane)
		commands = append(commands, command)
		heights = append(heights, h)
		return "%99", nil
	}
	m.killPane = func(pane string) error { killed = append(killed, pane); return nil }
	m.selectPane = func(pane string) error { selected = append(selected, pane); return nil }
	m.respawnPane = func(string, string) error { return nil }
	f.replies["agent.focus"] = func(_, out any) error {
		*out.(*proto.FocusResult) = proto.FocusResult{Argv: []string{"tmux", "-u", "attach-session", "-t", "eg-v1"}, Session: "eg-v1"}
		return nil
	}
	f.replies["focus.release"] = func(in, _ any) error {
		released = append(released, in.(proto.ReleaseParams).Session)
		return nil
	}
	selectRow(t, m, "thread:box/th1")
	run(m, m.ensureSides())
	if len(opened) != 0 || m.shellPane != "" {
		t.Fatalf("a folded drawer opened something: %v", opened)
	}
	if _, a := m.drawerShell(); a == nil {
		t.Fatal("the fixture's thread has no shell")
	}
	press(m, "_")
	if !m.drawerUp || len(opened) != 1 || opened[0] != "%1" || m.shellPane != "%99" || heights[0] != drawerOpen {
		t.Fatalf("_ did not open the live shell under the stage: up=%v opened=%v shell=%q %v", m.drawerUp, opened, m.shellPane, heights)
	}
	if !strings.Contains(commands[0], "'env' '-u' 'TMUX'") || !strings.Contains(commands[0], "'eg-v1'") {
		t.Fatalf("the live shell does not attach to its viewer: %s", commands[0])
	}
	press(m, "s")
	if len(selected) != 1 || selected[0] != "%99" {
		t.Fatalf("s did not put the keys in the live shell: %v", selected)
	}
	press(m, "_")
	if m.shellPane != "" || len(killed) == 0 || killed[len(killed)-1] != "%99" || len(released) != 1 || released[0] != "eg-v1" {
		t.Fatalf("folding did not close the shell and give its viewer back: shell=%q killed=%v released=%v", m.shellPane, killed, released)
	}
	// A loose agent's row has no thread, so no shell: the drawer says so,
	// stays open, and opens nothing.
	selectAgent(t, m, "egdir")
	press(m, "_")
	if !m.drawerUp || len(opened) != 1 || !strings.Contains(m.flash, "no shell in this thread") {
		t.Fatalf("no shell: up=%v opened=%v flash=%q", m.drawerUp, opened, m.flash)
	}
}
