package remote

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as a fake ssh: with EG_FAKE_SSH set it carries
// the -L it was given on this machine (the "box" is localhost) and lives
// until its stdin closes, as the real one does with `cat >/dev/null`.
func TestMain(m *testing.M) {
	if os.Getenv("EG_FAKE_SSH") != "" {
		os.Exit(fakeSSH(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeSSH(args []string) int {
	if log := os.Getenv("EG_FAKE_SSH_LOG"); log != "" {
		_ = os.WriteFile(log, []byte(strings.Join(args, " ")+"\n"), 0o600)
	}
	spec := ""
	for i, a := range args {
		if a == "-L" && i+1 < len(args) {
			spec = args[i+1]
		}
	}
	if os.Getenv("EG_FAKE_SSH_FAIL") != "" || spec == "" {
		fmt.Fprintln(os.Stderr, "channel_setup_fwd_listener_tcpip: cannot listen to port")
		return 255
	}
	p := strings.Split(spec, ":") // 127.0.0.1:LOCAL:localhost:REMOTE
	l, err := net.Listen("tcp", p[0]+":"+p[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 255
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r, err := net.Dial("tcp", "127.0.0.1:"+p[3])
				if err != nil {
					return
				}
				defer r.Close()
				go io.Copy(r, c)
				io.Copy(c, r)
			}()
		}
	}()
	io.Copy(io.Discard, os.Stdin)
	return 0
}

// fakeSSHOnPath puts an ssh on PATH that runs this test binary as fakeSSH.
func fakeSSHOnPath(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nEG_FAKE_SSH=1 exec '" + exe + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestForwardCarriesThePortAndCloses(t *testing.T) {
	dir := fakeSSHOnPath(t)
	log := filepath.Join(dir, "args")
	t.Setenv("EG_FAKE_SSH_LOG", log)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "from the box") }))
	defer srv.Close()
	remotePort, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])

	f, err := Target{Host: "me@box"}.Forward(context.Background(), remotePort, 0)
	if err != nil {
		t.Fatal(err)
	}
	if f.Local == remotePort || f.Local == 0 {
		t.Fatalf("the remote port is taken here, so the local one must differ: %d", f.Local)
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", f.Local))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "from the box" {
		t.Fatalf("through the tunnel: %q", body)
	}
	args, _ := os.ReadFile(log)
	for _, want := range []string{"ControlPath=none", "ExitOnForwardFailure=yes", fmt.Sprintf("-L 127.0.0.1:%d:localhost:%d", f.Local, remotePort), "me@box"} {
		if !strings.Contains(string(args), want) {
			t.Fatalf("ssh argv %q lacks %q", args, want)
		}
	}
	f.Close()
	if f.Err() != nil {
		t.Fatalf("a closed tunnel is not an error: %v", f.Err())
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(f.Local), 200*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("the local port still answers after Close")
	}
}

func TestForwardPrefersTheSamePortAndReportsSSHErrors(t *testing.T) {
	fakeSSHOnPath(t)
	if got := freePort(0); got == 0 {
		t.Fatal("no free port")
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if got := freePort(port); got != port {
		t.Fatalf("free port %d not preferred: %d", port, got)
	}
	t.Setenv("EG_FAKE_SSH_FAIL", "1")
	_, err := Target{Host: "box"}.Forward(context.Background(), port, 0)
	if err == nil || !strings.Contains(err.Error(), "cannot listen") {
		t.Fatalf("ssh's own error should come back: %v", err)
	}
}
