// Package remote lets eg on a laptop drive the supervisor on a box. The
// supervisor and tmux stay on the box; this forwards its Unix socket over
// SSH and runs interactive handoffs through `ssh -t`. SSH connections are
// shared through a control socket, so after the first one each call costs
// milliseconds.
package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Target is the box to drive.
type Target struct {
	Host string // user@host or an ssh config Host
}

func sshOpts() []string {
	return []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=8", "-o", "ControlMaster=auto",
		"-o", "ControlPath=~/.ssh/egdir-%r@%h:%p", "-o", "ControlPersist=yes"}
}

// stateDir holds the forwarded socket and bookkeeping for one host.
func (t Target) stateDir() string {
	home, _ := os.UserHomeDir()
	key := strings.NewReplacer("@", "_", ":", "_", "/", "_").Replace(t.Host)
	return filepath.Join(home, ".local/state/egdir/remote", key)
}

// Socket is the local path where the box's socket is forwarded.
func (t Target) Socket() string { return filepath.Join(t.stateDir(), "eg.sock") }

// Run runs a command on the box and returns its stdout. ssh joins remote
// arguments with spaces and hands them to the login shell, so they are
// quoted here to arrive as given.
func (t Target) Run(ctx context.Context, args ...string) (string, error) {
	argv := append(append([]string{"ssh"}, sshOpts()...), t.Host, "--", Quote(args))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", &RunError{Code: ee.ExitCode(), Stderr: strings.TrimSpace(string(ee.Stderr))}
		}
		return "", err
	}
	return string(out), nil
}

// RunError is a failed Run: ssh's own failure (exit 255, the box was not
// reached) or the command's on the box.
type RunError struct {
	Code   int
	Stderr string
}

// SSH reports whether ssh itself failed, so the command never ran.
func (e *RunError) SSH() bool { return e.Code == 255 }

func (e *RunError) Error() string {
	if e.SSH() {
		return sshReason(e.Stderr)
	}
	if e.Stderr == "" {
		return fmt.Sprintf("exit status %d", e.Code)
	}
	return e.Stderr
}

// sshReason is ssh's complaint as a reason: its last line (warnings come
// first), without the "ssh: " and "user@host: " ssh puts before it, since
// whoever shows it already names the host.
func sshReason(stderr string) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	msg := strings.TrimSpace(lines[len(lines)-1])
	for {
		rest := strings.TrimPrefix(msg, "ssh: ")
		if i := strings.Index(rest, ": "); i > 0 && !strings.Contains(rest[:i], " ") && strings.ContainsAny(rest[:i], "@.") {
			rest = rest[i+2:]
		}
		if rest == msg {
			break
		}
		msg = rest
	}
	if msg == "" {
		return "ssh failed"
	}
	return msg
}

// Connect makes sure the box's supervisor is up and its socket is forwarded
// to Socket(). It is safe to call when a forward already exists.
func (t Target) Connect(ctx context.Context) error {
	if err := os.MkdirAll(t.stateDir(), 0o700); err != nil {
		return err
	}
	if alive(t.Socket()) {
		return nil
	}
	// A master left behind by a box reboot, a long sleep, or a host change answers
	// nothing: exit it and start over rather than hang on it.
	if err := t.control(ctx, "check"); err != nil {
		_ = t.control(ctx, "exit")
		if home, herr := os.UserHomeDir(); herr == nil {
			_ = os.Remove(filepath.Join(home, ".ssh", "egdir-"+t.Host+":22"))
		}
	}
	// Starting the daemon on demand is what any eg command does; readlink gives the absolute socket path.
	out, err := t.Run(ctx, "sh", "-lc", "eg ls >/dev/null && readlink -f ~/.local/state/egdir/eg.sock")
	if err != nil {
		var re *RunError
		switch {
		case errors.As(err, &re) && re.SSH():
			return err
		case errors.As(err, &re) && re.Code == 127:
			return errors.New("eg is not installed there; egdir apply builds it")
		}
		return fmt.Errorf("eg ls there: %w", err)
	}
	remoteSock := strings.TrimSpace(out)
	if remoteSock == "" {
		return errors.New("eg there did not report its socket")
	}
	_ = os.Remove(t.Socket())
	// The forward rides the shared master connection. ssh and sshd send small
	// writes without delay only on an interactive session, so the master is
	// opened with a pty and a sleeping command; frames and keystrokes then
	// cross the LAN in milliseconds instead of waiting on delayed ACKs.
	master := append([]string{"ssh"}, sshOpts()...)
	master = append(master, "-tt", "-f", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4", t.Host, "--", "exec sleep 2147483647")
	mc := exec.CommandContext(ctx, master[0], master[1:]...)
	mc.Stdin, _ = os.Open(os.DevNull)
	_ = mc.Run() // a master may already exist; the forward below tells us if nothing works
	argv := append([]string{"ssh"}, sshOpts()...)
	argv = append(argv, "-o", "StreamLocalBindUnlink=yes", "-o", "ExitOnForwardFailure=yes", "-N", "-f",
		"-L", t.Socket()+":"+remoteSock, t.Host)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr bytes.Buffer // the TUI may be on screen; nothing goes to the terminal
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("forward its socket: %s", sshReason(msg))
		}
		return fmt.Errorf("forward its socket: %w", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if alive(t.Socket()) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("forwarded socket %s did not come up", t.Socket())
}

// control sends a ControlMaster command (check, exit) to the shared master.
func (t Target) control(ctx context.Context, op string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", "-o", "ControlPath=~/.ssh/egdir-%r@%h:%p", "-O", op, t.Host)
	return cmd.Run()
}

// alive reports whether something answers on the socket.
func alive(path string) bool {
	if _, err := os.Stat(path); err != nil {
		return false
	}
	d, err := dialTimeout(path, time.Second)
	if err != nil {
		return false
	}
	d.Close()
	return true
}

// Wrap turns a command meant for the box's terminal into one for this one.
func (t Target) Wrap(argv []string) []string {
	out := append([]string{"ssh"}, sshOpts()...)
	out = append(out, "-t", t.Host, "--")
	return append(out, Quote(argv))
}

// Quote renders argv for the remote shell.
func Quote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a == ";" {
			parts[i] = `\;`
			continue
		}
		parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}

// LastFocus remembers the viewer session handed out last, so a laptop-side
// `eg back` can release it (the laptop's tmux swallows the box's prefix).
func (t Target) LastFocus() string {
	b, err := os.ReadFile(filepath.Join(t.stateDir(), "last-focus"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (t Target) SetLastFocus(session string) {
	_ = os.MkdirAll(t.stateDir(), 0o700)
	if session == "" {
		_ = os.Remove(filepath.Join(t.stateDir(), "last-focus"))
		return
	}
	_ = os.WriteFile(filepath.Join(t.stateDir(), "last-focus"), []byte(session+"\n"), 0o600)
}

// An attach is the TUI's own `ssh -t BOX tmux attach …` child, recorded by
// pid under the tmux client it runs for, so `eg back` can end it with no
// supervisor to ask: the ssh exits, the terminal is the TUI's again, and
// the TUI releases the box's viewer session itself.

func attachDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local/state/egdir/attach")
}

// AttachKey names a client's record: its tty without /dev/, or "terminal"
// for a TUI outside tmux.
func AttachKey(tty string) string {
	if tty == "" {
		return "terminal"
	}
	return strings.NewReplacer("/dev/", "", "/", "").Replace(tty)
}

// RecordAttach notes that pid is the attach running for key.
func RecordAttach(key string, pid int) {
	_ = os.MkdirAll(attachDir(), 0o700)
	_ = os.WriteFile(filepath.Join(attachDir(), key), []byte(fmt.Sprintf("%d\n", pid)), 0o600)
}

// ClearAttach drops key's record once its attach has ended.
func ClearAttach(key string) { _ = os.Remove(filepath.Join(attachDir(), key)) }

// EndAttach ends the attach recorded for key, or with key "" the only one
// recorded, and says whether there was one. A record whose process is gone
// is dropped.
func EndAttach(key string) bool {
	keys := []string{key}
	if key == "" {
		entries, _ := os.ReadDir(attachDir())
		keys = nil
		for _, e := range entries {
			keys = append(keys, e.Name())
		}
		if len(keys) != 1 {
			return false
		}
	}
	b, err := os.ReadFile(filepath.Join(attachDir(), keys[0]))
	if err != nil {
		return false
	}
	ClearAttach(keys[0])
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err != nil || pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.SIGTERM) == nil
}
