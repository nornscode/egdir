package tui

import (
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// The desk follows the selection (docs/desk.md): when the cursor rests on an
// agent or a shell, its pane comes beside eg in place of the one that was
// following, and the keys stay here. A pinned pane stays through all of it.

// settleDelay is how long the cursor has to rest before the desk follows
// it, so that holding j does not churn tmux.
const settleDelay = 100 * time.Millisecond

type (
	// settleMsg is the rest timer running out; a later move made it stale.
	settleMsg int
	// deskPulled is a local pane arriving on the desk.
	deskPulled struct {
		agent string
		how   pullHow
		flash string
	}
	// pullFailed ends a pull that brought no pane; err is nil when the pull
	// was called off.
	pullFailed struct {
		agent  string
		pull   *comingPull
		follow bool
		err    error
	}
)

// comingPull is a box agent's attach on its way to the desk. cancelled is
// read off the UI thread, between the box's answer and opening the pane.
type comingPull struct {
	cancelled atomic.Bool
	keys      bool // Enter landed on it while it was coming
}

// pullHow says what a pull is for.
type pullHow struct {
	keys    bool // the keys go with it
	replace bool // the unpinned panes leave once it is up
	follow  bool // the selection brought it, not a key: no acknowledgement, no flash
	pin     bool // p brought it: the flash says so
	// room is the following pane it takes the place of, so the stage's
	// column keeps its shape; roomBox is that pane's record when a box's.
	room    *proto.DeskReplace
	roomBox *proto.DeskRemote
}

// bring puts the agent's pane on the desk as how says.
func (m *Model) bring(a *proto.AgentView, how pullHow) tea.Cmd {
	e := m.env()
	flash := a.Name + " is on the desk"
	switch {
	case how.follow:
		flash = ""
	case how.keys:
		flash = "keys in " + a.Name + "; prefix+" + m.cfg.Tmux.ReturnKey + " comes back"
	case how.pin:
		flash = a.Name + " is pinned"
	}
	if !how.follow {
		m.lastFocused = a.ID
	}
	if how.follow && m.atDesk(a) {
		return m.dropFollowing(a.ID)
	}
	if how.replace {
		how.room, how.roomBox = m.followingPane(a.ID)
	}
	if e.Box != nil {
		return m.pullRemote(e, a, how, flash)
	}
	id := a.ID
	c := m.dial(e)
	if c == nil {
		return func() tea.Msg {
			return pullFailed{agent: id, follow: how.follow, err: fmt.Errorf("%s is unreachable", e.Name)}
		}
	}
	params := proto.DeskParams{AgentRef: proto.AgentRef{Agent: id}, Client: e.client, Select: how.keys, Follow: how.follow, Replace: how.room}
	return func() tea.Msg {
		if err := c("desk.pull", params, nil); err != nil {
			return pullFailed{agent: id, follow: how.follow, err: err}
		}
		return deskPulled{agent: id, how: how, flash: flash}
	}
}

// followingPane is the pane a follow to keep takes the place of: the first
// on this desk that is neither keep nor pinned, a local agent's or a box's.
// nil when the desk has none, and the follow takes the stage's place.
func (m *Model) followingPane(keep string) (*proto.DeskReplace, *proto.DeskRemote) {
	d := m.deskEnv()
	if d == nil {
		return nil, nil
	}
	for i := range d.state.Agents {
		a := &d.state.Agents[i]
		if _, pinned := m.pinned[a.ID]; pinned || a.ID == keep || a.Desk != d.client.Overview || a.Lifecycle == model.LifecycleGone {
			continue
		}
		return &proto.DeskReplace{Agent: a.ID}, nil
	}
	for _, r := range m.remoteDesk {
		if _, pinned := m.pinned[r.Agent]; pinned || r.Agent == keep {
			continue
		}
		box := r
		return &proto.DeskReplace{Remote: &proto.DeskRemote{Host: r.Host, Agent: r.Agent}}, &box
	}
	return nil, nil
}

// replaced is a follow up in the following pane's place: that pane went
// home in the same step, and the rest of what was following goes now. A
// box's pane became the stage there, so only its viewer is left to drop.
func (m *Model) replaced(keep string, how pullHow) tea.Cmd {
	var cmds []tea.Cmd
	if r := how.roomBox; r != nil {
		delete(m.remoteDesk, remoteKey(r.Host, r.Agent))
		if c := m.dial(m.envNamed(r.Host)); c != nil && r.Session != "" {
			session := r.Session
			cmds = append(cmds, func() tea.Msg {
				_ = c("focus.release", proto.ReleaseParams{Session: session}, nil)
				return nil
			})
		}
	}
	skip := ""
	if how.room != nil && how.room.Remote == nil {
		skip = how.room.Agent
	}
	cmds = append(cmds, m.dropFollowing(keep, skip))
	return tea.Batch(cmds...)
}

// envNamed is the host called name, or nil.
func (m *Model) envNamed(name string) *env {
	for _, e := range m.envs {
		if e.Name == name {
			return e
		}
	}
	return nil
}

// settling runs a key or a click and, if it moved the selection, starts the
// rest timer. Anything still coming for another row is called off now, and
// the row stops saying so. Only input starts the timer: a list that
// rearranges under the cursor is not the cursor moving.
func (m *Model) settling(input func() (tea.Model, tea.Cmd)) (tea.Model, tea.Cmd) {
	before := m.restKey()
	m.noSettle = false
	mm, cmd := input()
	if m.restKey() == before {
		return mm, cmd
	}
	m.settleSeq++
	m.arriving = nil // the cursor went elsewhere: what was coming no longer goes to the desk
	keep := ""
	a := m.target()
	if a != nil {
		keep = a.ID
	}
	m.cancelComing(keep)
	if m.noSettle || m.deskEnv() == nil {
		return mm, cmd
	}
	seq := m.settleSeq
	return mm, tea.Batch(cmd, tea.Tick(m.settleDelay, func(time.Time) tea.Msg { return settleMsg(seq) }))
}

// refollow is the row under the cursor going away (its thread closed, its
// window gone): the cursor landed on another row without a key, and that
// is a rest like a move, or the desk would keep the empty stage. A list
// that only rearranges keeps the cursor's row and does not come here.
func (m *Model) refollow() tea.Cmd {
	if !m.lost {
		return nil
	}
	m.lost = false
	if m.deskEnv() == nil {
		return nil
	}
	m.settleSeq++
	seq := m.settleSeq
	return tea.Tick(m.settleDelay, func(time.Time) tea.Msg { return settleMsg(seq) })
}

// bootFollow brings the row eg starts on onto the stage, once: the desk
// follows the cursor's rests, and the first selection is not a move. It
// waits for both the stage and a selected row.
func (m *Model) bootFollow() tea.Cmd {
	if m.bootFollowed || m.stage == "" || m.deskEnv() == nil || m.restKey() == "" {
		return nil
	}
	m.bootFollowed = true
	return m.follow()
}

// restKey names the row under the cursor, "" when there is none.
func (m *Model) restKey() string {
	if p := m.panelSelected(); p != nil {
		return "panel:" + p.key
	}
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		return rowKey(m.rows[m.cursor])
	}
	return ""
}

// holdSettle cancels the rest timer and any the current input would start:
// the key has already said what happens to the desk.
func (m *Model) holdSettle() {
	m.settleSeq++
	m.noSettle = true
}

// follow is the rest timer's end: the desk takes what the cursor is on. A
// row with nothing to show (a group's heading) empties it: the following
// pane goes back and the stage returns, and only pins stay. An agent that
// cannot come here leaves the desk as it is.
func (m *Model) follow() tea.Cmd {
	a := m.target()
	if a == nil {
		return m.dropFollowing("")
	}
	if ok, _ := m.deskable(a); !ok {
		return nil
	}
	return m.bring(a, pullHow{replace: true, follow: true})
}

// cancelComing calls off the box attaches on their way, except keep's and
// the pinned ones.
func (m *Model) cancelComing(keep string) {
	for id, t := range m.coming {
		if id == keep {
			continue
		}
		if _, pinned := m.pinned[id]; pinned {
			continue
		}
		t.cancelled.Store(true)
		delete(m.coming, id)
	}
}

// dropFollowing sends every pane on this desk back, but keep, skip, and the
// pinned ones. It runs after the new pane is up, so eg keeps its width.
// Quiet: a pane someone else already moved is not worth an error, and the
// next settle looks again.
func (m *Model) dropFollowing(keep string, skip ...string) tea.Cmd {
	d := m.deskEnv()
	if d == nil {
		return nil
	}
	var cmds []tea.Cmd
	if c := m.dial(d); c != nil {
		for i := range d.state.Agents {
			a := &d.state.Agents[i]
			if _, pinned := m.pinned[a.ID]; pinned || a.ID == keep || slices.Contains(skip, a.ID) || a.Desk != d.client.Overview || a.Lifecycle == model.LifecycleGone {
				continue
			}
			params := proto.DeskParams{AgentRef: proto.AgentRef{Agent: a.ID}, Client: d.client, Follow: true}
			cmds = append(cmds, func() tea.Msg {
				_ = c("desk.release", params, nil)
				return nil
			})
		}
	}
	for _, r := range m.remoteDesk {
		if _, pinned := m.pinned[r.Agent]; pinned || r.Agent == keep {
			continue
		}
		cmds = append(cmds, m.releaseBox(r.Host, r.Agent, "", true))
	}
	return tea.Batch(cmds...)
}

// pin keeps the agent's pane on the desk through selection changes and
// Enter, pulling it first when it is not there. The value says whether the
// pane has been seen on the desk yet.
func (m *Model) pin(a *proto.AgentView) tea.Cmd {
	if m.pinned == nil {
		m.pinned = map[string]bool{}
	}
	on := m.atDesk(a)
	m.pinned[a.ID] = on
	_, coming := m.coming[a.ID]
	if on || coming {
		name := a.Name
		return func() tea.Msg { return flashMsg(name + " is pinned") }
	}
	return m.bring(a, pullHow{pin: true})
}

// prunePins forgets a pin once its pane has left the desk by any road: the
// CLI, its ssh ending, its window closing.
func (m *Model) prunePins() {
	for id, seen := range m.pinned {
		on := false
		for _, e := range m.envs {
			for i := range e.state.Agents {
				if e.state.Agents[i].ID == id && m.atDesk(&e.state.Agents[i]) {
					on = true
				}
			}
		}
		switch {
		case on:
			m.pinned[id] = true
		case seen:
			delete(m.pinned, id)
		}
	}
}

// remoteArrived is a box's pane up on the desk. A cursor that moved on
// while it came gets its desk back: the pane closes as soon as it opens.
func (m *Model) remoteArrived(msg remotePulled) tea.Cmd {
	if m.remoteDesk == nil {
		m.remoteDesk = map[string]proto.DeskRemote{}
	}
	id := msg.r.Agent
	key := remoteKey(msg.r.Host, id)
	if have, ok := m.remoteDesk[key]; ok && msg.r.Session == "" {
		msg.r.Session = have.Session
	}
	if msg.r.Session != "" {
		m.remoteDesk[key] = msg.r
	}
	t := msg.pull
	if m.coming[id] == t {
		delete(m.coming, id)
	}
	if t.cancelled.Load() && m.coming[id] == nil {
		return m.releaseBox(msg.r.Host, id, "", true)
	}
	if msg.flash != "" {
		m.setFlash(msg.flash)
	}
	var cmds []tea.Cmd
	if msg.how.replace {
		cmds = append(cmds, m.replaced(id, msg.how))
	}
	if a := m.target(); t.keys && !msg.how.keys && a != nil && a.ID == id {
		cmds = append(cmds, m.pull(a, true))
	}
	return tea.Batch(cmds...)
}

// pullEnded is a pull that brought nothing. A following pull's error shows
// only while the cursor is still on the row it was for.
func (m *Model) pullEnded(msg pullFailed) {
	if msg.pull != nil && m.coming[msg.agent] == msg.pull {
		delete(m.coming, msg.agent)
	}
	if seen, ok := m.pinned[msg.agent]; ok && !seen {
		delete(m.pinned, msg.agent)
	}
	if msg.err == nil {
		return
	}
	if a := m.target(); !msg.follow || (a != nil && a.ID == msg.agent) {
		m.fail(msg.err.Error())
	}
}

// deskLead is the bar at a row's left: pinned, following, or coming.
func (m *Model) deskLead(a *proto.AgentView) string {
	if a == nil {
		return " "
	}
	if _, coming := m.coming[a.ID]; coming {
		return "┆"
	}
	if !m.atDesk(a) {
		return " "
	}
	if _, pinned := m.pinned[a.ID]; pinned {
		return "▌"
	}
	return "▏"
}

// arrival is a thread just opened or resumed from here. Its row is there
// before its agent is (the worktrees take a while; a resume relaunches),
// so the desk cannot follow the selection when it lands: it waits for the
// agent instead. keys says the keys go with it, as Enter would.
type arrival struct {
	thread string
	keys   bool
}

// arrive brings the arriving thread's agent onto the desk once it is up,
// if the cursor still rests on that thread. It runs after every state
// change; until the agent appears it waits, and a move drops it.
func (m *Model) arrive() tea.Cmd {
	w := m.arriving
	if w == nil || m.pendingThread == w.thread {
		return nil // its row is not there yet
	}
	th := m.selectedThread()
	if th == nil || th.Name != w.thread {
		m.arriving = nil // the cursor is elsewhere
		return nil
	}
	a := m.target()
	if a == nil || a.Lifecycle != model.LifecycleLive {
		return nil // not up yet
	}
	m.arriving = nil
	if m.deskEnv() == nil {
		return nil
	}
	if ok, _ := m.deskable(a); !ok {
		return nil
	}
	m.holdSettle()
	if w.keys {
		return m.bring(a, pullHow{keys: true, replace: !m.atDesk(a)})
	}
	return m.bring(a, pullHow{replace: true, follow: true})
}
