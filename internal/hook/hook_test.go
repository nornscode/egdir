package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallMergesAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	settings := filepath.Join(home, ".claude", "settings.json")
	_ = os.MkdirAll(filepath.Dir(settings), 0o755)
	_ = os.WriteFile(settings, []byte(`{"theme":"dark","hooks":{"Stop":[{"hooks":[{"type":"command","command":"my-own-hook"}]}]}}`), 0o600)
	changed, err := Install()
	if err != nil || len(changed) != 2 {
		t.Fatal(err, changed)
	}
	var got map[string]any
	b, _ := os.ReadFile(settings)
	_ = json.Unmarshal(b, &got)
	if got["theme"] != "dark" {
		t.Fatal("other settings lost")
	}
	stop := got["hooks"].(map[string]any)["Stop"].([]any)
	if len(stop) != 2 || !hasHook(stop, "my-own-hook") || !hasHook(stop, "egdir-notify") {
		t.Fatalf("Stop hooks: %v", stop)
	}
	if changed, err := Install(); err != nil || len(changed) != 0 {
		t.Fatalf("second install changed %v (%v)", changed, err)
	}
	if info, err := os.Stat(filepath.Join(home, ".local", "bin", "egdir-notify")); err != nil || info.Mode()&0o111 == 0 {
		t.Fatal("hook not installed executable")
	}
}

// A machine with the hooks from before the heartbeat gains the one event
// it lacks, and everything it had stays.
func TestInstallAddsTheHeartbeatToAnOldSet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	settings := filepath.Join(home, ".claude", "settings.json")
	_ = os.MkdirAll(filepath.Dir(settings), 0o755)
	old := map[string]any{}
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "Stop", "SessionEnd"} {
		old[ev] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "egdir-notify", "timeout": 10}}}}
	}
	b, _ := json.Marshal(map[string]any{"hooks": old})
	_ = os.WriteFile(settings, b, 0o600)
	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Hooks map[string][]any `json:"hooks"`
	}
	b, _ = os.ReadFile(settings)
	_ = json.Unmarshal(b, &got)
	if len(got.Hooks) != len(Events) || len(got.Hooks["PostToolUse"]) != 1 || !hasHook(got.Hooks["PostToolUse"], "egdir-notify") {
		t.Fatalf("hooks: %v", got.Hooks)
	}
	for ev := range old {
		if len(got.Hooks[ev]) != 1 {
			t.Fatalf("%s doubled: %v", ev, got.Hooks[ev])
		}
	}
	if changed, err := Install(); err != nil || len(changed) != 0 {
		t.Fatalf("second install changed %v (%v)", changed, err)
	}
}

// rude gets the extension and an init.ts that loads it only where rude is
// used, and an init.ts of the user's own is never rewritten.
func TestInstallRude(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if changed, err := InstallRude(); err != nil || len(changed) != 0 {
		t.Fatalf("without ~/.rude: %v %v", changed, err)
	}
	dir := filepath.Join(home, ".rude")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "init.ts"), []byte("export default (rude: any) => {};\n"), 0o644)
	if changed, err := InstallRude(); err != nil || len(changed) != 2 {
		t.Fatalf("first install: %v %v", changed, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "egdir.ts")); string(b) != string(Rude) {
		t.Fatal("extension not written")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "init.ts")); string(b) != rudeInit {
		t.Fatalf("init.ts: %s", b)
	}
	if changed, err := InstallRude(); err != nil || len(changed) != 0 {
		t.Fatalf("second install: %v %v", changed, err)
	}
	own := "export default (rude) => { rude.def(\"x\", () => 1); };\n"
	_ = os.WriteFile(filepath.Join(dir, "init.ts"), []byte(own), 0o644)
	if _, err := InstallRude(); err == nil {
		t.Fatal("an init.ts that does not load the extension should say so")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "init.ts")); string(b) != own {
		t.Fatal("the user's init.ts was changed")
	}
}
