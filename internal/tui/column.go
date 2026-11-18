package tui

// The overview folded to a column (docs/desk.md, slice F): on the desk,
// eg's pane narrows to the width its names need and comes back, one key,
// and the choice outlives the TUI. tmux does the resizing; eg only says
// how wide its own pane is.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/tmux"
)

// prefs is what the TUI remembers between runs.
type prefs struct {
	Column bool `json:"column,omitempty"`
	Wide   int  `json:"wide,omitempty"` // eg's width before it folded
	// PanelOff folds the panel at the right of the desk to a strip (panel.go).
	PanelOff bool `json:"panel_off,omitempty"`
	// DrawerOpen opens the drawer under the stage past its prompt line (drawer.go).
	DrawerOpen bool `json:"drawer_open,omitempty"`
}

func readPrefs(path string) prefs {
	var p prefs
	if path == "" {
		return p
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &p)
	}
	return p
}

func writePrefs(path string, p prefs) {
	if path == "" {
		return
	}
	data, _ := json.Marshal(p)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, append(data, '\n'), 0o644)
}

// resizeTmux sets a pane's width on eg's tmux server.
func resizeTmux(socket string) func(pane string, width int) error {
	return func(pane string, width int) error {
		args := []string{}
		if socket != "" {
			args = append(args, "-L", socket)
		}
		return exec.Command("tmux", append(args, "resize-pane", "-t", pane, "-x", fmt.Sprint(width))...).Run()
	}
}

// resizeHeightTmux sets a pane's height on eg's server.
func resizeHeightTmux(socket string) func(pane string, height int) error {
	return func(pane string, height int) error {
		args := []string{}
		if socket != "" {
			args = append(args, "-L", socket)
		}
		// The height is remembered on the pane, for a stage that comes
		// back over the drawer to leave it (tmux.OpenStageOverDrawer).
		_ = exec.Command("tmux", append(append([]string{}, args...), "set-option", "-p", "-t", pane, tmux.OptHeight, fmt.Sprint(height))...).Run()
		return exec.Command("tmux", append(args, "resize-pane", "-t", pane, "-y", fmt.Sprint(height))...).Run()
	}
}

// columnWidth is as wide as the list's names need: the widest row with its
// marks and age, and the gutter and the air before the border, held
// between 24 columns and the desk's width.
func (m *Model) columnWidth() int {
	w := 0
	for _, r := range m.rows {
		name := ""
		switch {
		case r.thread != nil:
			name = r.thread.Name
		case r.agent != nil:
			name = r.agent.Name
			if r.indent {
				name = "  " + name
			}
		case r.note != "":
			name = r.note
		}
		w = max(w, ansi.StringWidth(name))
	}
	// " ! ● " before the name, " age" after it, the gutter, and two of air.
	return min(max(24, 5+w+4+1+2), max(24, m.cfg.Tmux.DeskWidth))
}

// toggleColumn folds eg's pane to its column, or back to the width it had.
func (m *Model) toggleColumn() tea.Cmd {
	d := m.deskEnv()
	if d == nil {
		return nil
	}
	if !m.column {
		m.wide = m.width
	}
	m.column = !m.column
	writePrefs(m.prefsPath, prefs{Column: m.column, Wide: m.wide})
	if !m.onDesk() && m.stage == "" {
		state := "back to its width"
		if m.column {
			state = "a column"
		}
		m.setFlash("eg is " + state + " once a pane is beside it")
		return nil
	}
	return m.applyColumn()
}

// applyColumn sets eg's pane to the width the fold says.
func (m *Model) applyColumn() tea.Cmd {
	d := m.deskEnv()
	if d == nil || m.resizePane == nil {
		return nil
	}
	width := m.columnWidth()
	if !m.column {
		width = max(m.wide, m.deskWidth())
	}
	pane, resize := d.client.Pane, m.resizePane
	return func() tea.Msg {
		if err := resize(pane, width); err != nil {
			return errMsg{fmt.Errorf("resize eg's pane: %v", err)}
		}
		return nil
	}
}

// deskChanged folds eg again when the desk gets its first pane, since
// tmux sized eg to the desk's width then; after that the layout is yours.
// With a stage nothing resized eg, so there is nothing to fold again.
func (m *Model) deskChanged(before bool) tea.Cmd {
	if m.column && m.stage == "" && !before && m.onDesk() {
		return m.applyColumn()
	}
	return nil
}

// keepDeskWidth puts eg back at its width when tmux hands it a share of a
// window resize (a client attaching at another size): with a stage beside
// it, eg is always desk_width, or its column when folded.
func (m *Model) keepDeskWidth() tea.Cmd {
	if m.stage == "" || m.resizePane == nil {
		return nil
	}
	want := m.deskWidth()
	if m.column {
		want = m.columnWidth()
	}
	if m.width == want || want <= 0 {
		return nil
	}
	d := m.deskEnv()
	if d == nil {
		return nil
	}
	pane, resize := d.client.Pane, m.resizePane
	return func() tea.Msg { _ = resize(pane, want); return nil }
}
