package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Forward is one `ssh -L` child: a port on this machine carried to a port on
// the box. It is its own ssh connection, not a request on the shared master,
// so closing it closes exactly this tunnel and nothing else. Its stdin is a
// pipe the remote end reads until EOF, so the tunnel ends when the process
// that opened it does, however that process ends. See docs/services.md.
type Forward struct {
	Local  int // the port on this machine
	Remote int // the port on the box

	cmd   *exec.Cmd
	stdin io.Closer
	done  chan struct{}
	mu    sync.Mutex
	err   error
	shut  bool
	errb  *bytes.Buffer
}

// Forward opens a tunnel from localhost:local to localhost:remote on the
// box. local 0 asks for remote's own number when it is free here, and any
// free port when not. It returns once the local port accepts connections.
func (t Target) Forward(ctx context.Context, remote, local int) (*Forward, error) {
	if remote <= 0 || remote > 65535 {
		return nil, fmt.Errorf("no port %d to tunnel", remote)
	}
	if local == 0 {
		local = freePort(remote)
	}
	if local == 0 {
		return nil, fmt.Errorf("no free port on this machine")
	}
	argv := []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=8", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ExitOnForwardFailure=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4",
		"-L", fmt.Sprintf("127.0.0.1:%d:localhost:%d", local, remote), t.Host, "--", "cat >/dev/null"}
	cmd := exec.Command("ssh", argv...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	f := &Forward{Local: local, Remote: remote, cmd: cmd, stdin: in, done: make(chan struct{}), errb: &bytes.Buffer{}}
	cmd.Stderr = f.errb
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ssh -L: %w", err)
	}
	go func() {
		err := cmd.Wait()
		f.mu.Lock()
		if !f.shut {
			msg := strings.TrimSpace(f.errb.String())
			switch {
			case msg != "":
				f.err = fmt.Errorf("tunnel to %s:%d: %s", t.Host, remote, lastLine(msg))
			case err != nil:
				f.err = fmt.Errorf("tunnel to %s:%d: %w", t.Host, remote, err)
			default:
				f.err = fmt.Errorf("tunnel to %s:%d ended", t.Host, remote)
			}
		}
		f.mu.Unlock()
		close(f.done)
	}()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(local), 200*time.Millisecond); err == nil {
			c.Close()
			return f, nil
		}
		select {
		case <-f.done:
			return nil, f.Err()
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-deadline.C:
			f.Close()
			return nil, fmt.Errorf("tunnel to %s:%d: localhost:%d did not open", t.Host, remote, local)
		case <-tick.C:
		}
	}
}

// Done is closed when the ssh child has exited.
func (f *Forward) Done() <-chan struct{} { return f.done }

// Err says why the tunnel ended on its own, or nil while it runs or after Close.
func (f *Forward) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// Close ends the tunnel and waits for ssh to go.
func (f *Forward) Close() {
	f.mu.Lock()
	f.shut = true
	f.mu.Unlock()
	_ = f.stdin.Close()
	if f.cmd.Process != nil {
		_ = f.cmd.Process.Kill()
	}
	<-f.done
}

// freePort is want when nothing on this machine listens on it, else a port
// the kernel picks, else 0.
func freePort(want int) int {
	if want > 0 {
		if l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(want)); err == nil {
			l.Close()
			return want
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func lastLine(s string) string {
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}
