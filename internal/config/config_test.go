package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "eg.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMissingFileIsDefaults(t *testing.T) {
	cfg, err := LoadFile(filepath.Join(t.TempDir(), "none.toml"))
	if err != nil || cfg.Tmux.MainSession != "main" || cfg.Supervisor.Poll.Duration != 2*time.Second {
		t.Fatal(err, cfg)
	}
}

func TestMergeKeepsUnmentionedDefaults(t *testing.T) {
	cfg, err := LoadFile(write(t, `
[tmux]
socket_name = "egtest"
[keys]
"agent.focus" = ["enter"]
[profiles.claude]
command = ["claude", "--model", "opus"]
[profiles.aider]
command = ["aider"]
interrupt = ["C-c"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tmux.SocketName != "egtest" || cfg.Tmux.MainSession != "main" {
		t.Fatalf("tmux: %+v", cfg.Tmux)
	}
	if strings.Join(cfg.Keys["agent.focus"], ",") != "enter" || strings.Join(cfg.Keys["nav.down"], ",") != "j,down" {
		t.Fatalf("keys: %v", cfg.Keys)
	}
	if strings.Join(cfg.Keys["agent.interact"], ",") != "" || strings.Join(cfg.Keys["board.type"], ",") != "i" {
		t.Fatalf("enter should have moved off agent.interact and left other defaults: %v %v", cfg.Keys["agent.interact"], cfg.Keys["board.type"])
	}
	if cfg.Profiles["claude"].Command[2] != "opus" || cfg.Profiles["aider"].Interrupt[0] != "C-c" || cfg.Profiles["codex"].Command[0] != "codex" {
		t.Fatalf("profiles: %v", cfg.Profiles)
	}
}

func TestErrorsNameTheFix(t *testing.T) {
	cases := map[string]string{
		"[keys]\n\"agent.fly\" = [\"f\"]":                         "no such action",
		"[keys]\n\"agent.ack\" = [\"j\"]\n\"nav.down\" = [\"j\"]": "bound to both",
		"[defaults]\nprofile = \"nope\"":                          "not in [profiles]",
		"[profiles.x]\ncommand = [\"a\", \"b\"]\nshell = true":    "shell = true needs",
		"[supervisor]\npoll = \"10ms\"":                           "too fast",
		"[supervisor]\npoll = \"soon\"":                           "not a duration",
		"[paths]\nsock = \"x\"":                                   "unknown key",
	}
	for body, want := range cases {
		_, err := LoadFile(write(t, body))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want it to mention %q", body, err, want)
		}
	}
}
