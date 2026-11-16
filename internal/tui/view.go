package tui

import (
	"fmt"
	"sort"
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
// there: the footer names ? and q, the keys that matter for the selected
// row, and a fresh flash in their place. The header is
// what needs you, and is not there when nothing does; an ask card sits above
// the prompt while the selected agent has one open, and under it the error
// block, until the next key.

func (m *Model) flashing() bool { return m.flash != "" && time.Since(m.flashAt) < 6*time.Second }

func (m *Model) showHeader() bool { return m.headerText() != "" }

func (m *Model) showFooter() bool { return true }

func (m *Model) bodyTop() int {
	if m.showHeader() {
		return 2 // the header and a blank line under it
	}
	return 0
}

// bodyHeight is what the list and panel get once the lines that exist are taken.
func (m *Model) bodyHeight() int {
	h := m.height - 1 - m.bodyTop() - len(m.askLines(m.width)) - len(m.errLines(m.width)) - len(m.questionLines(m.width))
	if m.showFooter() {
		h -= 2 // the footer and a blank line above it
	}
	return max(0, h)
}

func (m *Model) inBody(y int) bool { return y >= m.bodyTop() && y < m.bodyTop()+m.bodyHeight() }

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
	parts = append(parts, m.errLines(m.width)...)
	parts = append(parts, m.questionLines(m.width)...)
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

// headerText is what needs you, "1 needs you · 1 to review", and the
// filter a person set; "" when there is none of it. No counts of agents
// or windows, no clock: the column is read a hundred times a day.
func (m *Model) headerText() string {
	var parts []string
	switch n := m.attentionCount(); {
	case n == 1:
		parts = append(parts, attnSt.Render("1 needs you"))
	case n > 1:
		parts = append(parts, attnSt.Render(fmt.Sprintf("%d need you", n)))
	}
	if r := len(m.reviewHits()); r > 0 {
		parts = append(parts, bold.Render(fmt.Sprintf("%d to review", r)))
	}
	if m.attentionOnly {
		parts = append(parts, dim.Render("only what needs you"))
	}
	if m.filter != "" {
		parts = append(parts, dim.Render("/"+m.filter))
	}
	return strings.Join(parts, dim.Render(" · "))
}

func (m *Model) viewHeader() string {
	return ansi.Truncate(" "+m.headerText(), m.width, "…")
}

// viewPrompt is the prompt line. Its prompt says what Enter does when that
// matters: the selected agent or thread the line goes to, the workspace a
// thread starts in, or a bare > when nothing is selected. A line too long
// for the pane opens in the editor popup.
func (m *Model) viewPrompt() string {
	m.line.Prompt = m.promptText()
	return ansi.Truncate(m.line.View(), m.width, "")
}

// promptText says what the line goes to.
func (m *Model) promptText() string {
	p := "> "
	switch {
	case m.selectedThread() != nil:
		th := m.selectedThread()
		p = th.Name + " > "
		if ws := m.selectedWorkspace(); ws != nil && stopped(*ws) {
			p = th.Name + " (stopped) > "
		} else if m.target() == nil && !th.Planned {
			p = "new agent in " + th.Name + " > "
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
	return p
}

// viewMain is the list: eg's pane holds nothing else. What an agent is
// doing is its own pane, pulled beside this one.
func (m *Model) viewMain(h int) string {
	if len(m.rows) == 0 && m.filter == "" && !m.attentionOnly {
		return fit(nil, m.width, h)
	}
	return fit(strings.Split(m.viewList(m.listWidth(), h), "\n"), m.width, h)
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
		case r.group != "":
			lines = append(lines, m.renderGroup(r, cw, i == m.cursor))
		case r.detail != "":
			lines = append(lines, renderDetail(r, cw))
		case r.thread != nil && m.byState:
			lines = append(lines, m.renderCard(r, cw, i == m.cursor))
		case r.thread != nil:
			lines = append(lines, m.renderThread(r, cw, i == m.cursor))
		case r.agent != nil:
			lines = append(lines, m.renderAgent(r.env, r.agent, cw, i == m.cursor, r.indent))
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
	switch strings.TrimSuffix(state, "!") {
	case string(model.ActivityWorking), string(model.ActivityIdle), string(model.ActivityDone), string(model.ActivityInterrupted):
		state = strings.TrimPrefix(state, strings.TrimSuffix(state, "!")) // only waiting and failed are words
	}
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
	// A thread is a level, like a workspace: its glyph is the fold arrow,
	// and the windows beneath it carry the state glyphs. Folded, the arrow
	// takes the rolled-up state's colour, since those rows are hidden.
	st, glyph := dim, "▾"
	if r.header == "folded" {
		glyph = "▸"
		if glyphs[th.Activity] != "" {
			st = colors[th.Activity]
		}
	}
	mark := " "
	if th.Attention != model.AttentionNone && r.header == "folded" {
		mark = "!" // unfolded, the agent row beneath carries it
	}
	what := threadWhat(th)
	if th.Planned {
		st, glyph = dim, "◌"
	}
	if th.Review {
		mark = "»"
	}
	age := ""
	if !th.CreatedAt.IsZero() {
		age = model.FormatAge(time.Since(th.CreatedAt))
	}
	name := th.Name
	if len(th.PRs) > 0 {
		name += " ↗"
	}
	if r.header == "folded" {
		count := fmt.Sprintf("%d windows", th.Agents)
		if th.Agents == 1 {
			count = "1 window"
		}
		if what == "" {
			what = count
		}
	}
	if r.dim {
		mark, what, st = " ", "", dim
	}
	const ageW = 3
	nameW := min(ansi.StringWidth(name), max(8, w-5-1-ageW-1-8))
	name = ansi.Truncate(name, nameW, "…")
	whatW := max(0, w-5-nameW-1-ageW-1)
	whatCol := fmt.Sprintf("%-*s", whatW, ansi.Truncate(what, whatW, "…"))
	ageCol := fmt.Sprintf("%*s", ageW, age)
	lead := " "
	if r.header == "folded" {
		lead = m.deskLead(m.threadAgent(r.env, th)) // its agent's row is hidden; the bar is here
	}
	plain := lead + mark + " " + glyph + " " + name + " " + whatCol + " " + ageCol
	if selected {
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	if r.dim {
		return dim.Render(plain)
	}
	if mark == "!" {
		mark = attnSt.Render(mark)
	}
	return dim.Render(lead) + mark + " " + st.Render(glyph) + " " + bold.Render(name) + " " + st.Render(whatCol) + " " + dim.Render(ageCol)
}

// threadWhat is what a thread's row says beside its name: the ask or the
// waiting message, review or held, the plan's prompt, or a word for
// waiting and failed. The glyph carries working and idle.
func threadWhat(th *proto.ThreadView) string {
	what := ""
	if th.Activity == model.ActivityWaiting || th.Activity == model.ActivityFailed {
		what = string(th.Activity)
	}
	if th.Planned {
		what = th.Prompt
	}
	if th.Review {
		what = "review"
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
	return strings.Join(strings.Fields(what), " ")
}

// isShellName says whether a window name is just a shell program's name, which
// is what tmux gives a window nobody named.
func isShellName(name string) bool {
	switch name {
	case "zsh", "bash", "sh", "fish", "dash", "ksh", "nu", "-zsh", "-bash":
		return true
	}
	return false
}

// underThread is what a window of thread is, from its name: the part after
// "<thread>/", with a number the name ends in apart from it, so
// desk-K/claude-2 is "claude 2". A name that is not the thread's, as one
// from before windows were named for what they are, is not.
func underThread(name, thread string) (string, bool) {
	what, ok := strings.CutPrefix(name, thread+"/")
	if thread == "" || !ok || what == "" {
		return "", false
	}
	if i := strings.LastIndexByte(what, '-'); i > 0 && i < len(what)-1 && strings.Trim(what[i+1:], "0123456789") == "" {
		what = what[:i] + " " + what[i+1:]
	}
	return what, true
}

// threadName is the name of the thread with this id on the host, or "".
func threadName(e *env, id string) string {
	if e == nil || id == "" {
		return ""
	}
	for _, t := range e.state.Threads {
		if t.ID == id {
			return t.Name
		}
	}
	return ""
}

func (m *Model) renderAgent(e *env, a *proto.AgentView, w int, selected bool, indent bool) string {
	// The glyph carries working and idle; a word appears only for waiting
	// and failed. A server shows the port it listens on.
	st, glyph, state := colors[a.Activity], glyphs[a.Activity], ""
	switch {
	case a.Activity == model.ActivityFailed:
		state, glyph, st = "failed", "✕", colors[model.ActivityFailed]
	case a.Lifecycle == model.LifecycleShell:
		glyph, st = "$", dim
	case a.Lifecycle != model.LifecycleLive:
		glyph, st = "·", dim
	case len(a.Serving) > 0 && (a.Activity == model.ActivityUnknown || a.Observation.Source != model.SourceHook):
		state, glyph, st = fmt.Sprintf(":%d", a.Serving[0]), "⇄", headerSt
	case a.Activity == model.ActivityWaiting:
		state = "waiting"
	case a.Activity == model.ActivityUnknown || glyph == "":
		glyph, st = "·", dim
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
	pad := ""
	if indent {
		pad = "  "
	}
	// Columns: " ! g name… state age" with the name taking what is left.
	const stateW, ageW = 8, 3
	nameW := max(6, w-len(pad)-5-1-stateW-1-ageW)
	shown := a.Name
	if a.Lifecycle == model.LifecycleShell && isShellName(shown) {
		shown = "shell" // a window tmux named after its program, not a name anyone chose
	}
	// Under its thread, a window is <thread>/<what> and reads as the part
	// after the slash: claude, claude 2, shell.
	if what, ok := underThread(a.Name, threadName(e, a.ThreadID)); ok {
		shown = what
	}
	name := ansi.Truncate(shown, nameW, "…")
	name += strings.Repeat(" ", nameW-ansi.StringWidth(name))
	stateCol := fmt.Sprintf("%-*s", stateW, ansi.Truncate(state, stateW, ""))
	ageCol := fmt.Sprintf("%*s", ageW, age)
	lead := m.deskLead(a) // a bar marks a pane on the desk, beside eg
	if selected {
		plain := pad + lead + mark + " " + glyph + " " + name + " " + stateCol + " " + ageCol
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	if mark == "!" {
		mark = attnSt.Render(mark)
	}
	return pad + dim.Render(lead) + mark + " " + st.Render(glyph) + " " + name + " " + st.Render(stateCol) + " " + dim.Render(ageCol)
}

// renderEnv draws a host's row: its name, one word, shown only when there
// are two hosts. Unreachable, it is dim.
func (m *Model) renderEnv(e *env, w int, selected bool) string {
	arrow := "▾"
	if e.collapsed {
		arrow = "▸"
	}
	label := ansi.Truncate(arrow+" "+e.Name, w, "…")
	if selected {
		return cursorSt.Render(label + strings.Repeat(" ", max(0, w-ansi.StringWidth(label))))
	}
	if e.Err != "" {
		return dim.Render(label)
	}
	return bold.Render(label)
}

// renderItem draws a server or tunnel row.
func (m *Model) renderItem(it *item, w int, selected bool) string {
	// A service or server is "pad ⇄ name  right": the right side (port,
	// ready mark, and the tunnel's local port) is laid out first, so a narrow
	// list cuts the name, never the port.
	pad, name, right := "   ", "", ""
	switch it.kind {
	case "shells", "listening":
		arrow, label := "▸", fmt.Sprintf("%d shells", it.count)
		if it.open {
			arrow = "▾"
		}
		if it.kind == "listening" {
			label = fmt.Sprintf("%d listening", it.count)
		}
		lead := "   " // the arrow sits in the glyph column of the rows it stands for
		if it.thread != "" {
			lead = "     "
		}
		plain := ansi.Truncate(lead+arrow+" "+label, w, "…")
		if selected {
			return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
		}
		return dim.Render(plain)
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
	paged := m.paged
	if paged == nil {
		paged = m.helpLines
	}
	lines := paged(m.width)
	for len(lines) < h {
		lines = append(lines, "")
	}
	return strings.Join(lines[:h], "\n")
}

// helpLines is help laid out for a width: the keys that apply now, the
// prompt, the desk, and the states.
func (m *Model) helpLines(width int) []string {
	// Only the keys that apply to what is selected now; the rest appear
	// when their row is selected, and the palette lists them all.
	ids := make([]string, 0, len(m.cfg.Keys))
	titles := map[string]string{}
	elsewhere := 0
	for _, a := range m.actions() {
		if ok, _ := a.Enabled(m); !ok {
			elsewhere++
			continue
		}
		titles[a.ID] = a.Title
		ids = append(ids, a.ID)
	}
	idW := 0
	for _, id := range ids {
		idW = max(idW, ansi.StringWidth(id))
	}
	titleW := max(20, width-1-17-idW-1)
	var b strings.Builder
	b.WriteString(bold.Render(" keys") + dim.Render("  (edit [keys] in "+config.Path()+")") + "\n\n")
	for _, id := range ids {
		b.WriteString(fmt.Sprintf(" %-16s %-*s %s\n", m.keysFor(id), titleW, ansi.Truncate(titles[id], titleW, "…"), dim.Render(id)))
	}
	if elsewhere > 0 {
		b.WriteString(dim.Render(fmt.Sprintf(" %d more apply to other rows; : lists every command", elsewhere)) + "\n")
	}
	b.WriteString("\n" + bold.Render(" the list") + "\n")
	b.WriteString(" host › workspace › thread › its windows, each one step in. ▾ and ▸ fold a host, a workspace, or a thread; a folded thread's arrow takes its agents' state\n")
	b.WriteString(" ● an agent, coloured by its state (· not yet reported, ✕ failed); $ a shell; ⇄ a service, with its port; ◌ a planned thread; ! needs you; » to review\n")
	b.WriteString("\n" + bold.Render(" the prompt") + "\n")
	b.WriteString(" " + m.keysFor("prompt.focus") + " focuses it. What Enter does depends on the line and the selection:\n")
	b.WriteString("   a folder (/… or ~/…) or a git URL (git@…, https://…, or ending in .git) makes a workspace named after it, on the selected row's host, else this machine\n")
	b.WriteString("   text with an agent or a thread selected goes to that agent, or on a thread with no agent launches one with it; with a workspace or one of its windows selected it starts a thread there, named from its first three words\n")
	b.WriteString("   a line starting with : runs a command, the same ones the palette lists\n")
	b.WriteString(" an error stays above the prompt until the next key; :messages lists the last twenty errors and flashes\n")
	b.WriteString(" esc clears the line, then returns to the list; up and down pick another target without leaving the line, and up past the first row selects nothing\n")
	b.WriteString("\n" + bold.Render(" the desk") + "\n")
	b.WriteString(" " + m.keysFor("agent.enter") + " puts the keys in the pane beside eg; the pane follows the cursor when it rests on an agent or shell; " + m.keysFor("desk.pull") + " pins a pane so it stays, " + m.keysFor("desk.release") + " gives one back to its window\n")
	b.WriteString(" a permission ask is answered here with 1 2 3 or y n; any other ask in the agent's pane\n")
	b.WriteString(" eg log AGENT and eg thread log THREAD print a conversation in a shell\n")
	b.WriteString("\n" + bold.Render(" inside an agent's pane") + "\n")
	b.WriteString(" prefix+" + m.cfg.Tmux.ReturnKey + "          back to eg's pane (runs `eg back`; on a laptop, bind it in your own tmux)\n")
	b.WriteString(dim.Render(" the agent's own keys work as usual; eg is not in the way") + "\n\n")
	b.WriteString(bold.Render(" states") + "\n")
	b.WriteString(" " + colors[model.ActivityWorking].Render("● working") + "  " + colors[model.ActivityWaiting].Render("◆ waiting") + "  " +
		colors[model.ActivityIdle].Render("○ idle") + "  " + colors[model.ActivityFailed].Render("✕ failed") + "  " + dim.Render("$ shell  · done/exited/gone") + "\n")
	b.WriteString(dim.Render(" ? = reported long ago (not refreshed)   ~ = inferred from tmux, not reported by the agent   ! = needs you") + "\n")
	var out []string
	for _, l := range strings.Split(strings.TrimRight(b.String(), "\n"), "\n") {
		// Prose wraps to the width, its later lines indented under the first.
		indent := len(l) - len(strings.TrimLeft(l, " "))
		for i, w := range strings.Split(ansi.Wrap(l, max(20, width-1-indent-2), ""), "\n") {
			if i > 0 {
				w = strings.Repeat(" ", indent+2) + strings.TrimLeft(w, " ")
			}
			out = append(out, w)
		}
	}
	return out
}

// questionLines is a prompt's question and its hint, wrapped, when they
// do not fit on the line the answer is typed on; nil when they do.
func (m *Model) questionLines(w int) []string {
	if m.mode != modePrompt || 1+ansi.StringWidth(m.input.Prompt+m.input.Placeholder) <= w {
		return nil
	}
	text := strings.TrimSpace(m.input.Prompt)
	if m.input.Placeholder != "" && m.input.Value() == "" {
		text += " " + dim.Render("("+m.input.Placeholder+")")
	}
	lines := strings.Split(ansi.Wrap(text, max(10, w-1), ""), "\n")
	for i, l := range lines {
		lines[i] = " " + l
	}
	return lines
}

func (m *Model) viewFooter() string {
	switch m.mode {
	case modeFilter, modePrompt:
		if m.questionLines(m.width) != nil {
			// The question is on the lines above; the line keeps only the answer.
			prompt, hint := m.input.Prompt, m.input.Placeholder
			m.input.Prompt, m.input.Placeholder = "> ", ""
			defer func() { m.input.Prompt, m.input.Placeholder = prompt, hint }()
		}
		return " " + m.input.View()
	case modePalette:
		return dim.Render(" enter runs, esc closes")
	case modeHelp:
		return dim.Render(" esc closes help")
	}
	// ? and q, always, and while no flash wants the room the keys that
	// matter for the selected row.
	hint := func(key, label string) string { return bold.Render(key) + dim.Render(" "+label) }
	keys := " " + hint(m.cfg.KeyFor("help.toggle"), "help") + "  " + hint(m.cfg.KeyFor("app.quit"), "quit")
	if m.pendingKey != "" {
		return ansi.Truncate(m.viewPending(), m.width, "…")
	}
	if !m.flashing() {
		for _, h := range m.footerHints() {
			more := "  " + hint(m.cfg.KeyFor(h.id), h.label)
			if ansi.StringWidth(keys+more) > m.width {
				break
			}
			keys += more
		}
		return keys
	}
	room := m.width - ansi.StringWidth(keys) - 3
	return keys + "   " + ansi.Truncate(m.flash, max(0, room), "…")
}

// footerActions are the actions the footer may name, in the order they
// matter on a row, each with its one word.
var footerActions = []struct{ id, label string }{
	{"agent.enter", "open"},
	{"thread.diff", "diff"},
	{"desk.release", "release"},
	{"desk.pull", "pull"},
	{"agent.resume", "resume"},
	{"thread.shell", "shell"},
	{"thread.launch", "agent"},
	{"service.tunnel", "tunnel"},
	{"agent.focus", "attach"},
	{"thread.new", "thread"},
	{"shell.new", "shell"},
}

// footerHints are up to three of those for the selected row, by help's
// rule: the action applies now and a key reaches it here. Only when the
// list has the keys; at the prompt they are text.
func (m *Model) footerHints() (out []struct{ id, label string }) {
	if m.mode != modeNav || m.focus != focusList || m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	actions := map[string]Action{}
	for _, a := range m.actions() {
		actions[a.ID] = a
	}
	for _, h := range footerActions {
		a, known := actions[h.id]
		key := m.cfg.KeyFor(h.id)
		if !known || key == "" || m.keyAction(m.keys[key]) != h.id {
			continue
		}
		if ok, _ := a.Enabled(m); !ok {
			continue
		}
		if out = append(out, h); len(out) == 3 {
			break
		}
	}
	return out
}

// viewPending is the footer while a key waits for its second: the prefix,
// then each key that may follow it and what that key does.
func (m *Model) viewPending() string {
	titles := map[string]string{}
	for _, a := range m.actions() {
		titles[a.ID] = a.Title
	}
	var next []string
	for id, keys := range m.cfg.Keys {
		for _, bound := range keys {
			rest, ok := strings.CutPrefix(bound, m.pendingKey+" ")
			if !ok {
				continue
			}
			next = append(next, bold.Render(rest)+dim.Render(" "+strings.ToLower(shortTitle(titles[id]))))
		}
	}
	sort.Strings(next)
	return " " + bold.Render(m.pendingKey) + dim.Render(" … ") + strings.Join(next, "  ") + dim.Render("   esc")
}
