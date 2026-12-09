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
	body, out := runHookOut(t, home, env, input)
	if out != "" {
		t.Fatalf("hook printed %q", out)
	}
	return body
}

// runHookOut is runHook for a payload that may print: SessionStart under eg
// says where the agent runs.
func runHookOut(t *testing.T, home string, env []string, input string) (map[string]any, string) {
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
	if err != nil {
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
	return body, string(out)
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
	body = runHook(t, home, nil, `{"hook_event_name":"PermissionRequest","tool_name":"AskUserQuestion","tool_input":{"questions":[{"header":"Cleanup","question":"Which kind of cleanup?","options":[]}]}}`)
	if body["tool_input"] != "Which kind of cleanup?" {
		t.Fatalf("question tool input: %v", body["tool_input"])
	}
	// Other events carry no tool, and a window outside any thread has no thread.
	body = runHook(t, home, nil, `{"hook_event_name":"Stop"}`)
	if body["thread"] != nil || body["tool"] != nil || body["tool_input"] != nil {
		t.Fatalf("stop body: %v", body)
	}
}

// PostToolUse is a heartbeat: its own file, and the window's last event
// stays what it was.
func TestHookPostToolUseIsAHeartbeat(t *testing.T) {
	home := t.TempDir()
	body := runHook(t, home, []string{"EGDIR_WORKSPACE=stack"}, `{"hook_event_name":"UserPromptSubmit","session_id":"s1"}`)
	if body["state"] != "working" {
		t.Fatalf("prompt: %v", body)
	}
	after := runHook(t, home, []string{"EGDIR_WORKSPACE=stack"}, `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash"}`)
	if after["event"] != "UserPromptSubmit" || after["at"] != body["at"] {
		t.Fatalf("a heartbeat replaced the event: %v", after)
	}
	data, err := os.ReadFile(filepath.Join(home, ".local", "state", "egdir", "events", "w.beat"))
	if err != nil {
		t.Fatal(err)
	}
	var beat map[string]any
	if err := json.Unmarshal(data, &beat); err != nil {
		t.Fatal(err)
	}
	if beat["event"] != "PostToolUse" || beat["window"] != "w" || beat["workspace"] != "stack" || beat["at"] == nil || beat["state"] != nil {
		t.Fatalf("beat: %v", beat)
	}
}

// A session started under eg is told where it runs on SessionStart, and only
// then; a session eg did not start hears nothing.
func TestSessionStartContext(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	home := t.TempDir()
	script := filepath.Join(home, "egdir-notify")
	if err := os.WriteFile(script, Script, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(env []string, input string) string {
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMUX="}, env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	start := `{"hook_event_name":"SessionStart","source":"startup","cwd":"/w/threads/fix/app"}`
	out := run([]string{"EGDIR_WINDOW=fix/claude", "EGDIR_WORKSPACE=stack"}, start)
	for _, want := range []string{"under eg", "window fix/claude", "workspace stack", "thread fix", "/w/threads/fix/app", "eg help"} {
		if !strings.Contains(out, want) {
			t.Errorf("context lacks %q:\n%s", want, out)
		}
	}
	if out := run([]string{"EGDIR_WINDOW=fix/claude"}, `{"hook_event_name":"Stop"}`); out != "" {
		t.Errorf("Stop printed %q", out)
	}
	if out := run(nil, start); out != "" {
		t.Errorf("outside eg printed %q", out)
	}
}
