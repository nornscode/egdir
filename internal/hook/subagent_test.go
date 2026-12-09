package hook

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// The payloads in testdata/spike1 are Claude Code's own, recorded for
// slice B of docs/best-in-breed.md; see the README beside them.

// step is the hook's state file after one payload of a case.
type step struct {
	event string         // the payload's hook_event_name
	child string         // its agent_id, "" for the agent's own
	body  map[string]any // the window's state file afterwards
}

// spikeCase returns the payloads recorded under one {"case": NAME} line.
func spikeCase(t *testing.T, name string) []string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "spike1", "hooks.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	in := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var head struct {
			Case string `json:"case"`
		}
		_ = json.Unmarshal(sc.Bytes(), &head)
		if head.Case != "" {
			in = head.Case == name
			continue
		}
		if in {
			out = append(out, sc.Text())
		}
	}
	if len(out) == 0 {
		t.Fatalf("no case %q in the fixtures", name)
	}
	return out
}

// replay feeds a case to the hook in order and returns the file after each.
func replay(t *testing.T, home string, env []string, payloads []string) []step {
	t.Helper()
	var steps []step
	for _, p := range payloads {
		var h struct {
			Event string `json:"hook_event_name"`
			Agent string `json:"agent_id"`
		}
		if err := json.Unmarshal([]byte(p), &h); err != nil {
			t.Fatal(err)
		}
		body, out := runHookOut(t, home, env, p)
		if out != "" && h.Event != "SessionStart" {
			t.Fatalf("%s printed %q", h.Event, out)
		}
		steps = append(steps, step{event: h.Event, child: h.Agent, body: body})
	}
	return steps
}

// states is the walk as "Event[*] state running/failed/shells" read from the
// file after each payload, a child's event starred, tool calls left out:
// they never touch the file.
func states(steps []step) []string {
	var out []string
	for _, s := range steps {
		if s.event == "PostToolUse" || s.event == "PreToolUse" {
			continue
		}
		// The file's own word for its last event: one the hook ignored leaves it as it was.
		name := str(s.body["event"])
		if str(s.body["agent_id"]) != "" {
			name += "*"
		}
		line := name + " " + str(s.body["state"])
		if n, f, sh := num(s.body["subagents"]), num(s.body["subagents_failed"]), num(s.body["shells"]); n+f+sh > 0 {
			line += " " + string(rune('0'+n)) + "/" + string(rune('0'+f)) + "/" + string(rune('0'+sh))
		}
		out = append(out, line)
	}
	return out
}

func str(v any) string { s, _ := v.(string); return s }
func num(v any) int    { f, _ := v.(float64); return int(f) }

func wantStates(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("walk:\n got %q\nwant %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("step %d: got %q, want %q\n got %q\nwant %q", i, got[i], want[i], got, want)
		}
	}
}

// The slice's first question: a subagent that asks for permission says who
// it is. Its PermissionRequest carries agent_id (the Notification for the
// same prompt does not), and the ask shows in the agent's own TUI, so the
// agent is waiting, with the tool the child wants.
func TestSubagentPermissionRequestCarriesAgentID(t *testing.T) {
	payloads := spikeCase(t, "subask")
	asked := false
	for _, p := range payloads {
		var h map[string]any
		_ = json.Unmarshal([]byte(p), &h)
		switch h["hook_event_name"] {
		case "PermissionRequest":
			asked = true
			if h["agent_id"] != "ade4598abbbe4acad" || h["agent_type"] != "general-purpose" {
				t.Fatalf("the subagent's PermissionRequest names no child: %v", h)
			}
		case "Notification":
			if _, ok := h["agent_id"]; ok {
				t.Fatalf("the fixture's Notification carried agent_id; the docs say it does not: %v", h)
			}
		}
	}
	if !asked {
		t.Fatal("the subask case holds no PermissionRequest")
	}

	steps := replay(t, t.TempDir(), nil, payloads)
	wantStates(t, states(steps), []string{
		"SessionStart idle",
		"UserPromptSubmit working",
		"SubagentStart* working 1/0/0",
		"Stop working 1/0/0", // the turn ended with the child running
		"PermissionRequest* waiting 1/0/0",
		"Notification waiting 1/0/0",
		"SubagentStop* waiting", // a child never moves its agent on; the hand-back does
		"UserPromptSubmit working",
		"Stop idle",
		"Stop idle", // the prompt-suggestion helper's SubagentStop, agent_type "": ignored, the file is as it was
		"SessionEnd done",
	})
	for _, s := range steps {
		if s.event != "PermissionRequest" {
			continue
		}
		if s.body["agent_id"] != "ade4598abbbe4acad" || s.body["agent_type"] != "general-purpose" || s.body["tool"] != "Bash" || s.body["tool_input"] != "touch probe2.txt" {
			t.Fatalf("the child's ask: %v", s.body)
		}
	}
}

// A Stop that lists a running subagent leaves the agent working; the child's
// hand-back is a prompt, and the Stop after it has an empty list. The
// child's own events never move the agent, and its SubagentStop lists the
// child itself as running, which is not believed.
func TestStopWithARunningSubagentStaysWorking(t *testing.T) {
	steps := replay(t, t.TempDir(), nil, spikeCase(t, "sub"))
	wantStates(t, states(steps), []string{
		"SessionStart idle",
		"UserPromptSubmit working",
		"SubagentStart* working 1/0/0",
		"Stop working 1/0/0",
		"UserPromptSubmit working 1/0/0", // 2.1.340 hands back before the child's SubagentStop
		"SubagentStop* working",
		"Stop idle",
		"Stop idle", // the helper, ignored
		"SessionEnd done",
	})
	// A child's event that moves nothing names the agent's own last event, for a reader of the file alone.
	prompt, start := steps[1].body, steps[4].body
	if start["event"] != "SubagentStart" || start["own_event"] != "UserPromptSubmit" || start["own_at"] != prompt["at"] || prompt["own_event"] != "UserPromptSubmit" {
		t.Fatalf("own event: %v after %v", start, prompt)
	}
	held := steps[5] // the Stop with the child running
	if held.event != "Stop" || held.body["event"] != "Stop" {
		t.Fatalf("held stop: %v", held)
	}
	tasks, _ := held.body["background_tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("background_tasks not passed through: %v", held.body)
	}
	if task, _ := tasks[0].(map[string]any); task["id"] != "ac6baa73281763752" || task["type"] != "subagent" || task["agent_type"] != "general-purpose" {
		t.Fatalf("task: %v", tasks[0])
	}
}

// A background shell is counted apart and never holds the agent working: a
// subagent hands back, a dev server may never end.
func TestBackgroundShellNeverHoldsTheAgentWorking(t *testing.T) {
	steps := replay(t, t.TempDir(), nil, spikeCase(t, "shell"))
	wantStates(t, states(steps), []string{
		"SessionStart idle",
		"UserPromptSubmit working",
		"Stop idle 0/0/1",
		"UserPromptSubmit working 0/0/1",
		"Stop idle",
		"Stop idle", // the helper
		"SessionEnd done",
	})
}

// StopFailure fails the agent the moment its turn dies, with the error
// value and the message as the reason.
func TestStopFailureFailsTheAgent(t *testing.T) {
	steps := replay(t, t.TempDir(), nil, spikeCase(t, "fail400"))
	wantStates(t, states(steps), []string{"SessionStart idle", "UserPromptSubmit working", "StopFailure failed", "SessionEnd done"})
	failed := steps[2].body
	if failed["error"] != "unknown" || failed["message"] != "unknown: API Error: 400 stub says no" {
		t.Fatalf("failure: %v", failed)
	}
	// Spike 2's 529, as docs/best-in-breed.md describes its payload.
	body := runHook(t, t.TempDir(), nil, `{"hook_event_name":"StopFailure","session_id":"s1","error":"server_error","last_assistant_message":"API Error: 529 Overloaded."}`)
	if body["state"] != "failed" || body["message"] != "server_error: API Error: 529 Overloaded." {
		t.Fatalf("529: %v", body)
	}
}

// A child's StopFailure fails only the child: the agent carries on, and the
// failure shows in the count until the agent's turn is over.
func TestAChildsStopFailureIsOnlyACount(t *testing.T) {
	home := t.TempDir()
	run := func(payload string) map[string]any { return runHook(t, home, nil, payload) }
	run(`{"hook_event_name":"UserPromptSubmit"}`)
	run(`{"hook_event_name":"SubagentStart","agent_id":"a1","agent_type":"general-purpose"}`)
	run(`{"hook_event_name":"SubagentStart","agent_id":"a2","agent_type":"Explore"}`)
	body := run(`{"hook_event_name":"StopFailure","agent_id":"a1","agent_type":"general-purpose","error":"server_error","last_assistant_message":"API Error: 529"}`)
	if body["state"] != "working" || num(body["subagents"]) != 1 || num(body["subagents_failed"]) != 1 {
		t.Fatalf("a failed child: %v", body)
	}
	// Its SubagentStop, should one follow, does not bring it back or drop it.
	body = run(`{"hook_event_name":"SubagentStop","agent_id":"a1","agent_type":"general-purpose"}`)
	if body["state"] != "working" || num(body["subagents"]) != 1 || num(body["subagents_failed"]) != 1 {
		t.Fatalf("after the failed child's stop: %v", body)
	}
	body = run(`{"hook_event_name":"Stop","background_tasks":[{"id":"a2","type":"subagent","status":"running","agent_type":"Explore"}]}`)
	if body["state"] != "working" || num(body["subagents"]) != 1 || num(body["subagents_failed"]) != 1 {
		t.Fatalf("held with a failed child: %v", body)
	}
	body = run(`{"hook_event_name":"Stop","background_tasks":[]}`)
	if body["state"] != "idle" || num(body["subagents"]) != 0 || num(body["subagents_failed"]) != 0 {
		t.Fatalf("the turn is over: %v", body)
	}
}

// None of the fields is promised. Without them the hook does what it did
// before: a Stop is idle, and a child's own stop or end is never its agent's.
func TestMissingFieldsFallBack(t *testing.T) {
	home := t.TempDir()
	run := func(payload string) map[string]any { return runHook(t, home, nil, payload) }
	run(`{"hook_event_name":"UserPromptSubmit"}`)
	run(`{"hook_event_name":"SubagentStart","agent_id":"a1","agent_type":"general-purpose"}`)
	if body := run(`{"hook_event_name":"Stop"}`); body["state"] != "idle" {
		t.Fatalf("a Stop with no background_tasks: %v", body)
	}
	if body := run(`{"hook_event_name":"Stop","background_tasks":"soon"}`); body["state"] != "idle" {
		t.Fatalf("a Stop with a background_tasks that is no list: %v", body)
	}
	if body := run(`{"hook_event_name":"Stop","background_tasks":[{"id":"a1","type":"subagent","status":"completed"},{"type":"subagent"},7]}`); body["state"] != "working" || num(body["subagents"]) != 1 {
		t.Fatalf("only a task that is running, or says no status, counts: %v", body)
	}
	run(`{"hook_event_name":"UserPromptSubmit"}`)
	for _, ev := range []string{"Stop", "SessionEnd", "StopFailure", "SessionStart", "Notification"} {
		payload := `{"hook_event_name":"` + ev + `","agent_id":"a9","agent_type":"general-purpose","notification_type":"idle_prompt"}`
		if body := run(payload); body["state"] != "working" {
			t.Fatalf("a child's %s moved its agent: %v", ev, body)
		}
	}
	// An agent_id with no agent_type at all is still a child.
	if body := run(`{"hook_event_name":"Stop","agent_id":"a9"}`); body["state"] != "working" {
		t.Fatalf("a child with no type: %v", body)
	}
	// idle_prompt while a child runs is not the agent going idle.
	run(`{"hook_event_name":"Stop","background_tasks":[{"id":"a1","type":"subagent","status":"running"}]}`)
	if body := run(`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`); body["state"] != "working" {
		t.Fatalf("idle_prompt with a child running: %v", body)
	}
}

// A Stop that leaves the agent working is not a finished turn, so Fulla is
// not told; the Stop that ends it is forwarded as before.
func TestAHeldStopIsNotForwarded(t *testing.T) {
	var posts atomic.Int32
	var last atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		last.Store(buf.String())
		posts.Add(1)
	}))
	defer srv.Close()
	home := t.TempDir()
	env := []string{"EGDIR_NOTIFY_URL=" + srv.URL}
	runHook(t, home, env, `{"hook_event_name":"UserPromptSubmit"}`)
	runHook(t, home, env, `{"hook_event_name":"Stop","background_tasks":[{"id":"a1","type":"subagent","status":"running"}]}`)
	runHook(t, home, env, `{"hook_event_name":"SubagentStop","agent_id":"a1","agent_type":"general-purpose"}`)
	if n := posts.Load(); n != 0 {
		t.Fatalf("a held Stop was forwarded: %d posts, %v", n, last.Load())
	}
	runHook(t, home, env, `{"hook_event_name":"Stop","background_tasks":[]}`)
	if n := posts.Load(); n != 1 {
		t.Fatalf("the last Stop: %d posts", n)
	}
}

// box/ ships the same script and the same events the hook installs.
func TestBoxShipsTheSameHook(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "box", "egdir-notify"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(script, Script) {
		t.Fatal("box/egdir-notify and internal/hook/egdir-notify differ")
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "box", "claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if err := json.Unmarshal(b, &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Hooks) != len(Events) {
		t.Fatalf("box/claude/settings.json has %d events, hook.Events %d", len(settings.Hooks), len(Events))
	}
	for _, ev := range Events {
		if !hasHook(settings.Hooks[ev], "egdir-notify") {
			t.Fatalf("box/claude/settings.json lacks %s", ev)
		}
	}
	for _, ev := range []string{"SubagentStart", "SubagentStop", "StopFailure"} {
		if !hasHook(settings.Hooks[ev], "egdir-notify") {
			t.Fatalf("%s is not installed", ev)
		}
	}
	// egdir doctor names the version the payloads were checked against.
	cli, err := os.ReadFile(filepath.Join("..", "..", "box", "egdir"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(cli, []byte("CLAUDE_CHECKED="+CheckedClaude+" ")) {
		t.Fatalf("box/egdir does not say hooks were checked against %s", CheckedClaude)
	}
}
