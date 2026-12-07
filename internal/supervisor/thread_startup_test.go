package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

// A thread says it is opening from the moment its row appears until its
// first window is up, and not after.
func TestThreadIsOpeningUntilItsWindowIsUp(t *testing.T) {
	_, svc, st, _ := threadFixture(t)
	defer st.Close()
	sub, _, _ := svc.hub.Subscribe(0)
	defer svc.hub.Unsubscribe(sub)

	v, perr := svc.ThreadNew(context.Background(), proto.ThreadNewParams{Name: "slow", Projects: []string{"demo"}, Profile: "agent", Message: "go"})
	if perr != nil {
		t.Fatal(perr)
	}
	if v.Opening || threadNamed(t, svc, "slow").Opening {
		t.Fatalf("still opening after it opened: %+v", v)
	}
	var sawOpening, sawOpened bool
	for len(sub.C) > 0 {
		ev := <-sub.C
		if ev.Type != "thread.changed" || ev.Thread == nil || ev.Thread.Name != "slow" {
			continue
		}
		if ev.Thread.Opening {
			sawOpening = true
		} else if sawOpening {
			sawOpened = true
		}
	}
	if !sawOpening || !sawOpened {
		t.Fatalf("events: opening %v, then opened %v", sawOpening, sawOpened)
	}
}

// Another Claude Code rewriting ~/.claude.json can drop the trust opening
// a thread recorded; an agent launched in the thread records it again, for
// the threads folder too, so it does not sit at the trust dialog.
func TestLaunchInAThreadTrustsItAgain(t *testing.T) {
	_, svc, st, dir := threadFixture(t)
	defer st.Close()
	ctx := context.Background()
	home, _ := userHome()
	path := claudeConfigPath(home)

	if _, perr := svc.ThreadNew(ctx, proto.ThreadNewParams{Name: "lost", Projects: []string{"demo"}}); perr != nil {
		t.Fatal(perr)
	}
	if err := os.WriteFile(path, []byte(`{"numStartups": 3}`), 0o600); err != nil { // another session's copy, without it
		t.Fatal(err)
	}
	if _, perr := svc.launchInThread(ctx, proto.LaunchParams{Thread: "lost", Profile: "agent"}); perr != nil {
		t.Fatal(perr)
	}
	cfg := readClaudeConfig(t, path)
	for _, d := range []string{filepath.Join(dir, "threads"), filepath.Join(dir, "threads", "lost", "demo")} {
		if !trusted(cfg, realPath(d)) {
			t.Fatalf("%s not trusted: %v", d, cfg["projects"])
		}
	}
	if cfg["numStartups"] != float64(3) {
		t.Fatalf("other keys lost: %v", cfg)
	}
}
