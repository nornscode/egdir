package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// A worktree gets a trusted table appended once; the user's file stays as it
// was above it, and a folder the user answered for keeps that answer.
func TestTrustCodexFolder(t *testing.T) {
	home := t.TempDir()
	wt := filepath.Join(home, "threads", "fix", "alpha")
	no := filepath.Join(home, "threads", "fix", "beta")
	for _, d := range []string{wt, no} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(home, ".codex", "config.toml")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	own := "# mine\nmodel = \"gpt-6\"\n\n[projects." + `"` + realPath(no) + `"` + "]\ntrust_level = \"untrusted\"\n"
	_ = os.WriteFile(path, []byte(own), 0o600)
	for i := 0; i < 2; i++ {
		if err := trustCodexFolder(path, wt); err != nil {
			t.Fatal(err)
		}
		if err := trustCodexFolder(path, no); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), own) || strings.Count(string(b), "[projects.") != 2 {
		t.Fatalf("config:\n%s", b)
	}
	var cfg struct {
		Projects map[string]struct {
			TrustLevel string `toml:"trust_level"`
		}
	}
	if _, err := toml.Decode(string(b), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Projects[realPath(wt)].TrustLevel != "trusted" || cfg.Projects[realPath(no)].TrustLevel != "untrusted" {
		t.Fatalf("projects: %+v", cfg.Projects)
	}
}
