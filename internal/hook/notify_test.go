package hook

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runHook runs the embedded script as Claude Code would, with the hook's
// JSON on stdin, and returns the state file it wrote for the window.
func runHook(t *testing.T, home string, env []string, input string) map[string]any {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	script := filepath.Join(home, "egdir-notify")
	if err := os.WriteFile(script, Script, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", script)
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "EGDIR_WINDOW=w", "TMUX="}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Fatalf("hook: %v %q", err, out)
	}
	data, err := os.ReadFile(filepath.Join(home, ".local", "state", "egdir", "events", "w.json"))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestHookCarriesThreadAndPermissionTool(t *testing.T) {
	home := t.TempDir()
	body := runHook(t, home, []string{"EGDIR_THREAD=th_1"},
		`{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"go test \n  ./...","description":"run tests"}}`)
	if body["thread"] != "th_1" || body["tool"] != "Bash" || body["tool_input"] != "go test ./..." || body["state"] != "waiting" {
		t.Fatalf("permission body: %v", body)
	}
	body = runHook(t, home, []string{"EGDIR_THREAD=th_1"}, `{"hook_event_name":"PermissionRequest","tool_name":"Edit","tool_input":{"file_path":"/a/b.go","old_string":"x"}}`)
	if body["tool_input"] != "/a/b.go" {
		t.Fatalf("file tool input: %v", body["tool_input"])
	}
	// Other events carry no tool, and a window outside any thread has no thread.
	body = runHook(t, home, nil, `{"hook_event_name":"Stop"}`)
	if body["thread"] != nil || body["tool"] != nil || body["tool_input"] != nil {
		t.Fatalf("stop body: %v", body)
	}
}
