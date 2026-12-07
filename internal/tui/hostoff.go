package tui

// A host turned off is not dialed, shown, or warned about until it is
// turned on; the choice outlives the TUI (config.SetHostOff), and eg host
// off|on makes the same one from a shell.

import (
	tea "charm.land/bubbletea/v2"

	"github.com/nornscode/egdir/internal/proto"
)

// hostPower offers each host, to turn off or on.
func (m *Model) hostPower() tea.Cmd {
	var choices []Action
	for _, e := range m.envs {
		e := e
		title := "Turn " + e.Name + " off: stop dialing it, hide it, no warning"
		if e.Off {
			title = "Turn " + e.Name + " on: dial it again"
		}
		choices = append(choices, Action{ID: "host.power." + e.Name, Title: title, Enabled: always, Run: func(m *Model) tea.Cmd {
			return m.setHostOff(e, !e.Off)
		}})
	}
	return m.openChoice("host ", choices)
}

// setHostOff turns a host off, dropping its connection and what it said,
// or on, dialing it at once.
func (m *Model) setHostOff(e *env, off bool) tea.Cmd {
	if m.saveHostOff != nil {
		if err := m.saveHostOff(e.Name, off); err != nil {
			m.fail(err.Error())
			return nil
		}
	}
	e.Off = off
	if off {
		if e.Client != nil {
			e.Client.Close()
		}
		e.Client, e.Err, e.why, e.state = nil, "", "", proto.State{}
		m.rebuild()
		m.setFlash(e.Name + " is off")
		return nil
	}
	e.Err = "connecting"
	m.rebuild()
	idx := e.idx
	return func() tea.Msg { return redialNow{idx} }
}
