package supervisor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func readClaudeConfig(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func trusted(m map[string]any, dir string) bool {
	p, _ := m["projects"].(map[string]any)
	e, _ := p[dir].(map[string]any)
	return e["hasTrustDialogAccepted"] == true
}

// A missing config is made with the one entry; a second call changes nothing.
func TestTrustMissingConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	wt := filepath.Join(home, "threads", "fix", "alpha")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	path := claudeConfigPath(home)
	if path != filepath.Join(home, ".claude.json") {
		t.Fatalf("config path %q", path)
	}
	if err := trustClaudeFolder(path, wt); err != nil {
		t.Fatal(err)
	}
	if m := readClaudeConfig(t, path); !trusted(m, realPath(wt)) {
		t.Fatalf("not trusted: %v", m)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	before, _ := os.ReadFile(path)
	if err := trustClaudeFolder(path, wt); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("second call rewrote the file")
	}
}

// Other keys, other projects, and the project's own keys survive.
func TestTrustKeepsOtherContent(t *testing.T) {
	home := t.TempDir()
	wt := filepath.Join(home, "wt")
	_ = os.MkdirAll(wt, 0o755)
	wt = realPath(wt)
	path := filepath.Join(home, ".claude.json")
	orig := `{"numStartups": 7, "oauthAccount": {"x": 1}, "projects": {"/elsewhere": {"hasTrustDialogAccepted": true}, "` + wt + `": {"allowedTools": ["Bash"], "hasTrustDialogAccepted": false}}}`
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := trustClaudeFolder(path, wt); err != nil {
		t.Fatal(err)
	}
	m := readClaudeConfig(t, path)
	if m["numStartups"] != float64(7) || m["oauthAccount"] == nil {
		t.Fatalf("top-level keys lost: %v", m)
	}
	if !trusted(m, "/elsewhere") || !trusted(m, wt) {
		t.Fatalf("projects: %v", m["projects"])
	}
	e := m["projects"].(map[string]any)[wt].(map[string]any)
	if tools, _ := e["allowedTools"].([]any); len(tools) != 1 {
		t.Fatalf("project keys lost: %v", e)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode changed: %v", fi.Mode())
	}
}

// A file that is not a JSON object is left as it was.
func TestTrustLeavesBadConfig(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude.json")
	_ = os.WriteFile(path, []byte("not json"), 0o600)
	if err := trustClaudeFolder(path, home); err == nil {
		t.Fatal("bad config accepted")
	}
	if b, _ := os.ReadFile(path); string(b) != "not json" {
		t.Fatalf("bad config rewritten: %q", b)
	}
}

// The key is the real path, as Claude Code names a project.
func TestTrustUsesRealPathAndConfigDir(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "real")
	_ = os.MkdirAll(real, 0o755)
	link := filepath.Join(home, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, "cfg")
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	path := claudeConfigPath(home)
	if err := trustClaudeFolder(path, link); err != nil {
		t.Fatal(err)
	}
	if m := readClaudeConfig(t, filepath.Join(cfg, ".claude.json")); !trusted(m, realPath(real)) {
		t.Fatalf("not trusted by real path: %v", m)
	}
}
