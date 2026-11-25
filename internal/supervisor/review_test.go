package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// reportClock keeps the test's hook reports in order: each is later than
// the last, and than now.
var reportClock time.Time

func nextReport() time.Time {
	if now := time.Now(); reportClock.Before(now) {
		reportClock = now
	}
	reportClock = reportClock.Add(time.Second)
	return reportClock
}

// stop reports a Stop from the thread's agent, as its hook would.
func stop(t *testing.T, svc *Service, thread proto.ThreadView) {
	t.Helper()
	if perr := svc.Report(context.Background(), proto.ReportParams{Window: thread.Name + "/agent", Thread: thread.ID, Event: "Stop", At: nextReport()}); perr != nil {
		t.Fatal(perr)
	}
}

// A thread enters review when its agent stops with a diff against main, a
// comment marks what was seen and leaves review, and a hold keeps it there.
// The diff opens as a pane on the desk that discovery leaves alone.
func TestReviewQueueAndDiffPane(t *testing.T) {
	srv, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	svc.cfg.Defaults.Pager = "cat; sleep 300"
	if _, err := srv.NewWindow(ctx, "main", "eg", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	egWin, _ := srv.Display(ctx, "main:eg", "#{window_id}")
	egPane, _ := srv.Display(ctx, "main:eg", "#{pane_id}")
	_ = srv.SetPaneOption(ctx, egPane, optDesk, "1")
	client := proto.ClientInfo{TTY: "/dev/pts/none", Overview: egWin, Pane: egPane}

	th, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	wt := filepath.Join(th.Dir, "demo")

	// Stopped with nothing changed: not in review.
	stop(t, svc, th)
	svc.pollReviews(ctx)
	if v := threadNamed(t, svc, "fix"); v.Review {
		t.Fatalf("an empty diff is not review: %+v", v)
	}
	// Opening the diff of nothing says so, and opens no pane.
	if _, perr := svc.DeskDiff(ctx, proto.DeskDiffParams{ThreadDiffParams: proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: "fix"}}, Client: client}); perr == nil || !strings.Contains(perr.Message, "no changes since main") {
		t.Fatalf("empty diff: %v", perr)
	}

	// An untracked file and a stop: review. The real index is untouched.
	if err := os.WriteFile(filepath.Join(wt, "new.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stop(t, svc, th)
	svc.pollReviews(ctx)
	if v := threadNamed(t, svc, "fix"); !v.Review {
		t.Fatalf("a stopped thread with a diff is in review: %+v", v)
	}
	if got := gitIn(t, wt, "status", "--porcelain"); got != "?? new.txt" {
		t.Fatalf("the worktree's index changed: %q", got)
	}
	// A working agent is not in review, whatever its diff.
	if perr := svc.Report(ctx, proto.ReportParams{Window: "fix/agent", Thread: th.ID, Event: "UserPromptSubmit", At: nextReport()}); perr != nil {
		t.Fatal(perr)
	}
	if v := threadNamed(t, svc, "fix"); v.Review || v.Activity != model.ActivityWorking {
		t.Fatalf("working: %+v", v)
	}
	stop(t, svc, th)

	diff, perr := svc.ThreadDiff(ctx, proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: "fix"}})
	if perr != nil || !strings.Contains(diff.Text, "+++ b/demo/new.txt") {
		t.Fatalf("diff: %v %q", perr, diff.Text)
	}

	// The diff pane: on the desk, marked, the diff in it, and not an agent.
	res, perr := svc.DeskDiff(ctx, proto.DeskDiffParams{ThreadDiffParams: proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: "fix"}}, Client: client})
	if perr != nil {
		t.Fatal(perr)
	}
	diffPanes := func() []string {
		panes, _ := srv.WindowPanes(ctx, egWin)
		var out []string
		for _, p := range panes {
			if p.Diff == th.ID {
				out = append(out, p.PaneID)
			}
		}
		return out
	}
	if got := diffPanes(); len(got) != 1 || got[0] != res.Target {
		t.Fatalf("diff panes: %v, want %s", got, res.Target)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, _ := srv.Capture(ctx, res.Target, 20)
		if strings.Contains(out, "+hello") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pane shows no diff:\n%s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}
	svc.Reconcile(ctx)
	for _, a := range svc.State().Agents {
		if a.PaneID == res.Target {
			t.Fatalf("the diff pane became an agent: %+v", a)
		}
	}
	// A second diff of the thread replaces the first.
	if _, perr := svc.DeskDiff(ctx, proto.DeskDiffParams{ThreadDiffParams: proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: "fix"}}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	if got := diffPanes(); len(got) != 1 || got[0] == res.Target {
		t.Fatalf("second diff: %v", got)
	}

	// A comment goes to the agent with where it is about, and marks the diff seen.
	if _, perr := svc.ThreadComment(ctx, proto.ThreadCommentParams{ThreadRef: proto.ThreadRef{Thread: "fix"}, File: "demo/new.txt", Line: 1, Text: "say goodbye too"}); perr != nil {
		t.Fatal(perr)
	}
	agent := agentNamed(t, svc, "main/fix/agent")
	deadline = time.Now().Add(5 * time.Second)
	for {
		out, _ := srv.Capture(ctx, agent.PaneID, 20)
		if strings.Contains(out, "Review comment on demo/new.txt:1: say goodbye too") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not get the comment:\n%s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if v := threadNamed(t, svc, "fix"); v.Review || v.Reviewed["demo"] == "" {
		t.Fatalf("after a comment: %+v", v)
	}

	// The agent works again; only what moved since the mark is shown.
	if err := os.WriteFile(filepath.Join(wt, "second.txt"), []byte("goodbye\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stop(t, svc, th)
	svc.pollReviews(ctx)
	if v := threadNamed(t, svc, "fix"); !v.Review {
		t.Fatalf("moved since the mark: %+v", v)
	}
	diff, _ = svc.ThreadDiff(ctx, proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: "fix"}})
	if !strings.Contains(diff.Text, "second.txt") || strings.Contains(diff.Text, "new.txt") {
		t.Fatalf("since the mark: %q", diff.Text)
	}
	if full, _ := svc.ThreadDiff(ctx, proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: "fix"}, Full: true}); !strings.Contains(full.Text, "new.txt") {
		t.Fatalf("full: %q", full.Text)
	}

	// A hold marks it seen and keeps it in review, with its note, across a restart.
	if _, perr := svc.ThreadHold(ctx, proto.ThreadHoldParams{ThreadRef: proto.ThreadRef{Thread: "fix"}, Note: "wait for the design"}); perr != nil {
		t.Fatal(perr)
	}
	if v := threadNamed(t, svc, "fix"); !v.Review || !v.Held || v.Note != "wait for the design" {
		t.Fatalf("held: %+v", v)
	}
	ths, _ := st.Threads(ctx)
	if len(ths) != 1 || !ths[0].Held || ths[0].Note != "wait for the design" || ths[0].Reviewed["demo"] == "" {
		t.Fatalf("stored: %+v", ths)
	}

	// Leaving the desk takes the diff pane with it.
	if perr := svc.DeskClear(ctx, proto.DeskClearParams{Client: client}); perr != nil {
		t.Fatal(perr)
	}
	if got := diffPanes(); len(got) != 0 {
		t.Fatalf("diff pane left after clear: %v", got)
	}
}
