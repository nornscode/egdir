// eg is egdir's agent harness: a supervisor, a CLI, and a TUI over tmux.
//
//	eg                      open the TUI
//	eg daemon               run the supervisor in the foreground
//	eg ls [-a] [--json]     workspaces, threads, and windows with state (-a: every host)
//	eg show AGENT           one agent in detail, with its recent events
//	eg log AGENT [N]        the last N entries of the agent's conversation
//	eg attention            threads and agents that need a person
//	eg focus AGENT          hand this terminal (or this tmux client) to the agent
//	eg back [TTY]           return a tmux client to its overview (bound to prefix+g)
//	eg launch NAME [-p PROFILE] [-m MODEL] [-w WORKSPACE] [-d DIR] [-- extra args]
//	eg resume NAME          launch NAME again, continuing its last session
//	eg workspace new NAME [--dir DIR] [URL|PATH...]
//	                        a folder of repositories with a tmux session of its name (eg new is the same)
//	eg workspace adopt NAME REPO...
//	                        the same, from checkouts on the host: a name under its [paths] projects, or a path
//	eg workspace ls         every workspace: name, running or stopped, folder
//	eg workspace start|stop|rm NAME
//	eg interrupt AGENT      send the profile's interrupt key to the agent's pane
//	eg send AGENT TEXT...   type a line into the agent
//	eg peek AGENT [LINES]   the agent's screen
//	eg ack AGENT            clear the agent's attention
//	eg forget AGENT         drop the record of an agent whose window is gone
//	eg kill AGENT           close the agent's window
//	eg rename AGENT NAME    rename the agent's window
//	eg move AGENT DELTA     move the window DELTA places along its session (-1 up, 1 down)
//	eg reset AGENT          discard its recorded state (shows unknown until it reports)
//	eg event WINDOW EVENT [--state S] [--message M] [--workspace W]
//	                        report a lifecycle event (what egdir-notify does)
//	eg config               print the effective configuration
//	eg hooks                install the Claude Code hook and the rude extension here (what egdir apply does on a box)
//	eg stop                 stop the on-demand supervisor on this machine
//	eg thread new NAME [-w WORKSPACE] [-r REPO]... [-c COMPONENT]... [-m MESSAGE] [--profile P] [--later]
//	eg thread start THREAD  open a planned thread with its prompt
//	eg thread resume THREAD start its workspace if stopped and resume its agent's conversation
//	eg thread ls [-a]       open threads with their rolled-up state
//	eg thread show THREAD   one thread in detail, with its windows
//	eg thread log THREAD [N]
//	eg thread settle THREAD its work is done: its windows and services stop, its worktrees stay
//	eg thread archive THREAD put it away: its worktrees go too; the branch stays
//	eg thread pr THREAD     push its branch and open a draft pull request per repository it changed
//	eg thread serve THREAD [COMPONENT...]
//	                        run the thread's own copy of services, on its own port and cloned databases
//	eg tunnel WORKSPACE/COMPONENT | THREAD
//	                        carry a service's port on its host to this machine with ssh -L
//	eg thread diff THREAD [--full]
//	eg thread comment THREAD [FILE:LINE] TEXT...
//	eg thread hold THREAD [NOTE...]
//	eg desk diff THREAD     the thread's diff in a pane on the desk
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unsafe"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/hook"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/remote"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/supervisor"
	"github.com/nornscode/egdir/internal/tmux"
	"github.com/nornscode/egdir/internal/transcript"
	"github.com/nornscode/egdir/internal/tui"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "stage" {
		// The placeholder beside eg on the desk: before the config, so nothing it might say reaches the screen.
		if err := runStage(os.Args[2:]); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "panel" {
		_ = runPanel(os.Args[2:]) // the pane at the right of the desk; it says nothing either
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "eg:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	for _, w := range cfg.Warnings {
		fmt.Fprintln(os.Stderr, "eg:", w)
	}
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
		args = args[1:]
	}
	switch cmd {
	case "", "tui":
		return runTUI(cfg)
	case "daemon":
		local, ok := cfg.LocalHost()
		if !ok {
			return fmt.Errorf("no [hosts] entry is this machine (every one has ssh =); the daemon runs on a host, not here")
		}
		if local.Session != "" {
			cfg.Tmux.MainSession = local.Session
		}
		return runDaemon(cfg)
	case "config":
		b, _ := json.MarshalIndent(cfg, "", "  ")
		fmt.Println(string(b))
		return nil
	case "hooks":
		changed, err := hook.Install()
		if err != nil {
			return err
		}
		if len(changed) == 0 {
			fmt.Println("hooks already installed; Claude Code, Codex, and rude sessions on this machine report their state to eg")
		} else {
			fmt.Println("installed: " + strings.Join(changed, ", ") + "\nnew Claude Code, Codex, and rude sessions on this machine now report their state to eg")
		}
		fmt.Println(claudeChecked(context.Background()))
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	case "pager":
		// What the TUI's help popup runs: eg pager [--rm] FILE.
		rm := len(args) > 0 && args[0] == "--rm"
		if rm {
			args = args[1:]
		}
		if len(args) != 1 {
			return fmt.Errorf("usage: eg pager [--rm] FILE")
		}
		return tui.Pager(args[0], rm)
	case "popup":
		// What the TUI's palette and long-line popups run: eg popup DIR.
		if len(args) != 1 {
			return fmt.Errorf("usage: eg popup DIR")
		}
		return tui.RunPopup(args[0])
	case "stop":
		return cmdStop(cfg)
	case "host":
		return cmdHost(cfg, args)
	case "thread":
		if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
			fmt.Print(threadUsage)
			return nil
		}
	case "workspace":
		if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
			fmt.Print(workspaceUsage)
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if cmd == "ls" && slices.Contains(args, "-a") {
		return cmdLsAll(ctx, cfg, args)
	}
	if cmd == "back" && backLocally(ctx, cfg, args) {
		return nil
	}
	c, err := connect(cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	switch cmd {
	case "ls":
		return cmdLs(ctx, c, args)
	case "show":
		return cmdShow(ctx, c, args)
	case "log":
		return cmdLog(ctx, c, args)
	case "attention":
		return cmdAttention(ctx, c)
	case "thread":
		return cmdThread(ctx, c, args)
	case "focus":
		return cmdFocus(ctx, c, args)
	case "back":
		return cmdBack(ctx, c, args)
	case "desk":
		return cmdDesk(ctx, cfg, c, args)
	case "launch", "resume":
		return cmdLaunch(ctx, c, cmd == "resume", args)
	case "new":
		return cmdWorkspaceNew(ctx, cfg, c, args)
	case "workspace":
		return cmdWorkspace(ctx, cfg, c, args)
	case "interrupt":
		return simple(ctx, c, "agent.interrupt", args, "interrupt AGENT")
	case "ack":
		return simple(ctx, c, "agent.ack", args, "ack AGENT")
	case "forget":
		return simple(ctx, c, "agent.forget", args, "forget AGENT")
	case "kill":
		return simple(ctx, c, "window.kill", args, "kill AGENT")
	case "rename":
		if len(args) != 2 {
			return fmt.Errorf("usage: eg rename AGENT NAME")
		}
		return c.Call(ctx, "window.rename", proto.RenameParams{AgentRef: proto.AgentRef{Agent: args[0]}, Name: args[1]}, nil)
	case "move":
		if len(args) != 2 {
			return fmt.Errorf("usage: eg move AGENT DELTA   (-1 moves it up one place, 2 down two)")
		}
		d, err := strconv.Atoi(args[1])
		if err != nil {
			return fmt.Errorf("usage: eg move AGENT DELTA")
		}
		return c.Call(ctx, "window.move", proto.MoveParams{AgentRef: proto.AgentRef{Agent: args[0]}, Delta: d}, nil)
	case "reset":
		return simple(ctx, c, "agent.reset", args, "reset AGENT")
	case "send":
		if len(args) < 2 {
			return fmt.Errorf("usage: eg send AGENT TEXT...")
		}
		return c.Call(ctx, "agent.send", proto.SendParams{AgentRef: proto.AgentRef{Agent: args[0]}, Text: strings.Join(args[1:], " ")}, nil)
	case "peek":
		return cmdPeek(ctx, c, args)
	case "tunnel":
		return cmdTunnel(ctx, cfg, c, args)
	case "event":
		return cmdEvent(ctx, c, args)
	case "reconcile":
		return c.Call(ctx, "reconcile", nil, nil)
	}
	return fmt.Errorf("unknown command %q; eg help", cmd)
}

// cmdHost lists the hosts, on or off, or turns one off or on. An off host
// is not dialed: the TUI neither shows it nor warns that it is unreachable.
func cmdHost(cfg config.Config, args []string) error {
	switch {
	case len(args) == 0 || args[0] == "ls":
		off := cfg.HostsOff()
		tw := tabwriter.NewWriter(stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSTATE\tSSH")
		for _, h := range cfg.HostList() {
			state, ssh := "on", h.SSH
			if off[h.Name] {
				state = "off"
			}
			if ssh == "" {
				ssh = "(this machine)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", h.Name, state, ssh)
		}
		return tw.Flush()
	case len(args) == 2 && (args[0] == "off" || args[0] == "on"):
		if err := cfg.SetHostOff(args[1], args[0] == "off"); err != nil {
			return err
		}
		if args[0] == "off" {
			fmt.Fprintf(stdout, "%s is off: eg stops dialing it; eg host on %s brings it back\n", args[1], args[1])
		} else {
			fmt.Fprintf(stdout, "%s is on\n", args[1])
		}
		return nil
	}
	return fmt.Errorf("usage: eg host [ls] | eg host off|on NAME")
}

// cmdStop stops the on-demand supervisor on this machine, whatever $EG_HOST
// says: a box's daemon is a service, and its service manager stops it.
func cmdStop(cfg config.Config) error {
	c, err := client.Dial(cfg.Paths.Socket)
	if err != nil {
		fmt.Println("no supervisor running on this machine")
		return nil
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The daemon may close the connection before its reply gets out; that is the stop working.
	if err := c.Call(ctx, "daemon.stop", nil, nil); err != nil && !strings.Contains(err.Error(), "closed the connection") {
		return err
	}
	// Wait for it to let go of the socket, so the next command's daemon is not turned away by the lock.
	client.WaitGone(cfg.Paths.Socket, 5*time.Second)
	fmt.Println("supervisor stopped; the next eg command starts a fresh one")
	return nil
}

// cliHost is the host CLI commands talk to: $EG_HOST, else [defaults] host,
// else this machine, else the first host there is. $EG_HOST names a [hosts]
// entry; a user@host value reaches an unconfigured box. $EG_ENV, the old
// name, still works with a warning.
func cliHost(cfg config.Config) (config.NamedHost, error) {
	want := os.Getenv("EG_HOST")
	if want == "" {
		if want = os.Getenv("EG_ENV"); want != "" {
			fmt.Fprintln(os.Stderr, "eg: $EG_ENV is now $EG_HOST")
		}
	}
	if want == "" {
		want = cfg.Defaults.Host
	}
	if want != "" {
		h, err := cfg.FindHost(want)
		if err == nil && cfg.HostsOff()[h.Name] {
			return h, fmt.Errorf("%s is off; eg host on %s", h.Name, h.Name)
		}
		return h, err
	}
	if h, ok := cfg.LocalHost(); ok {
		return h, nil
	}
	return cfg.HostList()[0], nil
}

// box is the ssh target of the CLI's host, or nil when that is this machine
// (or cannot be resolved; connect reports why).
func box(cfg config.Config) *remote.Target {
	h, err := cliHost(cfg)
	if err != nil {
		return nil
	}
	return boxOf(h)
}

func boxOf(h config.NamedHost) *remote.Target {
	if h.Local() {
		return nil
	}
	return &remote.Target{Host: h.SSH}
}

func connect(cfg config.Config) (*client.Client, error) {
	h, err := cliHost(cfg)
	if err != nil {
		return nil, err
	}
	c, err := connectHost(cfg, h)
	if err != nil && boxOf(h) != nil {
		return nil, fmt.Errorf("%s is unreachable: %w", h.Name, err)
	}
	return c, err
}

func connectHost(cfg config.Config, h config.NamedHost) (*client.Client, error) {
	if t := boxOf(h); t != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := t.Connect(ctx); err != nil {
			return nil, err
		}
		return client.Dial(t.Socket())
	}
	exe, _ := os.Executable()
	return client.Connect(cfg.Paths.Socket, exe, cfg.Paths.Log)
}

func runDaemon(cfg config.Config) error {
	logger := log.New(os.Stderr, "eg ", log.LstdFlags)
	st, err := store.Open(cfg.Paths.Database)
	if err != nil {
		logger.Printf("exiting: open %s: %v", cfg.Paths.Database, err)
		return err
	}
	defer st.Close()
	svc := supervisor.New(cfg, st, logger)
	if os.Getenv("INVOCATION_ID") == "" { // not under systemd: an on-demand daemon, which leaves when unused
		svc.Idle = cfg.Supervisor.IdleExit.Duration
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Printf("exiting: panic: %v", r)
			panic(r)
		}
	}()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	// A signal ends the daemon with its name in the log. A hangup does not:
	// the daemon has no terminal of its own, so it says so and stays.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	go func() {
		for sig := range sigs {
			if sig == syscall.SIGHUP {
				logger.Print("hangup; a daemon has no terminal to lose, staying")
				continue
			}
			cancel(fmt.Errorf("signal %s", sig))
			return
		}
	}()
	err = supervisor.NewDaemon(svc, cfg.Paths.Socket).Serve(ctx)
	if err == supervisor.ErrAlreadyRunning {
		return nil // Serve said so in the log
	}
	return err
}

// insideRightTmux moves eg into its own tmux server when it has one: from a
// plain terminal it attaches (creating the main session when needed) with eg
// in a window of its own, replacing this process; from inside another tmux
// server it explains instead, since nesting servers is not what anyone wants.
// EG_TMUX=no skips both.
func insideRightTmux(cfg config.Config) error {
	name := cfg.Tmux.SocketName
	if _, local := cfg.LocalHost(); name == "" || !local || os.Getenv("EG_TMUX") == "no" {
		return nil
	}
	if t := os.Getenv("TMUX"); t != "" {
		sock, _, _ := strings.Cut(t, ",")
		if filepath.Base(sock) == name {
			return nil // already home
		}
		return fmt.Errorf("eg's tmux is `tmux -L %s`, and this is another tmux server (%s).\nRun eg from a plain terminal and it opens there itself; EG_TMUX=no runs it here anyway", name, filepath.Base(sock))
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		return err
	}
	main := cfg.Tmux.MainSession
	t := func(args ...string) ([]byte, error) {
		return exec.Command(tmuxPath, append([]string{"-L", name}, args...)...).Output()
	}
	if _, err := t("has-session", "-t", "="+main+":"); err != nil {
		home, _ := os.UserHomeDir()
		dir := cfg.Paths.Projects
		if dir == "" {
			dir = home
		}
		if _, err := t("new-session", "-d", "-s", main, "-c", dir); err != nil {
			return fmt.Errorf("start tmux -L %s: %w", name, err)
		}
	}
	exe, _ := os.Executable()
	if cfg.Tmux.Styled() {
		if err := (tmux.Server{SocketName: name}).StyleServer(context.Background(), exe, cfg.Tmux.ReturnKey); err != nil {
			return fmt.Errorf("style tmux -L %s: %w", name, err)
		}
	}
	out, _ := t("list-windows", "-t", "="+main+":", "-F", "#{window_name}")
	attach := []string{"tmux", "-L", name, "attach", "-t", "=" + main}
	if slices.Contains(strings.Fields(string(out)), "eg") {
		_, _ = t("select-window", "-t", "="+main+":eg")
	} else {
		// The stage is there before eg draws (docs/desk.md, "The stage"), so
		// eg is never wider than it stays.
		pane, err := (tmux.Server{SocketName: name}).OpenDeskWindow(context.Background(), main, "eg", exe, cfg.Tmux.DeskWidth)
		if err != nil {
			return fmt.Errorf("open eg's window: %w", err)
		}
		// The window takes this terminal's size as the client attaches, and
		// tmux shares the change between eg and the stage: eg gets its width
		// back in the same command, before the first frame.
		attach = append(attach, ";", "resize-pane", "-t", pane, "-x", strconv.Itoa(cfg.Tmux.DeskWidth))
	}
	// This terminal came for eg, so q should give it back: the attach below
	// keeps this pid, and the TUI detaches a client it finds recorded under
	// its tty with that pid. A client someone attached by hand has no record.
	if tty := terminalTTY(); tty != "" {
		_ = writeOwnClient(ownClientDir(cfg), tty, os.Getpid())
	}
	return syscall.Exec(tmuxPath, attach, os.Environ())
}

// terminalTTY is the terminal this process reads from, or "".
func terminalTTY() string {
	cmd := exec.Command("tty")
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ownClientDir holds one file per terminal eg attached itself to, named after
// the tty and holding the tmux client's pid.
func ownClientDir(cfg config.Config) string {
	return filepath.Join(filepath.Dir(cfg.Paths.Socket), "own-client")
}

func writeOwnClient(dir, tty string, pid int) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, filepath.Base(tty)), []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

// ownClientPID is the pid recorded for the tty, and whether there is one.
// The record is removed either way: it is for one quit.
func ownClientPID(dir, tty string) (int, bool) {
	path := filepath.Join(dir, filepath.Base(tty))
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	_ = os.Remove(path)
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid, err == nil
}

// detachOwnClient, after the TUI quits, detaches the tmux client that eg
// attached for this terminal, when it is still that client: the recorded
// pid is the client's pid. The tmux server and every agent stay.
func detachOwnClient(cfg config.Config) {
	tty := clientInfo(cfg).TTY
	if tty == "" || cfg.Tmux.SocketName == "" {
		return
	}
	pid, ok := ownClientPID(ownClientDir(cfg), tty)
	if !ok {
		return
	}
	t := func(args ...string) ([]byte, error) {
		return exec.Command("tmux", append([]string{"-L", cfg.Tmux.SocketName}, args...)...).Output()
	}
	out, err := t("display-message", "-p", "-t", tty, "#{client_pid}")
	if err != nil || strings.TrimSpace(string(out)) != strconv.Itoa(pid) {
		return
	}
	_, _ = t("detach-client", "-t", tty)
}

func runTUI(cfg config.Config) error {
	if err := insideRightTmux(cfg); err != nil {
		return err
	}
	// This machine is dialed before the screen opens, since it answers at
	// once. A box is dialed from inside the TUI: its ssh can take seconds,
	// or fail, and the screen must not wait for it.
	var hosts []tui.Host
	var errs []string
	off := cfg.HostsOff()
	for _, h := range cfg.HostList() {
		h := h
		redial := func() (*client.Client, error) { return connectHost(cfg, h) }
		if off[h.Name] {
			hosts = append(hosts, tui.Host{Name: h.Name, Box: boxOf(h), Off: true, Redial: redial})
			errs = append(errs, h.Name+" is off (eg host on "+h.Name+")")
			continue
		}
		if box := boxOf(h); box != nil {
			hosts = append(hosts, tui.Host{Name: h.Name, Box: box, Err: "connecting", Redial: redial})
			continue
		}
		c, err := connectHost(cfg, h)
		if err != nil {
			errs = append(errs, h.Name+": "+err.Error())
			hosts = append(hosts, tui.Host{Name: h.Name, Err: err.Error(), Redial: redial})
			continue
		}
		hosts = append(hosts, tui.Host{Name: h.Name, Client: c, Redial: redial})
	}
	if len(hosts) == len(errs) {
		return fmt.Errorf("no host answered: %s", strings.Join(errs, "; "))
	}
	defer func() {
		for _, h := range hosts {
			if h.Client != nil {
				h.Client.Close()
			}
		}
	}()
	err := tui.Run(cfg, hosts)
	detachOwnClient(cfg)
	return err
}

func simple(ctx context.Context, c *client.Client, method string, args []string, usage string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg %s", usage)
	}
	return c.Call(ctx, method, proto.AgentRef{Agent: args[0]}, nil)
}

// stdout is where commands print; tests capture it.
var stdout io.Writer = os.Stdout

func cmdLs(ctx context.Context, c *client.Client, args []string) error {
	st, err := c.State(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(args, "--json") {
		return json.NewEncoder(stdout).Encode(st)
	}
	printHosts(stdout, []hostState{{name: st.Host, state: st}})
	return nil
}

// cmdLsAll is eg ls -a: every host in the config, the way the TUI shows
// them. A host that does not answer is one line saying so.
func cmdLsAll(ctx context.Context, cfg config.Config, args []string) error {
	var hosts []hostState
	off := cfg.HostsOff()
	for _, h := range cfg.HostList() {
		hs := hostState{name: h.Name}
		if off[h.Name] {
			hs.off = true
			hosts = append(hosts, hs)
			continue
		}
		c, err := connectHost(cfg, h)
		if err == nil {
			hs.state, err = c.State(ctx)
			c.Close()
		}
		hs.err = err
		hosts = append(hosts, hs)
	}
	if slices.Contains(args, "--json") {
		states := []proto.State{}
		for _, h := range hosts {
			if h.off {
				continue
			}
			if h.err != nil {
				fmt.Fprintf(os.Stderr, "eg: %s: %v\n", h.name, h.err)
				continue
			}
			states = append(states, h.state)
		}
		return json.NewEncoder(stdout).Encode(states)
	}
	printHosts(stdout, hosts)
	return nil
}

// hostState is one host's answer to state, or why it gave none.
type hostState struct {
	name  string
	state proto.State
	err   error
	off   bool // turned off: not dialed (eg host on NAME)
}

// printHosts writes the listing and its footer, which counts windows.
func printHosts(w io.Writer, hosts []hostState) {
	windows, running := printRows(w, groupRows(hosts))
	where := fmt.Sprintf("%d hosts", len(hosts))
	if len(hosts) == 1 {
		where = hosts[0].name
	}
	footer(w, where, windows, running)
}

func footer(w io.Writer, where string, windows, running int) {
	fmt.Fprintf(w, "%d windows on %s, %d running an agent; ? = reported long ago, ~ = inferred from tmux, not reported\n", windows, where, running)
}

// lsRow is one line of a listing: a host or workspace heading, a thread, or
// a window. Exactly one of the four pointers is set.
type lsRow struct {
	host      *hostState
	workspace *model.Workspace
	thread    *proto.ThreadView
	agent     *proto.AgentView
	depth     int    // indentation: one level per heading above it, one more for a window inside a thread
	where     string // the workspace's name, written before the row's own when no heading says it (the attention queue)
}

// name is the first column: the row's name under its indentation.
func (r lsRow) name() string {
	var n string
	switch {
	case r.host != nil:
		n = r.host.name
	case r.workspace != nil:
		n = r.workspace.Name
	case r.thread != nil:
		n = r.thread.Name
	default:
		n = r.agent.Name
	}
	if r.where != "" {
		n = r.where + "/" + n
	}
	return strings.Repeat("  ", r.depth) + n
}

// groupRows orders the listing by host, then workspace, then thread, then
// window. A level with one member draws no heading: one host, no host row;
// one workspace, no workspace row. A stopped workspace keeps its row, which
// is what says it is stopped, and so does one with nothing beneath it.
func groupRows(hosts []hostState) []lsRow {
	var rows []lsRow
	for i := range hosts {
		h := &hosts[i]
		depth := 0
		if len(hosts) > 1 {
			rows = append(rows, lsRow{host: h})
			depth = 1
		}
		if h.err != nil || h.off {
			continue
		}
		rows = append(rows, workspaceRows(h.state, depth)...)
	}
	return rows
}

// workspaceRows is one host's listing from depth. Every open thread of a
// workspace comes first, by name, with its windows beneath it in the order
// given; windows outside any thread follow in the order given. A window
// whose thread is closed or unknown counts as outside one.
func workspaceRows(st proto.State, depth int) []lsRow {
	open := openThreads(st)
	inThread := map[string][]*proto.AgentView{}
	var loose []*proto.AgentView
	for i := range st.Agents {
		a := &st.Agents[i]
		if _, ok := open[a.ThreadID]; ok {
			inThread[a.ThreadID] = append(inThread[a.ThreadID], a)
		} else {
			loose = append(loose, a)
		}
	}
	workspaces := workspaceOrder(st)
	var rows []lsRow
	for i := range workspaces {
		ws := &workspaces[i]
		var inner []lsRow
		var threads []*proto.ThreadView
		for _, t := range open {
			if t.WorkspaceID == ws.ID {
				threads = append(threads, t)
			}
		}
		sort.Slice(threads, func(i, j int) bool { return threads[i].Name < threads[j].Name })
		for _, t := range threads {
			inner = append(inner, lsRow{thread: t})
			for _, a := range inThread[t.ID] {
				inner = append(inner, lsRow{agent: a, depth: 1})
			}
		}
		for _, a := range loose {
			if a.WorkspaceID == ws.ID {
				inner = append(inner, lsRow{agent: a})
			}
		}
		d := depth
		if len(workspaces) > 1 || len(inner) == 0 || workspaceStopped(*ws) {
			rows = append(rows, lsRow{workspace: ws, depth: d})
			d++
		}
		for _, r := range inner {
			r.depth += d
			rows = append(rows, r)
		}
	}
	return rows
}

// openThreads indexes the state's open threads by id.
func openThreads(st proto.State) map[string]*proto.ThreadView {
	open := map[string]*proto.ThreadView{}
	for i := range st.Threads {
		if t := &st.Threads[i]; t.Open() {
			open[t.ID] = t
		}
	}
	return open
}

// workspaceOrder is the state's workspaces in its order, then one for any
// workspace id a thread or window names that the state does not list.
func workspaceOrder(st proto.State) []model.Workspace {
	var out []model.Workspace
	seen := map[string]bool{}
	add := func(id, name string) {
		if !seen[id] {
			seen[id] = true
			out = append(out, model.Workspace{ID: id, Name: name})
		}
	}
	for _, w := range st.Workspaces {
		seen[w.ID] = true
		out = append(out, w)
	}
	for _, t := range st.Threads {
		if t.Open() {
			add(t.WorkspaceID, threadWorkspace(t))
		}
	}
	for _, a := range st.Agents {
		add(a.WorkspaceID, a.Workspace)
	}
	return out
}

// printRows writes the listing table and returns how many windows it holds
// and how many of them run an agent.
func printRows(w io.Writer, rows []lsRow) (windows, running int) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tSINCE\tATTENTION\tLIFECYCLE\tDIR")
	for _, r := range rows {
		switch {
		case r.host != nil:
			state, dir := "", ""
			switch {
			case r.host.off:
				state = "off"
			case r.host.err != nil:
				state, dir = "unreachable", r.host.err.Error()
			}
			fmt.Fprintf(tw, "%s\t%s\t\t\thost\t%s\n", r.name(), state, dir)
		case r.workspace != nil:
			fmt.Fprintf(tw, "%s\t%s\t\t\tworkspace\t%s\n", r.name(), workspaceState(*r.workspace), workspaceWhere(*r.workspace))
		case r.thread != nil:
			t := r.thread
			fmt.Fprintf(tw, "%s%s\t%s\t%s\t%s\tthread\t%s\n", r.name(), prMark(*t), threadState(*t), age(t.CreatedAt), t.Attention, t.Dir)
		default:
			a := r.agent
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.name(), agentState(*a), since(*a), a.Attention, a.Lifecycle, a.Dir)
			windows++
			if a.Profile != "" || a.Observation.Source == model.SourceHook {
				running++
			}
		}
	}
	tw.Flush()
	return windows, running
}

// workspaceState is a workspace row's state: stopped for a host workspace
// whose session is gone, a managed workspace's own state, and nothing for
// one that runs, whose rows say what it does.
func workspaceState(w model.Workspace) string {
	switch {
	case w.Kind == "managed":
		return w.State
	case w.Kind == "host" && !w.Running:
		return "stopped"
	}
	return ""
}

// workspaceStopped is true for a host workspace whose session is gone and
// a managed one that is not ready.
func workspaceStopped(w model.Workspace) bool {
	switch w.Kind {
	case "host":
		return !w.Running
	case "managed":
		return w.State != "" && w.State != "ready"
	}
	return false
}

// workspaceWhere is the folder of a workspace, or the container of a
// managed one.
func workspaceWhere(w model.Workspace) string {
	if w.Location != "" {
		return w.Location
	}
	return w.Container
}

// claudeChecked says which Claude Code the hook's payloads were checked
// against and which one is here: the subagent and failure fields it reads
// are not promised, and a version that drops one shows less, not an error.
func claudeChecked(ctx context.Context) string {
	here := "not found"
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "claude", "--version").Output(); err == nil {
		if f := strings.Fields(string(out)); len(f) > 0 {
			here = f[0]
		}
	}
	return "Claude Code hooks checked against " + hook.CheckedClaude + "; here: " + here
}

// agentState is the state column: the activity, ? when reported long ago,
// ~ when inferred from tmux rather than reported, and while it works, the
// subagents it runs: "working · 2 sub", "working · 2 sub, 1 failed".
func agentState(a proto.AgentView) string {
	state := string(a.Activity)
	if a.Stale {
		state += "?"
	}
	if a.Inferred && a.Activity != model.ActivityUnknown {
		state += "~"
	}
	return state + subCount(a.Activity, a.Children)
}

// subCount is what a working agent or thread says after its state about
// its subagents, or "". Background shells are not in it.
func subCount(act model.Activity, c model.Children) string {
	if s := c.String(); act == model.ActivityWorking && s != "" {
		return " · " + s
	}
	return ""
}

// now is the clock the age columns count from; tests pin it.
var now = time.Now

func since(a proto.AgentView) string {
	return age(a.Observation.At)
}

func age(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return model.FormatAge(now().Sub(t))
}

func cmdShow(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg show AGENT")
	}
	var a proto.AgentView
	if err := c.Call(ctx, "agent.get", proto.AgentRef{Agent: args[0]}, &a); err != nil {
		return err
	}
	fmt.Printf("%s/%s  id %s\n", a.Workspace, a.Name, a.ID)
	fmt.Printf("  state      %s%s (source %s, %s ago, event %s)\n", a.Activity, map[bool]string{true: " stale", false: ""}[a.Stale],
		orDash(string(a.Observation.Source)), model.FormatAge(a.Age), orDash(a.Observation.Event))
	fmt.Printf("  lifecycle  %s  command %s  pane %s  window %s\n", a.Lifecycle, orDash(a.Command), orDash(a.PaneID), orDash(a.WindowID))
	fmt.Printf("  attention  %s\n", orDash(string(a.Attention)))
	if c := a.Children; c.Running+c.Failed+c.Shells > 0 {
		fmt.Printf("  children   %d subagents running, %d failed, %d background shells\n", c.Running, c.Failed, c.Shells)
	}
	fmt.Printf("  dir        %s\n", orDash(a.Dir))
	fmt.Printf("  profile    %s  session %s\n", orDash(a.Profile), orDash(a.ExternalSession))
	if a.Observation.Message != "" {
		fmt.Printf("  message    %s\n", a.Observation.Message)
	}
	var evs []store.EventRecord
	if err := c.Call(ctx, "agent.history", map[string]any{"agent": a.ID, "limit": 15}, &evs); err != nil {
		return err
	}
	if len(evs) > 0 {
		fmt.Println("  recent events (newest first):")
		for _, e := range evs {
			msg := e.Message
			if len(msg) > 60 {
				msg = msg[:57] + "..."
			}
			fmt.Printf("    %s  %-18s %-8s %-5s %s\n", e.At.Local().Format("15:04:05"), e.Kind, e.Activity, e.Source, msg)
		}
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func cmdAttention(ctx context.Context, c *client.Client) error {
	st, err := c.State(ctx)
	if err != nil {
		return err
	}
	rows, review := attentionRows(st), reviewRows(st)
	if len(rows) == 0 && len(review) == 0 {
		fmt.Fprintln(stdout, "nobody needs you")
		return nil
	}
	windows, running := printRows(stdout, rows)
	if len(review) > 0 {
		if len(rows) > 0 {
			fmt.Fprintln(stdout)
		}
		fmt.Fprintln(stdout, "to review")
		w, r := printRows(stdout, review)
		windows, running = windows+w, running+r
	}
	footer(stdout, st.Host, windows, running)
	return nil
}

// reviewRows is the other queue (docs/desk.md): threads whose agent stopped
// with a diff that moved since it was last reviewed, or that are held.
func reviewRows(st proto.State) []lsRow {
	var rows []lsRow
	for i := range st.Threads {
		if t := &st.Threads[i]; t.Open() && t.Review {
			rows = append(rows, lsRow{thread: t, where: threadWorkspace(*t)})
		}
	}
	return rows
}

// attentionRows is the queue: threads that need a person first, the one
// with the oldest ask on top, each with its own windows that need one
// beneath it; then windows outside any thread, oldest first. The queue is
// not grouped, so each thread and loose window says its workspace.
func attentionRows(st proto.State) []lsRow {
	var need []*proto.AgentView
	for i := range st.Agents {
		if a := &st.Agents[i]; a.Attention != model.AttentionNone {
			need = append(need, a)
		}
	}
	sort.SliceStable(need, func(i, j int) bool { return need[i].Observation.At.Before(need[j].Observation.At) })
	open := openThreads(st)
	type queued struct {
		thread  *proto.ThreadView
		windows []*proto.AgentView
	}
	byThread := map[string]*queued{}
	var threads []*queued
	var loose []*proto.AgentView
	for _, a := range need {
		t, ok := open[a.ThreadID]
		if !ok {
			loose = append(loose, a)
			continue
		}
		if t.Review {
			continue // the review queue's
		}
		q := byThread[t.ID]
		if q == nil {
			q = &queued{thread: t}
			byThread[t.ID] = q
			threads = append(threads, q)
		}
		q.windows = append(q.windows, a)
	}
	// A thread whose rollup needs a person while none of its windows does
	// should not happen, but the queue is the place to notice it.
	for _, t := range open {
		if t.Attention != model.AttentionNone && !t.Review && byThread[t.ID] == nil {
			byThread[t.ID] = &queued{thread: t}
			threads = append(threads, byThread[t.ID])
		}
	}
	var rows []lsRow
	for _, q := range threads {
		rows = append(rows, lsRow{thread: q.thread, where: threadWorkspace(*q.thread)})
		for _, a := range q.windows {
			rows = append(rows, lsRow{agent: a, depth: 1})
		}
	}
	for _, a := range loose {
		rows = append(rows, lsRow{agent: a, where: a.Workspace})
	}
	return rows
}

// clientInfo describes the tmux client we are running in, if any. On a
// laptop driving a box, the local tmux is not the box's: always the
// ordinary-terminal path.
func clientInfo(cfg config.Config) proto.ClientInfo {
	if os.Getenv("TMUX") == "" || box(cfg) != nil {
		return proto.ClientInfo{}
	}
	args := []string{}
	if cfg.Tmux.SocketName != "" {
		args = append(args, "-L", cfg.Tmux.SocketName)
	}
	pane := os.Getenv("TMUX_PANE")
	out, err := exec.Command("tmux", append(args, "display-message", "-p", "-t", pane, "#{client_tty}|||#{window_id}")...).Output()
	if err != nil {
		return proto.ClientInfo{}
	}
	f := strings.Split(strings.TrimSpace(string(out)), "|||")
	if len(f) != 2 {
		return proto.ClientInfo{}
	}
	// Pane is left out on purpose: a CLI runs in some pane of the window, and
	// the supervisor finds eg's by its mark.
	return proto.ClientInfo{TTY: f[0], Overview: f[1]}
}

// cmdDesk pulls an agent onto the desk in this window, releases it, or
// clears the desk (docs/desk.md).
func cmdDesk(ctx context.Context, cfg config.Config, c *client.Client, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: eg desk pull AGENT | release AGENT | clear | diff THREAD")
	}
	ci := clientInfo(cfg)
	switch args[0] {
	case "pull", "release":
		if len(args) != 2 {
			return fmt.Errorf("usage: eg desk %s AGENT", args[0])
		}
		var res proto.DeskResult
		if err := c.Call(ctx, "desk."+args[0], proto.DeskParams{AgentRef: proto.AgentRef{Agent: args[1]}, Client: ci}, &res); err != nil {
			return err
		}
		fmt.Fprintln(stdout, res.Target)
		return nil
	case "clear":
		return c.Call(ctx, "desk.clear", proto.DeskClearParams{Client: ci}, nil)
	case "diff":
		if len(args) != 2 {
			return fmt.Errorf("usage: eg desk diff THREAD")
		}
		return c.Call(ctx, "desk.diff", proto.DeskDiffParams{ThreadDiffParams: proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: args[1]}}, Client: ci}, nil)
	}
	return fmt.Errorf("usage: eg desk pull AGENT | release AGENT | clear | diff THREAD")
}

func cmdFocus(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg focus AGENT")
	}
	cfg, _ := config.Load()
	var res proto.FocusResult
	if err := c.Call(ctx, "agent.focus", proto.FocusParams{AgentRef: proto.AgentRef{Agent: args[0]}, Client: clientInfo(cfg)}, &res); err != nil {
		return err
	}
	if res.Switched {
		return nil
	}
	argv := res.Argv
	if t := box(cfg); t != nil {
		argv = t.Wrap(argv)
		t.SetLastFocus(res.Session)
		defer t.SetLastFocus("")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	if res.Session != "" {
		_ = c.Call(ctx, "focus.release", proto.ReleaseParams{Session: res.Session}, nil)
	}
	return err
}

// backLocally is eg back when no supervisor is needed, which is the
// common case and must not wait for an on-demand one to start: an ssh
// attach the TUI runs for this client is its own child and ends with a
// signal, and on a desk the keys go back to eg's pane with plain tmux.
// It reports whether it did either.
func backLocally(ctx context.Context, cfg config.Config, args []string) bool {
	tty := ""
	if len(args) > 0 {
		tty = args[0]
	}
	if tty == "" {
		tty = clientInfo(cfg).TTY
	}
	if remote.EndAttach(remote.AttachKey(tty)) || (len(args) == 0 && remote.EndAttach("")) {
		return true
	}
	if tty == "" {
		return false
	}
	return backToDesk(ctx, tmux.Server{SocketName: cfg.Tmux.SocketName}, tty)
}

// backToDesk selects eg's pane, unzoomed, when the client at tty is on a desk.
func backToDesk(ctx context.Context, srv tmux.Server, tty string) bool {
	window, err := srv.DisplayClient(ctx, tty, "#{window_id}")
	if err != nil || window == "" {
		return false
	}
	panes, err := srv.WindowPanes(ctx, window)
	if err != nil {
		return false
	}
	for _, p := range panes {
		if p.IsDesk {
			_ = srv.Unzoom(ctx, window)
			return srv.SelectPane(ctx, p.PaneID) == nil
		}
	}
	return false
}

func cmdBack(ctx context.Context, c *client.Client, args []string) error {
	cfg, _ := config.Load()
	if t := box(cfg); t != nil {
		// On the laptop there is no box tmux client to move; end the viewer session we handed out, which
		// detaches the ssh and returns the terminal to the TUI or shell.
		if last := t.LastFocus(); last != "" {
			t.SetLastFocus("")
			return c.Call(ctx, "focus.release", proto.ReleaseParams{Session: last}, nil)
		}
		return fmt.Errorf("nothing to go back from")
	}
	tty := ""
	if len(args) > 0 {
		tty = args[0]
	}
	if tty == "" {
		tty = clientInfo(cfg).TTY
	}
	var res proto.BackResult
	return c.Call(ctx, "client.back", proto.BackParams{TTY: tty}, &res)
}

func cmdLaunch(ctx context.Context, c *client.Client, resume bool, args []string) error {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	profile := fs.String("p", "", "profile")
	workspace := fs.String("w", "", "workspace (default main)")
	dir := fs.String("d", "", "directory")
	modelName := fs.String("m", "", "model, passed to the agent as --model (default: none, the agent's own)")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		if resume {
			return fmt.Errorf("usage: eg resume NAME [-p PROFILE] [-m MODEL] [-w WORKSPACE] [-d DIR]")
		}
		return fmt.Errorf("usage: eg launch THREAD [-p PROFILE] [-m MODEL] [-- args], or eg launch NAME -w main [-d DIR] for a window on the box's main")
	}
	p := proto.LaunchParams{Workspace: *workspace, Name: rest[0], Profile: *profile, Dir: *dir, Resume: resume, Extra: rest[1:], Model: *modelName}
	if !resume && *workspace == "" && *dir == "" {
		// An agent is launched in a thread; it names its own window.
		p.Thread, p.Name = rest[0], ""
	}
	var a proto.AgentView
	err := c.Call(ctx, "agent.launch", p, &a)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s/%s running in %s (%s)\n", a.Workspace, a.Name, a.Target, a.ID)
	return nil
}

// Workspaces. A workspace is a folder of repositories with a tmux session
// of its name; see docs/hosts-and-workspaces.md. The supervisor resolves a
// workspace ref (id or name).

func cmdWorkspace(ctx context.Context, cfg config.Config, c *client.Client, args []string) error {
	sub, rest := args[0], args[1:]
	switch sub {
	case "new":
		return cmdWorkspaceNew(ctx, cfg, c, rest)
	case "adopt":
		return cmdWorkspaceAdopt(ctx, cfg, c, rest)
	case "ls":
		return cmdWorkspaceLs(ctx, c, rest)
	case "up", "down":
		return cmdWorkspaceUpDown(ctx, c, sub, rest)
	case "snapshot":
		return cmdWorkspaceSnapshot(ctx, c, rest)
	case "start", "stop", "rm":
		if len(rest) != 1 {
			return fmt.Errorf("usage: eg workspace %s WORKSPACE", sub)
		}
		var r proto.WorkspaceRemoved // workspace.rm's answer; the others fill its Workspace
		if err := c.Call(ctx, "workspace."+sub, proto.WorkspaceRef{Workspace: rest[0]}, &r); err != nil {
			return err
		}
		w := r.Workspace
		switch sub {
		case "start":
			fmt.Fprintf(stdout, "%s running at %s\n", w.Name, w.Location)
		case "stop":
			fmt.Fprintf(stdout, "%s stopped; %s is kept, and eg workspace start %s opens it again\n", w.Name, w.Location, w.Name)
		case "rm":
			fmt.Fprintf(stdout, "%s forgotten; %s is kept\n", w.Name, w.Location)
			if r.Volume != "" {
				fmt.Fprintf(stdout, "its databases are kept in volume %s; docker volume rm %s drops them\n", r.Volume, r.Volume)
			}
		}
		return nil
	}
	return fmt.Errorf("unknown workspace command %q; eg workspace", sub)
}

// cmdWorkspaceUpDown runs workspace.up or workspace.down and prints the
// workspace's service rows as they then stand.
func cmdWorkspaceUpDown(ctx context.Context, c *client.Client, sub string, args []string) error {
	fs := flag.NewFlagSet("workspace "+sub, flag.ContinueOnError)
	wait := 0
	if sub == "up" {
		fs.IntVar(&wait, "wait", 0, "seconds to wait for the ready checks (default 120; -1 not at all)")
	}
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: eg workspace %s NAME [COMPONENT...]", sub)
	}
	var w model.Workspace
	var err error
	if sub == "up" {
		err = c.Call(ctx, "workspace.up", proto.WorkspaceUpParams{WorkspaceRef: proto.WorkspaceRef{Workspace: rest[0]}, Components: rest[1:], Wait: wait}, &w)
	} else {
		err = c.Call(ctx, "workspace.down", proto.WorkspaceDownParams{WorkspaceRef: proto.WorkspaceRef{Workspace: rest[0]}, Components: rest[1:]}, &w)
	}
	if err != nil {
		return err
	}
	printServices(stdout, w, nil)
	return nil
}

// printServices is one line per running service of the workspace's own,
// or with thread set, of that thread's: component, port, ready, and the
// window that is its log.
func printServices(out io.Writer, w model.Workspace, thread *proto.ThreadView) {
	var rows []model.Service
	for _, s := range w.Services {
		if (thread == nil && s.ThreadID == "") || (thread != nil && s.ThreadID == thread.ID) {
			rows = append(rows, s)
		}
	}
	if len(rows) == 0 {
		if thread != nil {
			fmt.Fprintf(out, "%s runs no services of its own\n", thread.Name)
		} else {
			fmt.Fprintf(out, "%s runs no services\n", w.Name)
		}
		return
	}
	tw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVICE\tPORT\tREADY\tWINDOW")
	for _, s := range rows {
		ready := "no"
		switch {
		case s.Ready:
			ready = "yes"
		case s.Failed:
			ready = "failed"
		}
		win := "-"
		if s.Window != "" {
			win = w.Session + ":" + s.Component
			if thread != nil {
				win = w.Session + ":" + thread.Name + "-" + s.Component
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", s.Component, s.Port, ready, win)
	}
	tw.Flush()
}

// cmdWorkspaceSnapshot runs workspace.snapshot.
func cmdWorkspaceSnapshot(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg workspace snapshot NAME")
	}
	var w model.Workspace
	if err := c.Call(ctx, "workspace.snapshot", proto.WorkspaceSnapshotParams{WorkspaceRef: proto.WorkspaceRef{Workspace: args[0]}}, &w); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s: each database's template is now its live state; threads serving from now clone that\n", w.Name)
	printServices(stdout, w, nil)
	return nil
}

// cmdThreadServe runs thread.serve and prints the thread's own services.
func cmdThreadServe(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("thread serve", flag.ContinueOnError)
	wait := fs.Int("wait", 0, "seconds to wait for the ready checks (default 120; -1 not at all)")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: eg thread serve THREAD [COMPONENT...] [--wait SECONDS]")
	}
	var w model.Workspace
	if err := c.Call(ctx, "thread.serve", proto.ThreadServeParams{ThreadRef: proto.ThreadRef{Thread: rest[0]}, Components: rest[1:], Wait: *wait}, &w); err != nil {
		return err
	}
	var threads []proto.ThreadView
	if err := c.Call(ctx, "thread.list", nil, &threads); err != nil {
		return err
	}
	for _, t := range threads {
		if t.WorkspaceID == w.ID && t.Open() && (t.ID == rest[0] || t.Name == rest[0] || w.Name+"/"+t.Name == rest[0] || w.Name+":"+t.Name == rest[0]) {
			printServices(stdout, w, &t)
			return nil
		}
	}
	printServices(stdout, w, nil)
	return nil
}

const workspaceNewUsage = "usage: eg workspace new NAME [--dir DIR] [URL|PATH...]"

// workspaceNewParams parses eg workspace new. On this machine a path, to
// the folder or to a checkout, is made absolute here, since the supervisor's
// working directory is not the person's; a URL goes as it is, and so does
// everything bound for another host.
func workspaceNewParams(args []string, local bool) (proto.WorkspaceNewParams, error) {
	fs := flag.NewFlagSet("workspace new", flag.ContinueOnError)
	dir := fs.String("dir", "", "the folder (default <[paths] work>/NAME)")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return proto.WorkspaceNewParams{}, err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return proto.WorkspaceNewParams{}, fmt.Errorf("%s", workspaceNewUsage)
	}
	p := proto.WorkspaceNewParams{Name: rest[0], Dir: *dir}
	if local && p.Dir != "" {
		p.Dir = absPath(p.Dir)
	}
	for _, r := range rest[1:] {
		if local && !isGitURL(r) {
			r = absPath(r)
		}
		p.Repos = append(p.Repos, r)
	}
	return p, nil
}

// isGitURL tells a URL git clones (scheme://, git@host:, host:path) from a
// path on disk.
func isGitURL(s string) bool {
	if strings.Contains(s, "://") || strings.HasPrefix(s, "git@") {
		return true
	}
	host, _, ok := strings.Cut(s, ":")
	return ok && host != "" && !strings.ContainsAny(host, "/\\") && !strings.HasPrefix(host, ".")
}

func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func cmdWorkspaceNew(ctx context.Context, cfg config.Config, c *client.Client, args []string) error {
	h, err := cliHost(cfg)
	if err != nil {
		return err
	}
	p, err := workspaceNewParams(args, h.Local())
	if err != nil {
		return err
	}
	var w model.Workspace
	if err := c.Call(ctx, "workspace.new", p, &w); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s open at %s; eg thread new NAME -w %s opens a thread there, -m TEXT with an agent\n", w.Name, w.Location, w.Name)
	return nil
}

const workspaceAdoptUsage = "usage: eg workspace adopt NAME REPO...   (REPO: a checkout's name under the host's [paths] projects, or a path to one)"

// workspaceAdoptParams parses eg workspace adopt: workspace.new at the
// default folder with Adopt set, so every REPO is a checkout that exists on
// the host and nothing is cloned. A bare name goes as it is; the host
// resolves it under its own [paths] projects, which is the box's ~/projects
// when the CLI runs on a laptop. A path (one with a separator, or starting
// with ., /, or ~) is the host's; on this machine it is made absolute, since
// the supervisor's cwd is not ours. The host checks each before anything is
// made.
func workspaceAdoptParams(args []string, local bool) (proto.WorkspaceNewParams, error) {
	if len(args) < 2 || strings.HasPrefix(args[0], "-") {
		return proto.WorkspaceNewParams{}, fmt.Errorf("%s", workspaceAdoptUsage)
	}
	p := proto.WorkspaceNewParams{Name: args[0], Adopt: true}
	for _, r := range args[1:] {
		if isGitURL(r) {
			return proto.WorkspaceNewParams{}, fmt.Errorf("%s is a URL; adopt links checkouts that exist, and eg workspace new clones", r)
		}
		if !isBareName(r) && local {
			r = absPath(expandTilde(r))
		}
		p.Repos = append(p.Repos, r)
	}
	return p, nil
}

// isBareName is a repository named without a path: no separator, and not
// starting with ., /, or ~.
func isBareName(s string) bool {
	return s != "" && !strings.ContainsAny(s, `/\`) && !strings.HasPrefix(s, ".") && !strings.HasPrefix(s, "~")
}

// expandTilde turns ~ and ~/x into a path under this user's home, for a
// path that reached us quoted.
func expandTilde(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[1:])
}

// cmdWorkspaceAdopt moves a stack of existing checkouts, the box's
// ~/projects typically, under one workspace: the folder under [paths] work
// with a link per checkout, and a session. It prints each link from the
// workspace's recipe skeleton, which records where every checkout came
// from. Windows already open on those checkouts (main's) are left alone;
// new work there is a thread in the new workspace. See docs/services.md,
// "Moving the box's main".
func cmdWorkspaceAdopt(ctx context.Context, cfg config.Config, c *client.Client, args []string) error {
	h, err := cliHost(cfg)
	if err != nil {
		return err
	}
	p, err := workspaceAdoptParams(args, h.Local())
	if err != nil {
		return err
	}
	var w model.Workspace
	if err := c.Call(ctx, "workspace.new", p, &w); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s adopted at %s\n", w.Name, w.Location)
	sources := map[string]string{}
	for _, comp := range w.Components {
		sources[comp.Path] = comp.Source
	}
	for _, repo := range p.Repos {
		name := filepath.Base(repo)
		target := sources[name]
		if target == "" {
			target = repo
		}
		fmt.Fprintf(stdout, "  %s -> %s\n", name, target)
	}
	fmt.Fprintf(stdout, "eg thread new NAME -w %s opens a thread there; windows already open on these checkouts stay where they are\n", w.Name)
	return nil
}

func cmdWorkspaceLs(ctx context.Context, c *client.Client, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("usage: eg workspace ls")
	}
	st, err := c.State(ctx)
	if err != nil {
		return err
	}
	printWorkspaces(stdout, st.Workspaces)
	return nil
}

// printWorkspaces is one line per workspace: its name, whether it runs, and
// where it is.
func printWorkspaces(w io.Writer, workspaces []model.Workspace) {
	if len(workspaces) == 0 {
		fmt.Fprintln(w, "no workspaces; eg workspace new NAME [URL|PATH...] makes one")
		return
	}
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tFOLDER")
	for _, ws := range workspaces {
		state := workspaceState(ws)
		if state == "" {
			state = "running"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", ws.Name, state, orDash(workspaceWhere(ws)))
	}
	tw.Flush()
}

func cmdPeek(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: eg peek AGENT [LINES]")
	}
	lines := 40
	if len(args) > 1 {
		lines, _ = strconv.Atoi(args[1])
	}
	var res proto.PeekResult
	if err := c.Call(ctx, "agent.peek", proto.PeekParams{AgentRef: proto.AgentRef{Agent: args[0]}, Lines: lines}, &res); err != nil {
		return err
	}
	fmt.Print(res.Text)
	return nil
}

func cmdEvent(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("event", flag.ContinueOnError)
	state := fs.String("state", "", "working|waiting|idle|done|failed (default: derived from the event)")
	message := fs.String("message", "", "what the agent said")
	workspace := fs.String("workspace", "", "workspace (default main)")
	session := fs.String("session", "", "the agent's own session id")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 2 {
		return fmt.Errorf("usage: eg event WINDOW EVENT [--state S] [--message M] [--workspace W]")
	}
	return c.Call(ctx, "event.report", proto.ReportParams{Workspace: *workspace, Window: rest[0], Event: rest[1], State: *state, Message: *message, SessionID: *session, At: time.Now()}, nil)
}

// flagsFirst lets flags follow positional arguments (eg launch NAME -p claude),
// which Go's flag package otherwise stops at. "--" ends flag parsing.
func flagsFirst(args []string, bools ...string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			// A boolean flag (named in bools) takes no value.
			if !strings.Contains(a, "=") && i+1 < len(args) && !slices.Contains(bools, strings.TrimLeft(a, "-")) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		rest = append(rest, a)
	}
	return append(flags, rest...)
}

// Threads. The supervisor resolves a thread ref (id, name, workspace/name)
// for the methods that take one; show and log, which read state, resolve
// it here the same way. See docs/threads.md.

func cmdThread(ctx context.Context, c *client.Client, args []string) error {
	sub, rest := args[0], args[1:]
	switch sub {
	case "new":
		return cmdThreadNew(ctx, c, rest)
	case "resume":
		return cmdThreadResume(ctx, c, rest)
	case "start":
		return cmdThreadStart(ctx, c, rest)
	case "ls":
		return cmdThreadLs(ctx, c, rest)
	case "show":
		return cmdThreadShow(ctx, c, rest)
	case "log":
		return cmdThreadLog(ctx, c, rest)
	case "settle":
		return cmdThreadSettle(ctx, c, rest)
	case "archive":
		return cmdThreadArchive(ctx, c, rest)
	case "pr":
		return cmdThreadPR(ctx, c, rest)
	case "serve":
		return cmdThreadServe(ctx, c, rest)
	case "shell":
		if len(rest) != 1 {
			return fmt.Errorf("usage: eg thread shell THREAD")
		}
		var a proto.AgentView
		if err := c.Call(ctx, "thread.shell", proto.ThreadShellParams{ThreadRef: proto.ThreadRef{Thread: rest[0]}}, &a); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s/%s in %s (%s)\n", a.Workspace, a.Name, a.Dir, a.Target)
		return nil
	case "diff":
		return cmdThreadDiff(ctx, c, rest)
	case "comment":
		return cmdThreadComment(ctx, c, rest)
	case "hold":
		return cmdThreadHold(ctx, c, rest)
	}
	return fmt.Errorf("unknown thread command %q; eg thread", sub)
}

// cmdThreadDiff prints a thread's diff: since the review mark, or against
// main with --full or when it has none.
func cmdThreadDiff(ctx context.Context, c *client.Client, args []string) error {
	full := slices.Contains(args, "--full")
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--full" })
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread diff THREAD [--full]")
	}
	var res proto.ThreadDiffResult
	if err := c.Call(ctx, "thread.diff", proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: args[0]}, Full: full}, &res); err != nil {
		return err
	}
	fmt.Fprint(stdout, res.Text)
	return nil
}

// commentParams parses eg thread comment THREAD [FILE:LINE] TEXT...
func commentParams(args []string) (proto.ThreadCommentParams, error) {
	if len(args) < 2 {
		return proto.ThreadCommentParams{}, fmt.Errorf("usage: eg thread comment THREAD [FILE:LINE] TEXT...")
	}
	p := proto.ThreadCommentParams{ThreadRef: proto.ThreadRef{Thread: args[0]}}
	rest := args[1:]
	if file, num, ok := strings.Cut(rest[0], ":"); ok && len(rest) > 1 && file != "" {
		if n, err := strconv.Atoi(num); err == nil && n > 0 {
			p.File, p.Line, rest = file, n, rest[1:]
		} else if num == "" {
			p.File, rest = file, rest[1:]
		}
	}
	p.Text = strings.Join(rest, " ")
	return p, nil
}

func cmdThreadComment(ctx context.Context, c *client.Client, args []string) error {
	p, err := commentParams(args)
	if err != nil {
		return err
	}
	return c.Call(ctx, "thread.comment", p, nil)
}

func cmdThreadHold(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: eg thread hold THREAD [NOTE...]")
	}
	return c.Call(ctx, "thread.hold", proto.ThreadHoldParams{ThreadRef: proto.ThreadRef{Thread: args[0]}, Note: strings.Join(args[1:], " ")}, nil)
}

// multi collects a repeatable flag (-p a -p b, or -p a,b).
type multi []string

func (m *multi) String() string { return strings.Join(*m, ",") }

func (m *multi) Set(s string) error {
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			*m = append(*m, v)
		}
	}
	return nil
}

const threadNewUsage = "usage: eg thread new NAME [-w WORKSPACE] [-r REPO]... [-c COMPONENT]... [-m MESSAGE] [--profile P] [--later]"

// threadNewParams parses eg thread new. -p, the old name of -r, still works
// for a release and says so once on warn.
func threadNewParams(args []string, warn io.Writer) (proto.ThreadNewParams, error) {
	fs := flag.NewFlagSet("thread new", flag.ContinueOnError)
	workspace := fs.String("w", "", "workspace (default main)")
	var repos, projects, components multi
	fs.Var(&repos, "r", "a repository in the workspace folder (repeatable; default all of them, required on main)")
	fs.Var(&projects, "p", "the old name of -r")
	fs.Var(&components, "c", "a recipe component, in a managed workspace (repeatable)")
	message := fs.String("m", "", "the agent's first prompt; without it (or --profile) the thread opens with its shell and no agent")
	profile := fs.String("profile", "", "profile")
	later := fs.Bool("later", false, "plan it: record the name and -m as its prompt; eg thread start opens it")
	if err := fs.Parse(flagsFirst(args, "later")); err != nil {
		return proto.ThreadNewParams{}, err
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return proto.ThreadNewParams{}, fmt.Errorf("%s", threadNewUsage)
	}
	if len(projects) > 0 {
		fmt.Fprintln(warn, "eg: -p is now -r REPO, a repository in the workspace folder")
		repos = append(repos, projects...)
	}
	return proto.ThreadNewParams{Workspace: *workspace, Name: rest[0], Projects: repos, Components: components, Profile: *profile, Message: *message, Later: *later}, nil
}

func cmdThreadNew(ctx context.Context, c *client.Client, args []string) error {
	p, err := threadNewParams(args, os.Stderr)
	if err != nil {
		return err
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.new", p, &t); err != nil {
		return err
	}
	if t.Planned {
		fmt.Fprintf(stdout, "%s/%s planned (%s); eg thread start %s opens it\n", threadWorkspace(t), t.Name, t.ID, t.Name)
		return nil
	}
	fmt.Fprintf(stdout, "%s/%s open in %s (%s)\n", threadWorkspace(t), t.Name, t.Dir, t.ID)
	return nil
}

// cmdThreadResume picks a thread's conversation up again: its workspace is
// started if it is stopped, and its agent resumes the session the thread
// remembers.
func cmdThreadResume(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread resume THREAD")
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.resume", proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: args[0]}}, &t); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s/%s resumed in %s (%s)\n", threadWorkspace(t), t.Name, t.Dir, t.ID)
	return nil
}

func cmdThreadStart(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread start THREAD")
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.start", proto.ThreadStartParams{ThreadRef: proto.ThreadRef{Thread: args[0]}}, &t); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s/%s started at %s\n", threadWorkspace(t), t.Name, t.Dir)
	return nil
}

func cmdThreadSettle(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread settle THREAD")
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.settle", proto.ThreadSettleParams{ThreadRef: proto.ThreadRef{Thread: args[0]}}, &t); err != nil {
		return err
	}
	fmt.Printf("%s/%s settled; its worktrees stay at %s\n", threadWorkspace(t), t.Name, orDash(t.Dir))
	return nil
}

func cmdThreadArchive(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread archive THREAD")
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.archive", proto.ThreadArchiveParams{ThreadRef: proto.ThreadRef{Thread: args[0]}}, &t); err != nil {
		return err
	}
	fmt.Printf("%s/%s archived; branch %s kept\n", threadWorkspace(t), t.Name, orDash(t.Branch))
	return nil
}

func cmdThreadLs(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("thread ls", flag.ContinueOnError)
	all := fs.Bool("a", false, "archived threads too")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: eg thread ls [-a]")
	}
	var threads []proto.ThreadView
	if err := c.Call(ctx, "thread.list", nil, &threads); err != nil {
		return err
	}
	printThreads(os.Stdout, threads, *all)
	return nil
}

// printThreads is one line per thread: where it is, what it adds up to,
// and what it waits on. Archived threads show only with all.
func printThreads(w io.Writer, threads []proto.ThreadView, all bool) {
	shown := make([]proto.ThreadView, 0, len(threads))
	for _, t := range threads {
		if all || t.Open() {
			shown = append(shown, t)
		}
	}
	if len(shown) == 0 {
		fmt.Fprintln(w, "no open threads; eg thread new NAME opens one")
		return
	}
	sort.SliceStable(shown, func(i, j int) bool {
		if a, b := threadWorkspace(shown[i]), threadWorkspace(shown[j]); a != b {
			return a < b
		}
		return shown[i].Name < shown[j].Name
	})
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKSPACE\tTHREAD\tSTATE\tATTENTION\tAGENTS\tWAITING ON\tAGE")
	for _, t := range shown {
		fmt.Fprintf(tw, "%s\t%s%s\t%s\t%s\t%d\t%s\t%s\n", threadWorkspace(t), t.Name, prMark(t), threadState(t), t.Attention, t.Agents, cut(oneLine(t.Waiting), 50), age(t.CreatedAt))
	}
	tw.Flush()
}

func threadWorkspace(t proto.ThreadView) string {
	if t.Workspace != "" {
		return t.Workspace
	}
	return t.WorkspaceID
}

// threadState is the rolled-up activity: settled once settled, done once
// archived.
func threadState(t proto.ThreadView) string {
	switch {
	case !t.Open():
		return string(model.ActivityDone)
	case t.Settled():
		return "settled"
	case t.Planned:
		return "planned"
	case t.Review && t.Held:
		return "held"
	case t.Review:
		return "review"
	case t.Activity == "":
		return string(model.ActivityUnknown)
	}
	return string(t.Activity) + subCount(t.Activity, t.Children)
}

// findThread resolves a ref against the state: an id, a name, or
// workspace/name. An open thread wins over archived ones of the same name;
// a name two open threads share needs its workspace or the id.
func findThread(st proto.State, ref string) (proto.ThreadView, error) {
	ws, name, qualified := strings.Cut(ref, "/")
	var hits, open []proto.ThreadView
	for _, t := range st.Threads {
		switch {
		case t.ID == ref:
			return t, nil
		case qualified && t.Name == name && (t.Workspace == ws || t.WorkspaceID == ws):
		case !qualified && t.Name == ref:
		default:
			continue
		}
		hits = append(hits, t)
		if t.Open() {
			open = append(open, t)
		}
	}
	if len(open) > 0 {
		hits = open
	}
	switch len(hits) {
	case 0:
		return proto.ThreadView{}, fmt.Errorf("no thread %q; eg thread ls lists them", ref)
	case 1:
		return hits[0], nil
	}
	var names []string
	for _, t := range hits {
		names = append(names, threadWorkspace(t)+"/"+t.Name+" ("+t.ID+")")
	}
	return proto.ThreadView{}, fmt.Errorf("%q is %d threads: %s; use workspace/name or the id", ref, len(hits), strings.Join(names, ", "))
}

// threadWindows are the windows inside a thread, in state order.
func threadWindows(st proto.State, t proto.ThreadView) []proto.AgentView {
	var out []proto.AgentView
	for _, a := range st.Agents {
		if a.ThreadID == t.ID {
			out = append(out, a)
		}
	}
	return out
}

// threadAgent is the window a thread's conversation is read from: the one
// named after the thread, else the first that runs an agent.
func threadAgent(st proto.State, t proto.ThreadView) (proto.AgentView, bool) {
	var first *proto.AgentView
	for _, a := range threadWindows(st, t) {
		if a.Name == t.Name {
			return a, true
		}
		if first == nil && (a.Profile != "" || a.Observation.Source == model.SourceHook) {
			a := a
			first = &a
		}
	}
	if first != nil {
		return *first, true
	}
	return proto.AgentView{}, false
}

func cmdThreadShow(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread show THREAD")
	}
	st, err := c.State(ctx)
	if err != nil {
		return err
	}
	t, err := findThread(st, args[0])
	if err != nil {
		return err
	}
	printThread(os.Stdout, st, t)
	return nil
}

// printThread is the thread's fields, then its windows the way ls shows them.
func printThread(w io.Writer, st proto.State, t proto.ThreadView) {
	fmt.Fprintf(w, "%s/%s  id %s\n", threadWorkspace(t), t.Name, t.ID)
	fmt.Fprintf(w, "  state      %s  attention %s  windows %d\n", threadState(t), orDash(string(t.Attention)), t.Agents)
	fmt.Fprintf(w, "  branch     %s\n", orDash(t.Branch))
	fmt.Fprintf(w, "  dir        %s\n", orDash(t.Dir))
	fmt.Fprintf(w, "  components %s\n", orDash(strings.Join(t.Components, ", ")))
	fmt.Fprintf(w, "  opened     %s\n", stamp(t.CreatedAt))
	if !t.SettledAt.IsZero() {
		fmt.Fprintf(w, "  settled    %s\n", stamp(t.SettledAt))
	}
	if !t.ArchivedAt.IsZero() {
		fmt.Fprintf(w, "  archived   %s\n", stamp(t.ArchivedAt))
	}
	if t.Waiting != "" {
		fmt.Fprintf(w, "  waiting    %s\n", oneLine(t.Waiting))
	}
	if t.Ask != nil {
		fmt.Fprintf(w, "  ask        %s\n", askLine(*t.Ask))
	}
	for i, l := range prLines(t) {
		label := ""
		if i == 0 {
			label = "pulls"
		}
		fmt.Fprintf(w, "  %-11s↗ %s\n", label, l)
	}
	windows := threadWindows(st, t)
	if len(windows) == 0 {
		fmt.Fprintln(w, "  no windows")
		return
	}
	fmt.Fprintln(w, "  windows:")
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	for _, a := range windows {
		fmt.Fprintf(tw, "    %s\t%s\t%s\t%s\t%s\t%s\n", a.Name, agentState(a), since(a), a.Attention, a.Lifecycle, a.Dir)
	}
	tw.Flush()
}

// stamp is a time with how long ago it was, or - when unset.
func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04") + " (" + age(t) + " ago)"
}

// askLine is an ask on one line: its kind, then the tool and its argument
// or the message.
func askLine(a proto.Ask) string {
	return joinWords(a.Kind, a.Tool, a.Input, a.Message)
}

// The conversation. transcript.read serves an agent's last entries; log
// prints them one per line, cut to the terminal.

const logDefault = 40

func cmdLog(ctx context.Context, c *client.Client, args []string) error {
	args, open := cutFlag(args, "-a")
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("usage: eg log AGENT [N] [-a]")
	}
	n, err := limitArg(args, 1)
	if err != nil {
		return err
	}
	return printTranscript(ctx, c, proto.AgentRef{Agent: args[0]}, n, open)
}

func cmdThreadLog(ctx context.Context, c *client.Client, args []string) error {
	args, open := cutFlag(args, "-a")
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("usage: eg thread log THREAD [N] [-a]")
	}
	n, err := limitArg(args, 1)
	if err != nil {
		return err
	}
	st, err := c.State(ctx)
	if err != nil {
		return err
	}
	t, err := findThread(st, args[0])
	if err != nil {
		return err
	}
	a, ok := threadAgent(st, t)
	if !ok {
		return fmt.Errorf("thread %s/%s has no agent window to read", threadWorkspace(t), t.Name)
	}
	return printTranscript(ctx, c, proto.AgentRef{Agent: a.ID}, n, open)
}

// cutFlag takes flag out of args, wherever it is, and says whether it was there.
func cutFlag(args []string, flag string) ([]string, bool) {
	var out []string
	found := false
	for _, a := range args {
		if a == flag {
			found = true
			continue
		}
		out = append(out, a)
	}
	return out, found
}

// limitArg is args[i] as a count, or the default when absent.
func limitArg(args []string, i int) (int, error) {
	if len(args) <= i {
		return logDefault, nil
	}
	n, err := strconv.Atoi(args[i])
	if err != nil || n < 1 {
		return 0, fmt.Errorf("N is a number of entries, not %q", args[i])
	}
	return n, nil
}

func printTranscript(ctx context.Context, c *client.Client, ref proto.AgentRef, limit int, open bool) error {
	var res proto.TranscriptResult
	if err := c.Call(ctx, "transcript.read", proto.TranscriptParams{AgentRef: ref, Limit: limit}, &res); err != nil {
		return err
	}
	if len(res.Entries) == 0 {
		fmt.Println("nothing in the conversation yet")
		return nil
	}
	printEntries(os.Stdout, res.Entries, termWidth(), open)
	return nil
}

// printEntries writes one line per entry, cut to width columns. A
// subagent's lines fold under the call that started it, as one line with
// its name and a count; open prints them there instead, set in:
//
//	10:36 assistant  Hello. I'm here…
//	10:37 tool  Agent find the key
//	      ▸ Explore · 14 entries
//	10:38 ask  permission Bash rm -rf build
func printEntries(w io.Writer, entries []proto.Entry, width int, open bool) {
	f := transcript.Fold(entries)
	fold := func(key string) {
		kids := f.Groups[key]
		if len(kids) == 0 {
			return
		}
		if !open {
			count := fmt.Sprintf("%d entries", len(kids))
			if len(kids) == 1 {
				count = "1 entry"
			}
			fmt.Fprintln(w, cut("      ▸ "+f.Names[key]+" · "+count, width))
			return
		}
		fmt.Fprintln(w, cut("      ▾ "+f.Names[key], width))
		for _, k := range kids {
			fmt.Fprintln(w, cut("      │ "+entryLine(k), width))
		}
	}
	for _, e := range f.Main {
		if e.Role == transcript.RoleFold {
			fold(e.Call)
			continue
		}
		fmt.Fprintln(w, cut(entryLine(e), width))
		if e.Role == transcript.RoleTool && e.Subagent != "" {
			fold(e.Call)
		}
	}
}

func entryLine(e proto.Entry) string {
	at := "--:--"
	if !e.At.IsZero() {
		at = e.At.Local().Format("15:04")
	}
	return at + " " + e.Role + "  " + joinWords(e.Text, e.Tool, e.Arg)
}

// joinWords puts the non-empty parts on one line, a space apart.
func joinWords(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = oneLine(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

// oneLine folds runs of whitespace, newlines included, into one space.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// cut shortens s to width columns, ending it with an ellipsis. Width 0 or
// less leaves it alone.
func cut(s string, width int) string {
	if width <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	return string(r[:width-1]) + "…"
}

// termWidth is stdout's width, or 120 when stdout is not a terminal.
func termWidth() int {
	var ws struct{ Row, Col, X, Y uint16 }
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws))); errno == 0 && ws.Col > 0 {
		return int(ws.Col)
	}
	return 120
}

const threadUsage = `eg thread: one piece of work inside a workspace, on its own branch

  eg thread new NAME [-w WORKSPACE] [-r REPO]... [-c COMPONENT]... [-m MESSAGE] [--profile P] [--later]
                            open a thread: a worktree per repository on branch NAME, a window
                            group named NAME, and an agent given MESSAGE as its first prompt
                            --later plans it instead: the name, MESSAGE as its prompt, the
                            repositories and profile, and nothing else until it starts
  eg thread start THREAD    open a planned thread: its worktrees, branch, and agent with its prompt
  eg thread resume THREAD   start its workspace if it is stopped and resume its agent's conversation
  eg thread ls [-a]         open threads with their rolled-up state (-a: archived ones too)
  eg thread show THREAD     one thread in detail, with its windows
  eg thread log THREAD [N] [-a]  the last N entries of its agent's conversation (default 40)
  eg thread settle THREAD   its work is done: its windows close and its services stop; the worktrees,
                            branch, and cloned databases stay to review and push; resume wakes it
  eg thread archive THREAD  put it away, settled or not: its windows, services, cloned databases,
                            and worktrees go, the branch and transcript stay, and the lists leave it out
  eg thread pr THREAD       in each repository its branch changed, push the branch and open a draft
                            pull request with gh against the default branch, titled THREAD, the
                            agent's last message as the body; the URLs stay on the thread
  eg thread shell THREAD  open the thread's shell, THREAD/shell, in its first worktree, or find it;
                          with the ports and database URLs of the services the thread owns
  eg thread serve THREAD [COMPONENT...] [--wait SECONDS]
                            run the thread's own copy of each service of the recipe it has a
                            worktree of (or the ones named): the component's run, not its setup, in
                            the worktree, in a window THREAD-COMPONENT, on a port from the counter,
                            with each database its env names cloned from <db>_template as
                            <db>_THREAD. close stops them and drops the clones
  eg thread diff THREAD [--full]
                            its diff since you last reviewed it (--full: against main), every
                            repository's paths under its name, uncommitted changes included
  eg thread comment THREAD [FILE:LINE] TEXT...
                            send a review comment to its agent; the diff counts as reviewed
  eg thread hold THREAD [NOTE...]
                            keep it in review with a note; the diff counts as reviewed

-r names a repository in the workspace folder; without it a thread takes every repository
there, except on main, whose folder is all of ~/projects, where -r is required. In a managed
workspace, -c names recipe components (default: all of them). THREAD is an id, a name, or
workspace/name.
`

const workspaceUsage = `eg workspace: a folder of repositories with a tmux session of its name, on a host

  eg workspace new NAME [--dir DIR] [URL|PATH...]
                            make the folder (default ~/work/NAME), clone each URL into it as a
                            repository named after the URL, link each PATH to an existing checkout
                            in, and open the session with only its hidden hold window: no shell, no agent.
  eg workspace adopt NAME REPO...
                            the same from checkouts that exist on the host, nothing cloned: a bare
                            REPO is a checkout under the host's [paths] projects (the box's
                            ~/projects), a path is one on the host. Windows already open on those
                            checkouts stay where they are.
  eg workspace ls           every workspace: name, running or stopped, folder
  eg workspace start NAME   open the session again at the folder
  eg workspace stop NAME    kill the session and its services, stop its Postgres; the folder and
                            the record stay
  eg workspace rm NAME      stop it and forget the record, remove its Postgres container; the folder
                            and the database volume stay
  eg workspace up NAME [COMPONENT...] [--wait SECONDS]
                            run each component of NAME's egdir.json that has a run command (or the
                            ones named) in a window named after it, on a port from [ports] base up,
                            with its databases on the workspace's Postgres; waits for ready
  eg workspace down NAME [COMPONENT...]
                            stop them; with none named, every service and the Postgres container
                            (kept while a thread's own copy still runs on it)
  eg workspace snapshot NAME
                            refresh each <db>_template from the live database, which threads clone
                            from; the workspace's services stop for the seconds the copy takes

eg new is eg workspace new. A workspace is remembered until rm, and listed stopped while its
session is gone; eg never deletes the folder. Every tmux session on the host is a workspace.
`

const usage = `eg: egdir's agent harness

  eg                      open the TUI
  eg daemon               run the supervisor in the foreground
  eg ls [-a] [--json]     workspaces, threads, and windows with state (-a: every host)
  eg show AGENT           one agent in detail, with recent events
  eg log AGENT [N] [-a]   the last N entries of the agent's conversation (default 40);
                          a subagent's lines fold under its call, -a prints them
  eg attention            threads and agents that need a person
  eg focus AGENT          hand this terminal (or tmux client) to the agent
  eg back [TTY]           return a tmux client to its overview (prefix+g); on the desk, to eg's pane
  eg desk pull AGENT      pull the agent's pane onto the desk in this window, beside eg
  eg desk release AGENT   give the pane its own window back; eg desk clear releases them all
  eg desk diff THREAD     the thread's diff in a pane on the desk, through [defaults] pager
  eg launch THREAD [-p PROFILE] [-m MODEL] [-- extra args]
                          an agent in the thread, in its first worktree; a second one is <thread>-2
  eg launch NAME -w main [-p PROFILE] [-d DIR]
                          a window outside any thread, on the box's main only (a shell anywhere)
  eg resume NAME          launch NAME again, continuing its last session
  eg workspace new NAME [--dir DIR] [URL|PATH...]
                          a folder of repositories with a tmux session of its name (eg new is the same)
  eg workspace adopt NAME REPO...
                          the same from checkouts on the host: a name under its [paths] projects, or a path
  eg workspace ls         every workspace: name, running or stopped, folder
  eg workspace start|stop|rm NAME
                          open its session again, kill it, or forget it (eg workspace for more)
  eg interrupt AGENT      send the profile's interrupt key to the agent's pane
  eg send AGENT TEXT...   type a line into the agent
  eg peek AGENT [LINES]   the agent's screen
  eg ack AGENT            clear the agent's attention
  eg forget AGENT         drop the record of an agent whose window is gone
  eg kill AGENT           close the agent's window
  eg rename AGENT NAME    rename the agent's window
  eg move AGENT DELTA     move the window DELTA places along its session (-1 up, 1 down)
  eg reset AGENT          discard its recorded state (shows unknown until it reports)
  eg event WINDOW EVENT [--state S] [--message M] [--workspace W]
  eg config               the effective configuration
  eg hooks                install the Claude Code hook (and rude's, with ~/.rude) here, so local sessions report state
  eg stop                 stop this machine's on-demand supervisor (it also leaves by itself after idle_exit)
  eg host [ls]            the configured hosts, on or off
  eg host off|on NAME     stop or start dialing a host; an off one is not shown or warned about (remembered)
  eg thread new NAME [-w WORKSPACE] [-r REPO]... [-c COMPONENT]... [-m MESSAGE] [--profile P] [--later]
                          worktrees on branch NAME and its shell, NAME/shell; with -m or --profile, its agent, NAME/PROFILE
  eg thread start THREAD  open a planned thread (--later) with its prompt
  eg thread resume THREAD start its workspace if stopped and resume every agent it had
  eg thread ls [-a]       open threads with their rolled-up state
  eg thread show THREAD   one thread in detail, with its windows
  eg thread log THREAD [N]
  eg thread settle THREAD its work is done: windows and services stop, the worktrees stay
  eg thread archive THREAD
                          put it away: its worktrees go; the branch stays (eg thread for more)
  eg thread pr THREAD     push its branch and open a draft pull request per repository it changed
  eg thread shell THREAD  open the thread's shell, THREAD/shell, in its first worktree, or find it;
                          with the ports and database URLs of the services the thread owns
  eg thread serve THREAD [COMPONENT...]
                          run the thread's own copy of services, on its own port and cloned databases
  eg tunnel WORKSPACE/COMPONENT | THREAD
                          ssh -L a service's port on its host to a port here, until ctrl-c

AGENT is an id, workspace/name, or a window name; THREAD is a thread id, workspace/name, or name. Config: ~/.config/egdir/eg.toml ($EG_CONFIG).
Hosts are [hosts.NAME] tables: this machine (no ssh =) and boxes (ssh = "user@host"). Each runs
its own supervisor; the TUI shows them all. The commands above talk to $EG_HOST, else
[defaults] host, else this machine; $EG_HOST may also be a user@host not in the file.
`
