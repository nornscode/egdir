package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
	"github.com/nornscode/egdir/internal/transcript"
)

// These tests never start tmux: the tailer only reads files, so the Service
// is built on an unused socket name.

const (
	userLine      = `{"isSidechain":false,"type":"user","message":{"role":"user","content":"Fix the flaky test."},"uuid":"u1","timestamp":"2026-10-30T10:36:01.000Z"}` + "\n"
	assistantLine = `{"isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Looking."},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"go test ./..."}}]},"uuid":"u2","timestamp":"2026-10-30T10:36:05.000Z"}` + "\n"
	resultLine    = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]},"uuid":"u3","timestamp":"2026-10-30T10:36:07.000Z"}` + "\n"
	replyLine     = `{"isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"All green."}]},"uuid":"u4","timestamp":"2026-10-30T10:36:12.000Z"}` + "\n"
)

func transcriptService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	old := userHome
	userHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHome = old })
	svc, st := testService(t, tmux.Server{SocketName: "eg-test-unused-" + strings.ReplaceAll(t.Name(), "/", "-")}, dir)
	t.Cleanup(func() { st.Close() })
	svc.workspaces["main"] = &model.Workspace{ID: "main", Name: "main", Kind: "host", Session: "main", Running: true}
	return svc, home
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// pushed returns the next transcript event on sub, or nil when none is queued.
func pushed(sub *Sub) *proto.Event {
	select {
	case ev := <-sub.C:
		return &ev
	default:
		return nil
	}
}

func TestPollTranscriptsHost(t *testing.T) {
	ctx := context.Background()
	svc, home := transcriptService(t)
	cwd := "/home/dev/projects/demo"
	svc.agents["ag_1"] = &model.Agent{ID: "ag_1", WorkspaceID: "main", Name: "claude", Dir: cwd, ExternalSession: "sess-1", Lifecycle: model.LifecycleLive}
	path := transcript.Path(home, cwd, "sess-1")
	appendFile(t, path, userLine+assistantLine+resultLine)
	sub, _, _ := svc.hub.Subscribe(0)
	defer svc.hub.Unsubscribe(sub)

	// First sight: the history fills the ring and nothing is pushed.
	svc.pollTranscripts(ctx)
	if ev := pushed(sub); ev != nil {
		t.Fatalf("first sight pushed %+v", ev)
	}
	res, perr := svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "claude"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if len(res.Entries) != 4 || !res.Complete || res.Entries[2].Tool != "Bash" {
		t.Fatalf("transcript after priming: %+v", res)
	}

	// A new line is pushed, and only it.
	appendFile(t, path, replyLine)
	svc.pollTranscripts(ctx)
	ev := pushed(sub)
	if ev == nil || ev.Type != "transcript" || ev.Agent == nil || ev.Agent.ID != "ag_1" {
		t.Fatalf("push: %+v", ev)
	}
	if len(ev.Entries) != 1 || ev.Entries[0].ID != "u4" || ev.Entries[0].Text != "All green." {
		t.Fatalf("push entries: %+v", ev.Entries)
	}
	if ev := pushed(sub); ev != nil {
		t.Fatalf("extra push %+v", ev)
	}

	// A partial line waits; its completion is pushed.
	partial := `{"isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Shall I commit?"}]}`
	appendFile(t, path, partial)
	svc.pollTranscripts(ctx)
	if ev := pushed(sub); ev != nil {
		t.Fatalf("partial line pushed %+v", ev)
	}
	appendFile(t, path, `,"uuid":"u5","timestamp":"2026-10-30T10:36:20.000Z"}`+"\n")
	svc.pollTranscripts(ctx)
	ev = pushed(sub)
	if ev == nil || len(ev.Entries) != 1 || ev.Entries[0].ID != "u5" || ev.Entries[0].Role != transcript.RoleAsk {
		t.Fatalf("completed line: %+v", ev)
	}
	res, _ = svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "ag_1"}, Limit: 2})
	if len(res.Entries) != 2 || res.Complete || res.Entries[1].Role != transcript.RoleAsk {
		t.Fatalf("limited transcript: %+v", res)
	}
	// Nothing new: nothing pushed.
	svc.pollTranscripts(ctx)
	if ev := pushed(sub); ev != nil {
		t.Fatalf("idle tick pushed %+v", ev)
	}

	// The agent moves on past its question: the guess is withdrawn.
	appendFile(t, path, userLine)
	svc.pollTranscripts(ctx)
	pushed(sub)
	res, _ = svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "ag_1"}})
	if n := len(res.Entries); n != 7 || res.Entries[n-2].Role != transcript.RoleAssistant {
		t.Fatalf("ask not withdrawn: %+v", res.Entries)
	}

	// A new session behind the same window starts over, quietly.
	svc.agents["ag_1"].ExternalSession = "sess-2"
	appendFile(t, transcript.Path(home, cwd, "sess-2"), userLine)
	svc.pollTranscripts(ctx)
	if ev := pushed(sub); ev != nil {
		t.Fatalf("new session pushed %+v", ev)
	}
	res, _ = svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "ag_1"}})
	if len(res.Entries) != 1 {
		t.Fatalf("new session transcript: %+v", res)
	}

	// Gone: forgotten.
	svc.agents["ag_1"].Lifecycle = model.LifecycleGone
	svc.pollTranscripts(ctx)
	if n := len(svc.tails().states); n != 0 {
		t.Fatalf("%d states kept for a gone agent", n)
	}
}

func TestTranscriptCold(t *testing.T) {
	ctx := context.Background()
	svc, home := transcriptService(t)
	cwd := "/home/dev/projects/demo"
	svc.agents["ag_1"] = &model.Agent{ID: "ag_1", WorkspaceID: "main", Name: "claude", Dir: cwd, ExternalSession: "sess-1", Lifecycle: model.LifecycleLive}
	svc.agents["ag_2"] = &model.Agent{ID: "ag_2", WorkspaceID: "main", Name: "shell", Dir: cwd, Lifecycle: model.LifecycleShell}
	svc.agents["ag_3"] = &model.Agent{ID: "ag_3", WorkspaceID: "main", Name: "old", Dir: cwd, ExternalSession: "sess-3", Lifecycle: model.LifecycleExited}
	appendFile(t, transcript.Path(home, cwd, "sess-1"), userLine+assistantLine+resultLine+replyLine)
	appendFile(t, transcript.Path(home, cwd, "sess-3"), userLine)

	// Never polled: read now, with the tail the limit asks for.
	res, perr := svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "claude"}, Limit: 3})
	if perr != nil {
		t.Fatal(perr)
	}
	if len(res.Entries) != 3 || res.Complete || res.Entries[0].Tool != "Bash" {
		t.Fatalf("cold read: %+v", res)
	}
	// The read seeded the tailer, so the next tick publishes growth only.
	sub, _, _ := svc.hub.Subscribe(0)
	defer svc.hub.Unsubscribe(sub)
	svc.pollTranscripts(ctx)
	if ev := pushed(sub); ev != nil {
		t.Fatalf("tick after cold read pushed %+v", ev)
	}

	// An exited agent is not tailed, but its file is still readable.
	res, perr = svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "old"}})
	if perr != nil || len(res.Entries) != 1 || !res.Complete {
		t.Fatalf("exited agent: %+v %v", res, perr)
	}
	if _, ok := svc.tails().states["ag_3"]; ok {
		t.Fatal("an exited agent got tailer state")
	}

	// No session: say so.
	if _, perr = svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "shell"}}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("shell: %v", perr)
	}
	// A session whose file is not there yet: say so.
	svc.agents["ag_1"].ExternalSession = "sess-9"
	if _, perr = svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "claude"}}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("missing file: %v", perr)
	}
}

// fakeContainer answers the tailer's docker exec with a file it holds.
type fakeContainer struct {
	t       *testing.T
	content string
	argvs   [][]string
}

var tailOffset = regexp.MustCompile(`tail -c \+(\d+) `)

func (f *fakeContainer) Run(ctx context.Context, argv []string) (string, error) {
	f.argvs = append(f.argvs, argv)
	if len(argv) != 6 || argv[0] != "docker" || argv[1] != "exec" || argv[2] != "c1" || argv[3] != "sh" || argv[4] != "-c" {
		f.t.Fatalf("argv: %q", argv)
	}
	m := tailOffset.FindStringSubmatch(argv[5])
	if m == nil {
		f.t.Fatalf("script: %q", argv[5])
	}
	from, _ := strconv.Atoi(m[1])
	if f.content == "" {
		return "", fmt.Errorf("tail: cannot open")
	}
	if from-1 > len(f.content) {
		return fmt.Sprintf("%d\n", len(f.content)), nil
	}
	return fmt.Sprintf("%d\n%s", len(f.content), f.content[from-1:]), nil
}

func TestPollTranscriptsManaged(t *testing.T) {
	ctx := context.Background()
	svc, _ := transcriptService(t)
	clock := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return clock }
	svc.workspaces["ws_1"] = &model.Workspace{ID: "ws_1", Name: "stack", Kind: "managed", Container: "c1", Session: "work", State: "ready"}
	svc.agents["ag_1"] = &model.Agent{ID: "ag_1", WorkspaceID: "ws_1", Name: "api", Dir: "/home/workspace/api", ExternalSession: "sess-1", Lifecycle: model.LifecycleLive}
	fake := &fakeContainer{t: t}
	svc.tails().run = fake
	sub, _, _ := svc.hub.Subscribe(0)
	defer svc.hub.Unsubscribe(sub)

	// No file yet: nothing, and the path is the container's home.
	svc.pollTranscripts(ctx)
	if len(fake.argvs) != 1 || !strings.Contains(fake.argvs[0][5], "'/home/workspace/.claude/projects/-home-workspace-api/sess-1.jsonl'") {
		t.Fatalf("argvs: %q", fake.argvs)
	}
	if ev := pushed(sub); ev != nil {
		t.Fatalf("missing file pushed %+v", ev)
	}

	// The file appears: primed quietly.
	fake.content = userLine + assistantLine
	svc.pollTranscripts(ctx)
	if ev := pushed(sub); ev != nil {
		t.Fatalf("first sight pushed %+v", ev)
	}
	res, perr := svc.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: "stack/api"}})
	if perr != nil || len(res.Entries) != 3 || !res.Complete {
		t.Fatalf("managed transcript: %+v %v", res, perr)
	}

	// Growth within the container cadence is not read; after it, it is.
	fake.content += resultLine + replyLine
	calls := len(fake.argvs)
	clock = clock.Add(time.Second)
	svc.pollTranscripts(ctx)
	if len(fake.argvs) != calls {
		t.Fatalf("read the container on a fast tick: %d calls", len(fake.argvs)-calls)
	}
	clock = clock.Add(svc.cfg.Supervisor.Containers.Duration)
	svc.pollTranscripts(ctx)
	ev := pushed(sub)
	if ev == nil || ev.Agent.ID != "ag_1" || len(ev.Entries) != 2 || ev.Entries[1].Text != "All green." {
		t.Fatalf("managed push: %+v", ev)
	}
	// The second read started at the saved offset, not at the file's start.
	if last := fake.argvs[len(fake.argvs)-1][5]; !strings.Contains(last, fmt.Sprintf("tail -c +%d ", len(userLine+assistantLine)+1)) {
		t.Fatalf("offset not kept: %s", last)
	}
}

// The tailer keeps on the agent's thread a pull request it opened.
func TestPollTranscriptsRecordsOpenedPRs(t *testing.T) {
	ctx := context.Background()
	svc, home := transcriptService(t)
	cwd := "/home/dev/threads/fix/demo"
	svc.threads["th_1"] = &model.Thread{ID: "th_1", WorkspaceID: "main", Name: "fix", Branch: "fix"}
	svc.agents["ag_1"] = &model.Agent{ID: "ag_1", WorkspaceID: "main", ThreadID: "th_1", Name: "fix/claude", Dir: cwd, ExternalSession: "sess-1", Lifecycle: model.LifecycleLive}
	path := transcript.Path(home, cwd, "sess-1")
	appendFile(t, path, userLine+`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t9","name":"Bash","input":{"command":"git switch -c other && gh pr create --fill"}}]},"uuid":"p1"}`+"\n")
	svc.pollTranscripts(ctx)
	if got := svc.threads["th_1"].Opened; len(got) != 0 {
		t.Fatalf("opened before the result: %q", got)
	}
	result := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t9","content":"https://github.com/o/demo/pull/7"}]},"uuid":"p2"}` + "\n"
	appendFile(t, path, result+result)
	svc.pollTranscripts(ctx)
	if got := svc.threads["th_1"].Opened; len(got) != 1 || got[0] != "https://github.com/o/demo/pull/7" {
		t.Fatalf("opened: %q", got)
	}
}
