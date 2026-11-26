// Package hook carries egdir-notify, the Claude Code hook that records a
// window's state, so `eg hooks` can install it on any machine eg runs on.
package hook

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

//go:embed egdir-notify
var Script []byte

// Rude is the rude extension that reports a rude session's state through
// egdir-notify, installed as ~/.rude/egdir.ts.
//
//go:embed egdir-rude.ts
var Rude []byte

// rudeInit is the init.ts written where there is none, or only rude's empty
// one: it loads the extension. Any other init.ts is the user's to edit.
const rudeInit = `import { homedir } from "node:os";

export default async (rude: any) => {
  await rude.load(` + "`${homedir()}/.rude/egdir.ts`" + `);
};
`

// Events the hook listens to; the same set box/claude/settings.json ships.
var Events = []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "Stop", "SessionEnd", "PostToolUse"}

// Install writes the hook to ~/.local/bin/egdir-notify and merges it into
// ~/.claude/settings.json, keeping whatever else is there. It returns what
// it changed.
func Install() ([]string, error) {
	changed, err := installClaude()
	if err != nil {
		return changed, err
	}
	more, err := InstallRude()
	return append(changed, more...), err
}

// InstallRude writes the rude extension to ~/.rude/egdir.ts when rude is
// used here (~/.rude exists), and an init.ts that loads it when there is
// none or only the empty default. An init.ts of the user's own that does not
// load it is an error naming the line to add; nothing of theirs is edited.
func InstallRude() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, ".rude")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, nil
	}
	var changed []string
	ext := filepath.Join(dir, "egdir.ts")
	if old, err := os.ReadFile(ext); err != nil || !bytes.Equal(old, Rude) {
		if err := os.WriteFile(ext, Rude, 0o644); err != nil {
			return nil, err
		}
		changed = append(changed, ext)
	}
	initPath := filepath.Join(dir, "init.ts")
	old, err := os.ReadFile(initPath)
	switch {
	case err == nil && bytes.Contains(old, []byte("egdir.ts")):
	case errors.Is(err, os.ErrNotExist) || (err == nil && emptyInit(old)):
		if err := os.WriteFile(initPath, []byte(rudeInit), 0o644); err != nil {
			return changed, err
		}
		changed = append(changed, initPath)
	case err != nil:
		return changed, err
	default:
		return changed, fmt.Errorf("%s does not load %s; add to its default export: await rude.load(`${homedir()}/.rude/egdir.ts`)", initPath, ext)
	}
	return changed, nil
}

// emptyInit is rude's default init.ts, which does nothing.
func emptyInit(b []byte) bool {
	s := strings.Join(strings.Fields(string(b)), " ")
	return s == "" || s == "export default (rude) => {};" || s == "export default (rude: any) => {};"
}

func installClaude() ([]string, error) {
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
