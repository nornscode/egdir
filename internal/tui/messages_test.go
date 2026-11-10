package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
)

// An error is a block above the footer, wrapped to the pane and as tall as
// it needs; ticks and flashes leave it, a key clears it and still acts.
func TestErrorBlockWrapsAndHoldsUntilAKey(t *testing.T) {
	m := mixedModel()
	m.width = 48
	text := strings.TrimSpace(strings.Repeat("the supervisor said no ", 8))
	m.Update(errMsg{errors.New(text)})
	want := len(m.errLines(48))
	if want < 3 {
		t.Fatalf("%d lines for %d characters at 48 columns", want, len(text))
	}
	lines := view(m)
	if len(lines) != m.height {
		t.Fatalf("the screen is %d lines, the pane %d", len(lines), m.height)
	}
	var got []string
	for _, l := range lines[len(lines)-2-want : len(lines)-2] {
		if ansi.StringWidth(strings.TrimRight(l, " ")) > 48 {
			t.Fatalf("not wrapped: %q", l)
		}
		got = append(got, strings.TrimSpace(l))
	}
	if strings.Join(got, " ") != text {
		t.Fatalf("the block reads %q", got)
	}
	if strings.Contains(lines[len(lines)-2], "supervisor") {
		t.Fatalf("an error in the footer: %q", lines[len(lines)-2])
	}
	m.flashAt = time.Now().Add(-time.Hour)
	m.Update(tickMsg(time.Now()))
	m.Update(flashMsg("opened fix-login"))
	if m.errText != text {
		t.Fatal("only a key clears the error")
	}
	press(m, "esc") // the list has the keys
	if m.errText != "" || len(m.errLines(48)) != 0 {
		t.Fatalf("a key leaves the block: %q", m.errText)
	}
	// It lands while a person types: the key that clears it is still typed.
	press(m, "i")
	typeText(m, "ab")
	m.Update(errMsg{errors.New("late")})
	typeText(m, "c")
	if m.line.Value() != "abc" || m.errText != "" {
		t.Fatalf("line %q, error %q", m.line.Value(), m.errText)
	}
}

// A block taller than the pane leaves the footer and the prompt on it.
func TestErrorBlockFitsThePane(t *testing.T) {
	m := mixedModel()
	m.width, m.height = 48, 8
	m.Update(errMsg{errors.New(strings.Repeat("no\n", 40) + "end")})
	lines := view(m)
	if len(lines) != 8 || !strings.Contains(strings.Join(lines, "\n"), ":messages") {
		t.Fatalf("%d lines: %q", len(lines), lines)
	}
	if !strings.Contains(lines[6], "? help") {
		t.Fatalf("the footer went: %q", lines)
	}
}

// A key that does not apply says why in the block, by the title's first clause.
func TestRefusalIsAnError(t *testing.T) {
	m := mixedModel()
	m.selectID("a3")
	m.flash = ""
	press(m, "s")
	if m.flash != "" || !strings.HasPrefix(m.errText, "The thread's shell") || !strings.HasSuffix(m.errText, ": no thread selected") {
		t.Fatalf("flash %q, error %q", m.flash, m.errText)
	}
	if strings.Contains(m.errText, "ports and database") {
		t.Fatalf("the title's whole sentence: %q", m.errText)
	}
}

// :messages keeps the last twenty errors and flashes, newest first, with
// their times, and opens as help does.
func TestMessagesKeepTwenty(t *testing.T) {
	m := mixedModel()
	m.messages = nil
	for i := 0; i < 15; i++ {
		m.Update(flashMsg(fmt.Sprintf("flash %d", i)))
		m.Update(errMsg{fmt.Errorf("oops %d", i)})
	}
	if len(m.messages) != messagesKept {
		t.Fatalf("kept %d", len(m.messages))
	}
	lines := m.messageLines(80)
	body := lines[2:]
	if len(body) != 20 {
		t.Fatalf("%d lines: %q", len(body), body)
	}
	plain := ansi.Strip(body[0])
	if !strings.HasSuffix(plain, "oops 14") || !strings.Contains(plain, time.Now().Format("15:04")) {
		t.Fatalf("newest first, with its time: %q", plain)
	}
	if last := ansi.Strip(body[19]); !strings.HasSuffix(last, "flash 5") {
		t.Fatalf("the twentieth back: %q", last)
	}
	press(m, "esc")
	press(m, "i")
	typeText(m, ":messages")
	press(m, "enter")
	if m.mode != modeHelp || !strings.Contains(strings.Join(view(m), "\n"), "oops 14") {
		t.Fatalf(":messages: mode %v", m.mode)
	}
	press(m, "esc")
	if m.mode != modeNav {
		t.Fatalf("esc closes it: %v", m.mode)
	}
	press(m, "?")
	if !strings.Contains(strings.Join(view(m), "\n"), "keys") {
		t.Fatal("help is still help")
	}
}

func footerLine(m *Model) string {
	lines := view(m)
	return strings.TrimRight(lines[len(lines)-2], " ")
}

// The footer's keys follow the selection, each by help's rule, on one line
// at 48 columns; at the prompt, where those keys are text, there are none.
func TestFooterKeysFollowTheSelection(t *testing.T) {
	m := mixedModel()
	m.width = 48
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	m.envs[0].state.Agents[2].PaneID = "%9"
	m.rebuild()
	m.setFocus(focusList)
	m.flash = ""
	sel := func(pick func(r row) bool) {
		t.Helper()
		for i, r := range m.rows {
			if pick(r) {
				m.moveTo(i)
				return
			}
		}
		t.Fatal("no such row")
	}
	check := func(want string) {
		t.Helper()
		got := footerLine(m)
		if got != " ? help  q quit"+want {
			t.Fatalf("footer %q, want the keys %q", got, want)
		}
		if ansi.StringWidth(got) > 48 {
			t.Fatalf("%d columns: %q", ansi.StringWidth(got), got)
		}
	}
	// By help's rule: every key named is one help lists now.
	inHelp := func() {
		t.Helper()
		help := ansi.Strip(strings.Join(m.helpLines(120), "\n"))
		for _, h := range m.footerHints() {
			if !strings.Contains(help, h.id) {
				t.Fatalf("%s is in the footer and not in help", h.id)
			}
		}
	}
	sel(func(r row) bool { return r.thread != nil })
	check("  enter open  d diff  s shell")
	inHelp()
	sel(func(r row) bool { return r.agent != nil && r.agent.ID == "a3" })
	check("  enter open  p pull  f attach")
	inHelp()
	sel(func(r row) bool { return r.wsID == "ws1" })
	check("  enter open  t thread  c shell")
	inHelp()
	m.setFocus(focusPrompt)
	check("")
	// Outside tmux the desk's keys do not apply, so they are not named.
	m.setFocus(focusList)
	m.envs[0].client = proto.ClientInfo{}
	sel(func(r row) bool { return r.agent != nil && r.agent.ID == "a3" })
	check("  enter open  f attach  t thread")
}

// A narrow pane drops a whole key
// rather than cutting one.
func TestFooterDropsWholeKeys(t *testing.T) {
	m := mixedModel()
	m.setFocus(focusList)
	m.selectID("a3")
	m.width = 30
	m.flash = ""
	if got := footerLine(m); got != " ? help  q quit  enter open" {
		t.Fatalf("%q", got)
	}
}

// A key two actions share is named for the one it runs on this row, and
// not at all where that one does not apply.
func TestFooterNamesASharedKeyForItsRow(t *testing.T) {
	m, _, _ := serviceModel(t)
	selectItem(t, m, func(it *item) bool { return it.kind == "service" && it.thread == "" })
	m.setFocus(focusList)
	m.flash = ""
	if got := footerLine(m); !strings.Contains(got, "t tunnel") || strings.Contains(got, "t thread") {
		t.Fatalf("on a service: %q", got)
	}
	m.envs[0].Box = nil // the tunnel does not apply here, and t still means it
	if got := footerLine(m); strings.Contains(got, "t tunnel") || strings.Contains(got, "t thread") {
		t.Fatalf("with no tunnel to open: %q", got)
	}
}
