package tui

// What eg has said: a success is a toast over the foot of the list, wrapped
// to the pane, and goes; an error takes no room at all, only a count in the
// footer's ! until view.messages (! or m) is opened. A warning is a state
// that lasts, such as a host that is unreachable: counted in the same !
// (amber while it is alone) and pinned atop the messages until the state
// ends, however often they are read. Either can land while a person types,
// so it must neither take the keys nor squeeze the list.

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
	if isErr {
		m.unread++
	}
	if over := len(m.messages) - messagesKept; over > 0 {
		m.messages = append([]message(nil), m.messages[over:]...)
	}
}

// setFlash puts up a success as a toast. An empty one only clears it.
func (m *Model) setFlash(text string) {
	m.flash, m.flashAt = text, time.Now()
	if text != "" {
		m.remember(text, false)
	}
}

// fail files an error with the messages; the footer counts it.
func (m *Model) fail(text string) {
	m.remember(strings.TrimSpace(text), true)
}

// lastError is the newest error eg has said, or "".
func (m *Model) lastError() string {
	for i := len(m.messages) - 1; i >= 0; i-- {
		if m.messages[i].err {
			return m.messages[i].text
		}
	}
	return ""
}

// warnings are the states that last and want a person to know: each host
// that is not connected, and why, as last said. They are not kept; they are
// read off the hosts each time.
func (m *Model) warnings() []string {
	var out []string
	for _, e := range m.envs {
		if e.Off {
			continue
		}
		switch e.Err {
		case "", "connecting":
		case "unreachable":
			w := e.Name + " is unreachable"
			if e.why != "" {
				w += ": " + e.why
			}
			out = append(out, w+"; retrying")
		default:
			out = append(out, e.Name+": "+e.Err)
		}
	}
	return out
}

// messageLines lists the warnings pinned first, then the messages newest first, for a width, each with its
// time and later lines indented under its text.
func (m *Model) messageLines(width int) []string {
	out := []string{bold.Render(" messages"), ""}
	const stamp = "15:04:05"
	warns := m.warnings()
	for _, w := range warns {
		for j, l := range strings.Split(ansi.Wrap(w, max(10, width-len(stamp)-4), ""), "\n") {
			lead := strings.Repeat(" ", len(stamp))
			if j == 0 {
				lead = attnSt.Render(padRight("! now", len(stamp)))
			} else {
				lead = dim.Render(lead)
			}
			out = append(out, " "+lead+"  "+attnSt.Render(l))
		}
	}
	pinned := len(warns) > 0
	for _, e := range m.envs {
		if e.Off {
			out = append(out, " "+dim.Render(padRight("off", len(stamp))+"  "+e.Name+" is off; eg host on "+e.Name+" or the palette turns it on"))
			pinned = true
		}
	}
	if pinned {
		out = append(out, "")
	}
	if len(m.messages) == 0 {
		if pinned {
			return out
		}
		return append(out, dim.Render(" no errors or flashes yet"))
	}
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

// showMessages opens the list the way help opens; its errors are read.
func (m *Model) showMessages() tea.Cmd {
	m.unread = 0
	return m.openPager(m.messageLines)
}

func padRight(s string, n int) string { return s + strings.Repeat(" ", max(0, n-ansi.StringWidth(s))) }

// toastLines is a fresh flash as a card for a pane w wide: an accent bar
// down its left and the text wrapped beside it, nothing cut off.
func (m *Model) toastLines(w int) []string {
	if !m.flashing() {
		return nil
	}
	bar := keySt.Render("▌") + " "
	var out []string
	for _, l := range strings.Split(ansi.Wrap(m.flash, max(10, w-4), ""), "\n") {
		out = append(out, " "+bar+strings.TrimRight(l, " "))
	}
	return out
}

// overToast lays the toast over the last lines of body, which is h lines w wide.
func (m *Model) overToast(body string, w, h int) string {
	toast := m.toastLines(w)
	if len(toast) == 0 || h < len(toast)+2 {
		return body
	}
	lines := strings.Split(body, "\n")
	start := len(lines) - len(toast)
	lines[start-1] = strings.Repeat(" ", w) // a blank line above it, so it reads apart from the rows
	for i, t := range toast {
		lines[start+i] = t + strings.Repeat(" ", max(0, w-ansi.StringWidth(t)))
	}
	return strings.Join(lines, "\n")
}

// shortTitle is an action's title up to its first clause: "Settle the thread
// (asks first): …" reads "Settle the thread".
func shortTitle(title string) string {
	if i := strings.IndexAny(title, ":;("); i > 0 {
		return strings.TrimSpace(title[:i])
	}
	return title
}
