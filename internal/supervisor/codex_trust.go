package supervisor

// Codex asks once per folder whether to trust it, the way Claude Code does
// (claude_trust.go), and an agent launched with a brief in a new worktree
// would sit at that question. The answer lives in Codex's config,
// $CODEX_HOME/config.toml (~/.codex/config.toml), as a table
// [projects."<real path>"] with trust_level = "trusted". Launching Codex in
// a thread appends that table for the worktree. Nothing else in the file is
// touched: it is the user's, with comments and order a TOML encoder would
// lose, so the table is appended as text. A folder that already has a table
// keeps it, whatever it says; "untrusted" is the user's answer.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/nornscode/egdir/internal/hook"
)

// codexHome is where Codex keeps its config: $CODEX_HOME, else ~/.codex.
func codexHome(home string) string {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir
	}
	return filepath.Join(home, ".codex")
}

// trustCodexFolder marks dir trusted in the Codex config at path. A missing
// file is made with only that table; a file that does not parse is an error
// and is left alone.
func trustCodexFolder(path, dir string) error {
	trustMu.Lock()
	defer trustMu.Unlock()
	dir = realPath(dir)
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var cfg struct {
		Projects map[string]map[string]any `toml:"projects"`
	}
	if _, err := toml.Decode(string(data), &cfg); err != nil {
		return fmt.Errorf("%s does not parse as TOML; trust for %s not recorded: %v", path, dir, err)
	}
	if _, ok := cfg.Projects[dir]; ok {
		return nil
	}
	var b strings.Builder
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "\n[projects.%s]\ntrust_level = \"trusted\"\n", hook.TOMLString(dir))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
