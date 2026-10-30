package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestTmuxKey(t *testing.T) {
	cases := []struct {
		msg       tea.KeyPressMsg
		text, key string
		ok        bool
	}{
		{tea.KeyPressMsg{Code: 'a', Text: "a"}, "a", "", true},
		{tea.KeyPressMsg{Code: 'A', Text: "A", Mod: tea.ModShift}, "A", "", true},
		{tea.KeyPressMsg{Code: '/', Text: "/"}, "/", "", true},
		{tea.KeyPressMsg{Code: tea.KeyEnter}, "", "Enter", true},
		{tea.KeyPressMsg{Code: tea.KeyEscape}, "", "Escape", true},
		{tea.KeyPressMsg{Code: tea.KeyBackspace}, "", "BSpace", true},
		{tea.KeyPressMsg{Code: tea.KeyUp}, "", "Up", true},
		{tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, "", "BTab", true},
		{tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}, "", "C-c", true},
		{tea.KeyPressMsg{Code: 'x', Mod: tea.ModAlt}, "", "M-x", true},
		{tea.KeyPressMsg{Code: tea.KeyF5}, "", "F5", true},
		{tea.KeyPressMsg{Code: tea.KeyPgDown}, "", "NPage", true},
	}
	for _, c := range cases {
		text, key, ok := tmuxKey(c.msg)
		if text != c.text || key != c.key || ok != c.ok {
			t.Errorf("%s: got (%q, %q, %v), want (%q, %q, %v)", c.msg.String(), text, key, ok, c.text, c.key, c.ok)
		}
	}
}
