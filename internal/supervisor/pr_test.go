package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

// fakeGH puts a gh on PATH that logs each call (cwd and args, one per line)
// and prints a pull request URL named after the directory it ran in.
func fakeGH(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "gh.log")
	script := `#!/bin/sh
printf '%s|%s\n' "$(basename "$PWD")" "$*" >> '` + log + `'
echo "Creating draft pull request"
echo "https://github.com/test/$(basename "$PWD")/pull/1"
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestThreadPROpensOneDraftPerChangedRepository(t *testing.T) {
	_, svc, _, dir := threadFixture(t)
	ctx := context.Background()
	log := fakeGH(t)
	// Three repositories, each with a bare origin whose HEAD is main.
	for _, name := range []string{"demo", "api", "docs"} {
		proj := filepath.Join(dir, "projects", name)
		if name != "demo" {
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			gitIn(t, proj, "init", "-q", "-b", "main")
			gitIn(t, proj, "commit", "-q", "--allow-empty", "-m", "init")
		}
		origin := filepath.Join(dir, "origins", name+".git")
		gitIn(t, dir, "init", "-q", "--bare", "-b", "main", origin)
		gitIn(t, proj, "remote", "add", "origin", origin)
		gitIn(t, proj, "push", "-q", "origin", "main")
		gitIn(t, proj, "fetch", "-q", "origin")
		gitIn(t, proj, "remote", "set-head", "origin", "main")
	}
	v, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "fix-login", Projects: []string{"demo", "api", "docs"}, Profile: "agent"})
	if perr != nil {
		t.Fatal(perr)
	}
	// Nothing committed yet: there is nothing to open.
	if _, perr := svc.ThreadPR(ctx, proto.ThreadPRParams{ThreadRef: proto.ThreadRef{Thread: "fix-login"}}); perr == nil || perr.Code != proto.ErrUnavailable {
		t.Fatalf("a thread with no commits should say so: %v", perr)
	}
	for _, name := range []string{"demo", "api"} {
		gitIn(t, filepath.Join(v.Dir, name), "commit", "-q", "--allow-empty", "-m", "the fix in "+name)
	}

	got, perr := svc.ThreadPR(ctx, proto.ThreadPRParams{ThreadRef: proto.ThreadRef{Thread: "fix-login"}})
	if perr != nil {
		t.Fatal(perr)
	}
	if len(got.PRs) != 2 || got.PRFor("demo") != "https://github.com/test/demo/pull/1" || got.PRFor("api") != "https://github.com/test/api/pull/1" || got.PRFor("docs") != "" {
		t.Fatalf("pull requests: %+v", got.PRs)
	}
	for _, name := range []string{"demo", "api"} {
		if br := gitIn(t, filepath.Join(dir, "origins", name+".git"), "branch", "--list", "fix-login"); !strings.Contains(br, "fix-login") {
			t.Fatalf("%s: branch not pushed: %q", name, br)
		}
	}
	if br := gitIn(t, filepath.Join(dir, "origins", "docs.git"), "branch", "--list", "fix-login"); br != "" {
		t.Fatalf("docs had no commits and should not be pushed: %q", br)
	}
	calls, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 2 {
		t.Fatalf("gh calls: %q", calls)
	}
	for _, l := range lines {
		// No agent has said anything, so the body is the thread's name.
		if !strings.Contains(l, "pr create --draft --base main --head fix-login --title fix-login --body fix-login") {
			t.Fatalf("gh call: %q", l)
		}
	}
	if threadNamed(t, svc, "fix-login").PRFor("api") == "" {
		t.Fatal("the URLs should be on the thread's row")
	}

	// Again: the branch is pushed again and the pull requests are kept, not doubled.
	gitIn(t, filepath.Join(v.Dir, "api"), "commit", "-q", "--allow-empty", "-m", "more")
	again, perr := svc.ThreadPR(ctx, proto.ThreadPRParams{ThreadRef: proto.ThreadRef{Thread: "fix-login"}})
	if perr != nil || len(again.PRs) != 2 {
		t.Fatalf("second pr: %v %+v", perr, again.PRs)
	}
	if calls, _ := os.ReadFile(log); strings.Count(string(calls), "\n") != 2 {
		t.Fatalf("gh ran again for repositories that have their pull request: %q", calls)
	}
	if a, b := gitIn(t, filepath.Join(dir, "origins", "api.git"), "rev-parse", "fix-login"), gitIn(t, filepath.Join(v.Dir, "api"), "rev-parse", "HEAD"); a != b {
		t.Fatalf("the second push did not land: origin %s, worktree %s", a, b)
	}
}

func TestPRHelpers(t *testing.T) {
	if got := prURL("Creating\nhttps://github.com/a/b/pull/12\n"); got != "https://github.com/a/b/pull/12" {
		t.Fatal(got)
	}
	if got := existingPR(`gh pr create: a pull request for branch "x" into branch "main" already exists:` + "\nhttps://github.com/a/b/pull/3"); got != "https://github.com/a/b/pull/3" {
		t.Fatal(got)
	}
	if existingPR("https://github.com/a/b/pull/3 something else") != "" {
		t.Fatal("only an already-exists error names a pull request")
	}
	entries := []proto.Entry{{Role: "assistant", Text: "first"}, {Role: "assistant", Text: "Done: the login works.\n\nTests pass."}, {Role: "tool", Tool: "Bash"}, {Role: "assistant", Text: "  "}}
	if got := lastAssistant(entries); got != "Done: the login works.\n\nTests pass." {
		t.Fatal(got)
	}
}
