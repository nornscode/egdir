package tui

// The drawer: with the list by state, a pane under the stage that holds
// eg's prompt, so the line is typed where the agent it goes to is. Folded
// it is that one line; open it also holds two tabs under it, the selected
// thread's shell, live (drawershell.go), and its workspace's numbers. Like
// the panel, eg draws its lines and writes them to a file that the pane,
// running eg panel, shows; the keys stay with eg until s puts them in the
// shell. _ folds or opens it, remembered, and ` switches the tab. While it
// is up, eg's own pane has no prompt line.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

const (
	drawerFolded = 1  // the prompt line
	drawerOpen   = 10 // the tabs, what the tab shows, and the prompt
	tabShell     = "shell"
	tabStats     = "stats"
)

type drawerOpened struct {
	pane string
	err  error
}

// drawerShown says whether the prompt lives in the drawer now.
func (m *Model) drawerShown() bool { return m.byState && m.drawerPane != "" }

func (m *Model) drawerH() int {
	if m.drawerUp {
		return drawerOpen
	}
	return drawerFolded
}

// ensureSides opens what goes beside the stage: the panel and the drawer.
func (m *Model) ensureSides() tea.Cmd { return tea.Batch(m.ensurePanel(), m.ensureDrawer()) }

// ensureDrawer opens the drawer under the stage when the list is by state
// and eg is on a desk with its stage.
func (m *Model) ensureDrawer() tea.Cmd {
	d := m.deskEnv()
	if !m.byState || m.drawerPane != "" || m.drawerOpening || d == nil || d.client.Pane == "" || m.stage == "" || m.openDrawer == nil {
		return nil
	}
	m.drawerOpening = true
	if m.drawerFile == "" {
		m.drawerFile = filepath.Join(filepath.Dir(m.cfg.Paths.Socket), fmt.Sprintf("drawer-%d.txt", os.Getpid()))
	}
	m.drawerLast = ""
	_ = os.WriteFile(m.drawerFile, nil, 0o644)
	open, stage, file, h := m.openDrawer, m.stage, m.drawerFile, m.drawerH()
	return func() tea.Msg {
		self, err := os.Executable()
		if err != nil {
			return drawerOpened{err: err}
		}
		id, err := open(stage, fmt.Sprintf("%q panel %q %d", self, file, os.Getpid()), h)
		return drawerOpened{pane: id, err: err}
	}
}

func (m *Model) drawerOpened(msg drawerOpened) tea.Cmd {
	m.drawerOpening = false
	if msg.err != nil {
		m.setFlash("drawer: " + msg.err.Error())
		return nil
	}
	m.drawerPane = msg.pane
	m.writeDrawer()
	return nil
}

// closeDrawer takes the pane away; removing the file ends eg panel.
func (m *Model) closeDrawer() {
	if m.shellPane != "" && m.killPane != nil {
		_ = m.killPane(m.shellPane)
	}
	m.shellPane, m.shellKey, m.shellBusy = "", "", false
	if release := m.releaseShellViewer(); release != nil {
		release()
	}
	if m.drawerPane != "" && m.killPane != nil {
		_ = m.killPane(m.drawerPane)
	}
	if m.drawerFile != "" {
		_ = os.Remove(m.drawerFile)
	}
	m.drawerPane, m.drawerLast = "", ""
}

// toggleDrawer folds or opens the drawer, and remembers which.
func (m *Model) toggleDrawer() tea.Cmd {
	m.drawerUp = !m.drawerUp
	p := readPrefs(m.prefsPath)
	p.DrawerOpen = m.drawerUp
	writePrefs(m.prefsPath, p)
	if m.drawerPane == "" {
		return m.ensureDrawer()
	}
	m.writeDrawer()
	pane, resize, h := m.drawerPane, m.resizeHeight, m.drawerH()
	var cmd tea.Cmd
	if resize != nil {
		cmd = func() tea.Msg { _ = resize(pane, h); return nil }
	}
	return cmd
}

// nextTab switches the drawer's tab, opening it if it is folded.
func (m *Model) nextTab() tea.Cmd {
	if m.drawerTab == tabStats {
		m.drawerTab = tabShell
	} else {
		m.drawerTab = tabStats
	}
	if !m.drawerUp {
		return m.toggleDrawer()
	}
	m.writeDrawer()
	return nil
}

func (m *Model) tab() string {
	if m.drawerTab == "" {
		return tabShell
	}
	return m.drawerTab
}

// drawerWidth is the drawer's width: the window's, less eg's and the
// panel's and their borders.
func (m *Model) drawerWidth() int {
	d := m.deskEnv()
	if d == nil || m.windowWidth == nil {
		return 80
	}
	w := m.windowWidth(d.client) - m.width - 1
	if m.panelPane != "" {
		w -= m.panelW() + 1
	}
	return max(20, w)
}

// writeDrawer gives the pane what the drawer shows now, when that changed.
func (m *Model) writeDrawer() {
	if m.drawerPane == "" || m.drawerFile == "" {
		return
	}
	s := m.drawerText(m.drawerWidth())
	if s == m.drawerLast {
		return
	}
	m.drawerLast = s
	tmp := m.drawerFile + ".tmp"
	if os.WriteFile(tmp, []byte(s), 0o644) == nil {
		_ = os.Rename(tmp, m.drawerFile)
	}
}

// drawerText is the drawer: the prompt line, with a cursor drawn in while
// the keys are its; open, the tabs under it and what the tab shows, unless
// that is the live shell, in its own pane below.
func (m *Model) drawerText(w int) string {
	lines := []string{m.drawerPrompt(w)}
	if m.drawerUp {
		var tabs string
		for _, t := range []struct{ key, label string }{{tabShell, "❯ shell"}, {tabStats, "▤ stats"}} {
			if t.key == m.tab() {
				tabs += keySt.Underline(true).Render(t.label) + "   "
			} else {
				tabs += dim.Render(t.label) + "   "
			}
		}
		hint := keySt.Render("`") + dim.Render(" switches  ") + keySt.Render("_") + dim.Render(" folds")
		if m.shellLive() {
			hint = keySt.Render(m.keysFor("thread.shell")) + dim.Render(" types in it  ") + hint
		}
		lines = append(lines, padLine(" "+tabs, hint+" ", w))
		if !m.shellLive() {
			body := m.statsLines(w)
			if m.tab() == tabShell {
				body = m.shellLines(w)
			}
			room := drawerOpen - 2
			for len(body) < room {
				body = append(body, "")
			}
			lines = append(lines, body[len(body)-room:]...)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// drawerPrompt is the prompt line as the drawer shows it.
func (m *Model) drawerPrompt(w int) string {
	prompt := m.promptText()
	value := []rune(m.line.Value())
	if m.focus != focusPrompt || m.mode != modeNav {
		line := " " + promptSt.Render(prompt) + string(value)
		if len(value) == 0 && !m.drawerUp {
			line += dim.Render("   _ opens the drawer")
		}
		return ansi.Truncate(line, w, "…")
	}
	pos := max(0, min(m.line.Position(), len(value)))
	at := " "
	rest := ""
	if pos < len(value) {
		at, rest = string(value[pos]), string(value[pos+1:])
	}
	line := " " + promptSt.Render(prompt) + string(value[:pos]) + cursorBlock.Render(at) + rest
	return ansi.Truncate(line, w, "…")
}

// shellLines is what the shell tab says when the shell cannot be live
// there: none in the thread, or it is on the stage.
func (m *Model) shellLines(w int) []string {
	e, a := m.drawerShell()
	switch {
	case e == nil:
		return []string{"", dim.Render(" select a thread")}
	case a == nil:
		return []string{"", dim.Render(" no shell in this thread; " + m.keysFor("thread.shell") + " opens one")}
	case m.atDesk(a):
		return []string{"", dim.Render(" " + a.Name + " is on the stage")}
	}
	return []string{"", dim.Render(" " + a.Name + " …")}
}

// drawerShell is the selected thread's first shell.
func (m *Model) drawerShell() (*env, *proto.AgentView) {
	e, th := m.panelThread()
	if th == nil {
		return nil, nil
	}
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.ThreadID == th.ID && a.Lifecycle != model.LifecycleGone && m.shellKind(e, a) {
			return e, a
		}
	}
	return e, nil
}

// statsLines is the selected thread's workspace in numbers: its threads by
// group, its agents, how far its threads moved, and its services.
func (m *Model) statsLines(w int) []string {
	e, th := m.panelThread()
	if th == nil {
		return []string{"", dim.Render(" select a thread")}
	}
	var ws *model.Workspace
	for i := range e.state.Workspaces {
		if e.state.Workspaces[i].ID == th.WorkspaceID {
			ws = &e.state.Workspaces[i]
		}
	}
	groups := map[string]int{}
	add, del := 0, 0
	for i := range e.state.Threads {
		t := &e.state.Threads[i]
		if t.WorkspaceID != th.WorkspaceID || !t.ClosedAt.IsZero() {
			continue
		}
		groups[threadGroup(t)]++
		for _, r := range m.stats[statKey(e, t)].repos {
			add, del = add+r.Added, del+r.Removed
		}
	}
	agents, waiting := 0, 0
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.WorkspaceID != th.WorkspaceID || a.Lifecycle == model.LifecycleGone || m.shellKind(e, a) {
			continue
		}
		agents++
		if a.Attention != model.AttentionNone {
			waiting++
		}
	}
	name := th.Workspace
	out := []string{"",
		" " + bold.Render(name) + dim.Render(fmt.Sprintf("  %d threads: ", groups[groupNeeds]+groups[groupWorking]+groups[groupSettled])) +
			attnSt.Render(fmt.Sprintf("%d need you", groups[groupNeeds])) + dim.Render(" · ") +
			keySt.Render(fmt.Sprintf("%d working", groups[groupWorking])) + dim.Render(fmt.Sprintf(" · %d settled", groups[groupSettled])),
		" " + dim.Render(fmt.Sprintf("%d agents, %d waiting · against main ", agents, waiting)) +
			addSt.Render(fmt.Sprintf("+%d", add)) + " " + delSt.Render(fmt.Sprintf("−%d", del)),
	}
	if ws != nil && len(ws.Services) > 0 {
		out = append(out, "")
		svcs := append([]model.Service(nil), ws.Services...)
		sort.Slice(svcs, func(i, j int) bool { return svcs[i].Component < svcs[j].Component })
		for _, s := range svcs {
			who := "workspace"
			if s.ThreadID != "" {
				who = threadName(e, s.ThreadID)
			}
			port := ""
			if s.Port > 0 {
				port = fmt.Sprintf(":%d", s.Port)
			}
			state := dim.Render("starting")
			switch {
			case s.Failed:
				state = errSt.Render("failed")
			case s.Ready:
				state = addSt.Render("ready")
			}
			out = append(out, ansi.Truncate(" "+fmt.Sprintf("%-14s", s.Component)+dim.Render(fmt.Sprintf("%-14s", who))+state+dim.Render(" "+port), w, "…"))
		}
	}
	return out
}

// padLine puts l at the left and r at the right of a line w wide.
func padLine(l, r string, w int) string {
	gap := w - ansi.StringWidth(l) - ansi.StringWidth(r)
	if gap < 1 {
		return ansi.Truncate(l, w, "…")
	}
	return l + strings.Repeat(" ", gap) + r
}
