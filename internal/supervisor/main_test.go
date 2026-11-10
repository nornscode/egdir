package supervisor

import (
	"os"
	"testing"
)

// Tests never write the real home: opening a thread links Claude memory and
// marks worktrees trusted in ~/.claude.json, so every test runs with a
// throwaway home unless it sets its own.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "eg-home")
	if err != nil {
		panic(err)
	}
	userHome = func() (string, error) { return home, nil }
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
