package tui

// The tracker: the header's count of what needs you wears a ◉, and when
// that count grows the ◉ pings, rings going out and back for about a
// second, the way a motion tracker answers a contact. Only a rise pings;
// eg's first look at the hosts does not.

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

const pingFrames = 6

type pingTick struct{}

// tracker is the mark before the header's count, with its rings while it
// pings.
func (m *Model) tracker() string {
	if m.pingLeft <= 0 {
		return "◉ "
	}
	rings := []int{1, 2, 3, 2, 1, 0}[(pingFrames-m.pingLeft)%pingFrames]
	return "◉" + strings.Repeat(")", rings) + " "
}

// maybePing starts a ping when more need a person than eg last saw.
func (m *Model) maybePing() tea.Cmd {
	n := m.attentionCount()
	if !m.attnKnown {
		if len(m.rows) > 0 {
			m.attnKnown, m.attnSeen = true, n
		}
		return nil
	}
	rose := n > m.attnSeen
	m.attnSeen = n
	if !rose || m.pingLeft > 0 {
		return nil
	}
	m.pingLeft = pingFrames
	return pingAfter()
}

func (m *Model) pinged() tea.Cmd {
	m.pingLeft--
	if m.pingLeft <= 0 {
		return nil
	}
	return pingAfter()
}

func pingAfter() tea.Cmd {
	return tea.Tick(160*time.Millisecond, func(time.Time) tea.Msg { return pingTick{} })
}
