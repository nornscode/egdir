package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

var (
	dim      = lipgloss.NewStyle().Faint(true)
	bold     = lipgloss.NewStyle().Bold(true)
	headerSt = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("4"))
	promptSt = lipgloss.NewStyle().Foreground(lipgloss.Color("4")) // the prompt, and the lines a person typed
	cursorSt = lipgloss.NewStyle().Reverse(true)
	attnSt   = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	errSt    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	colors   = map[model.Activity]lipgloss.Style{
		model.ActivityWorking:     lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		model.ActivityWaiting:     lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true),
		model.ActivityIdle:        lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		model.ActivityDone:        lipgloss.NewStyle().Faint(true),
		model.ActivityFailed:      lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true),
		model.ActivityUnknown:     lipgloss.NewStyle().Faint(true),
		model.ActivityInterrupted: lipgloss.NewStyle().Foreground(lipgloss.Color("5")),
	}
	glyphs = map[model.Activity]string{
		model.ActivityWorking: "●", model.ActivityWaiting: "◆", model.ActivityIdle: "○",
		model.ActivityDone: "·", model.ActivityFailed: "✕", model.ActivityUnknown: "·", model.ActivityInterrupted: "◌",
	}
)

// Geometry. The prompt and the footer are the two lines that are always
// there: the footer names ? and q and carries a fresh flash, and nothing
// else; every other key is learned from ?. The header comes with the first
// row and leaves with the last; an ask card sits above the prompt while the
// selected agent has one open.

func (m *Model) flashing() bool { return m.flash != "" && time.Since(m.flashAt) < 6*time.Second }

func (m *Model) showHeader() bool { return len(m.rows) > 0 }

func (m *Model) showFooter() bool { return true }

func (m *Model) bodyTop() int {
	if m.showHeader() {
		return 2 // the header and a blank line under it
	}
	return 0
}

// bodyHeight is what the list and panel get once the lines that exist are taken.
func (m *Model) bodyHeight() int {
	h := m.height - 1 - m.bodyTop() - len(m.askLines(m.width))
	if m.showFooter() {
		h -= 2 // the footer and a blank line above it
	}
	return max(0, h)
}

func (m *Model) inBody(y int) bool { return y >= m.bodyTop() && y < m.bodyTop()+m.bodyHeight() }

// panelWidth is the right panel, or 0 on a narrow terminal that has only the list.
func (m *Model) panelWidth() int {
	if m.width < 100 {
		return 0
	}
	return m.width - m.listWidth() - 1
}

func (m *Model) panelHeight() int { return m.bodyHeight() }

func (m *Model) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.width == 0 {
		return v
	}
	var parts []string
	if m.showHeader() {
		parts = append(parts, m.viewHeader(), "")
	}
	if h := m.bodyHeight(); h > 0 {
		switch m.mode {
		case modeHelp:
			parts = append(parts, m.viewHelp(h))
		case modePalette:
			parts = append(parts, m.viewPalette(h))
		default:
			parts = append(parts, m.viewMain(h))
		}
	}
	if m.showFooter() {
		parts = append(parts, "")
	}
	parts = append(parts, m.askLines(m.width)...)
	if m.showFooter() {
		parts = append(parts, m.viewFooter())
	}
	parts = append(parts, m.viewPrompt())
	v.SetContent(strings.Join(parts, "\n"))
	switch {
	case m.mode == modeNav && m.focus == focusPrompt:
		if cur := m.line.Cursor(); cur != nil {
			cur.Y = m.height - 1
			v.Cursor = cur
		}
	case m.mode == modeFilter || m.mode == modePrompt:
		if cur := m.input.Cursor(); cur != nil {
			cur.X++ // the footer line starts with a space
			cur.Y = m.height - 2
			v.Cursor = cur
		}
	case m.mode == modePalette:
		if cur := m.input.Cursor(); cur != nil {
			cur.X++
			cur.Y = m.bodyTop()
			v.Cursor = cur
		}
	}
	return v
}

func (m *Model) viewHeader() string {
	n := m.attentionCount()
	windows, agents := m.counts()
	left := bold.Render(" eg ") + dim.Render(fmt.Sprintf(" %d agents · %d windows", agents, windows))
	if n > 0 {
		left += "  " + attnSt.Render(fmt.Sprintf("%d need you", n))
	}
	if r := len(m.reviewHits()); r > 0 {
		left += "  " + bold.Render(fmt.Sprintf("%d to review", r))
	}
	if m.attentionOnly {
		left += dim.Render("  [attention only]")
	}
	if m.filter != "" {
		left += dim.Render("  /" + m.filter)
	}
	right := dim.Render(time.Now().Format("15:04:05") + " ")
	gap := m.width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

// viewPrompt is the prompt line. Its prompt says what Enter does when that
// matters: the selected agent or thread the line goes to, the workspace a
// thread starts in, or a bare > when nothing is selected.
func (m *Model) viewPrompt() string {
	p := "> "
	switch {
	case m.selectedThread() != nil:
		th := m.selectedThread()
		p = th.Name + " > "
		if ws := m.selectedWorkspace(); ws != nil && stopped(*ws) {
			p = th.Name + " (stopped) > "
		}
	case m.selected() != nil:
		p = m.selected().Name + " > "
	case m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != "":
		if ws := m.selectedWorkspace(); ws != nil {
			p = "new thread in " + ws.Name + " > "
			if stopped(*ws) {
				p = ws.Name + " (stopped) > "
			}
		}
	}
	m.line.Prompt = p
	return ansi.Truncate(m.line.View(), m.width, "")
}

func (m *Model) viewMain(h int) string {
	listW := m.listWidth()
	panelW := m.panelWidth()
	if panelW <= 0 {
		listW = max(10, m.width-2) // list only, as on the desk: two columns of air before the pane border
	}
	m.listW = listW
	if len(m.rows) == 0 && m.filter == "" && !m.attentionOnly {
		return fit(nil, m.width, h) // nothing to list, nothing to divide
	}
	list := m.viewList(listW, h)
	if panelW <= 0 {
		return fit(strings.Split(list, "\n"), m.width, h)
	}
	right := m.viewPanel(panelW, h)
	bar := "│"
	st := dim
	if m.dragging || m.focus == focusPanel {
		bar, st = "┃", headerSt // the keys are in the panel
	}
	divider := st.Render(strings.TrimRight(strings.Repeat(bar+"\n", h), "\n"))
	return lipgloss.JoinHorizontal(lipgloss.Top, list, divider, right)
}

func (m *Model) viewList(w, h int) string {
	lines := make([]string, 0, h)
	cw := w - 1 // rows lay out one column narrower: the gutter on the left
	if len(m.rows) == 0 && (m.filter != "" || m.attentionOnly) {
		lines = append(lines, dim.Render("  nothing matches"))
	}
	start := m.scroll()
	for i := start; i < len(m.rows) && len(lines) < h; i++ {
		r := m.rows[i]
		switch {
		case r.thread != nil:
			lines = append(lines, m.renderThread(r, cw, i == m.cursor))
		case r.agent != nil:
			lines = append(lines, m.renderAgent(r.agent, cw, i == m.cursor, r.indent))
		case r.item != nil:
			lines = append(lines, m.renderItem(r.item, cw, i == m.cursor))
		case r.spacer:
			lines = append(lines, "")
		case r.note != "":
			lines = append(lines, dim.Render(ansi.Truncate("     · "+r.note, cw, "…")))
		case r.envHeader:
			lines = append(lines, m.renderEnv(r.env, cw, i == m.cursor))
		default:
			lines = append(lines, m.renderWorkspace(r, cw, i == m.cursor))
		}
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	for i, l := range lines {
		// One column of gutter on the left, so rows do not touch the edge.
		l = " " + ansi.Truncate(l, cw, "")
		lines[i] = l + strings.Repeat(" ", max(0, w-ansi.StringWidth(l)))
	}
	return strings.Join(lines, "\n")
}

// renderWorkspace is a workspace's heading: its name and its rolled-up
// state, nothing else. A stopped workspace is dim.
func (m *Model) renderWorkspace(r row, w int, selected bool) string {
	name := " " + r.header
	state := r.state
	stateW := ansi.StringWidth(state)
	nameW := max(4, w-stateW-2)
	name = ansi.Truncate(name, nameW, "…")
	plain := name + strings.Repeat(" ", max(1, w-ansi.StringWidth(name)-stateW)) + state
	if selected {
		return cursorSt.Render(ansi.Truncate(plain, w, "…"))
	}
	if r.dim {
		return dim.Render(plain)
	}
	st := colors[r.act]
	if strings.HasSuffix(state, "!") {
		st = attnSt
	}
	if r.act == "" || r.act == model.ActivityUnknown {
		st = dim
	}
	return headerSt.Render(name) + strings.Repeat(" ", max(1, w-ansi.StringWidth(name)-stateW)) + st.Render(state)
}

// renderThread is a thread's row: its name, rolled-up state, what it waits
// on, and its age. A folded thread shows how many windows it holds. A thread
// of a stopped workspace is dim, with no state to show.
func (m *Model) renderThread(r row, w int, selected bool) string {
	th := r.thread
	st, glyph := colors[th.Activity], glyphs[th.Activity]
	if glyph == "" {
		st, glyph = dim, "·"
	}
	mark := " "
	if th.Attention != model.AttentionNone {
		mark = "!"
	}
	what := string(th.Activity)
	if th.Activity == model.ActivityUnknown {
		what = ""
	}
	if th.Planned {
		st, glyph, what = dim, "◌", th.Prompt
	}
	if th.Review {
		mark, what = "»", "review"
		if th.Held {
			what = "held"
			if th.Note != "" {
				what += ": " + th.Note
			}
		}
	}
	switch {
	case th.Ask != nil && th.Ask.Kind == "permission":
		what = strings.TrimSpace(th.Ask.Tool + " " + th.Ask.Input)
	case th.Ask != nil && th.Ask.Message != "":
		what = th.Ask.Message
	case th.Waiting != "":
		what = th.Waiting
	}
	what = strings.Join(strings.Fields(what), " ")
	age := ""
	if !th.CreatedAt.IsZero() {
		age = model.FormatAge(time.Since(th.CreatedAt))
	}
	name := th.Name
	if len(th.PRs) > 0 {
		name += " ↗"
	}
	if r.header == "folded" {
		name, what = "▸ "+name, fmt.Sprintf("%d windows", th.Agents)
	}
	if r.dim {
		mark, glyph, what, st = " ", "·", "", dim
	}
	const ageW = 3
	nameW := min(ansi.StringWidth(name), max(8, w-5-1-ageW-1-8))
	name = ansi.Truncate(name, nameW, "…")
	whatW := max(0, w-5-nameW-1-ageW-1)
	whatCol := fmt.Sprintf("%-*s", whatW, ansi.Truncate(what, whatW, "…"))
	ageCol := fmt.Sprintf("%*s", ageW, age)
	plain := " " + mark + " " + glyph + " " + name + " " + whatCol + " " + ageCol
	if selected {
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	if r.dim {
		return dim.Render(plain)
	}
	if mark == "!" {
		mark = attnSt.Render(mark)
	}
	return " " + mark + " " + st.Render(glyph) + " " + bold.Render(name) + " " + st.Render(whatCol) + " " + dim.Render(ageCol)
}

func (m *Model) renderAgent(a *proto.AgentView, w int, selected bool, indent bool) string {
	st := colors[a.Activity]
	glyph := glyphs[a.Activity]
	state := string(a.Activity)
	if a.Lifecycle != model.LifecycleLive {
		state, glyph, st = string(a.Lifecycle), "·", dim
		if a.Lifecycle == model.LifecycleShell {
			glyph = "$"
		}
		if a.Activity == model.ActivityFailed {
			state, glyph, st = "failed", "✕", colors[model.ActivityFailed]
		}
	}
	if a.Stale {
		state += "?"
	}
	if a.Inferred && a.Lifecycle == model.LifecycleLive && a.Activity != model.ActivityUnknown {
		state += "~"
	}
	// Age is how old the agent's own last report is; an inference has no age worth a column.
	age := ""
	if !a.Observation.At.IsZero() && a.Observation.Source == model.SourceHook {
		age = model.FormatAge(time.Since(a.Observation.At))
	}
	mark := " "
	if a.Attention != model.AttentionNone {
		mark = "!"
	}
	if state == string(model.ActivityInterrupted) {
		state = "halted" // the list is narrow
	}
	if a.Lifecycle == model.LifecycleLive && len(a.Serving) > 0 && (a.Activity == model.ActivityUnknown || a.Observation.Source != model.SourceHook) {
		state, glyph, st = fmt.Sprintf(":%d", a.Serving[0]), "⇄", headerSt // a server: what it listens on
	} else if a.Lifecycle == model.LifecycleLive && a.Activity == model.ActivityUnknown {
		// Nothing reported: say nothing, not "unknown". What runs is the only fact, when it adds one.
		state, glyph, st = "", "·", dim
		switch {
		case a.Profile != "" && !strings.HasPrefix(a.Name, a.Profile):
			state = a.Profile
		case a.Profile == "" && a.Command != "" && a.Command != a.Name && !strings.HasPrefix(a.Name, a.Command):
			state = ansi.Truncate(a.Command, 8, "…")
		}
	}
	if a.Lifecycle == model.LifecycleShell {
		state = ""
	}
	pad := ""
	if indent {
		pad = "  "
	}
	// Columns: " ! g name… state age" with the name taking what is left.
	const stateW, ageW = 8, 3
	nameW := max(6, w-len(pad)-5-1-stateW-1-ageW)
	name := ansi.Truncate(a.Name, nameW, "…")
	name += strings.Repeat(" ", nameW-ansi.StringWidth(name))
	stateCol := fmt.Sprintf("%-*s", stateW, ansi.Truncate(state, stateW, ""))
	ageCol := fmt.Sprintf("%*s", ageW, age)
	lead := " " // a bar marks a pane that is on the desk, beside eg
	if a.Desk != "" {
		lead = "▌"
	}
	if selected {
		plain := pad + lead + mark + " " + glyph + " " + name + " " + stateCol + " " + ageCol
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	if mark == "!" {
		mark = attnSt.Render(mark)
	}
	return pad + dim.Render(lead) + mark + " " + st.Render(glyph) + " " + name + " " + st.Render(stateCol) + " " + dim.Render(ageCol)
}

// renderEnv draws a host's header row.
func (m *Model) renderEnv(e *env, w int, selected bool) string {
	arrow := "▾"
	if e.collapsed {
		arrow = "▸"
	}
	label := arrow + " " + e.Name
	if e.state.Host != "" {
		label += "  " + e.state.Host
	}
	n, need := 0, 0
	for _, a := range e.state.Agents {
		if a.Lifecycle == model.LifecycleGone {
			continue
		}
		n++
		if a.Attention != model.AttentionNone {
			need++
		}
	}
	right := fmt.Sprintf("%d", n)
	if need > 0 {
		right = fmt.Sprintf("%d!", need)
	}
	if e.Err != "" {
		right = "off"
	}
	pad := max(1, w-ansi.StringWidth(label)-ansi.StringWidth(right))
	plain := label + strings.Repeat(" ", pad) + right
	if selected {
		return cursorSt.Render(ansi.Truncate(plain, w, "…"))
	}
	out := bold.Render(label) + strings.Repeat(" ", pad)
	if need > 0 {
		return out + attnSt.Render(right)
	}
	return out + dim.Render(right)
}

// renderItem draws a server or tunnel row.
func (m *Model) renderItem(it *item, w int, selected bool) string {
	// A service or server is "pad ⇄ name  right": the right side (port,
	// ready mark, and the tunnel's local port) is laid out first, so a narrow
	// list cuts the name, never the port.
	pad, name, right := "   ", "", ""
	switch it.kind {
	case "service":
		s := it.own
		if it.thread != "" {
			pad = "     "
		}
		mark := "○" // ready has not answered
		switch {
		case s.Ready:
			mark = "●"
		case s.Failed:
			mark = "✗" // answered once, and stopped
		}
		name, right = s.Component, fmt.Sprintf(":%d %s", s.Port, mark)
	case "server":
		svc := it.service
		name, right = svc.Proc, fmt.Sprintf(":%d", svc.Port)
		if name == "" {
			name = "?"
		}
		if svc.HostPort > 0 {
			right += fmt.Sprintf("→%d", svc.HostPort)
		}
	}
	if ts := m.rowTunnel(it); ts != nil {
		if ts.open == nil {
			right += " ⇢…"
		} else {
			right += fmt.Sprintf(" ⇢:%d", ts.open.local)
		}
	}
	var plain string
	if it.kind == "tunnel" {
		plain = "   ⇅ " + ansi.Truncate(strings.TrimPrefix(it.tunnel.Command, "ssh "), w-6, "…")
	} else {
		nameW := max(4, min(14, w-ansi.StringWidth(pad)-2-1-ansi.StringWidth(right)))
		name = ansi.Truncate(name, nameW, "…")
		plain = pad + "⇄ " + name + strings.Repeat(" ", max(0, nameW-ansi.StringWidth(name))) + " " + right
	}
	plain = ansi.Truncate(plain, w, "…")
	if selected {
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	return dim.Render(plain)
}

// The panel.

// viewPanel is the right side: the selected agent's conversation, a glance
// at a shell's pane, or what eg knows about a heading, server, or tunnel.
func (m *Model) viewPanel(w, h int) string {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return fit(nil, w, h)
	}
	r := m.rows[m.cursor]
	switch {
	case r.envHeader:
		return m.viewEnv(r.env, w, h)
	case r.wsID != "":
		return m.viewWorkspace(r.env, r.wsID, w, h)
	case r.item != nil:
		return m.viewItem(r.item, w, h)
	}
	a := m.target()
	if a == nil {
		if r.thread != nil {
			return m.viewThread(r.thread, w, h)
		}
		return fit(nil, w, h)
	}
	if m.isShell(a) {
		return m.viewPeek(a, w, h)
	}
	return m.viewConversation(a, w, h)
}

// fit pads or cuts lines to exactly w by h.
func fit(lines []string, w, h int) string {
	out := make([]string, 0, h)
	for _, l := range lines {
		if len(out) == h {
			break
		}
		t := ansi.Truncate(l, w, "…")
		out = append(out, t+strings.Repeat(" ", max(0, w-ansi.StringWidth(t))))
	}
	for len(out) < h {
		out = append(out, strings.Repeat(" ", w))
	}
	return strings.Join(out, "\n")
}

// panelTitle names what the panel shows: the window, its workspace, its state.
func (m *Model) panelTitle(a *proto.AgentView, extra string) string {
	t := bold.Render(" "+a.Name) + dim.Render("  "+a.Workspace)
	if m.isShell(a) {
		t += dim.Render("  shell")
		if a.Command != "" && a.Lifecycle == model.LifecycleLive {
			t += dim.Render("  " + a.Command)
		}
	} else if a.Activity != model.ActivityUnknown {
		t += "  " + colors[a.Activity].Render(string(a.Activity))
		if a.Stale {
			t += errSt.Render(" stale")
		}
	}
	if extra != "" {
		t += dim.Render("  " + extra)
	}
	return t
}

// fold is a subagent's line in the rendered conversation: its index and the
// key enter toggles it by.
type fold struct {
	line int
	key  string
}

// convLines renders a conversation to lines of width w: a person's lines in
// the prompt colour, the agent's text wrapped, a tool call dimmed on one
// line, a result dimmed and cut to two, an open ask in the attention colour.
// A subagent's entries fold under the call that started it, as one line
// with its name and a count, and unfold in place when open names its key.
func convLines(entries []proto.Entry, w int, open map[string]bool) ([]string, []fold) {
	main, groups, names := splitSubagents(entries)
	var out []string
	var folds []fold
	addFold := func(key string) {
		kids := groups[key]
		if len(kids) == 0 {
			return
		}
		mark, count := "▸", fmt.Sprintf("%d entries", len(kids))
		if len(kids) == 1 {
			count = "1 entry"
		}
		if open[key] {
			mark = "▾"
		}
		folds = append(folds, fold{line: len(out), key: key})
		out = append(out, dim.Render(ansi.Truncate("   "+mark+" "+names[key]+" · "+count, w, "…")))
		if open[key] {
			inner, _ := convLines(kids, w-5, nil)
			for _, l := range inner {
				out = append(out, dim.Render("   │ ")+l)
			}
		}
	}
	for i, en := range main {
		entries := main
		switch en.Role {
		case "fold":
			addFold(en.Call)
		case "user":
			if i > 0 {
				out = append(out, "")
			}
			for j, l := range wrap(en.Text, w-2) {
				if j == 0 {
					out = append(out, promptSt.Render("> "+l))
				} else {
					out = append(out, promptSt.Render("  "+l))
				}
			}
		case "assistant":
			if i > 0 && entries[i-1].Role != "assistant" {
				out = append(out, "") // a reply stands apart from the tool calls before it
			}
			for _, l := range wrap(en.Text, w-1) {
				out = append(out, " "+l)
			}
		case "tool":
			line := " " + en.Tool
			if en.Arg != "" {
				line += "  " + strings.Join(strings.Fields(en.Arg), " ")
			}
			out = append(out, dim.Render(ansi.Truncate(line, w, "…")))
			if en.Subagent != "" {
				addFold(en.Call)
			}
		case "result":
			lines := wrap(en.Text, w-3)
			if len(lines) > 2 {
				lines = lines[:2]
				lines[1] = ansi.Truncate(lines[1], w-4, "") + "…"
			}
			for _, l := range lines {
				out = append(out, dim.Render("   "+l))
			}
		case "ask":
			text := en.Text
			if text == "" {
				text = "waiting for an answer"
			}
			for _, l := range wrap(text, w-2) {
				out = append(out, attnSt.Render("◆ "+l))
			}
		}
	}
	return out, folds
}

// splitSubagents separates a subagent's entries from the main conversation.
// Each goes to the call it names, else to the latest subagent call before
// it; one whose call is not held is shown at its own place, as a fold with
// no call line. The kept entries lose their marks, so they render plainly
// inside the fold.
func splitSubagents(entries []proto.Entry) (main []proto.Entry, groups map[string][]proto.Entry, names map[string]string) {
	groups, names = map[string][]proto.Entry{}, map[string]string{}
	calls := map[string]bool{}
	for _, en := range entries {
		if en.Side == "" && en.Role == "tool" && en.Subagent != "" && en.Call != "" {
			calls[en.Call] = true
		}
	}
	last := ""
	for _, en := range entries {
		if en.Side == "" {
			if en.Role == "tool" && en.Subagent != "" && en.Call != "" {
				last, names[en.Call] = en.Call, en.Subagent
			}
			main = append(main, en)
			continue
		}
		key := en.Parent
		switch {
		case key != "" && calls[key]:
		case key == "" && last != "":
			key = last
		default:
			if key == "" {
				key = "side:" + en.Side
			}
			if _, ok := groups[key]; !ok {
				main = append(main, proto.Entry{Role: "fold", Call: key})
				names[key] = "subagent"
			}
		}
		en.Side, en.Parent, en.Subagent = "", "", ""
		groups[key] = append(groups[key], en)
	}
	return main, groups, names
}

// wrap breaks text to lines no wider than w, keeping its own line breaks.
func wrap(text string, w int) []string {
	text = strings.TrimRight(text, "\n ")
	if text == "" {
		return nil
	}
	return strings.Split(ansi.Wrap(text, max(1, w), ""), "\n")
}

// convStart is the first visible line: the end while following, else where
// the person scrolled to, kept within the lines that exist.
func (m *Model) convStart(total, body int) int {
	maxStart := max(0, total-body)
	if m.conv.follow {
		return maxStart
	}
	return max(0, min(m.conv.scroll, maxStart))
}

// scrollPanel moves the conversation by a nav action. Scrolling up stops
// the following; reaching the end again, or G, resumes it.
func (m *Model) scrollPanel(id string) {
	body := m.panelHeight() - 2 // the title and the blank line under it
	lines, _ := convLines(m.conv.entries, m.panelWidth(), m.conv.open)
	total := len(lines)
	maxStart := max(0, total-body)
	cur := m.convStart(total, body)
	switch id {
	case "nav.down":
		cur++
	case "nav.up":
		cur--
	case "nav.page_down":
		cur += max(1, body/2)
	case "nav.page_up":
		cur -= max(1, body/2)
	case "nav.top":
		cur = 0
	case "nav.bottom":
		cur = maxStart
	}
	cur = max(0, min(cur, maxStart))
	m.conv.scroll = cur
	m.conv.follow = cur >= maxStart
}

func (m *Model) viewConversation(a *proto.AgentView, w, h int) string {
	extra := ""
	if !m.conv.follow && m.conv.loaded && m.conv.err == "" {
		extra = "scrolled; " + m.cfg.KeyFor("nav.bottom") + " follows"
	}
	lines := []string{m.panelTitle(a, extra), ""}
	body := h - 2
	var text []string
	switch {
	case !m.conv.loaded:
	case m.conv.err != "":
		text = []string{dim.Render(" no conversation: " + m.conv.err), dim.Render(" " + m.cfg.KeyFor("agent.focus") + " opens the pane")}
	case len(m.conv.entries) == 0:
		text = []string{dim.Render(" nothing yet")}
	default:
		var folds []fold
		text, folds = convLines(m.conv.entries, w, m.conv.open)
		start := m.convStart(len(text), body)
		// With the keys in the panel, the lowest subagent line in view is the
		// one enter opens, and it is marked.
		if m.focus == focusPanel {
			if f, ok := markedFold(folds, start, body); ok {
				plain := ansi.Strip(text[f.line])
				text[f.line] = cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
			}
		}
		text = text[start:min(len(text), start+body)]
	}
	return fit(append(lines, text...), w, h)
}

// markedFold is the lowest fold within the body lines from start.
func markedFold(folds []fold, start, body int) (fold, bool) {
	for i := len(folds) - 1; i >= 0; i-- {
		if f := folds[i]; f.line >= start && f.line < start+body {
			return f, true
		}
	}
	return fold{}, false
}

// panelFold is the key of the subagent line enter would toggle, or "".
func (m *Model) panelFold() string {
	if !m.conv.loaded || m.conv.err != "" {
		return ""
	}
	body := m.panelHeight() - 2
	text, folds := convLines(m.conv.entries, m.panelWidth(), m.conv.open)
	if f, ok := markedFold(folds, m.convStart(len(text), body), body); ok {
		return f.key
	}
	return ""
}

// viewPeek is a shell's panel: the last lines of its pane, refreshed each tick.
func (m *Model) viewPeek(a *proto.AgentView, w, h int) string {
	lines := []string{m.panelTitle(a, ""), ""}
	text := strings.Split(strings.TrimRight(m.peek.text, "\n"), "\n")
	if m.peek.text == "" {
		text = nil
	}
	if len(text) > h-2 {
		text = text[len(text)-(h-2):]
	}
	for _, l := range text {
		lines = append(lines, " "+l)
	}
	return fit(lines, w, h)
}

// viewThread is a thread's panel when it has no agent window to speak for it.
func (m *Model) viewThread(th *proto.ThreadView, w, h int) string {
	if th.Planned {
		lines := []string{bold.Render(" "+th.Name) + dim.Render("  "+th.Workspace+"  planned"), ""}
		for _, l := range wrap(th.Prompt, w-2) {
			lines = append(lines, promptSt.Render("> "+l))
		}
		lines = append(lines, "")
		if len(th.Components) > 0 {
			lines = append(lines, " parts     "+strings.Join(th.Components, " "))
		}
		lines = append(lines, dim.Render(" "+m.cfg.KeyFor("agent.enter")+" starts it: its worktrees, its branch, and its agent with this prompt"))
		return fit(lines, w, h)
	}
	lines := []string{
		bold.Render(" "+th.Name) + dim.Render("  "+th.Workspace),
		"",
		" branch    " + th.Branch,
		dim.Render(" " + th.Dir),
	}
	if len(th.Components) > 0 {
		lines = append(lines, " parts     "+strings.Join(th.Components, " "))
	}
	lines = append(lines, "", dim.Render(" no agent window in this thread"))
	return fit(lines, w, h)
}

// viewEnv is the panel for a host: the machine itself.
func (m *Model) viewEnv(e *env, w, h int) string {
	title := " " + e.Name
	if e.state.Host != "" {
		title += "  " + e.state.Host
	}
	if e.Box != nil {
		title += dim.Render("  via ssh " + e.Box.Host)
	} else {
		title += dim.Render("  this machine")
	}
	lines := []string{bold.Render(title), ""}
	if e.Err != "" {
		lines = append(lines, errSt.Render(" "+e.Err))
	}
	windows, agents, threads := 0, 0, 0
	for _, a := range e.state.Agents {
		if a.Lifecycle != model.LifecycleGone {
			windows++
			if isAgent(a) {
				agents++
			}
		}
	}
	for _, th := range e.state.Threads {
		if th.Open() {
			threads++
		}
	}
	lines = append(lines, fmt.Sprintf(" threads   %d", threads), fmt.Sprintf(" windows   %d in %d workspaces, %d running an agent", windows, len(e.state.Workspaces), agents))
	lines = append(lines, "", dim.Render(" Enter folds or unfolds this host in the list"))
	return fit(lines, w, h)
}

// viewWorkspace is the panel for a workspace header.
func (m *Model) viewWorkspace(e *env, wsID string, w, h int) string {
	var ws *model.Workspace
	for i := range e.state.Workspaces {
		if e.state.Workspaces[i].ID == wsID {
			ws = &e.state.Workspaces[i]
		}
	}
	var lines []string
	if ws == nil {
		lines = append(lines, " (gone)")
	} else {
		state := "running"
		if stopped(*ws) {
			state = "stopped"
		}
		lines = append(lines, bold.Render(" "+ws.Name)+dim.Render("  "+ws.Kind+" on "+e.Name+"  "+state), "")
		if ws.Kind == "managed" {
			lines = append(lines, fmt.Sprintf(" state     %s", ws.State), fmt.Sprintf(" container %s", ws.Container))
		} else {
			lines = append(lines, " session   "+ws.Session)
			if ws.Location != "" {
				lines = append(lines, " folder    "+ws.Location)
			}
		}
		n, need, threads := 0, 0, 0
		for _, a := range e.state.Agents {
			if a.WorkspaceID == wsID && a.Lifecycle != model.LifecycleGone {
				n++
				if a.Attention != model.AttentionNone {
					need++
				}
			}
		}
		for _, th := range e.state.Threads {
			if th.WorkspaceID == wsID && th.Open() {
				threads++
			}
		}
		ex := e.state.Extras[wsID]
		lines = append(lines, fmt.Sprintf(" threads   %d", threads), fmt.Sprintf(" windows   %d (%d need you)", n, need), fmt.Sprintf(" servers   %d", len(ex.Services)), fmt.Sprintf(" tunnels   %d", len(ex.Tunnels)))
	}
	hint := " Enter or " + m.keysFor("host.toggle") + " folds or unfolds this workspace; a line at the prompt starts a thread here"
	if ws != nil && stopped(*ws) {
		hint = " Enter starts this workspace again; Enter on one of its threads starts it and resumes that thread's agent"
	}
	lines = append(lines, "", dim.Render(hint))
	return fit(lines, w, h)
}

// viewItem is the panel for a server or tunnel.
func (m *Model) viewItem(it *item, w, h int) string {
	var lines []string
	switch it.kind {
	case "server":
		svc := it.service
		lines = append(lines, bold.Render(fmt.Sprintf(" %s  server on :%d", it.wsName, svc.Port)))
		if svc.Proc != "" {
			lines = append(lines, fmt.Sprintf(" process   %s (pid %d)", svc.Proc, svc.PID))
		}
		if svc.Bind != "" {
			lines = append(lines, dim.Render(" bound to  "+svc.Bind))
		}
		if svc.HostPort > 0 {
			lines = append(lines, fmt.Sprintf(" on box    127.0.0.1:%d (docker maps it)", svc.HostPort))
			lines = append(lines, dim.Render(fmt.Sprintf(" from here ssh -N -L %d:localhost:%d BOX, or bin/egdir-remote tunnel %s", svc.Port, svc.HostPort, it.wsName)))
		} else if it.ws == "main" {
			lines = append(lines, dim.Render(fmt.Sprintf(" from here ssh -N -L %d:localhost:%d BOX", svc.Port, svc.Port)))
		}
	case "tunnel":
		tn := it.tunnel
		lines = append(lines, bold.Render(" "+it.wsName+"  tunnel"), " command   "+tn.Command, fmt.Sprintf(" pid       %d", tn.PID))
		if len(tn.Ports) > 0 {
			lines = append(lines, fmt.Sprintf(" ports     %v", tn.Ports))
		}
	case "service":
		s := it.own
		owner := it.wsName + "'s"
		if it.thread != "" {
			owner = "thread " + it.thread + "'s own"
		}
		lines = append(lines, bold.Render(fmt.Sprintf(" %s  service on :%d", itemLabel(it), s.Port)), " "+owner+" copy of "+s.Component, " window    "+s.Window)
		switch {
		case s.Ready:
			lines = append(lines, " ready     answers")
		case s.Failed:
			lines = append(lines, " ready     stopped answering: the thread is failed")
		default:
			lines = append(lines, " ready     not answering")
		}
		if s.Window != "" && !it.managed {
			lines = append(lines, dim.Render(" enter attaches to its window, which is its log"))
		}
	}
	if ts := m.rowTunnel(it); ts != nil && ts.open != nil {
		lines = append(lines, fmt.Sprintf(" tunnel    localhost:%d here (%s closes it)", ts.open.local, m.cfg.KeyFor("service.tunnel")))
	} else if ok, _ := canTunnel(m); ok && (it.kind == "service" || it.kind == "server") {
		lines = append(lines, dim.Render(" "+m.cfg.KeyFor("service.tunnel")+" tunnels it here with ssh -L"))
	}
	if it.kind != "service" {
		lines = append(lines, "", dim.Render(" observed, not managed: eg lists what is listening and what forwards; it does not start or stop these yet"))
	}
	return fit(lines, w, h)
}

// askLines is the card above the prompt while the target has an ask open:
// a permission ask with its tool, argument, and answers; any other ask as
// one line that says where it is answered.
func (m *Model) askLines(w int) []string {
	if m.mode != modeNav {
		return nil
	}
	a := m.target()
	if a == nil {
		return nil
	}
	ask := a.Ask
	if ask == nil {
		if th := m.selectedThread(); th != nil {
			ask = th.Ask
		}
	}
	if ask == nil {
		return nil
	}
	cut := func(s string) string { return ansi.Truncate(s, w, "…") }
	if ask.Kind == "permission" {
		lines := []string{cut(attnSt.Render(" ◆ " + a.Name + " asks to run " + ask.Tool))}
		if in := strings.Join(strings.Fields(ask.Input), " "); in != "" {
			lines = append(lines, cut("   "+in))
		}
		lines = append(lines, cut("   "+bold.Render("1")+" allow   "+bold.Render("2")+" allow always   "+bold.Render("3")+" deny"+dim.Render("   y / n too")))
		return lines
	}
	msg := strings.Join(strings.Fields(ask.Message), " ")
	if msg == "" {
		msg = "is waiting for an answer"
	}
	return []string{cut(attnSt.Render(" ◆ "+a.Name+"  ") + msg + dim.Render("   enter to answer in the pane"))}
}

// attentionWhy says what an attention kind means without claiming more than
// the agent reported.
func attentionWhy(a model.Attention) string {
	switch a {
	case model.AttentionWaiting:
		return "waiting for input: a question, a permission ask, or a dialog"
	case model.AttentionFailed:
		return "failed: the process left mid-turn or reported an error"
	case model.AttentionCompleted:
		return "a turn finished since you last looked"
	case model.AttentionExited:
		return "the process exited; the window shows a shell or its last screen"
	}
	return string(a)
}

func (m *Model) viewPalette(h int) string {
	var b strings.Builder
	b.WriteString(" " + m.input.View() + "\n")
	b.WriteString(dim.Render(" "+strings.Repeat("─", max(0, m.width-2))) + "\n")
	// The description takes the width the keys and the id leave it; it is
	// cut only when the terminal is too narrow for all three.
	idW := 0
	for _, a := range m.palette {
		idW = max(idW, ansi.StringWidth(a.ID))
	}
	titleW := max(20, m.width-1-15-idW-1)
	shown := 0
	for i, a := range m.palette {
		if shown >= h-2 {
			break
		}
		ok, why := a.Enabled(m)
		keys := m.keysFor(a.ID)
		title := ansi.Truncate(a.Title, titleW, "…")
		line := fmt.Sprintf(" %-*s %-14s %s", titleW, title, dim.Render(keys), dim.Render(a.ID))
		if !ok {
			line = dim.Render(fmt.Sprintf(" %-*s %-14s %s", titleW, title, keys, "("+why+")"))
		}
		if i == m.paletteIdx {
			plain := ansi.Strip(line)
			line = cursorSt.Render(plain + strings.Repeat(" ", max(0, m.width-ansi.StringWidth(plain))))
		}
		b.WriteString(ansi.Truncate(line, m.width, "…") + "\n")
		shown++
	}
	for shown < h-2 {
		b.WriteString("\n")
		shown++
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *Model) viewHelp(h int) string {
	ids := make([]string, 0, len(m.cfg.Keys))
	titles := map[string]string{}
	for _, a := range m.actions() {
		titles[a.ID] = a.Title
		ids = append(ids, a.ID)
	}
	idW := 0
	for _, id := range ids {
		idW = max(idW, ansi.StringWidth(id))
	}
	titleW := max(20, m.width-1-17-idW-1)
	var b strings.Builder
	b.WriteString(bold.Render(" keys") + dim.Render("  (edit [keys] in "+config.Path()+")") + "\n\n")
	for _, id := range ids {
		b.WriteString(fmt.Sprintf(" %-16s %-*s %s\n", m.keysFor(id), titleW, ansi.Truncate(titles[id], titleW, "…"), dim.Render(id)))
	}
	b.WriteString("\n" + bold.Render(" the prompt") + "\n")
	b.WriteString(" " + m.keysFor("prompt.focus") + " focuses it. What Enter does depends on the line and the selection:\n")
	b.WriteString("   a folder (/… or ~/…) or a git URL (git@…, https://…, or ending in .git) makes a workspace named after it, on the selected row's host, else this machine\n")
	b.WriteString("   text with an agent or a thread selected goes to that agent; with a workspace or one of its windows selected it starts a thread there, named from its first three words\n")
	b.WriteString("   a line starting with : runs a command, the same ones the palette lists\n")
	b.WriteString(" esc clears the line, then returns to the list; up and down pick another target without leaving the line, and up past the first row selects nothing\n")
	b.WriteString("\n" + bold.Render(" the conversation") + "\n")
	b.WriteString(" " + m.keysFor("panel.focus") + " moves the keys to the panel, " + m.keysFor("list.focus") + " brings them back; there j k ctrl+d ctrl+u G and g g scroll, and scrolling up stops the following until G\n")
	b.WriteString(" a permission ask is answered with 1 2 3 or y n; any other ask with Enter, which attaches to the pane\n")
	b.WriteString("\n" + bold.Render(" inside an agent (attached)") + "\n")
	if e := m.env(); e != nil && e.Box != nil {
		b.WriteString(" prefix+" + m.cfg.Tmux.ReturnKey + " in your own tmux, bound to `eg back`, or the box's prefix+d: back to this overview\n")
	} else {
		b.WriteString(" prefix+" + m.cfg.Tmux.ReturnKey + "          back to this overview (runs `eg back`)\n")
	}
	b.WriteString(dim.Render(" the agent's own keys work as usual; eg is not in the way") + "\n\n")
	b.WriteString(bold.Render(" states") + "\n")
	b.WriteString(" " + colors[model.ActivityWorking].Render("● working") + "  " + colors[model.ActivityWaiting].Render("◆ waiting") + "  " +
		colors[model.ActivityIdle].Render("○ idle") + "  " + colors[model.ActivityFailed].Render("✕ failed") + "  " + dim.Render("$ shell  · done/exited/gone") + "\n")
	b.WriteString(dim.Render(" ? = reported long ago (not refreshed)   ~ = inferred from tmux, not reported by the agent   ! = needs you") + "\n")
	lines := strings.Split(b.String(), "\n")
	for len(lines) < h {
		lines = append(lines, "")
	}
	return strings.Join(lines[:h], "\n")
}

func (m *Model) viewFooter() string {
	switch m.mode {
	case modeFilter, modePrompt:
		return " " + m.input.View()
	case modePalette:
		return dim.Render(" enter runs, esc closes")
	case modeHelp:
		return dim.Render(" esc closes help")
	}
	// Two keys, always: every other key is learned from ?. A fresh flash
	// follows them.
	hint := func(id, label string) string {
		return bold.Render(m.cfg.KeyFor(id)) + dim.Render(" "+label)
	}
	keys := " " + hint("help.toggle", "help") + "  " + hint("app.quit", "quit")
	if !m.flashing() {
		return keys
	}
	room := m.width - ansi.StringWidth(keys) - 3
	flash := ansi.Truncate(m.flash, max(0, room), "…")
	if strings.HasPrefix(m.flash, "error") {
		flash = errSt.Render(flash)
	}
	return keys + "   " + flash
}
