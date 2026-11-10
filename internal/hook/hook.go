// Package hook carries egdir-notify, the Claude Code hook that records a
// window's state, so `eg hooks` can install it on any machine eg runs on.
package hook

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed egdir-notify
var Script []byte

// Events the hook listens to; the same set box/claude/settings.json ships.
var Events = []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "Stop", "SessionEnd", "PostToolUse"}

// Install writes the hook to ~/.local/bin/egdir-notify and merges it into
// ~/.claude/settings.json, keeping whatever else is there. It returns what
// it changed.
func Install() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var changed []string
	bin := filepath.Join(home, ".local", "bin", "egdir-notify")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return nil, err
	}
	if old, err := os.ReadFile(bin); err != nil || !bytes.Equal(old, Script) {
		if err := os.WriteFile(bin, Script, 0o755); err != nil {
			return nil, err
		}
		changed = append(changed, bin)
	}
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	settings := map[string]any{}
	if b, err := os.ReadFile(settingsPath); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &settings); err != nil {
			return changed, fmt.Errorf("%s: %w", settingsPath, err)
		}
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	merged := false
	for _, ev := range Events {
		entries, _ := hooks[ev].([]any)
		if hasHook(entries, "egdir-notify") {
			continue
		}
		entries = append(entries, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "egdir-notify"}}})
		hooks[ev] = entries
		merged = true
	}
	if merged {
		settings["hooks"] = hooks
		if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
			return changed, err
		}
		b, _ := json.MarshalIndent(settings, "", "  ")
		if err := os.WriteFile(settingsPath, append(b, '\n'), 0o600); err != nil {
			return changed, err
		}
		changed = append(changed, settingsPath)
	}
	return changed, nil
}

func hasHook(entries []any, command string) bool {
	for _, e := range entries {
		m, _ := e.(map[string]any)
		inner, _ := m["hooks"].([]any)
		for _, h := range inner {
			hm, _ := h.(map[string]any)
			if c, _ := hm["command"].(string); c == command || filepath.Base(c) == command {
				return true
			}
		}
	}
	return false
}
