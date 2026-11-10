package tmux

import (
	"context"
	"strings"
	"testing"
)

func TestParsePanesAndFirstPanes(t *testing.T) {
	out := "main|||@1|||claude|||%1|||0|||node|||/home/u/projects/norns|||123|||1761700000|||1|||0|||4242|||/dev/pts/1\n" +
		"main|||@1|||claude|||%2|||1|||bash|||/home/u/projects/norns|||124|||1761700000|||1|||0|||4242|||/dev/pts/2\n" +
		"main|||@2|||egdir|||%3|||0|||bash|||/home/u/.egdir|||125|||0|||2|||1|||4242|||/dev/pts/3\n" +
		"main|||@0|||eg|||%4|||1|||node|||/home/u/projects/fulla|||126|||1761700000|||0|||0|||4242|||/dev/pts/4|||other|||fulla||||||\n" +
		"garbage line\n"
	panes := ParsePanes(out)
	if len(panes) != 4 {
		t.Fatalf("got %d panes", len(panes))
	}
	if d := panes[3]; d.Home != "other" || d.Name != "fulla" || d.Hold || d.IsDesk {
		t.Fatalf("desk marks: %+v", d)
	}
	panes = panes[:3]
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
