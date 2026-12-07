package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

func TestLocate(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "-home-dev-projects-demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sess-1.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, home, cwd, session string
		wantPath                 string
		wantOK                   bool
	}{
		{"exists", home, "/home/dev/projects/demo", "sess-1", filepath.Join(dir, "sess-1.jsonl"), true},
		{"other session", home, "/home/dev/projects/demo", "sess-9", filepath.Join(dir, "sess-9.jsonl"), false},
		{"other cwd", home, "/home/dev/projects/other", "sess-1", filepath.Join(home, ".claude", "projects", "-home-dev-projects-other", "sess-1.jsonl"), false},
		{"no session", home, "/home/dev/projects/demo", "", "", false},
		{"no cwd", home, "", "sess-1", "", false},
		{"no home", "", "/home/dev/projects/demo", "sess-1", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, ok := Locate(c.home, c.cwd, c.session)
			if p != c.wantPath || ok != c.wantOK {
				t.Fatalf("Locate = %q, %v; want %q, %v", p, ok, c.wantPath, c.wantOK)
			}
		})
	}
	if Encode("/Users/dev/.emacs.d/my_proj") != "-Users-dev--emacs-d-my-proj" {
		t.Fatalf("Encode should dash every non-alphanumeric character: %q", Encode("/Users/dev/.emacs.d/my_proj"))
	}
	if Encode("/Users/dev/projects/egdir") != "-Users-dev-projects-egdir" {
		t.Fatalf("Encode: %q", Encode("/Users/dev/projects/egdir"))
	}
}

func roles(entries []proto.Entry) string {
	var r []string
	for _, e := range entries {
		r = append(r, e.Role)
	}
	return strings.Join(r, " ")
}

func TestTailSession(t *testing.T) {
	entries, next, err := Tail("testdata/session.jsonl", 0)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat("testdata/session.jsonl")
	if next != st.Size() {
		t.Fatalf("next = %d, want the file size %d", next, st.Size())
	}
	// The summary, the attachment, and the thinking block leave no entry; the
	// sidechain is kept, marked as a subagent's line with no call to fold under.
	if got := roles(entries); got != "user assistant tool result user assistant" {
		t.Fatalf("roles: %s\n%+v", got, entries)
	}
	if side := entries[4]; side.ID != "s1" || side.Side != "-" || side.Parent != "" {
		t.Fatalf("sidechain entry: %+v", side)
	}
	entries = append(entries[:4], entries[5:]...)
	if entries[0].ID != "u1" || entries[0].Text != "Fix the flaky test in store." || !entries[0].At.Equal(time.Date(2026, 10, 30, 10, 36, 1, 123000000, time.UTC)) {
		t.Fatalf("user entry: %+v", entries[0])
	}
	if entries[1].ID != "u2" || entries[1].Text != "I'll run the tests to see which one fails." {
		t.Fatalf("assistant entry: %+v", entries[1])
	}
	if entries[2].ID != "u2#1" || entries[2].Tool != "Bash" || entries[2].Arg != "go test ./internal/store/..." {
		t.Fatalf("tool entry: %+v", entries[2])
	}
	if entries[3].Role != RoleResult || entries[3].Text != "--- FAIL: TestEvents (0.01s) store_test.go:42: got 2 events, want 1" {
		t.Fatalf("result entry: %+v", entries[3])
	}
	// The final assistant line is a statement, not a question.
	if entries[4].Role != RoleAssistant {
		t.Fatalf("last entry: %+v", entries[4])
	}
	// Reading again from the end yields nothing new.
	more, again, err := Tail("testdata/session.jsonl", next)
	if err != nil || len(more) != 0 || again != next {
		t.Fatalf("Tail at end: %v %d %v", more, again, err)
	}
}

func TestTailPlainStringAndAsk(t *testing.T) {
	entries, _, err := Tail("testdata/plainstring.jsonl", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := roles(entries); got != "user ask" {
		t.Fatalf("roles: %s\n%+v", got, entries)
	}
	if entries[0].Text != "hello there" || entries[1].Text != "Hello. What should I work on?" {
		t.Fatalf("entries: %+v", entries)
	}
	last, ask := Summarize(entries)
	if last != "Hello. What should I work on?" || ask != last {
		t.Fatalf("Summarize = %q, %q", last, ask)
	}
	// The same lines with more after them are not an ask: MarkAsk is only for the file's end.
	entries = append(entries[:0:0], proto.Entry{Role: RoleAssistant, Text: "Ready?"}, proto.Entry{Role: RoleUser, Text: "yes"})
	MarkAsk(entries)
	if entries[0].Role != RoleAssistant {
		t.Fatalf("MarkAsk marked a non-final entry: %+v", entries)
	}
	if last, ask := Summarize(entries); last != "Ready?" || ask != "" {
		t.Fatalf("Summarize = %q, %q", last, ask)
	}
}

func TestTailTruncated(t *testing.T) {
	src, err := os.ReadFile("testdata/truncated.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, src, 0o644); err != nil {
		t.Fatal(err)
	}
	entries, next, err := Tail(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Text != "ship it" {
		t.Fatalf("entries: %+v", entries)
	}
	firstNL := strings.IndexByte(string(src), '\n')
	if next != int64(firstNL+1) {
		t.Fatalf("next = %d, want the partial line's start %d", next, firstNL+1)
	}
	// Claude finishes the line.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(` now."}]},"uuid":"t2","timestamp":"2026-10-30T12:00:03.000Z"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	entries, next2, err := Tail(path, next)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Role != RoleAssistant || entries[0].Text != "Shipping now." || entries[0].ID != "t2" {
		t.Fatalf("entries after completion: %+v", entries)
	}
	st, _ := os.Stat(path)
	if next2 != st.Size() {
		t.Fatalf("next = %d, want %d", next2, st.Size())
	}
}

func TestTailToolArguments(t *testing.T) {
	entries, _, err := Tail("testdata/tools.jsonl", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := roles(entries); got != "tool tool tool tool tool result result" {
		t.Fatalf("roles: %s", got)
	}
	want := []struct{ tool, arg string }{
		{"Read", "/home/dev/projects/demo/internal/store/store.go"},
		{"Grep", "dedupe"},
		{"Agent", "Find the dedupe key"},
		{"Mystery", "first string"}, // no known key: the first string value by key order
		{"Empty", ""},
	}
	for i, w := range want {
		if entries[i].Tool != w.tool || entries[i].Arg != w.arg {
			t.Errorf("entry %d: %+v, want %s %q", i, entries[i], w.tool, w.arg)
		}
	}
	if entries[5].Text != "1\tpackage store 2" {
		t.Errorf("result from text blocks: %q", entries[5].Text)
	}
	if entries[6].Text != "" {
		t.Errorf("empty result: %q", entries[6].Text)
	}
}

func TestParseOffsetsAndNoise(t *testing.T) {
	data := []byte("not json\n\n" + `{"type":"user","message":{"role":"user","content":"hi"},"uuid":"x","timestamp":"bad"}` + "\n" + `{"type":"user"`)
	entries, next := Parse(data, 100)
	if len(entries) != 1 || entries[0].Text != "hi" || !entries[0].At.IsZero() {
		t.Fatalf("entries: %+v", entries)
	}
	if want := int64(100 + len(data) - len(`{"type":"user"`)); next != want {
		t.Fatalf("next = %d, want %d", next, want)
	}
	if e, n := Parse([]byte(`{"type":"user"`), 7); e != nil || n != 7 {
		t.Fatalf("no newline: %v %d", e, n)
	}
}

func TestShortening(t *testing.T) {
	long := strings.Repeat("x", 200)
	if got := oneLine("  a\n\n b  "+long, argMax); len([]rune(got)) != argMax || !strings.HasPrefix(got, "a b xxx") || !strings.HasSuffix(got, "…") {
		t.Fatalf("oneLine: %q", got)
	}
	if got := firstLines("\n\none\n\ntwo\nthree\n", 2, 100); got != "one two" {
		t.Fatalf("firstLines: %q", got)
	}
}

const (
	agentCall   = `{"type":"assistant","uuid":"m1","timestamp":"2026-11-09T10:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"Agent","input":{"description":"find the key","prompt":"Search for the dedupe key.","subagent_type":"Explore"}}]}}`
	agentResult = `{"type":"user","uuid":"m2","timestamp":"2026-11-09T10:01:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":[{"type":"text","text":"It is in store.go."}]}]},"toolUseResult":{"status":"completed","agentId":"a1b2","content":[{"type":"text","text":"It is in store.go."}]}}`
	subPrompt   = `{"type":"user","uuid":"s1","isSidechain":true,"agentId":"a1b2","timestamp":"2026-11-09T10:00:01Z","message":{"role":"user","content":"Search for the dedupe key."}}`
	subTool     = `{"type":"assistant","uuid":"s2","isSidechain":true,"agentId":"a1b2","timestamp":"2026-11-09T10:00:02Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_s","name":"Grep","input":{"pattern":"dedupe"}}]}}`
	subReply    = `{"type":"assistant","uuid":"s3","isSidechain":true,"agentId":"a1b2","timestamp":"2026-11-09T10:00:59Z","message":{"role":"assistant","content":[{"type":"text","text":"Shall I look further?"}]}}`
)

// A finished subagent's own file is read when its call's result arrives, and
// its entries follow the result, each naming the call that started it.
func TestSubagentFileFoldsUnderItsCall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess.jsonl")
	sub := filepath.Join(dir, "sess", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "agent-a1b2.jsonl"), []byte(subPrompt+"\n"+subTool+"\n"+subReply+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(agentCall+"\n"+agentResult+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, _, err := Tail(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := roles(entries); got != "tool result user tool assistant" {
		t.Fatalf("roles: %s\n%+v", got, entries)
	}
	if call := entries[0]; call.Call != "toolu_a" || call.Subagent != "Explore" || call.Side != "" {
		t.Fatalf("call: %+v", call)
	}
	if res := entries[1]; res.Call != "toolu_a" || res.Side != "" {
		t.Fatalf("result: %+v", res)
	}
	for _, e := range entries[2:] {
		if e.Side != "a1b2" || e.Parent != "toolu_a" {
			t.Fatalf("subagent entry: %+v", e)
		}
	}
	// The subagent's closing question is not the main agent's ask.
	if entries[4].Role != RoleAssistant {
		t.Fatalf("a subagent's question became an ask: %+v", entries[4])
	}
	if last, ask := Summarize(entries); last != "" || ask != "" {
		t.Fatalf("summary took the subagent's text: %q %q", last, ask)
	}
}

// Inline sidechain lines, as older versions wrote them, fold under the call
// whose result names their agent, or under the call still open.
func TestInlineSidechainsFindTheirCall(t *testing.T) {
	data := agentCall + "\n" + subPrompt + "\n" + subTool + "\n" + agentResult + "\n"
	entries, _ := Parse([]byte(data), 0)
	if got := roles(entries); got != "tool user tool result" {
		t.Fatalf("roles: %s", got)
	}
	for _, e := range entries[1:3] {
		if e.Side != "a1b2" || e.Parent != "toolu_a" {
			t.Fatalf("inline entry: %+v", e)
		}
	}
	// Read in two pieces, the subagent's lines still find the open call.
	noID := strings.ReplaceAll(subTool, `"agentId":"a1b2",`, "")
	entries, _ = Parse([]byte(agentCall+"\n"+noID+"\n"), 0)
	if e := entries[1]; e.Side != "-" || e.Parent != "toolu_a" {
		t.Fatalf("open call: %+v", e)
	}
	// A subagent already inline is not read again from a file.
	dir := t.TempDir()
	path := filepath.Join(dir, "sess.jsonl")
	_ = os.MkdirAll(filepath.Join(dir, "sess", "subagents"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "sess", "subagents", "agent-a1b2.jsonl"), []byte(subReply+"\n"), 0o644)
	_ = os.WriteFile(path, []byte(data), 0o644)
	entries, _, _ = Tail(path, 0)
	if got := roles(entries); got != "tool user tool result" {
		t.Fatalf("read twice: %s", got)
	}
}

// A pull request counts as opened when gh pr create's result names it; a
// URL another command prints does not.
func TestOpenedPairsCallAndResult(t *testing.T) {
	data := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git commit -m \"a long message\" && git push -u origin fix && gh pr create --fill"}}]},"uuid":"a1"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"remote: ok\nWarning: 1 uncommitted change\nhttps://github.com/o/r/pull/12"}]},"uuid":"a2"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"gh pr view 9 --json url"}}]},"uuid":"a3"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"https://github.com/o/r/pull/9"}]},"uuid":"a4"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t3","name":"mcp__github__create_pull_request","input":{"title":"x"}}]},"uuid":"a5"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t3","content":[{"type":"text","text":"{\"html_url\":\"https://github.com/o/other/pull/3\"}"}]}]},"uuid":"a6"}
`
	entries, _ := Parse([]byte(data), 0)
	got := Opened(entries)
	if strings.Join(got, " ") != "https://github.com/o/r/pull/12 https://github.com/o/other/pull/3" {
		t.Fatalf("opened: %q", got)
	}
}
