package supervisor

// Claude Code asks once per folder whether to trust it, and an agent
// launched with a brief in a new worktree sits at that dialog until a
// person answers. The answer is per-project state in the user's global
// config, ~/.claude.json (or $CLAUDE_CONFIG_DIR/.claude.json): an entry
// under "projects" keyed by the folder's real absolute path, with
// "hasTrustDialogAccepted": true. Claude Code 2.1.322 reads it as
// projects[path].hasTrustDialogAccepted, walking up from the working
// directory. Opening a thread sets it for each worktree, which is what a
// person would do at the dialog for a folder made from a checkout they
// already work in.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// trustMu keeps two threads opening at once from losing each other's write.
var trustMu sync.Mutex

// claudeConfigPath is the global config Claude Code reads trust from.
func claudeConfigPath(home string) string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, ".claude.json")
	}
	return filepath.Join(home, ".claude.json")
}

// trustClaudeFolder marks dir as trusted in the config at path. Every other
// key, in the file and in the project's entry, is kept as it was; a file
// already saying so is not rewritten. A missing file is made with only that
// entry. A file that is not a JSON object is an error and is left alone.
func trustClaudeFolder(path, dir string) error {
	trustMu.Lock()
	defer trustMu.Unlock()
	dir = realPath(dir)
	top := map[string]json.RawMessage{}
	mode := os.FileMode(0o600)
	data, err := os.ReadFile(path)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return err
	default:
		if fi, err := os.Stat(path); err == nil {
			mode = fi.Mode().Perm()
		}
		if err := json.Unmarshal(data, &top); err != nil || top == nil {
			return fmt.Errorf("%s is not a JSON object; trust for %s not recorded", path, dir)
		}
	}
	projects := map[string]map[string]json.RawMessage{}
	if raw, ok := top["projects"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &projects); err != nil {
			return fmt.Errorf("%s: projects: %v", path, err)
		}
	}
	entry := projects[dir]
	if entry == nil {
		entry = map[string]json.RawMessage{}
	}
	if string(entry["hasTrustDialogAccepted"]) == "true" {
		return nil
	}
	entry["hasTrustDialogAccepted"] = json.RawMessage("true")
	projects[dir] = entry
	raw, err := json.Marshal(projects)
	if err != nil {
		return err
	}
	top["projects"] = raw
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	// Written beside and renamed, so a Claude Code reading the file never
	// sees half of it.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".claude.json.eg-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
