package tui

// The panel (docs/desk.md, slice O): with the list by state, the desk's
// window holds eg, the stage, and at the right edge a pane that shows the
// selected thread: its repositories and how far each has moved from main,
// its agents, shells, and services, and what can be done to it. eg draws
// it and writes the lines to a file; the pane runs eg panel, which shows
// the file. eg owns the keys: l or → moves the cursor into the panel, j and
// k move within it, and the desk follows it there as it does in the list;
// h or ← comes back. It starts folded to a strip of what it holds, a mark
// and a count for each part; | opens it and folds it again, remembered; l
// opens a folded one. It is not opened when the window is too narrow for the list, the
// stage, and the panel.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
)

const (
	panelWidth = 36
	panelStrip = 4 // folded
)

// panelW is the panel's width, open or folded.
func (m *Model) panelW() int {
	if m.panelOff {
		return panelStrip
	}
	return panelWidth
}

// panelEntry is one line of the panel. A line with an agent or an item is
// one the cursor can rest on.
type panelEntry struct {
	key   string
	line  func(w int, selected bool) string
	agent *proto.AgentView
	item  *item
}

func (p panelEntry) selectable() bool { return p.agent != nil || p.item != nil }

// statEntry is a thread's distance from main, as last read.
type statEntry struct {
	at    time.Time
	repos []proto.RepoStat
	ok    bool // false: the supervisor could not say, so nothing is shown
	stale bool // a Stop since: read again, showing this until then
}

type statMsg struct {
	key   string
	repos []proto.RepoStat
	ok    bool
}

type panelOpened struct {
	pane string
	err  error
}

// panelShown says whether the list is by state with the panel up.
func (m *Model) panelShown() bool { return m.panelPane != "" }

// panelThread is the thread the panel shows: the selected card.
func (m *Model) panelThread() (*env, *proto.ThreadView) {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil, nil
	}
	r := m.rows[m.cursor]
	if r.thread == nil {
		return nil, nil
	}
	return r.env, r.thread
}

func statKey(e *env, th *proto.ThreadView) string { return e.Name + "/" + th.ID }

// panelEntries lays out the panel for the selected thread.
func (m *Model) panelEntries() []panelEntry {
	e, th := m.panelThread()
	if th == nil {
		return nil
	}
	text := func(s string) panelEntry {
		return panelEntry{line: func(w int, _ bool) string { return ansi.Truncate(s, w, "…") }}
	}
	blank := text("")
	heading := func(s string) panelEntry { return text(titleSt.Render(" " + s)) }
	var out []panelEntry
	out = append(out, text(" "+nameSt.Render(th.Name)))
	where := th.Workspace + " · " + e.Name
	if th.Branch != "" && th.Branch != th.Name {
		where = th.Branch + " · " + where
	}
	out = append(out, text(dim.Render(" "+where)))

	stats := map[string]proto.RepoStat{}
	st := m.stats[statKey(e, th)]
	haveStat := st.ok
	for _, r := range st.repos {
		stats[r.Name] = r
	}
	prs := m.prs[statKey(e, th)].prs
	live := map[string]bool{}
	for _, pr := range prs {
		live[pr.Repo] = true
	}
	repos := append([]string{}, th.Components...)
	if len(repos) == 0 {
		for _, r := range st.repos {
			repos = append(repos, r.Name)
		}
	}
	if len(repos) > 0 {
		out = append(out, blank, heading("repositories"))
		for _, name := range repos {
			name := name
			pr := th.PRFor(name) != "" || live[name]
			r, moved := stats[name]
			out = append(out, panelEntry{line: func(w int, _ bool) string {
				right := ""
				switch {
				case moved:
					right = addSt.Render(fmt.Sprintf("+%d", r.Added)) + " " + delSt.Render(fmt.Sprintf("−%d", r.Removed))
				case haveStat:
					right = dim.Render("no changes")
				}
				if pr {
					right += " ↗"
				}
				n := ansi.Truncate(name, max(4, w-3-ansi.StringWidth(right)), "…")
				return "   " + n + strings.Repeat(" ", max(1, w-3-ansi.StringWidth(n)-ansi.StringWidth(right))) + right
			}})
		}
	}

	if len(prs) > 0 {
		out = append(out, blank, heading("pull requests"))
		for _, pr := range prs {
			pr := pr
			for i := range prLines(pr, panelWidth-1) {
				i := i
				out = append(out, panelEntry{line: func(w int, _ bool) string { return prLines(pr, w)[i] }})
			}
		}
	}

	var agents, shells []*proto.AgentView
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.ThreadID != th.ID || a.Lifecycle == model.LifecycleGone {
			continue
		}
		if m.shellKind(e, a) {
			shells = append(shells, a)
		} else {
			agents = append(agents, a)
		}
	}
	windows := func(title string, as []*proto.AgentView) {
		if len(as) == 0 {
			return
		}
		out = append(out, blank, heading(title))
		for _, a := range as {
			a := a
			out = append(out, panelEntry{key: "agent:" + a.ID, agent: a, line: func(w int, sel bool) string { return m.renderAgent(e, a, w, sel, false) }})
		}
	}
	windows("agents", agents)
	windows("shells", shells)

	var services []*item
	for _, ws := range e.state.Workspaces {
		if ws.ID != th.WorkspaceID {
			continue
		}
		for _, s := range ws.Services {
			if s.ThreadID == th.ID {
				services = append(services, &item{kind: "service", host: e.Name, managed: ws.Kind == "managed", ws: ws.ID, wsName: ws.Name, thread: th.Name, own: s})
			}
		}
	}
	if len(services) > 0 {
		out = append(out, blank, heading("services"))
		for _, it := range services {
			it := it
			out = append(out, panelEntry{key: "service:" + it.own.Component, item: it, line: func(w int, sel bool) string { return m.renderItem(it, w, sel) }})
		}
	}
	out = append(out, blank, text(" "+keySt.Render("o")+dim.Render(" folder  ")+keySt.Render("d")+dim.Render(" diff  ")+keySt.Render("|")+dim.Render(" fold")))
	return out
}

// panelSelected is the entry the panel's cursor is on, while it is there.
func (m *Model) panelSelected() *panelEntry {
	if !m.inPanel || !m.panelShown() {
		return nil
	}
	n := 0
	for _, p := range m.panelEntries() {
		if !p.selectable() {
			continue
		}
		if n == m.panelSel {
			return &p
		}
		n++
	}
	return nil
}

func (m *Model) panelCount() int {
	n := 0
	for _, p := range m.panelEntries() {
		if p.selectable() {
			n++
		}
	}
	return n
}

// enterPanel moves the cursor into the panel, onto its first window,
// opening it when it is folded.
func (m *Model) enterPanel() tea.Cmd {
	if !m.panelShown() || m.panelCount() == 0 {
		return nil
	}
	var cmd tea.Cmd
	if m.panelOff {
		cmd = m.togglePanel()
	}
	m.inPanel, m.panelSel = true, 0
	return cmd
}

func (m *Model) leavePanel() tea.Cmd {
	m.inPanel = false
	return nil
}

func (m *Model) panelMove(delta int) {
	m.panelSel = max(0, min(m.panelCount()-1, m.panelSel+delta))
}

// panelText is the panel as eg writes it for the pane.
func (m *Model) panelText(w int) string {
	sel := m.panelSelected()
	var lines []string
	for _, p := range m.panelEntries() {
		lines = append(lines, p.line(w, sel != nil && p.key != "" && p.key == sel.key))
	}
	return strings.Join(lines, "\n") + "\n"
}

// stripText is the folded panel: a mark and a count for each part of the
// selected thread, the diff's repositories, its agents, shells, and
// services, under a › that says it opens.
func (m *Model) stripText() string {
	lines := []string{"", " " + keySt.Render("‹")}
	e, th := m.panelThread()
	if th != nil {
		// How far the thread moved, in lines, once read: 0 says nothing yet.
		if st := m.stats[statKey(e, th)]; st.ok {
			n := 0
			for _, r := range st.repos {
				n += r.Added + r.Removed
			}
			lines = append(lines, "", " "+addSt.Render("±"), " "+dim.Render(shortCount(n)))
		}
		// Its pull requests, by how their checks stand.
		if prs := m.prs[statKey(e, th)].prs; len(prs) > 0 {
			lines = append(lines, "", " "+dim.Render("↗"), " "+prMark(prs))
		}
		// Each agent by its state, so a folded panel still says what it does.
		var agents []string
		shells, services := 0, 0
		for i := range e.state.Agents {
			a := &e.state.Agents[i]
			if a.ThreadID != th.ID || a.Lifecycle == model.LifecycleGone {
				continue
			}
			if m.shellKind(e, a) {
				shells++
				continue
			}
			mark, ok := glyphs[a.Activity]
			if !ok {
				mark = "·"
			}
			st, ok := colors[a.Activity]
			if !ok {
				st = dim
			}
			agents = append(agents, " "+st.Render(mark))
		}
		if len(agents) > 0 {
			lines = append(append(lines, "", " "+claudeSt.Render("✳")), agents...)
		}
		for _, ws := range e.state.Workspaces {
			for _, s := range ws.Services {
				if ws.ID == th.WorkspaceID && s.ThreadID == th.ID {
					services++
				}
			}
		}
		part := func(mark string, n int) {
			if n > 0 {
				lines = append(lines, "", " "+mark, " "+dim.Render(fmt.Sprint(n)))
			}
		}
		part(dim.Render("❯"), shells)
		part(addSt.Render("⇄"), services)
	}
	return strings.Join(lines, "\n") + "\n"
}

// shortCount fits a count in the strip's three columns: 1534 is 1k.
func shortCount(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 100000:
		return fmt.Sprintf("%dk", n/1000)
	}
	return "99k"
}

// writePanel gives the pane what the panel shows now, when that changed.
func (m *Model) writePanel() {
	if m.panelPane == "" || m.panelFile == "" {
		return
	}
	s := ""
	switch {
	case m.panelOff:
		s = m.stripText()
	default:
		s = m.panelText(panelWidth - 1)
	}
	if s == m.panelLast {
		return
	}
	m.panelLast = s
	tmp := m.panelFile + ".tmp"
	if os.WriteFile(tmp, []byte(s), 0o644) == nil {
		_ = os.Rename(tmp, m.panelFile)
	}
}

// ensurePanel opens the panel, open or folded, when the list is by state,
// eg is on a desk with its stage, and the window has the room.
func (m *Model) ensurePanel() tea.Cmd {
	d := m.deskEnv()
	if m.panelPane != "" || m.panelOpening || d == nil || d.client.Pane == "" || m.stage == "" || m.openPanel == nil {
		return nil
	}
	if m.windowWidth != nil && m.windowWidth(d.client) < m.deskWidth()+40+m.panelW() {
		return nil
	}
	m.panelOpening = true
	if m.panelFile == "" {
		m.panelFile = filepath.Join(filepath.Dir(m.cfg.Paths.Socket), fmt.Sprintf("panel-%d.txt", os.Getpid()))
	}
	m.panelLast = ""
	_ = os.WriteFile(m.panelFile, nil, 0o644)
	open, pane, file, width := m.openPanel, d.client.Pane, m.panelFile, m.panelW()
	return func() tea.Msg {
		self, err := os.Executable()
		if err != nil {
			return panelOpened{err: err}
		}
		id, err := open(pane, fmt.Sprintf("%q panel %q %d", self, file, os.Getpid()), width)
		return panelOpened{pane: id, err: err}
	}
}

func (m *Model) panelOpened(msg panelOpened) tea.Cmd {
	m.panelOpening = false
	if msg.err != nil {
		m.setFlash("panel: " + msg.err.Error())
		return nil
	}
	m.panelPane = msg.pane
	m.writePanel()
	return m.keepDeskWidth()
}

// closePanel takes the pane away; removing the file ends eg panel.
func (m *Model) closePanel() {
	if m.panelPane != "" && m.killPane != nil {
		_ = m.killPane(m.panelPane)
	}
	if m.panelFile != "" {
		_ = os.Remove(m.panelFile)
	}
	m.panelPane, m.panelLast, m.inPanel = "", "", false
}

// togglePanel folds or opens the panel, and remembers which.
func (m *Model) togglePanel() tea.Cmd {
	m.panelOff = !m.panelOff
	if m.panelOff {
		m.inPanel = false
	}
	p := readPrefs(m.prefsPath)
	p.PanelOpen = !m.panelOff
	writePrefs(m.prefsPath, p)
	if m.panelPane == "" {
		return m.ensurePanel()
	}
	m.writePanel()
	pane, resize, width := m.panelPane, m.resizePane, m.panelW()
	if resize == nil {
		return nil
	}
	return func() tea.Msg { _ = resize(pane, width); return nil }
}

// layoutChanged lays the desk out again: eg's width, the panel, the drawer.
func (m *Model) layoutChanged() tea.Cmd { return tea.Batch(m.keepDeskWidth(), m.ensureSides()) }

// maybeStat reads threads' distance from main for the list by state: the
// panel's thread when its reading is older than five seconds, and every
// card's once; a Stop of one of its agents makes the reading stale
// (applyEvent), and it shows until the next one lands.
func (m *Model) maybeStat() tea.Cmd {
	var cmds []tea.Cmd
	if m.panelShown() {
		if e, th := m.panelThread(); th != nil && !th.Planned {
			if st, ok := m.stats[statKey(e, th)]; !ok || time.Since(st.at) >= 5*time.Second {
				cmds = append(cmds, m.readStat(e, th))
			}
		}
	}
	// Each card shows its diff once read; a card never read is read, a few
	// at a time, and again after a Stop.
	for _, r := range m.rows {
		if len(m.statPending) >= 3 {
			break
		}
		if r.thread == nil || r.thread.Planned {
			continue
		}
		if st, ok := m.stats[statKey(r.env, r.thread)]; !ok || st.stale {
			cmds = append(cmds, m.readStat(r.env, r.thread))
		}
	}
	return tea.Batch(cmds...)
}

// readStat asks the thread's host how far it has moved, unless it is
// already asking.
func (m *Model) readStat(e *env, th *proto.ThreadView) tea.Cmd {
	key := statKey(e, th)
	if m.statPending[key] {
		return nil
	}
	c := m.dial(e)
	if c == nil {
		return nil
	}
	if m.statPending == nil {
		m.statPending = map[string]bool{}
	}
	m.statPending[key] = true
	id := th.ID
	return func() tea.Msg {
		var res proto.ThreadStatResult
		if err := c("thread.stat", proto.ThreadRef{Thread: id}, &res); err != nil {
			return statMsg{key: key}
		}
		return statMsg{key: key, repos: res.Repos, ok: true}
	}
}

func (m *Model) gotStat(msg statMsg) {
	delete(m.statPending, msg.key)
	if m.stats == nil {
		m.stats = map[string]statEntry{}
	}
	if msg.ok {
		m.stats[msg.key] = statEntry{at: time.Now(), repos: msg.repos, ok: true}
	} else if st, ok := m.stats[msg.key]; !ok {
		m.stats[msg.key] = statEntry{at: time.Now()} // not again for five seconds
	} else {
		st.at, st.stale = time.Now(), false // keep what was read; not again for five seconds
		m.stats[msg.key] = st
	}
}

// staleStat has a thread's distance from main read again, keeping the last
// reading on screen until the new one lands.
func (m *Model) staleStat(key string) {
	if st, ok := m.stats[key]; ok {
		st.at, st.stale = time.Time{}, true
		m.stats[key] = st
	}
}

// sameObservation says whether the agent already holds this observation,
// so a repeat of it is not news.
func sameObservation(agents []proto.AgentView, id string, ob model.Observation) bool {
	for i := range agents {
		if agents[i].ID == id {
			return agents[i].Observation.Event == ob.Event && agents[i].Observation.At.Equal(ob.At)
		}
	}
	return false
}

// openPanelTmux and killPaneTmux are the panel's tmux on eg's server.
func openPanelTmux(socket string) func(pane, command string, width int) (string, error) {
	return func(pane, command string, width int) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return tmux.Server{SocketName: socket}.OpenPanel(ctx, pane, command, width)
	}
}

func killPaneTmux(socket string) func(pane string) error {
	return func(pane string) error {
		args := []string{}
		if socket != "" {
			args = append(args, "-L", socket)
		}
		return exec.Command("tmux", append(args, "kill-pane", "-t", pane)...).Run()
	}
}
