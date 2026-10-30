package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// tmuxKey translates a Bubble Tea key press into what tmux send-keys wants:
// literal text, or a named key. ok is false for keys tmux has no name for.
func tmuxKey(msg tea.KeyPressMsg) (text, key string, ok bool) {
	if msg.Mod == 0 && msg.Text != "" {
		return msg.Text, "", true
	}
	if msg.Mod == tea.ModShift && msg.Text != "" {
		return msg.Text, "", true
	}
	s := msg.String()
	named := map[string]string{
		"enter": "Enter", "esc": "Escape", "backspace": "BSpace", "tab": "Tab", "shift+tab": "BTab",
		"up": "Up", "down": "Down", "left": "Left", "right": "Right", "home": "Home", "end": "End",
		"pgup": "PPage", "pgdown": "NPage", "delete": "DC", "insert": "IC", "space": "Space",
		"shift+up": "S-Up", "shift+down": "S-Down", "shift+left": "S-Left", "shift+right": "S-Right",
		"shift+enter": "S-Enter",
	}
	if k, found := named[s]; found {
		return "", k, true
	}
	for i := 1; i <= 12; i++ {
		if s == fmt.Sprintf("f%d", i) {
			return "", fmt.Sprintf("F%d", i), true
		}
	}
	if rest, found := strings.CutPrefix(s, "ctrl+"); found {
		if k, named := named[rest]; named {
			return "", "C-" + k, true
		}
		if len(rest) == 1 {
			return "", "C-" + rest, true
		}
		return "", "", false
	}
	if rest, found := strings.CutPrefix(s, "alt+"); found {
		if k, named := named[rest]; named {
			return "", "M-" + k, true
		}
		if len(rest) == 1 {
			return "", "M-" + rest, true
		}
	}
	return "", "", false
}
