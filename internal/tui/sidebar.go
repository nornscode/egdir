package tui

// The list by state: an alternative to host > workspace > thread. It holds
// threads and nothing else, in three groups, what needs you, what is
// working, and what has settled (folded behind its count), each a card:
// its workspace and its state, the thread, its branch with how far it has
// moved and who works in it, and for one that needs you, what it waits on.
// Only the selected card is filled; one that needs you has a rail in its
// state's colour. Cards never animate; one moves only when its group does. A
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
				r.many = many
				rows := []row{r, {env: e, card: th, part: partName}, {env: e, card: th, part: partMeta}}
				if threadGroup(th) == groupNeeds && cardNote(th) != "" {
					rows = append(rows, row{env: e, card: th, part: partNote})
				}
				rows = append(rows, row{spacer: true})
				put(threadGroup(th), th.CreatedAt, rows...)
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
		if len(rows) > 0 && !rows[len(rows)-1].spacer {
			rows = append(rows, row{spacer: true})
		}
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

// renderGroup is a group's heading: its name and how many it holds, the
// count with › when the group is folded.
func (m *Model) renderGroup(r row, w int, selected bool) string {
	label := strings.ToUpper(r.group[:1]) + r.group[1:]
	count := fmt.Sprint(r.count)
	if !m.groupOpen(r.group) {
		count += " ›"
	}
	gap := strings.Repeat(" ", max(1, w-1-ansi.StringWidth(label)-ansi.StringWidth(count)))
	if selected {
		return selRow(ansi.Truncate(" "+label+gap+count, w, ""))
	}
	st := map[string]lipgloss.Style{groupNeeds: attnSt, groupWorking: bold, groupSettled: dim}[r.group]
	return " " + st.Render(label) + gap + dim.Render(count)
}

// The lines of a card after its first.
const (
	partName = "name" // the thread's name
	partMeta = "meta" // its branch, how far it moved, who works in it
	partNote = "note" // what it waits on, for one that needs you
)

// runes are the states a card reads by, after the Elder Futhark: need for
// waiting, thorn for failed, the journey for working, ice for idle, home
// for done, hail for interrupted, and the guard for review.
var runes = map[model.Activity]string{
	model.ActivityWaiting: "ᚾ", model.ActivityFailed: "ᚦ", model.ActivityWorking: "ᚱ",
	model.ActivityIdle: "ᛁ", model.ActivityDone: "ᛟ", model.ActivityInterrupted: "ᚺ",
}

const runeReview, runePlanned = "ᛉ", "ᛈ"

// cardState is a card's state in a rune and a word, and its colour: a
// state that needs you in its own colour, working in cyan, the rest dim.
func cardState(th *proto.ThreadView) (string, lipgloss.Style) {
	switch {
	case th.Planned:
		return runePlanned + " planned", dim
	case th.Review && th.Held:
		return runeReview + " held", reviewSt
	case th.Review:
		return runeReview + " review", reviewSt
	}
	r, ok := runes[th.Activity]
	if !ok {
		return "· " + string(th.Activity), dim
	}
	st := dim
	switch {
	case threadGroup(th) == groupNeeds:
		st = colors[th.Activity]
		if th.Attention != model.AttentionNone && th.Activity != model.ActivityFailed {
			st = attnSt
		}
	case th.Activity == model.ActivityWorking:
		st = colors[th.Activity]
	}
	return r + " " + string(th.Activity), st
}

// cardNote is what a card that needs you says on its last line.
func cardNote(th *proto.ThreadView) string {
	what := threadWhat(th)
	switch what {
	case string(th.Activity):
		return ""
	case "review":
		return "diff moved since review"
	}
	return what
}

// cardSelected says whether a card's lines are the selected card's.
func (m *Model) cardSelected(th *proto.ThreadView) bool {
	return th != nil && m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].thread == th
}

// cardRail is the column left of a card: the desk's mark when its agent is
// on the stage, else a rail in its state's colour when it needs you.
func (m *Model) cardRail(e *env, th *proto.ThreadView) string {
	_, st := cardState(th)
	lead := m.deskLead(m.threadAgent(e, th))
	needs := threadGroup(th) == groupNeeds
	switch {
	case lead != " " && needs:
		return st.Render(lead)
	case lead != " ":
		return keySt.Render(lead)
	case needs:
		return st.Render("▎")
	}
	return " "
}

// cardLine lays out one line of a card: its rail, then l and r at the two
// ends, filled when the card is selected.
func (m *Model) cardLine(e *env, th *proto.ThreadView, l, r string, w int) string {
	inner := w - 1
	gap := inner - ansi.StringWidth(l) - ansi.StringWidth(r)
	if gap < 1 {
		l = ansi.Truncate(l, max(0, inner-ansi.StringWidth(r)-1), "…")
		gap = max(1, inner-ansi.StringWidth(l)-ansi.StringWidth(r))
	}
	line := l + strings.Repeat(" ", gap) + r
	rail := m.cardRail(e, th)
	if m.cardSelected(th) {
		return rail + onLift(line)
	}
	return rail + line
}

// renderCard is a card's first line: its workspace, and its state with how
// long the thread has been open.
func (m *Model) renderCard(r row, w int, _ bool) string {
	th := r.thread
	where := th.Workspace
	if r.many {
		where += " · " + r.env.Name
	}
	state, st := cardState(th)
	if !th.CreatedAt.IsZero() {
		state += " " + model.FormatAge(time.Since(th.CreatedAt))
	}
	if r.dim {
		st = dim
	}
	return m.cardLine(r.env, th, " "+dim.Render(where), st.Render(state)+" ", w)
}

// renderCardPart is one of a card's lines after its first.
func (m *Model) renderCardPart(r row, w int) string {
	th := r.card
	switch r.part {
	case partName:
		name := th.Name
		if len(th.PRs) > 0 {
			name += " ↗"
		}
		st := bold
		if r.dim {
			st = dim
		}
		return m.cardLine(r.env, th, " "+st.Render(name), "", w)
	case partMeta:
		branch := ""
		if th.Branch != "" {
			branch = "⑂ " + th.Branch
		}
		right := strings.TrimSpace(m.cardDiff(r.env, th) + " " + m.cardAgents(r.env, th))
		if right != "" {
			right += " "
		}
		return m.cardLine(r.env, th, " "+dim.Render(ansi.Truncate(branch, max(4, w/2), "…")), right, w)
	case partNote:
		_, st := cardState(th)
		return m.cardLine(r.env, th, " "+st.UnsetBold().Render(cardNote(th)), "", w)
	}
	return ""
}

// cardDiff is how far a thread has moved from main, over its repositories,
// once it has been read.
func (m *Model) cardDiff(e *env, th *proto.ThreadView) string {
	st, ok := m.stats[statKey(e, th)]
	if !ok || !st.ok {
		return ""
	}
	add, del := 0, 0
	for _, r := range st.repos {
		add, del = add+r.Added, del+r.Removed
	}
	if add == 0 && del == 0 {
		return ""
	}
	return addSt.Render(fmt.Sprintf("+%d", add)) + " " + delSt.Render(fmt.Sprintf("−%d", del))
}

// cardAgents is a mark for each window in the thread: ✳ Claude, ◈ Codex,
// ❯ a shell, ◆ any other agent.
func (m *Model) cardAgents(e *env, th *proto.ThreadView) string {
	var b strings.Builder
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.ThreadID != th.ID || a.Lifecycle == model.LifecycleGone {
			continue
		}
		switch {
		case m.shellKind(e, a):
			b.WriteString(dim.Render("❯"))
		case strings.HasPrefix(a.Profile, "claude"):
			b.WriteString(claudeSt.Render("✳"))
		case strings.HasPrefix(a.Profile, "codex"):
			b.WriteString(codexSt.Render("◈"))
		default:
			b.WriteString(dim.Render("◆"))
		}
	}
	return b.String()
}
