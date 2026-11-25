package remote

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestWrapQuotesForTheRemoteShell(t *testing.T) {
	argv := Target{Host: "me@box"}.Wrap([]string{"docker", "exec", "-it", "c", "sh", "-c", "tmux new-session -d; exec tmux attach -t 'eg-x'"})
	if argv[0] != "ssh" || argv[len(argv)-3] != "me@box" || argv[len(argv)-2] != "--" {
		t.Fatalf("%v", argv)
	}
	last := argv[len(argv)-1]
	if !strings.HasPrefix(last, "'docker' 'exec' '-it' 'c' 'sh' '-c' 'tmux new-session -d; exec tmux attach -t '\\''eg-x'\\'''") {
		t.Fatalf("%s", last)
	}
	if !contains(argv, "-t") {
		t.Fatal("interactive handoff needs a tty")
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestEndAttachEndsTheRecordedChild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	key := AttachKey("/dev/pts/7")
	if key != "pts7" || AttachKey("") != "terminal" {
		t.Fatalf("keys: %q %q", key, AttachKey(""))
	}
	if EndAttach(key) {
		t.Fatal("ended an attach that was never recorded")
	}
	RecordAttach(key, cmd.Process.Pid)
	if !EndAttach("") { // the only record, with no tty to name it
		t.Fatal("did not end the recorded attach")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the child kept running")
	}
	if EndAttach(key) {
		t.Fatal("the record outlived its attach")
	}
}
