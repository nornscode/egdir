// Package tmux drives a tmux server through its CLI. A Server is the local
// one, or one inside a container reached through a command prefix such as
// "docker exec -i NAME". Nothing here changes server-wide options or bindings.
package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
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
	// Desk marks, from pane options eg sets (docs/desk.md). A pane with Home
	// is an agent of that session named Name, wherever it sits; Hold marks
	// the placeholder window that keeps a session alive while its only
	// agent is on a desk.
	Home   string // @eg_home
	Name   string // @eg_name
	Hold   bool   // @eg_hold
	IsDesk bool   // @eg_desk: eg's own pane
	// Service is the component a workspace service's window runs, from the
	// window option @eg_service (docs/services.md): its log, not an agent.
	Service string
	// Diff is the thread id of a diff pane eg opened on a desk (@eg_diff).
	Diff string
	// Remote marks a pane on a desk that runs the ssh attach to an agent
	// on a box (@eg_remote): "HOST AGENT-ID VIEWER-SESSION".
	Remote string
	// Stage marks the blank placeholder beside eg on a desk (@eg_stage), and
	// Staged every pane of a window eg keeps a stage in (@eg_staged, a
	// window option). See stage.go.
	Stage  bool
	Staged bool
	// Panel marks the pane at the right of a desk that shows the selected
	// thread (@eg_panel): eg's, never an agent's, and never a desk pane.
	Panel bool
}

// sep separates fields in list formats. Tabs and control characters come out
// mangled from some container locales, so this is printable and unlikely.
const sep = "|||"

const paneFormat = "#{session_name}" + sep + "#{window_id}" + sep + "#{window_name}" + sep + "#{pane_id}" + sep +
	"#{pane_index}" + sep + "#{pane_current_command}" + sep + "#{pane_current_path}" + sep + "#{pane_pid}" + sep + "#{window_activity}" + sep + "#{window_index}" + sep + "#{pane_dead}" + sep + "#{pid}" + sep + "#{pane_tty}" +
	sep + "#{@eg_home}" + sep + "#{@eg_name}" + sep + "#{@eg_hold}" + sep + "#{@eg_desk}" + sep + "#{@eg_service}" + sep + "#{@eg_diff}" + sep + "#{@eg_remote}" +
	sep + "#{@eg_stage}" + sep + "#{@eg_staged}" + sep + "#{@eg_panel}"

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
		if len(f) != 13 && len(f) != 17 && len(f) != 18 && len(f) != 19 && len(f) != 20 && len(f) != 22 && len(f) != 23 { // 13: output recorded before the desk marks, 17 before the service mark, 18 before diff panes, 19 before remote panes, 20 before the stage, 22 before the panel
			continue
		}
		idx, _ := strconv.Atoi(f[4])
		pid, _ := strconv.Atoi(f[7])
		act, _ := strconv.ParseInt(f[8], 10, 64)
		widx, _ := strconv.Atoi(f[9])
		p := Pane{Session: f[0], WindowID: f[1], WindowName: f[2], PaneID: f[3], PaneIndex: idx, Command: f[5], Path: f[6], PID: pid, WindowIdx: widx, Dead: f[10] == "1", ServerPID: f[11], TTY: f[12]}
		if len(f) >= 17 {
			p.Home, p.Name, p.Hold, p.IsDesk = f[13], f[14], f[15] != "", f[16] != ""
		}
		if len(f) >= 18 {
			p.Service = f[17]
		}
		if len(f) >= 19 {
			p.Diff = f[18]
		}
		if len(f) >= 20 {
			p.Remote = f[19]
		}
		if len(f) >= 22 {
			p.Stage, p.Staged = f[20] != "", f[21] != ""
		}
		if len(f) >= 23 {
			p.Panel = f[22] != ""
		}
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

// deskFilter keeps the panes eg put on a desk: an agent's (@eg_home), a
// diff (@eg_diff), or an ssh attach to a box (@eg_remote).
const deskFilter = "#{||:#{!=:#{@eg_home},},#{||:#{!=:#{@eg_diff},},#{!=:#{@eg_remote},}}}"

// DeskPanes lists every pane on the server that is on a desk: one with
// @eg_home set, a diff pane, or a box's attach, whatever session holds it.
// See docs/desk.md.
func (s Server) DeskPanes(ctx context.Context) ([]Pane, error) {
	out, err := s.run(ctx, "list-panes", "-a", "-f", deskFilter, "-F", paneFormat)
	if err != nil {
		if strings.Contains(err.Error(), "no server running") || strings.Contains(err.Error(), "No such file") {
			return nil, nil
		}
		return nil, err
	}
	return ParsePanes(out), nil
}

// WindowPanes lists the panes of one window, the panel aside: the desk
// is eg, the stage or what is pulled, and nothing else.
func (s Server) WindowPanes(ctx context.Context, window string) ([]Pane, error) {
	out, err := s.run(ctx, "list-panes", "-t", window, "-F", paneFormat)
	if err != nil {
		return nil, err
	}
	var panes []Pane
	for _, p := range ParsePanes(out) {
		if !p.Panel {
			panes = append(panes, p)
		}
	}
	return panes, nil
}

// OpenPanel opens the panel at the right edge of window, the full height,
// width cells wide, running shellCommand, and marks it; the keys stay where
// they were. It returns the pane's id.
func (s Server) OpenPanel(ctx context.Context, window, shellCommand string, width int) (string, error) {
	out, err := s.run(ctx, "split-window", "-d", "-h", "-f", "-l", strconv.Itoa(width), "-P", "-F", "#{pane_id}", "-t", window, shellCommand)
	if err != nil {
		return "", err
	}
	pane := strings.TrimSpace(out)
	_, err = s.run(ctx, "set-option", "-p", "-t", pane, "@eg_panel", "1")
	return pane, err
}

// OpenDrawer opens a pane height rows high under stage, running
// shellCommand, and marks it eg's as the panel is (@eg_panel), so the desk
// never counts it. Panes pulled beside the stage later split the stage's
// row, so the drawer stays under all of them.
func (s Server) OpenDrawer(ctx context.Context, stage, shellCommand string, height int) (string, error) {
	out, err := s.run(ctx, "split-window", "-d", "-v", "-l", strconv.Itoa(height), "-P", "-F", "#{pane_id}", "-t", stage, shellCommand)
	if err != nil {
		return "", err
	}
	pane := strings.TrimSpace(out)
	_, _ = s.run(ctx, "set-option", "-p", "-t", pane, OptHeight, strconv.Itoa(height))
	_, err = s.run(ctx, "set-option", "-p", "-t", pane, "@eg_panel", "1")
	return pane, err
}

// JoinPane moves src into dst's window beside dst: to its right when
// horizontal, below it otherwise. size is the new pane's width or height in
// cells; 0 splits dst in half. The moved pane keeps its id and its options.
func (s Server) JoinPane(ctx context.Context, src, dst string, horizontal bool, size int) error {
	args := []string{"join-pane", "-d", "-s", src, "-t", dst}
	if horizontal {
		args = append(args, "-h")
	} else {
		args = append(args, "-v")
	}
	if size > 0 {
		args = append(args, "-l", strconv.Itoa(size))
	}
	_, err := s.run(ctx, args...)
	return err
}

// SplitPane opens a new pane beside dst running shellCommand in dir: to its
// right when horizontal, below it otherwise, size cells wide or high (0
// halves dst). The keys stay where they were. It returns the new pane's id.
func (s Server) SplitPane(ctx context.Context, dst, dir, shellCommand string, horizontal bool, size int) (string, error) {
	args := []string{"split-window", "-d", "-P", "-F", "#{pane_id}", "-t", dst}
	if horizontal {
		args = append(args, "-h")
	} else {
		args = append(args, "-v")
	}
	if size > 0 {
		args = append(args, "-l", strconv.Itoa(size))
	}
	if dir != "" {
		args = append(args, "-c", dir)
	}
	args = append(args, shellCommand)
	out, err := s.run(ctx, args...)
	return strings.TrimSpace(out), err
}

// BreakPane makes src the only pane of a new window named name at the end
// of session, and returns the window's id.
func (s Server) BreakPane(ctx context.Context, src, session, name string) (string, error) {
	if err := s.keepDrawer(ctx, src, false, func() error {
		_, err := s.run(ctx, "break-pane", "-d", "-s", src, "-t", session+":", "-n", name)
		return err
	}); err != nil {
		return "", err
	}
	return s.Display(ctx, src, "#{window_id}")
}

// LowestPane is the pane of window with the greatest top edge among those
// on a desk (with @eg_home, or a diff pane), or "" when none is.
func (s Server) LowestPane(ctx context.Context, window string) string {
	out, err := s.run(ctx, "list-panes", "-t", window, "-f", deskFilter, "-F", "#{pane_top}"+sep+"#{pane_id}")
	if err != nil {
		return ""
	}
	best, bestTop := "", -1
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Split(line, sep)
		if len(f) != 2 {
			continue
		}
		if top, _ := strconv.Atoi(f[0]); top > bestTop {
			best, bestTop = f[1], top
		}
	}
	return best
}

// SpreadPanes spreads pane and the panes beside it evenly (select-layout -E),
// all but eg's own under them: the drawer keeps its height (keepDrawer),
// and the panes over it share the rest evenly.
func (s Server) SpreadPanes(ctx context.Context, pane string) error {
	return s.keepDrawer(ctx, pane, true, func() error {
		_, err := s.run(ctx, "select-layout", "-E", "-t", pane)
		return err
	})
}

// keepDrawer runs f, a change to the panes of pane's window, and gives the
// drawer under the stage (and what it holds) back the heights it had: a
// spread evens it out with the stage's panes, and a pane leaving the
// column gives its rows to the one under it. The pane over the drawer takes
// the difference; with even, the panes of its column then share it. A
// change to the drawer itself is left as it is.
func (s Server) keepDrawer(ctx context.Context, pane string, even bool, f func() error) error {
	before := s.drawerStack(ctx, pane)
	for _, b := range before {
		if b.id == pane {
			before = nil
		}
	}
	if err := f(); err != nil || len(before) == 0 {
		return err
	}
	want := map[string]int{}
	for _, b := range before {
		want[b.id] = b.height
	}
	s.fitDrawer(ctx, before[0].id, want, even)
	return nil
}

// FitDrawer sets the heights of the drawer under the stage and what it
// holds, by pane, from the pane over them: what a resize of the window
// spread among every pane goes back to the stage.
func (s Server) FitDrawer(ctx context.Context, want map[string]int) {
	for pane := range want {
		s.fitDrawer(ctx, pane, want, false)
		return
	}
}

func (s Server) fitDrawer(ctx context.Context, pane string, want map[string]int, even bool) {
	for id, h := range want {
		_, _ = s.run(ctx, "set-option", "-p", "-t", id, OptHeight, strconv.Itoa(h))
	}
	after := s.drawerStack(ctx, pane)
	if len(after) != len(want) {
		return
	}
	extra := 0
	for _, a := range after {
		h, ok := want[a.id]
		if !ok {
			return
		}
		extra += a.height - h
	}
	if extra == 0 {
		return
	}
	// The pane over the stack grows into what it was given (or gives back
	// what it lacks), taking from the first under it before the next; then
	// each but the last is set, against the one below, which ends at its
	// height too.
	column := s.columnOver(ctx, after[0])
	if len(column) == 0 {
		return
	}
	over := column[len(column)-1]
	_, _ = s.run(ctx, "resize-pane", "-t", over.id, "-y", strconv.Itoa(over.height+extra))
	for _, a := range after[:len(after)-1] {
		_, _ = s.run(ctx, "resize-pane", "-t", a.id, "-y", strconv.Itoa(want[a.id]))
	}
	if even && len(column) > 1 {
		// Each but the last moves only the border under it.
		rows := extra
		for _, c := range column {
			rows += c.height
		}
		each := rows / len(column)
		for _, c := range column[:len(column)-1] {
			_, _ = s.run(ctx, "resize-pane", "-t", c.id, "-y", strconv.Itoa(each))
		}
	}
}

// box is a pane's place in its window.
type box struct {
	id                       string
	top, left, width, height int
	panel, drawer            bool // eg's; and of those, under the stage (@eg_height)
}

func (s Server) boxes(ctx context.Context, pane string) []box {
	out, err := s.run(ctx, "list-panes", "-t", pane, "-F",
		"#{pane_id}"+sep+"#{pane_top}"+sep+"#{pane_left}"+sep+"#{pane_width}"+sep+"#{pane_height}"+sep+"#{@eg_panel}"+sep+"#{"+OptHeight+"}")
	if err != nil {
		return nil
	}
	var all []box
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Split(line, sep)
		if len(f) != 7 {
			continue
		}
		n := func(i int) int { v, _ := strconv.Atoi(f[i]); return v }
		all = append(all, box{id: f[0], top: n(1), left: n(2), width: n(3), height: n(4), panel: f[5] != "", drawer: f[6] != ""})
	}
	return all
}

// drawerStack is eg's panes under the stage, top first: the drawer and
// what it holds. They are marked with the height eg gave them, or lie
// below the window's top, where eg, the stage and the panel start.
func (s Server) drawerStack(ctx context.Context, pane string) []box {
	all := s.boxes(ctx, pane)
	top := -1
	for _, b := range all {
		if top < 0 || b.top < top {
			top = b.top
		}
	}
	var out []box
	for _, b := range all {
		if b.panel && (b.drawer || b.top > top) {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].top < out[j].top })
	return out
}

// columnOver is the panes stacked over b, top first, each just over the
// next with only a border between: the stage's column over the drawer.
func (s Server) columnOver(ctx context.Context, b box) []box {
	all := s.boxes(ctx, b.id)
	var column []box
	for at := b; ; {
		found := false
		for _, o := range all {
			if !o.panel && o.top+o.height+1 == at.top && o.left == b.left && o.width == b.width {
				column = append([]box{o}, column...)
				at, found = o, true
				break
			}
		}
		if !found {
			return column
		}
	}
}

// SelectPane makes pane the active one of its window.
func (s Server) SelectPane(ctx context.Context, pane string) error {
	_, err := s.run(ctx, "select-pane", "-t", pane)
	return err
}

// KillPane closes one pane; its window closes with it when it was the last.
// A desk's drawer keeps its height (keepDrawer).
func (s Server) KillPane(ctx context.Context, pane string) error {
	return s.keepDrawer(ctx, pane, false, func() error {
		_, err := s.run(ctx, "kill-pane", "-t", pane)
		return err
	})
}

// Zoom makes pane fill its window; Unzoom restores the window's layout.
// resize-pane -Z toggles, so each checks the flag first.
func (s Server) Zoom(ctx context.Context, pane string) error {
	if z, _ := s.Display(ctx, pane, "#{window_zoomed_flag}"); z == "1" {
		return nil
	}
	_, err := s.run(ctx, "resize-pane", "-Z", "-t", pane)
	return err
}

func (s Server) Unzoom(ctx context.Context, window string) error {
	if z, _ := s.Display(ctx, window, "#{window_zoomed_flag}"); z != "1" {
		return nil
	}
	_, err := s.run(ctx, "resize-pane", "-Z", "-t", window)
	return err
}

// SetPaneOption sets an option on one pane; a user option starts with @.
// UnsetPaneOption removes it. tmux 3.2 made window options settable per pane.
func (s Server) SetPaneOption(ctx context.Context, pane, name, value string) error {
	_, err := s.run(ctx, "set-option", "-p", "-t", pane, name, value)
	return err
}

func (s Server) UnsetPaneOption(ctx context.Context, pane, name string) error {
	_, err := s.run(ctx, "set-option", "-p", "-u", "-t", pane, name)
	return err
}

// TintDesk draws the desk without border lines: the borders and eg's own
// panes (eg, the panel, the drawer) take the colour bg, so an agent's pane
// stands out from them with a column of it around it. panes are eg's;
// the window is theirs.
func (s Server) TintDesk(ctx context.Context, bg string, panes ...string) error {
	if len(panes) == 0 {
		return nil
	}
	style := "bg=" + bg + ",fg=" + bg
	for _, o := range [][2]string{{"pane-border-lines", "spaces"}, {"pane-border-style", style}, {"pane-active-border-style", style}} {
		if _, err := s.run(ctx, "set-option", "-w", "-t", panes[0], o[0], o[1]); err != nil {
			return err
		}
	}
	for _, p := range panes {
		for _, o := range []string{"window-style", "window-active-style"} {
			if _, err := s.run(ctx, "set-option", "-p", "-t", p, o, "bg="+bg); err != nil {
				return err
			}
		}
	}
	return nil
}

// SetWindowOption sets an option on one window.
func (s Server) SetWindowOption(ctx context.Context, window, name, value string) error {
	_, err := s.run(ctx, "set-option", "-w", "-t", window, name, value)
	return err
}

// HasSession reports whether the session exists.
// UnsetWindowOption removes an option from one window.
func (s Server) UnsetWindowOption(ctx context.Context, window, name string) error {
	_, err := s.run(ctx, "set-option", "-w", "-u", "-t", window, name)
	return err
}

// HasWindow says whether session has a window of exactly this name. A
// display-message against a name tmux does not find answers with the
// session's current window, so the names are listed and compared.
func (s Server) HasWindow(ctx context.Context, session, name string) bool {
	out, err := s.run(ctx, "list-windows", "-t", "="+session+":", "-F", "#{window_name}")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if line == name {
			return true
		}
	}
	return false
}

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

// MoveWindowBefore puts window src just before dst, in dst's session.
func (s Server) MoveWindowBefore(ctx context.Context, src, dst string) error {
	_, err := s.run(ctx, "move-window", "-d", "-b", "-s", src, "-t", dst) // -d: the client stays where it is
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

// The theme's colours, shared with the TUI: eg's borders and popups are
// tmux's to draw.
const (
	ThemeAccent = "#7dcfff"
	ThemeViolet = "#bb9af7"
	ThemeAmber  = "#e0af68"
	ThemeMuted  = "#737aa2" // 3.4:1 on a grey terminal background
	ThemeBorder = "#3b4261"
)

// StyleServer sets up a server that is eg's own: no status line (eg draws
// its own header and footer), the mouse on, and prefix+returnKey running
// `exe back` for the client that pressed it. Options set here override
// whatever the user's tmux.conf gave this server.
func (s Server) StyleServer(ctx context.Context, exe, returnKey string) error {
	cmds := [][]string{
		{"set-option", "-g", "status", "off"},
		// Pane borders are one quiet dark line everywhere, and nothing marks
		// the active pane: tmux 3.8 colours only part of a border as the
		// active one's, which read as a line that stopped half way. eg's
		// cursor says where the keys are.
		{"set-option", "-g", "pane-border-lines", "single"},
		{"set-option", "-g", "pane-border-indicators", "off"},
		{"set-option", "-g", "pane-border-style", "fg=" + ThemeBorder + ",bg=default"},
		{"set-option", "-g", "pane-active-border-style", "fg=" + ThemeBorder + ",bg=default"},
		// Popups sit on the terminal's own background, not tmux 3.8's grey,
		// in a rounded cyan frame.
		{"set-option", "-g", "popup-style", "bg=default,fg=default"},
		{"set-option", "-g", "popup-border-style", "fg=" + ThemeAccent + ",bg=default"},
		{"set-option", "-g", "popup-border-lines", "rounded"},
		// The desk border names the return key on the pane that has the keys.
		{"set-option", "-g", "@eg_return", returnKey},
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
// BareViewer makes a viewer session show nothing but its window: no status
// line. A desk pane names itself on its border, so the bar would only add
// a second tmux's chrome inside the first.
func (s Server) BareViewer(ctx context.Context, session string) error {
	_, err := s.run(ctx, "set-option", "-t", "="+session+":", "status", "off")
	return err
}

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
