package supervisor

import (
	"strings"
	"testing"
)

func TestContainerArgvUsesPrivateInnerSession(t *testing.T) {
	argv := containerArgv("egdir-ws-demo", "work", "eg-pts3", "cla'ude")
	if argv[0] != "docker" || argv[2] != "-it" || argv[3] != "egdir-ws-demo" || argv[4] != "sh" {
		t.Fatalf("argv %v", argv)
	}
	script := argv[6]
	for _, want := range []string{"new-session -d -t 'work' -s 'eg-pts3'", `select-window -t 'eg-pts3:cla'\''ude'`, "bind-key g detach-client", "exec tmux attach-session -t '=eg-pts3'"} {
		if !strings.Contains(script, want) {
			t.Fatalf("script lacks %q: %s", want, script)
		}
	}
	if strings.Contains(script, "attach-session -t 'work'") {
		t.Fatal("must attach the private session, never work itself")
	}
}

func TestQuoteArgvKeepsTmuxSeparators(t *testing.T) {
	q := quoteArgv([]string{"tmux", "bind-key", "g", "detach-client", ";", "attach", "-t", "a b"})
	if q != `'tmux' 'bind-key' 'g' 'detach-client' \; 'attach' '-t' 'a b'` {
		t.Fatalf("%s", q)
	}
}

func TestTTYKey(t *testing.T) {
	if ttyKey("/dev/pts/4") != "pts4" || ttyKey("/dev/ttys016") != "ttys016" {
		t.Fatal(ttyKey("/dev/pts/4"), ttyKey("/dev/ttys016"))
	}
}
