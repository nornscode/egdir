package hook

// Codex runs a hook from hooks.json only once a person has trusted it: at
// startup it lists the untrusted ones and waits, which would hold a Codex
// that eg launched with a brief. The answer is kept in config.toml as
//
//	[hooks.state."<hooks.json path>:<event>:<group>:<handler>"]
//	trusted_hash = "sha256:<hex>"
//
// where the hash is SHA-256 over the compact, key-sorted JSON of the hook's
// normalized identity: {"event_name", "matcher" when set, "hooks": [the one
// handler with "type", "command", "timeout", "async"]}. That is Codex's
// hook_hash (codex-rs/hooks/src/engine/discovery.rs, checked against
// Codex 0.174). eg writes it for its own entries only, the ones it just
// put there, and appends the tables as text so the user's file keeps its
// comments and order. Should Codex change the recipe, the hash stops
// matching and Codex asks, as it would have anyway.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// codexEventKeys are Codex's names for the events in its trust keys.
var codexEventKeys = map[string]string{
	"SessionStart": "session_start", "UserPromptSubmit": "user_prompt_submit",
	"PermissionRequest": "permission_request", "Stop": "stop",
	"SessionEnd": "session_end", "PostToolUse": "post_tool_use",
}

// codexHookHash is Codex's trust hash for one command handler.
func codexHookHash(eventKey string, matcher *string, command string, timeout *uint64, async bool) string {
	t := uint64(600)
	if eventKey == "session_end" || eventKey == "interrupt" {
		t = 1
	}
	if timeout != nil {
		t = *timeout
	}
	if eventKey == "session_end" || eventKey == "interrupt" {
		t = min(max(t, 1), 3)
	} else {
		t = max(t, 1)
	}
	identity := map[string]any{
		"event_name": eventKey,
		"hooks":      []any{map[string]any{"type": "command", "command": command, "timeout": t, "async": async}},
	}
	if matcher != nil {
		identity["matcher"] = *matcher
	}
	b, _ := json.Marshal(identity) // encoding/json sorts map keys and writes no spaces
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// trustCodexHooks records trust in config.toml beside hooksPath for each
// egdir-notify handler in hooksPath that has no state yet. A handler with
// fields beyond the ones hashed is left for Codex to ask about, and so is
// one whose state the user already set. It says whether it wrote.
func trustCodexHooks(hooksPath string) (bool, error) {
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		return false, err
	}
	var file struct {
		Hooks map[string][]struct {
			Matcher *string          `json:"matcher"`
			Hooks   []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return false, fmt.Errorf("%s: %w", hooksPath, err)
	}
	configPath := filepath.Join(filepath.Dir(hooksPath), "config.toml")
	config, err := os.ReadFile(configPath)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	var cfg struct {
		Hooks struct {
			State map[string]map[string]any `toml:"state"`
		} `toml:"hooks"`
	}
	if _, err := toml.Decode(string(config), &cfg); err != nil {
		return false, fmt.Errorf("%s does not parse as TOML; Codex will ask to trust egdir-notify: %v", configPath, err)
	}
	var add strings.Builder
	for _, ev := range CodexEvents {
		key := codexEventKeys[ev]
		for g, group := range file.Hooks[ev] {
			for h, handler := range group.Hooks {
				command, _ := handler["command"].(string)
				if handler["type"] != "command" || filepath.Base(command) != "egdir-notify" {
					continue
				}
				var timeout *uint64
				async := false
				plain := true
				for k, v := range handler {
					switch k {
					case "type", "command":
					case "timeout":
						f, ok := v.(float64)
						if !ok || f < 0 {
							plain = false
						}
						n := uint64(f)
						timeout = &n
					case "async":
						async, plain = v == true, plain && (v == true || v == false)
					default:
						plain = false
					}
				}
				stateKey := fmt.Sprintf("%s:%s:%d:%d", hooksPath, key, g, h)
				if _, set := cfg.Hooks.State[stateKey]; set || !plain {
					continue
				}
				fmt.Fprintf(&add, "\n[hooks.state.%s]\ntrusted_hash = %q\n", TOMLString(stateKey), codexHookHash(key, group.Matcher, command, timeout, async))
			}
		}
	}
	if add.Len() == 0 {
		return false, nil
	}
	prefix := ""
	if len(config) > 0 && !strings.HasSuffix(string(config), "\n") {
		prefix = "\n"
	}
	f, err := os.OpenFile(configPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return false, err
	}
	if _, err := f.WriteString(prefix + add.String()); err != nil {
		f.Close()
		return false, err
	}
	return true, f.Close()
}

// TOMLString is s as a TOML basic string.
func TOMLString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
