package remote

import (
	"strings"
	"testing"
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
