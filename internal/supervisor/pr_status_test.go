package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

func TestParsePRViewCountsChecks(t *testing.T) {
	out := `{"number":16,"url":"https://github.com/o/r/pull/16","title":"t","state":"OPEN","isDraft":true,"reviewDecision":"CHANGES_REQUESTED",
"statusCheckRollup":[
 {"__typename":"CheckRun","status":"COMPLETED","conclusion":"SUCCESS"},
 {"__typename":"CheckRun","status":"COMPLETED","conclusion":"SKIPPED"},
 {"__typename":"CheckRun","status":"COMPLETED","conclusion":"FAILURE"},
 {"__typename":"CheckRun","status":"IN_PROGRESS","conclusion":""},
 {"__typename":"StatusContext","state":"ERROR"},
 {"__typename":"StatusContext","state":"PENDING"}]}`
	got, ok := parsePRView("r", out)
	want := proto.PRStatus{Repo: "r", Number: 16, URL: "https://github.com/o/r/pull/16", Title: "t", State: "open", Draft: true, Review: "changes_requested", Passed: 2, Failed: 2, Pending: 2}
	if !ok || got != want {
		t.Fatalf("got %+v %v", got, ok)
	}
	if _, ok := parsePRView("r", "no pull requests found"); ok {
		t.Fatal("gh's refusal read as a pull request")
	}
}

// thread.prs asks gh for the branch's pull request in each repository and
// leaves out one that has none; a second read within prTTL is kept.
func TestThreadPRsReadsEachRepository(t *testing.T) {
	_, svc, _, dir := threadFixture(t)
	ctx := context.Background()
	for _, name := range []string{"api"} {
		proj := filepath.Join(dir, "projects", name)
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		gitIn(t, proj, "init", "-q", "-b", "main")
		gitIn(t, proj, "commit", "-q", "--allow-empty", "-m", "init")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "gh.log")
	script := `#!/bin/sh
printf '%s|%s\n' "$(basename "$PWD")" "$*" >> '` + log + `'
if [ "$(basename "$PWD")" = api ]; then echo "no pull requests found for branch" >&2; exit 1; fi
echo '{"number":3,"url":"https://github.com/test/demo/pull/3","state":"MERGED","statusCheckRollup":[]}'
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix-login", Projects: []string{"demo", "api"}, Profile: "agent"}); perr != nil {
		t.Fatal(perr)
	}
	for range 2 {
		res, perr := svc.ThreadPRs(ctx, proto.ThreadRef{Thread: "fix-login"})
		if perr != nil {
			t.Fatal(perr)
		}
		if len(res.PRs) != 1 || res.PRs[0].Repo != "demo" || res.PRs[0].Number != 3 || res.PRs[0].State != "merged" {
			t.Fatalf("prs: %+v", res.PRs)
		}
	}
	calls, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "pr view fix-login --json") {
		t.Fatalf("gh calls: %q", lines)
	}
}

// thread.prs follows the worktree to the branch the agent switched to, and
// reads the pull requests its agents opened by URL.
func TestThreadPRsFollowsBranchAndOpened(t *testing.T) {
	_, svc, _, _ := threadFixture(t)
	ctx := context.Background()
	bin := t.TempDir()
	log := filepath.Join(bin, "gh.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + log + `'
case "$3" in
other) echo '{"number":5,"url":"https://github.com/test/demo/pull/5","state":"OPEN"}' ;;
https://github.com/test/demo/pull/2) echo '{"number":2,"url":"https://github.com/test/demo/pull/2","state":"MERGED"}' ;;
*) echo "no pull requests found" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	th, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix-login", Projects: []string{"demo"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	gitIn(t, filepath.Join(th.Dir, "demo"), "switch", "-q", "-c", "other")
	svc.mu.Lock()
	svc.threads[th.ID].Opened = []string{"https://github.com/test/demo/pull/2"}
	svc.mu.Unlock()

	res, perr := svc.ThreadPRs(ctx, proto.ThreadRef{Thread: "fix-login"})
	if perr != nil {
		t.Fatal(perr)
	}
	if len(res.PRs) != 2 || res.PRs[0].Number != 5 || res.PRs[1].Number != 2 || res.PRs[1].Repo != "demo" {
		t.Fatalf("prs: %+v", res.PRs)
	}
	// A merged one is not asked for again.
	forgetPRs(svc, th.ID)
	if _, perr := svc.ThreadPRs(ctx, proto.ThreadRef{Thread: "fix-login"}); perr != nil {
		t.Fatal(perr)
	}
	calls, _ := os.ReadFile(log)
	if n := strings.Count(string(calls), "pull/2"); n != 1 {
		t.Fatalf("merged pull request read %d times: %s", n, calls)
	}
}
