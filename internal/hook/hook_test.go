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
