package tui

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// Action is one named thing the TUI can do. Keys and the palette both resolve
// to actions, so a binding is never a second implementation of anything.
type Action struct {
	ID    string
	Title string
	// Enabled says whether the action applies right now, and why not.
	Enabled func(m *Model) (bool, string)
	Run     func(m *Model) tea.Cmd
}

func always(*Model) (bool, string) { return true, "" }

func needsAgent(m *Model) (bool, string) {
	if m.selected() == nil {
		return false, "no agent selected"
	}
	return true, ""
}

// needsTarget: an agent to talk to, selected itself or through its thread.
func needsTarget(m *Model) (bool, string) {
	if m.target() == nil {
		if th := m.selectedThread(); th != nil {
			return false, th.Name + " has no agent window"
		}
		return false, "no agent selected"
	}
	return true, ""
}

func needsLive(m *Model) (bool, string) {
	a := m.target()
	if a == nil {
		return needsTarget(m)
	}
	if a.Lifecycle != model.LifecycleLive {
		return false, fmt.Sprintf("%s is %s", a.Name, a.Lifecycle)
	}
	return true, ""
}

func needsThread(m *Model) (bool, string) {
	if m.selectedThread() == nil {
		return false, "no thread selected"
	}
	return true, ""
}

func needsWindow(m *Model) (bool, string) {
	a := m.target()
	if a == nil {
		return needsTarget(m)
	}
	if a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown {
		return false, fmt.Sprintf("%s has no window (%s)", a.Name, a.Lifecycle)
	}
	return true, ""
}

func needsRows(m *Model) (bool, string) {
	if len(m.rows) == 0 {
		return false, "nothing listed yet"
	}
	return true, ""
}

// needsWorkspace: a running workspace for a new window, under the cursor
// or the only one there is.
// recipeWorkspace is a host workspace with a service in its recipe.
func recipeWorkspace(m *Model) (bool, string) {
	ws := m.selectedWorkspace()
	switch {
	case ws == nil:
		return false, "no workspace selected"
	case ws.Kind != "host" || ws.ID == "main":
		return false, "services run in host workspaces with an egdir.json"
	case !hasService(*ws):
		return false, ws.Name + "'s recipe has no component with a run command"
	}
	return true, ""
}

func hasService(ws model.Workspace) bool {
	for _, c := range ws.Components {
		if c.IsService() {
			return true
		}
	}
	return false
}

func needsWorkspace(m *Model) (bool, string) {
	e, id := m.promptWorkspace()
	ws := m.workspace(e, id)
	if ws == nil {
		return false, "no workspace selected"
	}
	if stopped(*ws) {
		return false, ws.Name + " is stopped"
	}
	return true, ""
}

func (m *Model) actions() []Action {
	return []Action{
		{"nav.down", "Move down", always, func(m *Model) tea.Cmd { m.move(1); return nil }},
		{"nav.up", "Move up", always, func(m *Model) tea.Cmd { m.move(-1); return nil }},
		{"nav.top", "Go to top", always, func(m *Model) tea.Cmd { m.moveTo(0); return nil }},
		{"nav.bottom", "Go to bottom", always, func(m *Model) tea.Cmd { m.moveTo(len(m.rows) - 1); return nil }},
		{"nav.page_down", "Page down", always, func(m *Model) tea.Cmd { m.move(m.bodyHeight() / 2); return nil }},
		{"nav.page_up", "Page up", always, func(m *Model) tea.Cmd { m.move(-m.bodyHeight() / 2); return nil }},
		{"agent.enter", "Enter: put the keys in the agent's real pane on the desk (attach where it cannot be pulled); start or resume a thread with no agent; fold a heading", needsRows, (*Model).enter},
		{"agent.focus", "Attach: hand this whole terminal to the agent's pane; on the desk, zoom its pane", needsWindow, (*Model).focusAgent},
		{"prompt.focus", "Type at the prompt: Enter sends to the selected agent; with none, what the line could make opens in the launcher", always, func(m *Model) tea.Cmd { return m.setFocus(focusPrompt) }},
		{"host.toggle", "Fold or unfold this level: the host, workspace, or thread under the cursor (on a window, what holds it)", needsRows, (*Model).toggleEnv},
		{"agent.last", "Attach to the agent you were in last", func(m *Model) (bool, string) {
			if m.lastFocused == "" {
				return false, "nothing focused yet"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { m.selectID(m.lastFocused); return m.focusAgent() }},
		{"agent.next_attention", "Jump to the next thread, then window, that needs you; inside tmux its pane comes onto the desk", func(m *Model) (bool, string) {
			if m.attentionCount() == 0 {
				return false, "nobody needs you"
			}
			return true, ""
		}, func(m *Model) tea.Cmd {
			m.nextAttention()
			if a := m.target(); a != nil {
				if ok, _ := m.deskable(a); ok {
					m.holdSettle()
					return m.bring(a, pullHow{replace: true})
				}
			}
			return nil
		}},
		{"desk.pull", "Pin the agent's real pane on the desk: it stays through selection changes and Enter, until P or desk.clear (the keys stay here)", func(m *Model) (bool, string) {
			return m.deskable(m.target())
		}, func(m *Model) tea.Cmd { return m.pin(m.target()) }},
		{"desk.release", "Release the agent from the desk: its pane goes back to its own window", func(m *Model) (bool, string) {
			a := m.target()
			if a == nil {
				return false, "no agent selected"
			}
			if !m.atDesk(a) {
				return false, a.Name + " is not on the desk"
			}
			return true, ""
		}, func(m *Model) tea.Cmd {
			a := m.target()
			m.holdSettle() // a rest timer still running would bring it straight back
			delete(m.pinned, a.ID)
			if m.env().Box != nil {
				return m.releaseRemote(m.env(), a)
			}
			return m.call(m.env(), "desk.release", proto.DeskParams{AgentRef: proto.AgentRef{Agent: a.ID}, Client: m.env().client}, nil, a.Name+" is back in its window")
		}},
		{"desk.clear", "Clear the desk: every pane on it goes back to its own window", func(m *Model) (bool, string) {
			if !m.onDesk() {
				return false, "nothing is on the desk"
			}
			return true, ""
		}, func(m *Model) tea.Cmd {
			cmds := m.clearDeskCmds("the desk is clear")
			if cmds == nil {
				return nil
			}
			return tea.Batch(cmds...)
		}},
		{"agent.interrupt", "Interrupt the agent (its profile's interrupt key); on a thread's row, close the thread", func(m *Model) (bool, string) {
			if m.selectedThread() != nil {
				return true, ""
			}
			return needsLive(m)
		}, func(m *Model) tea.Cmd {
			if m.selectedThread() != nil {
				return m.closeThread()
			}
			return m.call(m.env(), "agent.interrupt", m.selectedRef(), nil, "interrupt sent to "+m.target().Name)
		}},
		{"service.tunnel", "Tunnel: carry the service's port on its host to a port here with ssh -L, or close the tunnel it has", canTunnel, (*Model).toggleTunnel},
		{"thread.pr", "Pull requests: push the thread's branch and open a draft per repository it changed, the agent's last message as the body", needsThread, (*Model).threadPR},
		{"thread.serve", "Serve: run the thread's own copy of each service it has a worktree of, on its own port, with its databases cloned from the templates", func(m *Model) (bool, string) {
			th := m.selectedThread()
			if th == nil {
				return false, "no thread selected"
			}
			if ws := m.selectedWorkspace(); ws == nil || ws.Kind != "host" || ws.ID == "main" {
				return false, "threads serve in host workspaces with an egdir.json"
			} else if !hasService(*ws) {
				return false, ws.Name + "'s recipe has no component with a run command"
			}
			return true, ""
		}, (*Model).serveThread},
		{"workspace.up", "Up: run the workspace's services, each in a window of its own, with its Postgres", recipeWorkspace, func(m *Model) tea.Cmd {
			ws := m.selectedWorkspace()
			return m.call(m.env(), "workspace.up", proto.WorkspaceUpParams{WorkspaceRef: proto.WorkspaceRef{Workspace: ws.ID}, Wait: -1}, nil, ws.Name+" up")
		}},
		{"workspace.down", "Down: stop the workspace's services and its Postgres", recipeWorkspace, func(m *Model) tea.Cmd {
			ws := m.selectedWorkspace()
			return m.call(m.env(), "workspace.down", proto.WorkspaceDownParams{WorkspaceRef: proto.WorkspaceRef{Workspace: ws.ID}}, nil, ws.Name+" down")
		}},
		{"workspace.snapshot", "Snapshot: refresh the database templates threads clone from with the live data; the services stop for the copy", func(m *Model) (bool, string) {
			ws := m.selectedWorkspace()
			if ok, why := recipeWorkspace(m); !ok {
				return ok, why
			}
			if len(ws.Databases) == 0 {
				return false, ws.Name + "'s recipe has no databases"
			}
			return true, ""
		}, func(m *Model) tea.Cmd {
			ws := m.selectedWorkspace()
			return m.call(m.env(), "workspace.snapshot", proto.WorkspaceSnapshotParams{WorkspaceRef: proto.WorkspaceRef{Workspace: ws.ID}}, nil, ws.Name+"'s templates are its live data now")
		}},
		{"thread.close", "Close the thread (asks first): its windows close, its worktrees go, its branch stays", needsThread, (*Model).closeThread},
		{"thread.review", "Next thread in review: its agent comes onto the desk with its diff beside it", func(m *Model) (bool, string) {
			if len(m.reviewHits()) == 0 {
				return false, "nothing to review"
			}
			return true, ""
		}, (*Model).review},
		{"thread.diff", "The thread's diff in a pane on the desk, since you last reviewed it, through the pager", func(m *Model) (bool, string) {
			return m.diffable(m.reviewThread())
		}, func(m *Model) tea.Cmd { return m.openDiff(m.reviewThread()) }},
		{"thread.comment", "Comment on the thread's diff: [file:line] text goes to its agent, and marks the diff reviewed", func(m *Model) (bool, string) {
			if m.reviewThread() == nil {
				return false, "no thread selected"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { return m.openPrompt(promptComment) }},
		{"thread.hold", "Hold the thread in review with a note; the diff counts as reviewed", func(m *Model) (bool, string) {
			if m.reviewThread() == nil {
				return false, "no thread selected"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { return m.openPrompt(promptHold) }},
		{"open.dir", "Open the directory outside the terminal: Finder or the file manager here, VS Code over ssh on a box", func(m *Model) (bool, string) {
			_, why := m.openTarget()
			return why == "", why
		}, (*Model).openDir},
		{"agent.ack", "Acknowledge attention", needsTarget, func(m *Model) tea.Cmd {
			return m.call(m.env(), "agent.ack", m.selectedRef(), nil, m.target().Name+" acknowledged")
		}},
		{"agent.resume", "Resume: reopen the window as it ran before (an agent continues its last session)", func(m *Model) (bool, string) {
			a := m.selected()
			if a == nil {
				return false, "no agent selected"
			}
			if a.Lifecycle == model.LifecycleLive {
				return false, a.Name + " is still running"
			}
			return true, ""
		}, func(m *Model) tea.Cmd {
			a := m.selected()
			return m.call(m.env(), "agent.launch", map[string]any{"workspace": a.WorkspaceID, "name": a.Name, "resume": true, "profile": a.Profile}, nil, a.Name+" resumed")
		}},
		{"workspace.new", "New workspace, in the launcher: a name, then its repositories, git URLs or checkouts", always, func(m *Model) tea.Cmd { return m.newWorkspaceLauncher("", "") }},
		{"thread.new", "New thread in this workspace, in the launcher, from a name: its branch, a worktree of every repository, and a shell; no agent", needsWorkspace, func(m *Model) tea.Cmd {
			return m.newThreadLauncher("")
		}},
		{"thread.launch", "New agent in this thread, in the launcher: its profile, its model, and an optional first message", func(m *Model) (bool, string) {
			th := m.selectedThread()
			switch {
			case th == nil:
				return false, "no thread selected"
			case th.Planned:
				return false, th.Name + " is planned; enter starts it"
			}
			if ws := m.selectedWorkspace(); ws != nil && stopped(*ws) {
				return false, ws.Name + " is stopped"
			}
			if len(m.agentProfiles()) == 0 {
				return false, "no profile runs an agent"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { return m.newAgentLauncher(m.selectedThread(), "") }},
		{"workspace.start", "Start the workspace: open its session at its folder again", func(m *Model) (bool, string) {
			ws := m.selectedWorkspace()
			if ws == nil {
				return false, "no workspace selected"
			}
			if !stopped(*ws) {
				return false, ws.Name + " is running"
			}
			return true, ""
		}, (*Model).startWorkspace},
		{"workspace.stop", "Stop the workspace (asks first): its session closes; the folder and its threads stay", func(m *Model) (bool, string) {
			ws := m.selectedWorkspace()
			if ws == nil {
				return false, "no workspace selected"
			}
			if stopped(*ws) {
				return false, ws.Name + " is stopped"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { return m.openPrompt(promptStopWorkspace) }},
		{"workspace.rm", "Forget the workspace (asks first): its session closes and eg drops its record; the folder stays", func(m *Model) (bool, string) {
			if m.selectedWorkspace() == nil {
				return false, "no workspace selected"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { return m.openPrompt(promptRmWorkspace) }},
		{"thread.resume", "Resume the thread: start its workspace if stopped and continue its agent's conversation", func(m *Model) (bool, string) {
			th := m.selectedThread()
			if th == nil {
				return false, "no thread selected"
			}
			if m.target() != nil {
				return false, th.Name + " has an agent window"
			}
			return true, ""
		}, (*Model).resumeThread},
		{"window.close", "Close the window (asks first); a gone window's record is forgotten; on a thread's row, close the thread; on a workspace's row, stop it", func(m *Model) (bool, string) {
			if m.selectedThread() != nil {
				return true, ""
			}
			if ws := m.selectedWorkspace(); ws != nil && m.selected() == nil {
				if stopped(*ws) {
					return false, ws.Name + " is stopped"
				}
				return true, ""
			}
			return needsAgent(m)
		}, func(m *Model) tea.Cmd {
			if m.selectedThread() != nil {
				return m.closeThread()
			}
			if m.selected() == nil && m.selectedWorkspace() != nil {
				return m.openPrompt(promptStopWorkspace)
			}
			if a := m.selected(); a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown {
				return m.call(m.env(), "agent.forget", m.selectedRef(), nil, a.Name+" forgotten")
			}
			return m.openPrompt(promptKill)
		}},
		{"shell.new", "New shell, in the selected thread's worktree as <thread>/shell-2 or in the selected workspace as shell; asks nothing", func(m *Model) (bool, string) {
			if th := m.reviewThread(); th != nil && !th.Planned && th.Dir != "" {
				if ws := m.workspace(m.env(), th.WorkspaceID); ws != nil && stopped(*ws) {
					return false, ws.Name + " is stopped"
				}
				return true, ""
			}
			return needsWorkspace(m)
		}, (*Model).newShell},
		{"thread.shell", "The thread's shell, <thread>/shell in its first worktree, onto the desk with the keys in it; opened first if it has none, with the ports and database URLs of the services the thread owns", func(m *Model) (bool, string) {
			th := m.selectedThread()
			switch {
			case th == nil:
				return false, "no thread selected"
			case th.Planned:
				return false, th.Name + " is planned; enter starts it"
			}
			if ws := m.selectedWorkspace(); ws != nil && stopped(*ws) {
				return false, ws.Name + " is stopped"
			}
			return true, ""
		}, (*Model).threadShell},
		{"window.rename", "Rename the window", func(m *Model) (bool, string) {
			if m.selected() == nil {
				return false, "no window selected"
			}
			return needsWindow(m)
		}, func(m *Model) tea.Cmd { return m.openPrompt(promptRename) }},
		{"window.move_up", "Move the window up one place in its session", needsWindow, func(m *Model) tea.Cmd { return m.moveWindow(-1) }},
		{"window.move_down", "Move the window down one place in its session", needsWindow, func(m *Model) tea.Cmd { return m.moveWindow(1) }},
		{"view.filter", "Filter threads and agents", always, func(m *Model) tea.Cmd { return m.openFilter() }},
		{"view.attention", "Toggle attention-only view", always, func(m *Model) tea.Cmd {
			m.attentionOnly = !m.attentionOnly
			m.rebuild()
			return nil
		}},
		{"view.sidebar", "Group the list by state (needs you, working, settled) or by host and workspace", always, func(m *Model) tea.Cmd {
			m.byState = !m.byState
			m.rebuild()
			return m.layoutChanged()
		}},
		{"view.panel", "Fold the panel at the right of the desk to a strip, or open it; remembered", func(m *Model) (bool, string) {
			if !m.byState {
				return false, "the panel comes with the list by state (L)"
			}
			if m.deskEnv() == nil {
				return false, "the desk is eg's own tmux window; run eg inside tmux"
			}
			return true, ""
		}, (*Model).togglePanel},
		{"view.drawer", "Open the drawer under the stage past its prompt line, to the thread's shell and its workspace's numbers, or fold it; remembered", func(m *Model) (bool, string) {
			if !m.drawerShown() {
				return false, "the drawer comes with the list by state (L) on a desk"
			}
			return true, ""
		}, (*Model).toggleDrawer},
		{"view.drawer_tab", "Switch the drawer between the thread's shell and its workspace's numbers", func(m *Model) (bool, string) {
			if !m.drawerShown() {
				return false, "the drawer comes with the list by state (L) on a desk"
			}
			return true, ""
		}, (*Model).nextTab},
		{"panel.enter", "Move into the panel: the selected thread's windows and services", func(m *Model) (bool, string) {
			switch {
			case m.inPanel:
				return false, "already in the panel"
			case !m.panelShown():
				return false, "no panel"
			case m.panelCount() == 0:
				return false, "nothing in the panel to select"
			}
			return true, ""
		}, (*Model).enterPanel},
		{"panel.leave", "Back from the panel to the list", func(m *Model) (bool, string) {
			if !m.inPanel {
				return false, "not in the panel"
			}
			return true, ""
		}, (*Model).leavePanel},
		{"view.refresh", "Refresh from tmux now", always, func(m *Model) tea.Cmd { return m.reload(true) }},
		{"view.messages", "Messages: the last twenty errors and flashes, with their times", always, (*Model).showMessages},
		{"view.column", "Fold eg's pane on the desk to a column as wide as its names, or back to the width it had; remembered", func(m *Model) (bool, string) {
			if m.deskEnv() == nil {
				return false, "the desk is eg's own tmux window; run eg inside tmux"
			}
			return true, ""
		}, (*Model).toggleColumn},
		{"palette.open", "Command palette", always, func(m *Model) tea.Cmd { return m.openPalette("") }},
		{"help.toggle", "Help: inside tmux a popup over the whole window, else in eg's pane", always, func(m *Model) tea.Cmd {
			if m.mode == modeHelp {
				m.mode = modeNav
				return nil
			}
			return m.openHelp()
		}},
		{"app.quit", "Quit (agents keep running)", always, func(m *Model) tea.Cmd { return m.quit() }},
	}
}

// actionNamed is the action of an id, which must be one.
func actionNamed(m *Model, id string) Action {
	for _, a := range m.actions() {
		if a.ID == id {
			return a
		}
	}
	panic("no action " + id)
}

// keysFor lists the keys bound to an action, for help and the palette.
func (m *Model) keysFor(id string) string {
	return strings.Join(m.cfg.Keys[id], " ")
}

// bindings inverts the keymap: key -> action id.
// A key shared by actions for different rows (config.SharedKeys) lists
// them in that order; the first that is for the selected row runs.
func bindings(keys map[string][]string) map[string][]string {
	out := map[string][]string{}
	for action, ks := range keys {
		for _, k := range ks {
			out[k] = append(out[k], action)
		}
	}
	rank := map[string]int{}
	for _, set := range config.SharedKeys {
		for i, id := range set {
			rank[id] = i
		}
	}
	for _, ids := range out {
		sort.Slice(ids, func(i, j int) bool {
			if rank[ids[i]] != rank[ids[j]] {
				return rank[ids[i]] < rank[ids[j]]
			}
			return ids[i] < ids[j]
		})
	}
	return out
}

// paletteItems ranks actions, or the choices on offer, for the palette query.
func (m *Model) paletteItems(query string) []Action {
	all := m.actions()
	if m.choices != nil {
		all = m.choices
	}
	return rankBy(all, func(a Action) (string, string, bool) {
		ok, _ := a.Enabled(m)
		return a.ID, a.Title, ok
	}, query)
}

// rankBy is the palette's rule. Blank, it is what applies now, as help is;
// typing finds the rest, best matches first.
func rankBy[T any](all []T, about func(T) (id, title string, applies bool), query string) []T {
	if query == "" {
		var now []T
		for _, a := range all {
			if _, _, ok := about(a); ok {
				now = append(now, a)
			}
		}
		return now
	}
	q := strings.ToLower(query)
	type scored struct {
		a T
		s int
	}
	var out []scored
	for _, a := range all {
		id, title, _ := about(a)
		hay := strings.ToLower(id + " " + title)
		score := 0
		for _, word := range strings.Fields(q) {
			if !strings.Contains(hay, word) {
				score = -1
				break
			}
			if strings.HasPrefix(strings.ToLower(title), word) {
				score += 2
			}
			score++
		}
		if score >= 0 {
			out = append(out, scored{a, score})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].s > out[j].s })
	items := make([]T, len(out))
	for i, s := range out {
		items[i] = s.a
	}
	return items
}

// clearDeskCmds releases every pane on the desk, box attaches included,
// and flashes okf when it is given. nil when eg is not on a desk.
func (m *Model) clearDeskCmds(okf string) []tea.Cmd {
	e := m.deskEnv()
	if e == nil {
		return nil
	}
	m.holdSettle()
	m.pinned = nil
	m.cancelComing("")
	var cmds []tea.Cmd
	for key, r := range m.remoteDesk {
		delete(m.remoteDesk, key)
		for _, b := range m.envs {
			if b.Name == r.Host {
				cmds = append(cmds, m.call(b, "focus.release", proto.ReleaseParams{Session: r.Session}, nil, ""))
			}
		}
	}
	return append(cmds, m.call(e, "desk.clear", proto.DeskClearParams{Client: e.client}, nil, okf))
}
