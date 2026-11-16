package tui

// The list by state: an alternative to host > workspace > thread. It holds
// threads and nothing else, in three groups, what needs you, what is
// working, and what has settled (folded behind its count), each a card of
// two lines: the thread and its state, then its workspace and host. A
// thread's shells, services, and repositories belong to a panel on the
// right, not to this list. A workspace with no open thread is a settled
// row, the one place to start its first thread. L switches; [tmux]
// sidebar = "state" starts here.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// stateWidth is eg's width beside the stage in the list by state: a thread
// card needs less room than the tree, and the panel takes the right.
const stateWidth = 32

// deskWidth is the width eg keeps beside the stage.
func (m *Model) deskWidth() int {
	if m.byState {
		return min(stateWidth, m.cfg.Tmux.DeskWidth)
	}
	return m.cfg.Tmux.DeskWidth
}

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

// stateRows is every host's open threads in the three groups.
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
			threads := 0
			for _, r := range body {
				if r.thread != nil {
					threads++
				}
			}
			if threads == 0 {
				if q == "" && !m.attentionOnly {
					r := m.workspaceHeader(e, w, model.ActivityUnknown, false, false)
					r.header = w.Name // nothing beneath it to fold
					put(groupSettled, time.Time{}, r)
				}
				continue
			}
			// workspaceRows lays a thread out with its windows beneath it;
			// a card takes the thread alone.
			for _, r := range body {
				if r.thread == nil {
					continue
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
				put(threadGroup(th), th.CreatedAt, r, row{env: e, detail: detail})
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

// renderGroup is a group's heading: its name and how many it holds.
func (m *Model) renderGroup(r row, w int, selected bool) string {
	label := r.group
	if !m.groupOpen(r.group) {
		label += " ›"
	}
	count := fmt.Sprint(r.count)
	plain := " " + label + strings.Repeat(" ", max(1, w-1-ansi.StringWidth(label)-len(count))) + count
	if selected {
		return selRow(ansi.Truncate(plain, w, ""))
	}
	st := map[string]lipgloss.Style{groupNeeds: attnSt, groupWorking: keySt}[r.group]
	if r.group == groupSettled {
		st = dim
	}
	return " " + st.Render(label) + dim.Render(strings.TrimPrefix(plain, " "+label))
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
		return selRow(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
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
