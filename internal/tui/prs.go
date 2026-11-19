package tui

// The panel's pull requests: what GitHub says of the selected thread's
// branch in each repository (thread.prs), its state, review, and checks.
// It is read on selection, again after a minute or an agent's Stop; the
// supervisor keeps a reading for half a minute, so many desks cost GitHub
// little.

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
)

const prEvery = time.Minute

type prEntry struct {
	at  time.Time
	prs []proto.PRStatus
}

type prMsg struct {
	key string
	prs []proto.PRStatus
	ok  bool
}

// maybePRs reads the panel's thread's pull requests when its reading is
// older than a minute.
func (m *Model) maybePRs() tea.Cmd {
	if !m.panelShown() {
		return nil
	}
	e, th := m.panelThread()
	if th == nil || th.Planned {
		return nil
	}
	key := statKey(e, th)
	if r, ok := m.prs[key]; ok && time.Since(r.at) < prEvery {
		return nil
	}
	if m.prPending[key] {
		return nil
	}
	c := m.dial(e)
	if c == nil {
		return nil
	}
	if m.prPending == nil {
		m.prPending = map[string]bool{}
	}
	m.prPending[key] = true
	id := th.ID
	return func() tea.Msg {
		var res proto.ThreadPRsResult
		if err := c("thread.prs", proto.ThreadRef{Thread: id}, &res); err != nil {
			return prMsg{key: key}
		}
		return prMsg{key: key, prs: res.PRs, ok: true}
	}
}

func (m *Model) gotPRs(msg prMsg) {
	delete(m.prPending, msg.key)
	if m.prs == nil {
		m.prs = map[string]prEntry{}
	}
	old := m.prs[msg.key]
	if !msg.ok {
		old.at = time.Now() // keep what was read, try again in a minute
		m.prs[msg.key] = old
		return
	}
	m.prs[msg.key] = prEntry{at: time.Now(), prs: msg.prs}
}

// stalePRs makes the thread's next reading come at once, keeping what it shows.
func (m *Model) stalePRs(key string) {
	if r, ok := m.prs[key]; ok {
		r.at = time.Time{}
		m.prs[key] = r
	}
}

// prLines are a pull request in the panel: the repository, number, and
// state, and under it the checks and the review when there are any.
func prLines(pr proto.PRStatus, w int) []string {
	state := prStateText(pr)
	left := fmt.Sprintf("%s #%d", pr.Repo, pr.Number)
	left = ansi.Truncate(left, max(4, w-4-ansi.StringWidth(state)), "…")
	out := []string{"   " + left + strings.Repeat(" ", max(1, w-3-ansi.StringWidth(left)-ansi.StringWidth(state))) + state}

	var checks []string
	if pr.Passed > 0 {
		checks = append(checks, addSt.Render(fmt.Sprintf("✓%d", pr.Passed)))
	}
	if pr.Failed > 0 {
		checks = append(checks, delSt.Render(fmt.Sprintf("✗%d", pr.Failed)))
	}
	if pr.Pending > 0 {
		checks = append(checks, keySt.UnsetBold().Render(fmt.Sprintf("●%d", pr.Pending)))
	}
	review := ""
	switch pr.Review {
	case "approved":
		review = addSt.Render("approved")
	case "changes_requested":
		review = attnSt.Render("changes requested")
	case "review_required":
		review = dim.Render("needs review")
	}
	if len(checks) == 0 && review == "" {
		return out
	}
	l := strings.Join(checks, " ")
	gap := max(1, w-5-ansi.StringWidth(l)-ansi.StringWidth(review))
	return append(out, ansi.Truncate("     "+l+strings.Repeat(" ", gap)+review, w, "…"))
}

func prStateText(pr proto.PRStatus) string {
	switch {
	case pr.State == "merged":
		return reviewSt.UnsetBold().Render("merged")
	case pr.State == "closed":
		return delSt.Render("closed")
	case pr.Draft:
		return dim.Render("draft")
	}
	return addSt.Render("open")
}

// prMark is the strip's word on the thread's pull requests: ✗ when a
// check failed, ● while one runs, ✓ when all passed, else their count.
func prMark(prs []proto.PRStatus) string {
	failed, pending, passed := 0, 0, 0
	for _, pr := range prs {
		if pr.State != "open" {
			continue
		}
		failed += pr.Failed
		pending += pr.Pending
		passed += pr.Passed
	}
	switch {
	case failed > 0:
		return delSt.Render("✗")
	case pending > 0:
		return keySt.UnsetBold().Render("●")
	case passed > 0:
		return addSt.Render("✓")
	}
	return dim.Render(fmt.Sprint(len(prs)))
}
