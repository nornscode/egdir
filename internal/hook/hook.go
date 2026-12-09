// Package hook carries egdir-notify, the Claude Code hook that records a
// window's state, so `eg hooks` can install it on any machine eg runs on.
// Codex and rude report through the same script.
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
// SubagentStart and SubagentStop count an agent's subagents, and StopFailure
// is a turn that died on an API error (docs/best-in-breed.md, slice B).
var Events = []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "Stop", "SessionEnd", "PostToolUse",
	"SubagentStart", "SubagentStop", "StopFailure"}

// CheckedClaude is the Claude Code version the hook's payloads were last
// checked against. None of the fields it reads carries a promise, so a
// newer Claude Code may say less; the hook then does what it did before.
const CheckedClaude = "2.1.340"

// CodexEvents are the ones Codex sends that egdir-notify reads. Codex has no
// Notification; it asks through PermissionRequest.
var CodexEvents = []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "Stop", "SessionEnd", "PostToolUse"}

// Install writes the hook to ~/.local/bin/egdir-notify and merges it into
// ~/.claude/settings.json, and into Codex's hooks.json and rude's init where
// those are used, keeping whatever else is there. It returns what it changed.
func Install() ([]string, error) {
	changed, err := installClaude()
	if err != nil {
		return changed, err
	}
	more, err := InstallCodex()
	changed = append(changed, more...)
	if err != nil {
		return changed, err
	}
	more, err = InstallRude()
	return append(changed, more...), err
}

// CodexHome is where Codex keeps its config: $CODEX_HOME, else ~/.codex.
func CodexHome() (string, error) {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

// InstallCodex merges egdir-notify into Codex's hooks.json when Codex is
// used here (its home exists), and records it as trusted in Codex's
// config.toml so Codex runs it without asking (codex_trust.go). Codex takes
// the same hook shape and payload as Claude Code.
func InstallCodex() ([]string, error) {
	dir, err := CodexHome()
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, nil
	}
	path := filepath.Join(dir, "hooks.json")
	var changed []string
	merged, err := mergeHooks(path, CodexEvents)
	if err != nil {
		return nil, err
	}
	if merged {
		changed = append(changed, path)
	}
	trusted, err := trustCodexHooks(path)
	if trusted {
		changed = append(changed, filepath.Join(dir, "config.toml"))
	}
	return changed, err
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
	merged, err := mergeHooks(settingsPath, Events)
	if err != nil {
		return changed, err
	}
	if merged {
		changed = append(changed, settingsPath)
	}
	return changed, nil
}

// mergeHooks adds egdir-notify to each event in the "hooks" of the JSON file
// at path where it is missing, keeping everything else, and says whether it
// wrote the file.
func mergeHooks(path string, events []string) (bool, error) {
	settings := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &settings); err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	merged := false
	for _, ev := range events {
		entries, _ := hooks[ev].([]any)
		if hasHook(entries, "egdir-notify") {
			continue
		}
		entries = append(entries, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "egdir-notify"}}})
		hooks[ev] = entries
		merged = true
	}
	if !merged {
		return false, nil
	}
	settings["hooks"] = hooks
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	b, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return false, err
	}
	return true, nil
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
