package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
)

// By state on a desk the drawer opens under the stage and takes the
// prompt from eg's pane; _ opens it to the thread's shell, live in a pane
// of its own under the drawer's lines, s puts the keys there, and ` switches
// to the workspace's numbers, closing the shell and giving its viewer back.
func TestDrawer(t *testing.T) {
	m, f := deskModel()
	m.prefsPath = t.TempDir() + "/prefs.json"
	m.cfg.Paths.Socket = t.TempDir() + "/eg.sock"
	m.stage = "%50"
	var opened, commands, killed, selected, released []string
	heights := map[string][]int{}
	m.openDrawer = func(below, command string, h int) (string, error) {
		opened = append(opened, below)
		commands = append(commands, command)
		if below == "%50" {
			heights["%98"] = append(heights["%98"], h)
			return "%98", nil
		}
		heights["%99"] = append(heights["%99"], h)
		return "%99", nil
	}
	m.resizeHeight = func(pane string, h int) error {
		heights[pane] = append(heights[pane], h)
		return nil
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
	press(m, "L")
	run(m, m.ensureSides())
	if len(opened) != 1 || opened[0] != "%50" || heights["%98"][0] != drawerFolded || m.drawerPane != "%98" {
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
	if _, a := m.drawerShell(); a == nil {
		t.Fatal("the fixture's thread has no shell")
	}
	press(m, "_")
	if !m.drawerUp || len(opened) != 2 || opened[1] != "%98" || m.shellPane != "%99" || heights["%99"][0] != drawerOpen-3 {
		t.Fatalf("_ did not open the live shell under the drawer: up=%v opened=%v shell=%q %v", m.drawerUp, opened, m.shellPane, heights)
	}
	if !strings.Contains(commands[1], "'env' '-u' 'TMUX'") || !strings.Contains(commands[1], "'eg-v1'") {
		t.Fatalf("the live shell does not attach to its viewer: %s", commands[1])
	}
	open := ansi.Strip(m.drawerText(80))
	if lines := strings.Split(strings.TrimSuffix(open, "\n"), "\n"); len(lines) != 2 || !strings.Contains(lines[0], m.promptText()) || !strings.Contains(lines[1], "❯ shell") {
		t.Fatalf("with the shell live the drawer's lines are not the prompt and the tabs:\n%s", open)
	}
	press(m, "s")
	if len(selected) != 1 || selected[0] != "%99" {
		t.Fatalf("s did not put the keys in the live shell: %v", selected)
	}
	press(m, "`")
	if m.shellPane != "" || len(killed) == 0 || killed[len(killed)-1] != "%99" || len(released) != 1 || released[0] != "eg-v1" {
		t.Fatalf("the stats tab did not close the shell and give its viewer back: shell=%q killed=%v released=%v", m.shellPane, killed, released)
	}
	if hs := heights["%98"]; hs[len(hs)-1] != drawerOpen {
		t.Fatalf("the drawer's lines did not get their height back: %v", hs)
	}
	stats := ansi.Strip(m.drawerText(80))
	if !strings.Contains(stats, "threads:") || !strings.Contains(stats, "agents") {
		t.Fatalf("no numbers in the stats tab:\n%s", stats)
	}
}
