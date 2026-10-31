package tui

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/nornscode/egdir/internal/model"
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

func (m *Model) actions() []Action {
	return []Action{
		{"nav.down", "Move down", always, func(m *Model) tea.Cmd { m.move(1); return nil }},
		{"nav.up", "Move up", always, func(m *Model) tea.Cmd { m.move(-1); return nil }},
		{"nav.top", "Go to top", always, func(m *Model) tea.Cmd { m.moveTo(0); return nil }},
		{"nav.bottom", "Go to bottom", always, func(m *Model) tea.Cmd { m.moveTo(len(m.rows) - 1); return nil }},
		{"nav.page_down", "Page down", always, func(m *Model) tea.Cmd { m.move(m.bodyHeight() / 2); return nil }},
		{"nav.page_up", "Page up", always, func(m *Model) tea.Cmd { m.move(-m.bodyHeight() / 2); return nil }},
		{"agent.enter", "Enter: attach to a shell, or to an agent whose question is answered in its pane; type to any other agent; fold a heading", needsRows, (*Model).enter},
		{"agent.focus", "Attach: hand this whole terminal to the agent's pane", needsWindow, (*Model).focusAgent},
		{"prompt.focus", "Type at the prompt: Enter sends to the selected agent, or starts a thread", always, func(m *Model) tea.Cmd { return m.setFocus(focusPrompt) }},
		{"panel.focus", "Read the conversation: the keys scroll the panel", func(m *Model) (bool, string) {
			if m.panelWidth() <= 0 {
				return false, "the terminal is too narrow for a panel"
			}
			return needsTarget(m)
		}, func(m *Model) tea.Cmd { return m.setFocus(focusPanel) }},
		{"list.focus", "Back to the list", always, func(m *Model) tea.Cmd { return m.setFocus(focusList) }},
		{"env.toggle", "Fold or unfold this level: the environment, workspace, or thread under the cursor (on a window, what holds it)", needsRows, (*Model).toggleEnv},
		{"agent.last", "Attach to the agent you were in last", func(m *Model) (bool, string) {
			if m.lastFocused == "" {
				return false, "nothing focused yet"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { m.selectID(m.lastFocused); return m.focusAgent() }},
		{"agent.next_attention", "Jump to the next thread, then window, that needs you", func(m *Model) (bool, string) {
			if m.attentionCount() == 0 {
				return false, "nobody needs you"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { m.nextAttention(); return nil }},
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
		{"thread.close", "Close the thread (asks first): its windows close, its worktrees go, its branch stays", needsThread, (*Model).closeThread},
		{"open.dir", "Open the directory outside the terminal: Finder or the file manager here, VS Code over ssh on a box", func(m *Model) (bool, string) {
			_, why := m.openTarget()
			return why == "", why
		}, (*Model).openDir},
		{"agent.ack", "Acknowledge attention", needsTarget, func(m *Model) tea.Cmd {
			return m.call(m.env(), "agent.ack", m.selectedRef(), nil, m.target().Name+" acknowledged")
		}},
		{"agent.launch", "New window in this workspace: an agent (claude, codex) or a shell", always, func(m *Model) tea.Cmd { return m.openPrompt(promptLaunch) }},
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
		{"workspace.create", "New project: directory + agent", always, func(m *Model) tea.Cmd { return m.openPrompt(promptNew) }},
		{"window.close", "Close the window (asks first); a gone window's record is forgotten; on a thread's row, close the thread", func(m *Model) (bool, string) {
			if m.selectedThread() != nil {
				return true, ""
			}
			return needsAgent(m)
		}, func(m *Model) tea.Cmd {
			if m.selectedThread() != nil {
				return m.closeThread()
			}
			if a := m.selected(); a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown {
				return m.call(m.env(), "agent.forget", m.selectedRef(), nil, a.Name+" forgotten")
			}
			return m.openPrompt(promptKill)
		}},
		{"window.shell", "New shell in this workspace", func(m *Model) (bool, string) {
			if m.env() == nil {
				return false, "no environment"
			}
			return true, ""
		}, (*Model).newShell},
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
		{"view.gone", "Show or hide windows that are gone", always, func(m *Model) tea.Cmd {
			m.showGone = !m.showGone
			m.rebuild()
			return nil
		}},
		{"view.refresh", "Refresh from tmux now", always, func(m *Model) tea.Cmd { return m.reload(true) }},
		{"view.list_narrower", "Narrow the list (shift+left; drag the divider with the mouse, too)", always, func(m *Model) tea.Cmd { return m.setListWidth(m.listWidth() - 4) }},
		{"view.list_wider", "Widen the list (shift+right)", always, func(m *Model) tea.Cmd { return m.setListWidth(m.listWidth() + 4) }},
		{"palette.open", "Command palette", always, func(m *Model) tea.Cmd { return m.openPalette("") }},
		{"help.toggle", "Help", always, func(m *Model) tea.Cmd {
			if m.mode == modeHelp {
				m.mode = modeNav
			} else {
				m.mode = modeHelp
			}
			return nil
		}},
		{"app.quit", "Quit (agents keep running)", always, func(m *Model) tea.Cmd { return m.quit() }},
	}
}

// keysFor lists the keys bound to an action, for help and the palette.
func (m *Model) keysFor(id string) string {
	return strings.Join(m.cfg.Keys[id], " ")
}

// bindings inverts the keymap: key -> action id.
func bindings(keys map[string][]string) map[string]string {
	out := map[string]string{}
	for action, ks := range keys {
		for _, k := range ks {
			out[k] = action
		}
	}
	return out
}

// paletteItems ranks actions for the palette query.
func (m *Model) paletteItems(query string) []Action {
	all := m.actions()
	if query == "" {
		return all
	}
	q := strings.ToLower(query)
	type scored struct {
		a Action
		s int
	}
	var out []scored
	for _, a := range all {
		hay := strings.ToLower(a.ID + " " + a.Title)
		score := 0
		for _, word := range strings.Fields(q) {
			if !strings.Contains(hay, word) {
				score = -1
				break
			}
			if strings.HasPrefix(strings.ToLower(a.Title), word) {
				score += 2
			}
			score++
		}
		if score >= 0 {
			out = append(out, scored{a, score})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].s > out[j].s })
	items := make([]Action, len(out))
	for i, s := range out {
		items[i] = s.a
	}
	return items
}
