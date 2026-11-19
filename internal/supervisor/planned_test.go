package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

// A planned thread is a record and nothing else until it starts: no
// directory, no branch, no window. Starting it opens it as thread new would,
// keeping its id; closing a planned thread drops it.
func TestPlannedThreadStartsLater(t *testing.T) {
	srv, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	proj := filepath.Join(dir, "projects", "demo")

	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "later", Projects: []string{"demo"}, Later: true}); perr == nil || perr.Code != proto.ErrBadRequest {
		t.Fatalf("a plan without a prompt: %v", perr)
	}
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "later", Later: true, Message: "x"}); perr == nil || perr.Code != proto.ErrBadRequest {
		t.Fatalf("a plan on main without a repository: %v", perr)
	}
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "later", Projects: []string{"demo"}, Profile: "agent", Message: "tidy the store", Later: true})
	if perr != nil {
		t.Fatal(perr)
	}
	if !v.Planned || v.Prompt != "tidy the store" || v.Profile != "agent" || v.Dir != "" || v.Agents != 0 || strings.Join(v.Components, ",") != "demo" {
		t.Fatalf("planned: %+v", v)
	}
	threadDir := filepath.Join(dir, "threads", "later")
	if _, err := os.Stat(threadDir); !os.IsNotExist(err) {
		t.Fatal("a planned thread made its directory")
	}
	if got := gitIn(t, proj, "branch", "--list", "later"); got != "" {
		t.Fatalf("a planned thread made its branch: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "state", "threads", "later.json")); !os.IsNotExist(err) {
		t.Fatal("a planned thread wrote a state file")
	}
	if srv.HasSession(ctx, "main") {
		if ids, _ := srv.WindowIDs(ctx, "main"); len(ids) != 1 {
			t.Fatalf("a planned thread opened a window: %v", ids)
		}
	}
	// It survives a reconcile and a restart, and its name is taken.
	svc.Reconcile(ctx)
	if got := threadNamed(t, svc, "later"); !got.Planned || !got.Open() {
		t.Fatalf("after reconcile: %+v", got)
	}
	ths, _ := st.Threads(ctx)
	if len(ths) != 1 || !ths[0].Planned || ths[0].Prompt != "tidy the store" || ths[0].Profile != "agent" {
		t.Fatalf("stored: %+v", ths)
	}
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "later", Projects: []string{"demo"}, Profile: "agent"}); perr == nil || !strings.Contains(perr.Message, "eg thread start later") {
		t.Fatalf("new over a plan: %v", perr)
	}
	if _, perr := svc.ThreadDiff(ctx, proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: "later"}}); perr == nil {
		t.Fatal("a planned thread has no diff")
	}

	// Resume on a planned thread starts it, with what it recorded.
	started, perr := svc.ThreadResume(ctx, proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: "later"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if started.ID != v.ID || started.Planned || started.Dir != threadDir || started.Agents != 1 {
		t.Fatalf("started: %+v", started)
	}
	if got := gitIn(t, filepath.Join(threadDir, "demo"), "rev-parse", "--abbrev-ref", "HEAD"); got != "later" {
		t.Fatalf("worktree on %q", got)
	}
	if a := agentNamed(t, svc, "main/later"); a.Profile != "agent" || a.ThreadID != v.ID {
		t.Fatalf("agent: %+v", a)
	}
	if _, perr := svc.ThreadStart(ctx, proto.ThreadStartParams{ThreadRef: proto.ThreadRef{Thread: "later"}}); perr == nil {
		t.Fatal("start on an open thread")
	}

	// Closing a plan drops it.
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "someday", Projects: []string{"demo"}, Message: "maybe", Later: true}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc.ThreadArchive(ctx, proto.ThreadArchiveParams{ThreadRef: proto.ThreadRef{Thread: "someday"}}); perr != nil {
		t.Fatal(perr)
	}
	for _, th := range svc.State().Threads {
		if th.Name == "someday" {
			t.Fatalf("a closed plan is still listed: %+v", th)
		}
	}
	if ths, _ := st.Threads(ctx); len(ths) != 1 {
		t.Fatalf("rows after dropping the plan: %+v", ths)
	}
}

// A planned thread whose directory someone made by hand is started.
func TestPlannedThreadFoundStarted(t *testing.T) {
	_, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "byhand", Projects: []string{"demo"}, Message: "x", Later: true}); perr != nil {
		t.Fatal(perr)
	}
	gitIn(t, filepath.Join(dir, "projects", "demo"), "worktree", "add", "-b", "byhand", filepath.Join(dir, "threads", "byhand", "demo"))
	svc.Reconcile(ctx)
	if v := threadNamed(t, svc, "byhand"); v.Planned || v.Dir != filepath.Join(dir, "threads", "byhand") {
		t.Fatalf("found: %+v", v)
	}
}
