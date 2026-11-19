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
	if strings.Join(cfg.Keys["agent.enter"], ",") != "" || strings.Join(cfg.Keys["thread.settle"], ",") != "x" {
		t.Fatalf("enter should have moved off agent.enter and left other defaults: %v %v", cfg.Keys["agent.enter"], cfg.Keys["thread.settle"])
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

func TestHostsTable(t *testing.T) {
	cfg, err := LoadFile(write(t, `
[hosts.local]
[hosts.box]
ssh = "me@box"
session = "main"
[defaults]
host = "box"
`))
	if err != nil || len(cfg.Warnings) != 0 {
		t.Fatal(err, cfg.Warnings)
	}
	hosts := cfg.HostList()
	if len(hosts) != 2 || hosts[0].Name != "local" || !hosts[0].Local() || hosts[1].SSH != "me@box" || hosts[1].Session != "main" {
		t.Fatalf("%+v", hosts)
	}
	if h, err := cfg.FindHost("box"); err != nil || h.SSH != "me@box" {
		t.Fatal(h, err)
	}
	if h, err := cfg.FindHost("x@y"); err != nil || h.SSH != "x@y" || h.Name != "x@y" {
		t.Fatal(h, err)
	}
	if _, err := cfg.FindHost("cloud"); err == nil || !strings.Contains(err.Error(), "local, box") {
		t.Fatalf("an unknown name should list the hosts: %v", err)
	}
	if _, err := LoadFile(write(t, "[defaults]\nhost = \"nowhere\"\n")); err == nil || !strings.Contains(err.Error(), "[hosts.nowhere]") {
		t.Fatalf("defaults.host must name a host: %v", err)
	}
}

func TestLegacyTablesLoadWithWarnings(t *testing.T) {
	cfg, err := LoadFile(write(t, `
[environments.local]
session = "main"
[environments.box]
host = "me@box"
[keys]
"env.toggle" = ["f"]
"workspace.create" = ["W"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 3 || !strings.Contains(cfg.Warnings[0], "[hosts.NAME]") || !strings.Contains(strings.Join(cfg.Warnings, " "), "host.toggle") {
		t.Fatalf("%q", cfg.Warnings)
	}
	if k := cfg.Keys["workspace.new"]; len(k) != 1 || k[0] != "W" {
		t.Fatalf("workspace.create should rebind workspace.new: %v", k)
	}
	hosts := cfg.HostList()
	if len(hosts) != 2 || hosts[0].Name != "local" || hosts[0].Session != "main" || hosts[1].SSH != "me@box" {
		t.Fatalf("%+v", hosts)
	}
	if k := cfg.Keys["host.toggle"]; len(k) != 1 || k[0] != "f" {
		t.Fatalf("env.toggle should rebind host.toggle: %v", cfg.Keys["host.toggle"])
	}
	if _, old := cfg.Keys["env.toggle"]; old {
		t.Fatal("env.toggle should not survive as an action")
	}

	// agent.launch and window.shell are shell.new now, their keys merged.
	cfg, err = LoadFile(write(t, "[keys]\n\"agent.launch\" = [\"c\"]\n\"window.shell\" = [\"S\"]\n"))
	if err != nil || len(cfg.Warnings) != 2 || !strings.Contains(cfg.Warnings[0], "shell.new") {
		t.Fatal(err, cfg.Warnings)
	}
	if k := cfg.Keys["shell.new"]; len(k) != 2 {
		t.Fatalf("shell.new keys: %v", k)
	}

	// The panel's keys are gone with it; an old file still loads.
	cfg, err = LoadFile(write(t, "[keys]\n\"panel.focus\" = [\"l\"]\n\"view.list_wider\" = [\">\"]\n"))
	if err != nil || len(cfg.Warnings) != 2 || !strings.Contains(cfg.Warnings[0], "gone with the conversation panel") {
		t.Fatal(err, cfg.Warnings)
	}
	if _, kept := cfg.Keys["panel.focus"]; kept {
		t.Fatal("panel.focus survived")
	}

	cfg, err = LoadFile(write(t, "[remote]\nhost = \"me@box\"\n"))
	if err != nil || len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "[hosts.box]") {
		t.Fatal(err, cfg.Warnings)
	}
	if hosts := cfg.HostList(); len(hosts) != 1 || hosts[0].Name != "box" || hosts[0].SSH != "me@box" {
		t.Fatalf("%+v", hosts)
	}
	if _, ok := cfg.LocalHost(); ok {
		t.Fatal("a [remote]-only config has no local host")
	}

	cfg, err = LoadFile(filepath.Join(t.TempDir(), "none.toml"))
	if err != nil || len(cfg.HostList()) != 1 || cfg.HostList()[0].Name != "local" {
		t.Fatal(err, cfg.HostList())
	}
}

func TestPortsAndPostgres(t *testing.T) {
	cfg, err := LoadFile(write(t, ""))
	if err != nil || cfg.Ports.Base != 4000 || cfg.Defaults.Postgres != "" {
		t.Fatalf("defaults: %v ports %+v postgres %q", err, cfg.Ports, cfg.Defaults.Postgres)
	}
	cfg, err = LoadFile(write(t, "[ports]\nbase = 5000\n[defaults]\npostgres = \"postgres://me:pw@localhost:5432\"\n"))
	if err != nil || cfg.Ports.Base != 5000 || cfg.Defaults.Postgres != "postgres://me:pw@localhost:5432" || cfg.Defaults.Profile != "claude" {
		t.Fatalf("merged: %v ports %+v defaults %+v", err, cfg.Ports, cfg.Defaults)
	}
	for body, want := range map[string]string{
		"[ports]\nbase = 80\n":                   "[ports] base = 80 must be between 1024 and 65535",
		"[defaults]\npostgres = \"localhost\"\n": "[defaults] postgres = \"localhost\" must be a postgres:// URL",
	} {
		if _, err := LoadFile(write(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: %v, want %q", body, err, want)
		}
	}
}

// t is the thread on a workspace and the tunnel on a service: a key two
// actions may share because they are for different rows.
func TestSharedKeysValidate(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Keys["service.tunnel"] = []string{"t"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("t for the thread and the tunnel: %v", err)
	}
	cfg.Keys["thread.launch"] = []string{"t"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("a key shared by actions for the same row should be refused")
	}
}

func TestStuckAfter(t *testing.T) {
	if d := Default().Supervisor.StuckAfter.Duration; d != 20*time.Minute {
		t.Fatalf("default stuck_after %v", d)
	}
	p := filepath.Join(t.TempDir(), "eg.toml")
	if err := os.WriteFile(p, []byte("[supervisor]\nstuck_after = \"45m\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(p)
	if err != nil || cfg.Supervisor.StuckAfter.Duration != 45*time.Minute {
		t.Fatalf("stuck_after from the file: %v %v", cfg.Supervisor.StuckAfter, err)
	}
}

// A profile names its models, the first the default; a profile from before
// models loads with none, and asks for nothing.
func TestProfilesNameTheirModels(t *testing.T) {
	cfg, err := LoadFile(write(t, `
[profiles.claude]
command = ["claude"]
models = ["claude-fable-5-2", "claude-opus-5-5"]
[profiles.codex]
command = ["codex"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Profiles["claude"].DefaultModel(); got != "claude-fable-5-2" {
		t.Fatalf("default model %q", got)
	}
	if got := cfg.Profiles["codex"].Models; len(got) != 0 {
		t.Fatalf("codex models %v", got)
	}
	if got := Default().Profiles["claude"].DefaultModel(); got != "claude-opus-5-5" {
		t.Fatalf("shipped default %q", got)
	}
	if _, err := LoadFile(write(t, "[profiles.watch]\ncommand = []\nmodels = [\"x\"]\n")); err == nil || !strings.Contains(err.Error(), "models") {
		t.Fatalf("models without a command: %v", err)
	}
	if _, err := LoadFile(write(t, "[profiles.claude]\ncommand = [\"claude\"]\nmodels = [\"\"]\n")); err == nil {
		t.Fatal("an empty model name loaded")
	}
}

// The example config is a config.
func TestExampleConfigLoads(t *testing.T) {
	cfg, err := LoadFile(filepath.Join("..", "..", "examples", "eg.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles["claude"].Models) != 2 {
		t.Fatalf("example claude models %v", cfg.Profiles["claude"].Models)
	}
}

// The default keys are few: Enter goes into a pane, Esc there interrupts,
// and x settles a thread; the rest is in the palette.
func TestDefaultKeysAreFew(t *testing.T) {
	keys := Default().Keys
	if got := keys["thread.settle"]; len(got) != 1 || got[0] != "x" {
		t.Fatalf("thread.settle: %v", got)
	}
	for _, id := range []string{"agent.interrupt", "agent.ack", "agent.focus", "desk.pull", "window.close", "service.tunnel"} {
		if len(keys[id]) != 0 {
			t.Fatalf("%s has keys %v; it is in the palette only", id, keys[id])
		}
	}
}

// A config that binds an action eg no longer has still loads, and says so.
func TestRetiredKeysWarn(t *testing.T) {
	cfg, err := LoadFile(write(t, "[keys]\n\"prompt.focus\" = [\"i\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Keys["prompt.focus"]; ok {
		t.Fatalf("prompt.focus kept: %v", cfg.Keys["prompt.focus"])
	}
	found := false
	for _, w := range cfg.Warnings {
		found = found || strings.Contains(w, "prompt.focus")
	}
	if !found {
		t.Fatalf("no warning: %v", cfg.Warnings)
	}
}

// A file from before settling binds thread.close: it works as thread.settle,
// with a warning.
func TestThreadCloseKeyIsThreadSettle(t *testing.T) {
	cfg, err := LoadFile(write(t, `
[keys]
"thread.close" = ["X"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Keys["thread.settle"], ","); got != "X" {
		t.Fatalf("thread.settle: %q", got)
	}
	if len(cfg.Warnings) == 0 || !strings.Contains(strings.Join(cfg.Warnings, " "), "thread.settle") {
		t.Fatalf("warnings: %v", cfg.Warnings)
	}
}
