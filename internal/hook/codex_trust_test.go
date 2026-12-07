package hook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// Hashes Codex 0.174 wrote into a real config.toml when a person trusted
// these hooks; ours must come out the same.
func TestCodexHookHashMatchesCodex(t *testing.T) {
	ten := uint64(10)
	bash := "Bash"
	cases := []struct {
		event   string
		matcher *string
		command string
		timeout *uint64
		want    string
	}{
		{"stop", nil, "/Users/amackera/.codex/hooks/ccmux-stop.sh", nil, "sha256:0ce64963b8f69f41f2dd6da8ddf532918c286dbfa280e6e3054ee637ecd890fa"},
		{"session_start", nil, "bash '/Users/amackera/.codex/herdr-agent-state.sh' session", &ten, "sha256:4090e5ce8d861962ecb3c49d753f76afe64590ffb3c167d5b0b75afc0faa49c0"},
		{"pre_tool_use", &bash, "'/Users/amackera/.codex/hooks/rtk-rewrite.sh'", nil, "sha256:86558b29e053b96db1704028bce465f1843929dd9d12f0c0e8fa68398910f006"},
	}
	for _, c := range cases {
		if got := codexHookHash(c.event, c.matcher, c.command, c.timeout, false); got != c.want {
			t.Errorf("%s %s: %s, want %s", c.event, c.command, got, c.want)
		}
	}
}

// With ~/.codex there, eg hooks adds egdir-notify to hooks.json beside the
// user's own and trusts each entry in config.toml, keeping the rest of both;
// a second run changes nothing. Without it, Codex is left alone.
func TestInstallCodex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	if changed, err := InstallCodex(); err != nil || len(changed) != 0 {
		t.Fatalf("without ~/.codex: %v %v", changed, err)
	}
	dir := filepath.Join(home, ".codex")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "hooks.json"), []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"mine.sh"}]}]}}`), 0o644)
	own := "# mine\nmodel = \"gpt-6\"\n\n[hooks.state]\n\n[hooks.state.\"x:stop:0:0\"]\ntrusted_hash = \"sha256:abc\""
	_ = os.WriteFile(filepath.Join(dir, "config.toml"), []byte(own), 0o600)
	changed, err := InstallCodex()
	if err != nil || len(changed) != 2 {
		t.Fatalf("first install: %v %v", changed, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	if !strings.HasPrefix(string(b), own+"\n") {
		t.Fatalf("the user's config was changed:\n%s", b)
	}
	var cfg struct {
		Model string
		Hooks struct {
			State map[string]struct {
				TrustedHash string `toml:"trusted_hash"`
			}
		}
	}
	if _, err := toml.Decode(string(b), &cfg); err != nil {
		t.Fatalf("config no longer parses: %v\n%s", err, b)
	}
	hooks := filepath.Join(dir, "hooks.json")
	stop := cfg.Hooks.State[hooks+":stop:1:0"].TrustedHash
	if cfg.Model != "gpt-6" || len(cfg.Hooks.State) != 1+len(CodexEvents) || stop != codexHookHash("stop", nil, "egdir-notify", nil, false) {
		t.Fatalf("config: %+v", cfg)
	}
	if _, ok := cfg.Hooks.State[hooks+":stop:0:0"]; ok {
		t.Fatal("the user's own hook was trusted")
	}
	if changed, err := InstallCodex(); err != nil || len(changed) != 0 {
		t.Fatalf("second install: %v %v", changed, err)
	}
}
