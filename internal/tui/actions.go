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

func needsLive(m *Model) (bool, string) {
	a := m.selected()
	if a == nil {
		return false, "no agent selected"
	}
	if a.Lifecycle != model.LifecycleLive {
		return false, fmt.Sprintf("%s is %s", a.Name, a.Lifecycle)
	}
	return true, ""
}

// needsPane: something that takes keys, an agent or a shell.
func needsPane(m *Model) (bool, string) {
	a := m.selected()
	if a == nil {
		return false, "no agent selected"
	}
	if a.Lifecycle != model.LifecycleLive && a.Lifecycle != model.LifecycleShell {
		return false, fmt.Sprintf("%s is %s", a.Name, a.Lifecycle)
	}
	return true, ""
}

func needsBoard(m *Model) (bool, string) {
	if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != "" {
		return true, ""
	}
	return false, "select a workspace to use its board"
}

func needsWindow(m *Model) (bool, string) {
	a := m.selected()
	if a == nil {
		return false, "no agent selected"
	}
	if a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown {
		return false, fmt.Sprintf("%s has no window (%s)", a.Name, a.Lifecycle)
	}
	return true, ""
}

func (m *Model) actions() []Action {
	return []Action{
		{"nav.down", "Move down", always, func(m *Model) tea.Cmd { m.move(1); return nil }},
		{"nav.up", "Move up", always, func(m *Model) tea.Cmd { m.move(-1); return nil }},
		{"nav.top", "Go to top", always, func(m *Model) tea.Cmd { m.moveTo(0); return nil }},
		{"nav.bottom", "Go to bottom", always, func(m *Model) tea.Cmd { m.moveTo(len(m.rows) - 1); return nil }},
		{"nav.page_down", "Page down", always, func(m *Model) tea.Cmd { m.move(m.listHeight() / 2); return nil }},
		{"nav.page_up", "Page up", always, func(m *Model) tea.Cmd { m.move(-m.listHeight() / 2); return nil }},
		{"agent.focus", "Full screen: hand this whole terminal to the agent's pane", needsWindow, (*Model).focus},
		{"agent.interact", "Interact: type into the window under the cursor, or into the board's focused tile on a workspace row; on an environment heading, fold or unfold everything but the path to it", func(m *Model) (bool, string) {
			if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].envHeader {
				return true, ""
			}
			if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != "" {
				if m.target() == nil {
					return false, "no window to type into"
				}
				return true, ""
			}
			return needsPane(m)
		}, func(m *Model) tea.Cmd {
			if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].envHeader {
				return m.foldAll()
			}
			return m.interactStart()
		}},
		{"board.type", "Type into the window under the cursor, or the one shown in the board's focused panel", func(m *Model) (bool, string) {
			a := m.target()
			if a == nil {
				return false, "no window selected"
			}
			if a.Lifecycle != model.LifecycleLive && a.Lifecycle != model.LifecycleShell {
				return false, fmt.Sprintf("%s is %s", a.Name, a.Lifecycle)
			}
			return true, ""
		}, (*Model).interactStart},
		{"board.next_tab", "Board: show the next window in the focused panel", needsBoard, func(m *Model) tea.Cmd { return m.cycleTab(1) }},
		{"board.prev_tab", "Board: show the previous window in the focused panel", needsBoard, func(m *Model) tea.Cmd { return m.cycleTab(-1) }},
		{"board.next_panel", "Board: focus the next panel (agents, shells, servers)", needsBoard, func(m *Model) tea.Cmd { return m.cyclePanel(1) }},
		{"board.prev_panel", "Board: focus the previous panel", needsBoard, func(m *Model) tea.Cmd { return m.cyclePanel(-1) }},
		{"env.toggle", "Fold or unfold this level: the environment or workspace under the cursor (on a window, its workspace)", always, (*Model).toggleEnv},
		{"agent.fit", "Resize the agent's pane to this panel even while others view it", needsLive, func(m *Model) tea.Cmd {
			m.fitOnce = true
			return m.watch()
		}},
		{"agent.last", "Focus last agent", func(m *Model) (bool, string) {
			if m.lastFocused == "" {
				return false, "nothing focused yet"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { m.selectID(m.lastFocused); return m.focus() }},
		{"agent.next_attention", "Jump to next agent needing attention", func(m *Model) (bool, string) {
			if m.attentionCount() == 0 {
				return false, "nobody needs you"
			}
			return true, ""
		}, func(m *Model) tea.Cmd { m.nextAttention(); return nil }},
		{"agent.interrupt", "Interrupt agent (its profile's interrupt key)", needsLive, func(m *Model) tea.Cmd {
			return m.call("agent.interrupt", m.selectedRef(), nil, "interrupt sent to %s")
		}},
		{"agent.ack", "Acknowledge attention", needsAgent, func(m *Model) tea.Cmd {
			return m.call("agent.ack", m.selectedRef(), nil, "%s acknowledged")
		}},
		{"agent.send", "Send a line to the agent", needsPane, func(m *Model) tea.Cmd { return m.openPrompt(promptSend) }},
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
			return m.call("agent.launch", map[string]any{"workspace": a.WorkspaceID, "name": a.Name, "resume": true, "profile": a.Profile}, nil, "%s resumed")
		}},
		{"workspace.create", "New project: directory + agent", always, func(m *Model) tea.Cmd { return m.openPrompt(promptNew) }},
		{"window.close", "Close the window (asks first); a gone window's record is forgotten", needsAgent, func(m *Model) tea.Cmd {
			if a := m.selected(); a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown {
				return m.call("agent.forget", m.selectedRef(), nil, "%s forgotten")
			}
			return m.openPrompt(promptKill)
		}},
		{"window.shell", "New shell in this workspace", func(m *Model) (bool, string) {
			if m.env() == nil {
				return false, "no environment selected"
			}
			return true, ""
		}, (*Model).newShell},
		{"window.rename", "Rename the window", needsWindow, func(m *Model) tea.Cmd { return m.openPrompt(promptRename) }},
		{"window.move_up", "Move the window up one place in its session", needsWindow, func(m *Model) tea.Cmd { return m.moveWindow(-1) }},
		{"window.move_down", "Move the window down one place in its session", needsWindow, func(m *Model) tea.Cmd { return m.moveWindow(1) }},
		{"view.filter", "Filter agents", always, func(m *Model) tea.Cmd { return m.openFilter() }},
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
		{"view.preview", "Toggle preview pane", always, func(m *Model) tea.Cmd {
			m.showPreview = !m.showPreview
			return m.watch()
		}},
		{"palette.open", "Command palette", always, func(m *Model) tea.Cmd { return m.openPalette() }},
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
