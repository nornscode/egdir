package tmux

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestParsePanesAndFirstPanes(t *testing.T) {
	out := "main|||@1|||claude|||%1|||0|||node|||/home/u/projects/norns|||123|||1761700000|||1|||0|||4242|||/dev/pts/1\n" +
		"main|||@1|||claude|||%2|||1|||bash|||/home/u/projects/norns|||124|||1761700000|||1|||0|||4242|||/dev/pts/2\n" +
		"main|||@2|||egdir|||%3|||0|||bash|||/home/u/.egdir|||125|||0|||2|||1|||4242|||/dev/pts/3\n" +
		"garbage line\n"
	panes := ParsePanes(out)
	if len(panes) != 3 {
		t.Fatalf("got %d panes", len(panes))
	}
	first := FirstPanes(panes)
	if len(first) != 2 || first[0].PaneID != "%1" || first[1].WindowName != "egdir" {
		t.Fatalf("FirstPanes wrong: %+v", first)
	}
	if first[0].ServerPID != "4242" || first[0].TTY != "/dev/pts/1" {
		t.Fatalf("server pid: %+v", first[0])
	}
	if !first[1].Dead || first[0].Dead {
		t.Fatalf("dead flag: %+v", first)
	}
	if first[0].Activity.Unix() != 1761700000 || !first[1].Activity.IsZero() {
		t.Fatalf("activity parse: %v %v", first[0].Activity, first[1].Activity)
	}
}

func TestQuote(t *testing.T) {
	q := Quote([]string{"claude", "--append-system-prompt", "it's a $HOME; `test`"})
	want := `'claude' '--append-system-prompt' 'it'\''s a $HOME; ` + "`test`'"
	if q != want {
		t.Fatalf("got %s\nwant %s", q, want)
	}
}

type fakeRunner struct{ argv [][]string }

func (f *fakeRunner) Run(_ context.Context, argv []string) (string, error) {
	f.argv = append(f.argv, argv)
	return "@9\n", nil
}

func TestArgvPrefixAndSocket(t *testing.T) {
	f := &fakeRunner{}
	s := Server{Prefix: []string{"docker", "exec", "-i", "box"}, SocketName: "", Runner: f}
	id, err := s.NewWindow(context.Background(), "work", "norns", "/workspace/norns", Exec(Quote([]string{"claude"})), map[string]string{"EGDIR_WINDOW": "norns"})
	if err != nil || id != "@9" {
		t.Fatal(err, id)
	}
	got := strings.Join(f.argv[0], " ")
	if !strings.HasPrefix(got, "docker exec -i box tmux new-window -d -P -F #{window_id} -t work: -n norns -c /workspace/norns -e EGDIR_WINDOW=norns exec 'claude'") {
		t.Fatalf("argv: %s", got)
	}
	s2 := Server{SocketName: "egtest", Runner: f}
	_ = s2.SendText(context.Background(), "@1", "hello")
	if strings.Join(f.argv[1], " ") != "tmux -L egtest send-keys -t @1 -l -- hello" {
		t.Fatalf("argv: %v", f.argv[1])
	}
}

func TestStreamScreenDeliversFrames(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	s := Server{SocketName: "eg-stream-test"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = (ExecRunner{}).Run(ctx, s.Argv("kill-server"))
	defer func() { _, _ = (ExecRunner{}).Run(context.Background(), s.Argv("kill-server")) }()
	if _, err := s.NewSession(ctx, "t", "w", "", "cat"); err != nil {
		t.Fatal(err)
	}
	frames := 0
	sawText := false
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = s.SendText(ctx, "t:w", "hello stream")
	}()
	err := s.StreamScreen(ctx, "t:w", 30*time.Millisecond, func(sc Screen, err error) bool {
		if err != nil {
			t.Errorf("frame error: %v", err)
			return false
		}
		frames++
		if strings.Contains(strings.Join(sc.Lines, "\n"), "hello stream") {
			sawText = true
			return false
		}
		return frames < 100
	})
	if err != nil && err != context.Canceled {
		t.Fatal(err)
	}
	if !sawText || frames < 2 {
		t.Fatalf("frames %d, saw text %v", frames, sawText)
	}
}

func TestStdinPrefixPutsTheFlagBeforeTheContainer(t *testing.T) {
	s := Server{Prefix: []string{"docker", "exec", "box"}}
	if got := strings.Join(s.stdinPrefix(), " "); got != "docker exec -i box" {
		t.Fatalf("%q", got)
	}
	if got := strings.Join(Server{}.stdinPrefix(), " "); got != "" {
		t.Fatalf("local prefix %q", got)
	}
}
