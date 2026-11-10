package tui

// What eg has said: a success flashes in the footer and goes; an error is a
// red block above the prompt until the next key, since it can land while a
// person types and a modal would take the keys. :messages lists both.

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// messagesKept is how many errors and flashes :messages can list.
const messagesKept = 20

type message struct {
	at   time.Time
	text string
	err  bool
}

func (m *Model) remember(text string, isErr bool) {
	m.messages = append(m.messages, message{time.Now(), text, isErr})
	if over := len(m.messages) - messagesKept; over > 0 {
		m.messages = append([]message(nil), m.messages[over:]...)
	}
}

// setFlash puts a success in the footer. An empty one only clears it.
func (m *Model) setFlash(text string) {
	m.flash, m.flashAt = text, time.Now()
	if text != "" {
		m.remember(text, false)
	}
}

// fail holds an error above the prompt.
func (m *Model) fail(text string) {
	text = strings.TrimSpace(text)
	m.errText = text
	m.remember(text, true)
}

// errLines is the error block wrapped to w: as many lines as it needs, short
// of pushing the footer and the prompt off the pane.
func (m *Model) errLines(w int) []string {
	if m.errText == "" {
		return nil
	}
	lines := strings.Split(ansi.Wrap(m.errText, max(10, w-2), ""), "\n")
	if room := max(1, m.height-m.bodyTop()-len(m.askLines(w))-3); len(lines) > room {
		lines = append(lines[:room-1:room-1], "… the rest is in :messages")
	}
	for i, l := range lines {
		lines[i] = " " + errSt.Render(strings.TrimRight(l, " "))
	}
	return lines
}

// messageLines lists the messages newest first, for a width, each with its
// time and later lines indented under its text.
func (m *Model) messageLines(width int) []string {
	out := []string{bold.Render(" messages"), ""}
	if len(m.messages) == 0 {
		return append(out, dim.Render(" no errors or flashes yet"))
	}
	const stamp = "15:04:05"
	for i := len(m.messages) - 1; i >= 0; i-- {
		msg := m.messages[i]
		for j, l := range strings.Split(ansi.Wrap(msg.text, max(10, width-len(stamp)-4), ""), "\n") {
			lead := strings.Repeat(" ", len(stamp))
			if j == 0 {
				lead = msg.at.Format(stamp)
			}
			if msg.err {
				l = errSt.Render(l)
			}
			out = append(out, " "+dim.Render(lead)+"  "+l)
		}
	}
	return out
}

// showMessages opens the list the way help opens.
func (m *Model) showMessages() tea.Cmd { return m.openPager(m.messageLines) }

// shortTitle is an action's title up to its first clause: "Close the thread
// (asks first): …" reads "Close the thread".
func shortTitle(title string) string {
	if i := strings.IndexAny(title, ":;("); i > 0 {
		return strings.TrimSpace(title[:i])
	}
	return title
}
