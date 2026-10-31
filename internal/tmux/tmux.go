// Package tmux drives a tmux server through its CLI. A Server is the local
// one, or one inside a container reached through a command prefix such as
// "docker exec -i NAME". Nothing here changes server-wide options or bindings.
package tmux

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Runner executes a tmux command line. It is an interface so tests can fake it.
type Runner interface {
	Run(ctx context.Context, argv []string) (string, error)
}

// ExecRunner runs commands for real.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, argv []string) (string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = withoutTmux(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("%s: %s", strings.Join(argv, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return string(out), nil
}

// withoutTmux drops $TMUX and $TMUX_PANE: a daemon started from inside a
// tmux pane must talk to the server named in its config, not the one it
// happened to be born in.
func withoutTmux(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Server is one tmux server.
type Server struct {
	Prefix     []string // e.g. docker exec -i CONTAINER; empty for the local server
	SocketName string   // tmux -L NAME, for isolated test servers
	Runner     Runner
}

// stdinPrefix is Prefix with stdin kept open: for "docker exec NAME" that
// is "docker exec -i NAME", the flag before the name, where docker reads it.
func (s Server) stdinPrefix() []string {
	if len(s.Prefix) >= 3 && s.Prefix[0] == "docker" && s.Prefix[1] == "exec" {
		out := append([]string{"docker", "exec", "-i"}, s.Prefix[2:]...)
		return out
	}
	return append([]string{}, s.Prefix...)
}

// Argv is the command line for a tmux invocation on this server.
func (s Server) Argv(args ...string) []string {
	argv := append([]string{}, s.Prefix...)
	argv = append(argv, "tmux")
	if s.SocketName != "" {
		argv = append(argv, "-L", s.SocketName)
	}
	return append(argv, args...)
}

func (s Server) run(ctx context.Context, args ...string) (string, error) {
	r := s.Runner
	if r == nil {
		r = ExecRunner{}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return r.Run(ctx, s.Argv(args...))
}

// Pane is one tmux pane, with its window.
type Pane struct {
	Session    string
	WindowID   string // "@3": stable while the server lives
	WindowName string
	PaneID     string // "%7"
	WindowIdx  int
	PaneIndex  int
	Dead       bool   // the pane's command exited and remain-on-exit kept the pane
	ServerPID  string // the tmux server's pid: window ids are only meaningful within one server lifetime
	TTY        string // the pane\'s tty, where its processes can be found
	Command    string // pane_current_command
	Path       string
	PID        int
	Activity   time.Time // window_activity
}

// sep separates fields in list formats. Tabs and control characters come out
// mangled from some container locales, so this is printable and unlikely.
const sep = "|||"

const paneFormat = "#{session_name}" + sep + "#{window_id}" + sep + "#{window_name}" + sep + "#{pane_id}" + sep +
	"#{pane_index}" + sep + "#{pane_current_command}" + sep + "#{pane_current_path}" + sep + "#{pane_pid}" + sep + "#{window_activity}" + sep + "#{window_index}" + sep + "#{pane_dead}" + sep + "#{pid}" + sep + "#{pane_tty}"

// Panes lists every pane of one session. A missing session is not an error:
// it returns no panes and ok=false.
func (s Server) Panes(ctx context.Context, session string) (panes []Pane, ok bool, err error) {
	// "=name:" makes tmux match the session exactly: "=" against a window of the same
	// name, the trailing ":" against a dot in the name being read as window.pane.
	out, err := s.run(ctx, "list-panes", "-s", "-t", "="+session+":", "-F", paneFormat)
	if err != nil {
		if strings.Contains(err.Error(), "can't find session") || strings.Contains(err.Error(), "no server running") ||
			strings.Contains(err.Error(), "No such file") {
			return nil, false, nil
		}
		return nil, false, err
	}
	return ParsePanes(out), true, nil
}

// ParsePanes parses list-panes output in paneFormat.
func ParsePanes(out string) []Pane {
	var panes []Pane
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Split(line, sep)
		if len(f) != 13 {
			continue
		}
		idx, _ := strconv.Atoi(f[4])
		pid, _ := strconv.Atoi(f[7])
		act, _ := strconv.ParseInt(f[8], 10, 64)
		widx, _ := strconv.Atoi(f[9])
		p := Pane{Session: f[0], WindowID: f[1], WindowName: f[2], PaneID: f[3], PaneIndex: idx, Command: f[5], Path: f[6], PID: pid, WindowIdx: widx, Dead: f[10] == "1", ServerPID: f[11], TTY: f[12]}
		if act > 0 {
			p.Activity = time.Unix(act, 0)
		}
		panes = append(panes, p)
	}
	return panes
}

// FirstPanes keeps pane 0 (the lowest index) of each window, in window order.
// By egdir's convention that pane runs the agent.
func FirstPanes(panes []Pane) []Pane {
	var out []Pane
	seen := map[string]int{}
	for _, p := range panes {
		if i, ok := seen[p.WindowID]; ok {
			if p.PaneIndex < out[i].PaneIndex {
				out[i] = p
			}
			continue
		}
		seen[p.WindowID] = len(out)
		out = append(out, p)
	}
	return out
}

// Sessions lists the server's sessions.
func (s Server) Sessions(ctx context.Context) ([]string, error) {
	out, err := s.run(ctx, "list-sessions", "-F", "#{session_name}")
	if err != nil {
		if strings.Contains(err.Error(), "no server running") || strings.Contains(err.Error(), "No such file") {
			return nil, nil
		}
		return nil, err
	}
	return strings.Fields(out), nil
}

// HasSession reports whether the session exists.
func (s Server) HasSession(ctx context.Context, session string) bool {
	_, err := s.run(ctx, "has-session", "-t", "="+session)
	return err == nil
}

// NewWindow opens a window running shellCommand in dir and returns its id.
// shellCommand runs under the user's shell; build it with Quote so arguments
// stay arguments.
func (s Server) NewWindow(ctx context.Context, session, name, dir, shellCommand string, env map[string]string) (string, error) {
	args := []string{"new-window", "-d", "-P", "-F", "#{window_id}", "-t", session + ":", "-n", name}
	if dir != "" {
		args = append(args, "-c", dir)
	}
	for _, k := range sortedKeys(env) {
		args = append(args, "-e", k+"="+env[k])
	}
	if shellCommand != "" {
		args = append(args, shellCommand)
	}
	out, err := s.run(ctx, args...)
	return strings.TrimSpace(out), err
}

// KillWindow closes a window and everything in it.
func (s Server) KillWindow(ctx context.Context, window string) error {
	_, err := s.run(ctx, "kill-window", "-t", window)
	return err
}

// RenameWindow gives a window a new name.
func (s Server) RenameWindow(ctx context.Context, window, name string) error {
	_, err := s.run(ctx, "rename-window", "-t", window, name)
	return err
}

// SwapWindows exchanges two windows' places.
func (s Server) SwapWindows(ctx context.Context, a, b string) error {
	_, err := s.run(ctx, "swap-window", "-d", "-s", a, "-t", b)
	return err
}

// WindowIDs lists a session's windows in index order.
func (s Server) WindowIDs(ctx context.Context, session string) ([]string, error) {
	out, err := s.run(ctx, "list-windows", "-t", "="+session+":", "-F", "#{window_id}")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// KeepOnExit makes a window keep its pane after the command exits, so an
// agent that dies leaves its last screen and a dead pane, not a vanished
// window. RespawnPane restarts it in place.
func (s Server) KeepOnExit(ctx context.Context, window string) error {
	_, err := s.run(ctx, "set-option", "-w", "-t", window, "remain-on-exit", "on")
	return err
}

// RespawnPane runs shellCommand in a pane whose command has exited.
func (s Server) RespawnPane(ctx context.Context, pane, dir, shellCommand string, env map[string]string) error {
	args := []string{"respawn-pane", "-k", "-t", pane}
	if dir != "" {
		args = append(args, "-c", dir)
	}
	for _, k := range sortedKeys(env) {
		args = append(args, "-e", k+"="+env[k])
	}
	if shellCommand != "" {
		args = append(args, shellCommand)
	}
	_, err := s.run(ctx, args...)
	return err
}

// NewSession creates a detached session whose first window runs shellCommand.
func (s Server) NewSession(ctx context.Context, session, window, dir, shellCommand string) (string, error) {
	args := []string{"new-session", "-d", "-P", "-F", "#{window_id}", "-s", session, "-n", window}
	if dir != "" {
		args = append(args, "-c", dir)
	}
	if shellCommand != "" {
		args = append(args, shellCommand)
	}
	out, err := s.run(ctx, args...)
	return strings.TrimSpace(out), err
}

// NewGroupedSession makes a session that shares target's windows but has its
// own current window, so one viewer can look at a window without moving
// anyone else's. Grouped sessions are cheap and die with kill-session.
func (s Server) NewGroupedSession(ctx context.Context, name, target string) error {
	_, err := s.run(ctx, "new-session", "-d", "-s", name, "-t", target)
	return err
}

// StyleServer sets up a server that is eg's own: no status line (eg draws
// its own header and footer), the mouse on, and prefix+returnKey running
// `exe back` for the client that pressed it. Options set here override
// whatever the user's tmux.conf gave this server.
func (s Server) StyleServer(ctx context.Context, exe, returnKey string) error {
	cmds := [][]string{
		{"set-option", "-g", "status", "off"},
		{"set-option", "-g", "mouse", "on"},
		{"set-option", "-g", "focus-events", "on"},
		{"set-option", "-g", "renumber-windows", "on"},
		{"set-option", "-s", "escape-time", "10"},
	}
	if returnKey != "" && exe != "" {
		cmds = append(cmds, []string{"bind-key", returnKey, "run-shell", "-b", exe + " back '#{client_tty}'"})
	}
	for _, c := range cmds {
		if _, err := s.run(ctx, c...); err != nil {
			return err
		}
	}
	return nil
}

// StyleViewer gives a handoff session the one status line eg's server
// shows: the window you are in, and the way back.
func (s Server) StyleViewer(ctx context.Context, session, returnKey string) error {
	back := "prefix " + returnKey + " back to eg"
	if returnKey == "" {
		back = "eg back returns"
	}
	cmds := [][]string{
		{"set-option", "-t", "=" + session + ":", "status", "on"},
		{"set-option", "-t", "=" + session + ":", "status-position", "bottom"},
		{"set-option", "-t", "=" + session + ":", "status-style", "bg=colour3,fg=colour0"},
		{"set-option", "-t", "=" + session + ":", "status-left-length", "60"},
		{"set-option", "-t", "=" + session + ":", "status-left", " eg → #{window_name} "},
		{"set-option", "-t", "=" + session + ":", "status-right-length", "40"},
		{"set-option", "-t", "=" + session + ":", "status-right", " " + back + " "},
		{"set-option", "-t", "=" + session + ":", "window-status-format", ""},
		{"set-option", "-t", "=" + session + ":", "window-status-current-format", ""},
	}
	for _, c := range cmds {
		if _, err := s.run(ctx, c...); err != nil {
			return err
		}
	}
	return nil
}

// SelectWindow makes target the current window of its session.
func (s Server) SelectWindow(ctx context.Context, target string) error {
	_, err := s.run(ctx, "select-window", "-t", target)
	return err
}

// KillSession ends a session; its attached clients detach.
func (s Server) KillSession(ctx context.Context, session string) error {
	_, err := s.run(ctx, "kill-session", "-t", "="+session)
	return err
}

// SendText types text into a pane and presses Enter. -l keeps it literal.
func (s Server) SendText(ctx context.Context, target, text string) error {
	if _, err := s.run(ctx, "send-keys", "-t", target, "-l", "--", text); err != nil {
		return err
	}
	_, err := s.run(ctx, "send-keys", "-t", target, "Enter")
	return err
}

// SendKeys sends named keys (Escape, C-c) to a pane.
func (s Server) SendKeys(ctx context.Context, target string, keys ...string) error {
	_, err := s.run(ctx, append([]string{"send-keys", "-t", target}, keys...)...)
	return err
}

// Capture returns the last lines of a pane as text.
func (s Server) Capture(ctx context.Context, target string, lines int) (string, error) {
	out, err := s.run(ctx, "capture-pane", "-p", "-J", "-t", target, "-S", fmt.Sprintf("-%d", lines))
	if err != nil {
		return "", err
	}
	// capture-pane pads to the pane height; trim trailing blank lines so a preview is the real tail.
	return strings.TrimRight(out, " \n") + "\n", nil
}

// SwitchClient moves the client at tty to target (a window id or session:window).
func (s Server) SwitchClient(ctx context.Context, tty, target string) error {
	_, err := s.run(ctx, "switch-client", "-c", tty, "-t", target)
	return err
}

// DetachClient detaches the client at tty.
func (s Server) DetachClient(ctx context.Context, tty string) error {
	_, err := s.run(ctx, "detach-client", "-t", tty)
	return err
}

// ClientSession is the session a client is attached to, or "" when unknown.
func (s Server) ClientSession(ctx context.Context, tty string) string {
	out, err := s.run(ctx, "display-message", "-p", "-c", tty, "#{client_session}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Display evaluates a format for a target.
func (s Server) Display(ctx context.Context, target, format string) (string, error) {
	args := []string{"display-message", "-p"}
	if target != "" {
		args = append(args, "-t", target)
	}
	out, err := s.run(ctx, append(args, format)...)
	return strings.TrimSpace(out), err
}

// DisplayClient evaluates a format for the client at tty.
func (s Server) DisplayClient(ctx context.Context, tty, format string) (string, error) {
	out, err := s.run(ctx, "display-message", "-p", "-c", tty, format)
	return strings.TrimSpace(out), err
}

// Message shows a line in the status bar of the client at tty.
func (s Server) Message(ctx context.Context, tty, text string) {
	_, _ = s.run(ctx, "display-message", "-c", tty, text)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Quote renders argv as one POSIX shell command with every argument
// single-quoted. tmux hands new-window's command to a shell, so this is how
// an executable and its arguments survive untouched.
func Quote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}

// Exec makes the shell tmux starts replace itself with the command, so the
// pane's current command is the agent itself and not a wrapper shell. tmux
// reports the pane's foreground process group leader; a command run as a
// child of a non-interactive shell would show as "sh" or "bash".
func Exec(command string) string {
	return "exec " + command
}

// ClientSessionOf is the session the client at tty is attached to, found by
// listing clients, which is reliable where display-message -c is not.
func (s Server) ClientSessionOf(ctx context.Context, tty string) string {
	out, err := s.run(ctx, "list-clients", "-F", "#{client_tty}"+sep+"#{client_session}")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, sep)
		if len(f) == 2 && f[0] == tty {
			return f[1]
		}
	}
	return ""
}

// SwitchClientLast moves the client to its last session.
func (s Server) SwitchClientLast(ctx context.Context, tty string) error {
	_, err := s.run(ctx, "switch-client", "-c", tty, "-l")
	return err
}

// ClientRef is one attached client.
type ClientRef struct {
	TTY     string
	Session string
}

// ClientSessions lists attached clients with their sessions.
func (s Server) ClientSessions(ctx context.Context) ([]ClientRef, error) {
	out, err := s.run(ctx, "list-clients", "-F", "#{client_tty}"+sep+"#{client_session}")
	if err != nil {
		if strings.Contains(err.Error(), "no server running") {
			return nil, nil
		}
		return nil, err
	}
	var refs []ClientRef
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if f := strings.Split(line, sep); len(f) == 2 && f[0] != "" {
			refs = append(refs, ClientRef{TTY: f[0], Session: f[1]})
		}
	}
	return refs, nil
}

// PrivateSessions lists sessions whose name starts with prefix, that have no
// client attached, and that are older than grace.
func (s Server) PrivateSessions(ctx context.Context, prefix string, grace time.Duration, now time.Time) []string {
	out, err := s.run(ctx, "list-sessions", "-F", "#{session_name}"+sep+"#{session_attached}"+sep+"#{session_created}")
	if err != nil {
		return nil
	}
	var names []string
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Split(line, sep)
		if len(f) != 3 || !strings.HasPrefix(f[0], prefix) || f[1] != "0" {
			continue
		}
		created, _ := strconv.ParseInt(f[2], 10, 64)
		if created == 0 || now.Sub(time.Unix(created, 0)) > grace {
			names = append(names, f[0])
		}
	}
	return names
}

// Screen is a pane as rendered by tmux: styled lines plus the cursor.
type Screen struct {
	Lines    []string // with SGR escapes, one per row
	CursorX  int
	CursorY  int
	Width    int
	Height   int
	InMode   bool // copy mode or similar: keys are tmux's, not the program's
	Clients  int  // clients looking at the window right now
	Attached int  // clients attached to the window's session: they own its size
}

// CaptureScreen returns the visible pane with its colors, and where the
// cursor is. tmux is the terminal emulator; this is a snapshot of it, taken
// with one tmux invocation (two commands) so a frame costs one process.
func (s Server) CaptureScreen(ctx context.Context, target string) (Screen, error) {
	const infoFormat = "#{cursor_x}" + sep + "#{cursor_y}" + sep + "#{pane_width}" + sep + "#{pane_height}" + sep + "#{pane_in_mode}" + sep + "#{window_active_clients}" + sep + "#{session_attached}"
	out, err := s.run(ctx, "display-message", "-p", "-t", target, infoFormat, ";", "capture-pane", "-e", "-p", "-t", target)
	if err != nil {
		return Screen{}, err
	}
	info, body, _ := strings.Cut(out, "\n")
	f := strings.Split(strings.TrimSpace(info), sep)
	if len(f) != 7 {
		return Screen{}, fmt.Errorf("unexpected pane info %q", info)
	}
	var sc Screen
	sc.CursorX, _ = strconv.Atoi(f[0])
	sc.CursorY, _ = strconv.Atoi(f[1])
	sc.Width, _ = strconv.Atoi(f[2])
	sc.Height, _ = strconv.Atoi(f[3])
	sc.InMode = f[4] == "1"
	sc.Clients, _ = strconv.Atoi(f[5])
	sc.Attached, _ = strconv.Atoi(f[6])
	sc.Lines = strings.Split(strings.TrimRight(body, "\n"), "\n")
	return sc, nil
}

// ResizeWindow sets a window's size. Only sensible when no client is
// looking at it; attached clients own the size otherwise.
func (s Server) ResizeWindow(ctx context.Context, window string, width, height int) error {
	_, err := s.run(ctx, "resize-window", "-t", window, "-x", strconv.Itoa(width), "-y", strconv.Itoa(height))
	return err
}

// UnsizeWindow undoes ResizeWindow: the window follows its clients again.
// resize-window pins a window to a manual size, which would otherwise
// outlive the watch that asked for it.
func (s Server) UnsizeWindow(ctx context.Context, window string) error {
	_, err := s.run(ctx, "set-option", "-w", "-t", window, "-u", "window-size")
	return err
}

// SendLiteral types text without Enter.
func (s Server) SendLiteral(ctx context.Context, target, text string) error {
	_, err := s.run(ctx, "send-keys", "-t", target, "-l", "--", text)
	return err
}

// StreamScreen runs one long-lived process that snapshots the pane every
// interval and calls fn with each frame, until ctx ends or fn returns false.
// For a container that is one docker exec for the whole stream instead of
// one per frame, which is what makes typing into a container agent feel
// local. Frames are separated by an ASCII record separator line.
func (s Server) StreamScreen(ctx context.Context, target string, interval time.Duration, fn func(Screen, error) bool) error {
	const infoFormat = "#{cursor_x}" + sep + "#{cursor_y}" + sep + "#{pane_width}" + sep + "#{pane_height}" + sep + "#{pane_in_mode}" + sep + "#{window_active_clients}" + sep + "#{session_attached}"
	tmuxCmd := "tmux"
	if s.SocketName != "" {
		tmuxCmd += " -L " + Quote([]string{s.SocketName})
	}
	// The loop lives exactly as long as we hold its stdin: a background reader
	// waits for EOF on stdin and then kills the loop. That ends it when the
	// daemon stops the watch, dies, or is restarted, on the host and inside a
	// container alike, where a closed stdout does not make writes fail.
	// (A background job's stdin becomes /dev/null, so the lifeline is read through fd 3.)
	script := fmt.Sprintf(`exec 3<&0; ( while read -r _ <&3; do :; done; kill -9 $$ 2>/dev/null ) & while :; do { %[1]s display-message -p -t %[2]s %[3]s \; capture-pane -e -p -t %[2]s 2>&1 || echo; } ; printf '\036\n' || exit; sleep %[4]s; done`,
		tmuxCmd, Quote([]string{target}), Quote([]string{infoFormat}), fmt.Sprintf("%.3f", interval.Seconds()))
	argv := append(s.stdinPrefix(), "sh", "-c", script) // stdin stays open for the lifeline
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = withoutTmux(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	lifeline, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer lifeline.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { _ = cmd.Wait() }()
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 256*1024), 16*1024*1024)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.Index(data, []byte("\036\n")); i >= 0 {
			return i + 2, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	for sc.Scan() {
		frame := strings.TrimRight(sc.Text(), "\n")
		info, body, _ := strings.Cut(frame, "\n")
		f := strings.Split(strings.TrimSpace(info), sep)
		if len(f) != 7 {
			if !fn(Screen{}, fmt.Errorf("%s", strings.TrimSpace(info))) {
				return nil
			}
			continue
		}
		var scr Screen
		scr.CursorX, _ = strconv.Atoi(f[0])
		scr.CursorY, _ = strconv.Atoi(f[1])
		scr.Width, _ = strconv.Atoi(f[2])
		scr.Height, _ = strconv.Atoi(f[3])
		scr.InMode = f[4] == "1"
		scr.Clients, _ = strconv.Atoi(f[5])
		scr.Attached, _ = strconv.Atoi(f[6])
		scr.Lines = strings.Split(strings.TrimRight(body, "\n"), "\n")
		if !fn(scr, nil) {
			return nil
		}
	}
	return ctx.Err()
}

// KeySink is one long-lived shell next to the pane that turns lines into
// send-keys calls, so a keystroke costs a pipe write rather than a process
// (and, for a container, rather than a docker exec).
type KeySink struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	mu     sync.Mutex
	tmux   string
	target string
	dead   bool
}

// OpenKeySink starts the shell for target.
func (s Server) OpenKeySink(ctx context.Context, target string) (*KeySink, error) {
	tmuxCmd := "tmux"
	if s.SocketName != "" {
		tmuxCmd += " -L " + Quote([]string{s.SocketName})
	}
	argv := append(s.stdinPrefix(), "sh") // reads commands from stdin; exits at EOF, so it cannot outlive us
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = withoutTmux(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	k := &KeySink{cmd: cmd, in: in, tmux: tmuxCmd, target: target}
	go func() { _ = cmd.Wait(); k.mu.Lock(); k.dead = true; k.mu.Unlock() }()
	return k, nil
}

// Send types text literally, then the named keys. ok is false once the
// shell is gone; the caller then falls back to a direct call.
func (k *KeySink) Send(text string, keys []string) (ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.dead {
		return false
	}
	var b strings.Builder
	if text != "" {
		b.WriteString(k.tmux + " send-keys -t " + Quote([]string{k.target}) + " -l -- " + Quote([]string{text}) + "\n")
	}
	if len(keys) > 0 {
		b.WriteString(k.tmux + " send-keys -t " + Quote([]string{k.target}) + " " + Quote(keys) + "\n")
	}
	if _, err := io.WriteString(k.in, b.String()); err != nil {
		k.dead = true
		return false
	}
	return true
}

// Close ends the shell.
func (k *KeySink) Close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	_ = k.in.Close()
	if k.cmd.Process != nil {
		_ = syscall.Kill(-k.cmd.Process.Pid, syscall.SIGKILL)
	}
}

// Capture is one pane's tail from CapturePanes. When the cursor was asked
// for, CursorY indexes Lines (the row the cursor is on) and HasCursor is set.
type Capture struct {
	Lines            []string
	CursorX, CursorY int
	HasCursor        bool
}

// CapturePanes reads the bottom rows of several panes in one tmux round trip
// (one process, one docker exec for a container). cursorFor names the pane
// whose cursor position to report too, or is empty.
func (s Server) CapturePanes(ctx context.Context, targets []string, rows int, cursorFor string) (map[string]Capture, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	tmuxCmd := "tmux"
	if s.SocketName != "" {
		tmuxCmd += " -L " + Quote([]string{s.SocketName})
	}
	var b strings.Builder
	for _, t := range targets {
		if t == cursorFor {
			fmt.Fprintf(&b, "%s display-message -p -t %s '#{cursor_x} #{cursor_y} #{pane_height}' 2>/dev/null; printf '\\037\\n'; ", tmuxCmd, Quote([]string{t}))
		}
		fmt.Fprintf(&b, "%s capture-pane -e -p -S -%d -t %s 2>/dev/null; printf '\\036\\n'; ", tmuxCmd, rows, Quote([]string{t}))
	}
	argv := append([]string{}, s.Prefix...)
	argv = append(argv, "sh", "-c", b.String())
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = withoutTmux(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	parts := strings.Split(string(out), "\036\n")
	result := map[string]Capture{}
	for i, t := range targets {
		if i >= len(parts) {
			break
		}
		part := parts[i]
		c := Capture{}
		cursorIdx := -1
		if t == cursorFor {
			if head, rest, ok := strings.Cut(part, "\037\n"); ok {
				part = rest
				var cx, cy, height int
				if n, _ := fmt.Sscanf(strings.TrimSpace(head), "%d %d %d", &cx, &cy, &height); n == 3 && height > 0 {
					// The capture ends at the pane's bottom row, so the cursor's row counts back from the end.
					all := strings.Split(strings.TrimRight(part, "\n"), "\n")
					cursorIdx = len(all) - height + cy
					c.CursorX = cx
				}
			}
		}
		lines := strings.Split(strings.TrimRight(part, "\n"), "\n")
		// Keep the last non-empty rows: a pane's tail is where its prompt and log are.
		for len(lines) > 0 && len(lines) > cursorIdx+1 && strings.TrimSpace(stripSGRLocal(lines[len(lines)-1])) == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) > rows {
			cursorIdx -= len(lines) - rows
			lines = lines[len(lines)-rows:]
		}
		c.Lines = lines
		if cursorIdx >= 0 && cursorIdx < len(lines) {
			c.CursorY, c.HasCursor = cursorIdx, true
		}
		result[t] = c
	}
	return result, nil
}

func stripSGRLocal(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !(s[j] >= 0x40 && s[j] <= 0x7e) {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
