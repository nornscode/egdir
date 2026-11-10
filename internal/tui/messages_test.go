package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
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
