package tui

// The list by state: an alternative to host > workspace > thread. Threads
// fall into three groups, what needs you, what is working, and what has
// settled (folded behind its count), each a card of two lines: the
// thread and its state, then its workspace and host. A card's windows are
// not rows; the selected card's are in a context card at the foot of the
// list, with its branch, host, and services. Enter or z on a card opens
// its windows beneath it. L switches; [tmux] sidebar = "state" starts here.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

const (
	groupNeeds   = "needs you"
	groupWorking = "working"
	groupSettled = "settled"
)

// groupOpen says whether a group's members are shown. Settled starts
// folded; the others start open.
func (m *Model) groupOpen(g string) bool {
	if g == groupSettled {
		return m.opened["group:"+g]
	}
	return !m.folded["group:"+g]
}

func (m *Model) toggleGroup(g string) {
	if m.opened == nil {
		m.opened = map[string]bool{}
	}
	if m.folded == nil {
		m.folded = map[string]bool{}
	}
	if g == groupSettled {
		m.opened["group:"+g] = !m.opened["group:"+g]
	} else {
		m.folded["group:"+g] = !m.folded["group:"+g]
	}
	m.rebuild()
}

func cardKey(r row) string { return "card:" + r.env.Name + "/" + r.thread.ID }

func (m *Model) toggleCard(r row) {
	if m.opened == nil {
		m.opened = map[string]bool{}
	}
	m.opened[cardKey(r)] = !m.opened[cardKey(r)]
	m.rebuild()
}

// stateRows is every host's threads, and the windows outside any thread,
// in the three groups. A workspace with nothing open in it is a settled
// row of its own, so a thread can still be started there.
func (m *Model) stateRows(q string) []row {
	type unit struct {
		at   time.Time
		rows []row
	}
	groups := map[string][]unit{}
	put := func(g string, at time.Time, rows ...row) { groups[g] = append(groups[g], unit{at, rows}) }
	many := len(m.envs) >= 2
	for _, e := range m.envs {
		if e.Err != "" && len(e.state.Workspaces) == 0 {
			put(groupSettled, time.Time{}, row{env: e, note: e.Name + ": " + e.Err})
			continue
		}
		for _, w := range e.state.Workspaces {
			body, _, _ := m.workspaceRows(e, w, q)
			if len(body) == 0 {
				if q == "" && !m.attentionOnly {
					put(groupSettled, time.Time{}, m.workspaceHeader(e, w, model.ActivityUnknown, false, false))
				}
				continue
			}
			// workspaceRows lays a thread out with its windows beneath it;
			// a card takes the thread and, opened, those windows.
			for i := 0; i < len(body); i++ {
				r := body[i]
				if r.thread == nil {
					if r.agent != nil && !r.indent {
						put(agentGroup(r.agent), r.agent.CreatedAt, r)
					}
					continue // a workspace's own services, listeners, and tunnels are its business, not a thread's
				}
				th := r.thread
				r.header = "" // a card is never folded the old way
				detail := w.Name
				if th.Branch != "" && th.Branch != th.Name {
					detail += " · " + th.Branch
				}
				if many {
					detail += " · " + e.Name
				}
				if len(th.PRs) > 0 {
					detail += " · ↗"
				}
				card := []row{r, {env: e, detail: detail}}
				open := m.opened[cardKey(r)]
				for i+1 < len(body) && body[i+1].indent {
					i++
					if open {
						card = append(card, body[i])
					}
				}
				put(threadGroup(th), th.CreatedAt, card...)
			}
		}
	}
	var rows []row
	for _, g := range []string{groupNeeds, groupWorking, groupSettled} {
		us := groups[g]
		if len(us) == 0 {
			continue
		}
		sort.SliceStable(us, func(i, j int) bool { return us[i].at.Before(us[j].at) })
		rows = append(rows, row{group: g, count: len(us)})
		if !m.groupOpen(g) && q == "" {
			continue
		}
		for _, u := range us {
			rows = append(rows, u.rows...)
		}
	}
	return rows
}

func threadGroup(th *proto.ThreadView) string {
	switch {
	case th.Attention != model.AttentionNone || th.Review:
		return groupNeeds
	case th.Activity == model.ActivityWorking:
		return groupWorking
	}
	return groupSettled
}

func agentGroup(a *proto.AgentView) string {
	switch {
	case a.Attention != model.AttentionNone:
		return groupNeeds
	case a.Lifecycle == model.LifecycleLive && a.Activity == model.ActivityWorking:
		return groupWorking
	}
	return groupSettled
}

// renderGroup is a group's heading: its name and how many it holds.
func (m *Model) renderGroup(r row, w int, selected bool) string {
	label := r.group
	if !m.groupOpen(r.group) {
		label += " ›"
	}
	count := fmt.Sprint(r.count)
	plain := " " + label + strings.Repeat(" ", max(1, w-1-ansi.StringWidth(label)-len(count))) + count
	if selected {
		return cursorSt.Render(ansi.Truncate(plain, w, ""))
	}
	return dim.Render(plain)
}

// renderCard is a card's first line: the state's glyph, the thread, and
// what it waits on or how old it is.
func (m *Model) renderCard(r row, w int, selected bool) string {
	th := r.thread
	st, glyph := colors[th.Activity], glyphs[th.Activity]
	if glyph == "" || th.Activity == model.ActivityUnknown {
		st, glyph = dim, "·"
	}
	mark := " "
	if th.Attention != model.AttentionNone {
		mark = "!"
	}
	what := threadWhat(th)
	if th.Planned {
		st, glyph = dim, "◌"
	}
	if th.Review {
		mark = "»"
	}
	right := ""
	if !th.CreatedAt.IsZero() {
		right = model.FormatAge(time.Since(th.CreatedAt))
	}
	if what != "" {
		right = what
	}
	lead := m.deskLead(m.threadAgent(r.env, th))
	name := th.Name
	rightW := min(ansi.StringWidth(right), max(3, w/2))
	right = ansi.Truncate(right, rightW, "…")
	nameW := max(4, w-5-1-rightW)
	name = ansi.Truncate(name, nameW, "…")
	gap := strings.Repeat(" ", max(1, w-5-ansi.StringWidth(name)-rightW))
	plain := lead + mark + " " + glyph + " " + name + gap + right
	if selected {
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	if r.dim {
		return dim.Render(plain)
	}
	if mark == "!" {
		mark = attnSt.Render(mark)
	}
	rs := dim
	if what != "" {
		rs = st
	}
	return dim.Render(lead) + mark + " " + st.Render(glyph) + " " + bold.Render(name) + gap + rs.Render(right)
}

// renderDetail is a card's second line, under the thread's name.
func renderDetail(r row, w int) string {
	return dim.Render(ansi.Truncate("     "+r.detail, w, "…"))
}

// cardLines is the context card for the selected thread, drawn at the
// foot of the list: its branch and host, its windows, and its services.
// Nothing when the list is by place, nothing is selected, or the card is
// opened in the list already.
func (m *Model) cardLines(w int) []string {
	if !m.byState || m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	r := m.rows[m.cursor]
	if r.thread == nil || m.opened[cardKey(r)] {
		return nil
	}
	e, th := r.env, r.thread
	where := th.Branch
	if where == "" {
		where = th.Name
	}
	lines := []string{dim.Render(strings.Repeat("─", max(0, w))), dim.Render(ansi.Truncate(" "+where+" · "+e.Name, w, "…"))}
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.ThreadID == th.ID && a.Lifecycle != model.LifecycleGone {
			lines = append(lines, m.renderAgent(e, a, w, false, false))
		}
	}
	for _, ws := range e.state.Workspaces {
		if ws.ID != th.WorkspaceID {
			continue
		}
		for _, s := range ws.Services {
			if s.ThreadID == th.ID {
				lines = append(lines, m.renderItem(&item{kind: "service", host: e.Name, managed: ws.Kind == "managed", ws: ws.ID, wsName: ws.Name, thread: th.Name, own: s}, w, false))
			}
		}
	}
	return lines
}
