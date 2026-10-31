// eg is egdir's agent harness: a supervisor, a CLI, and a TUI over tmux.
//
//	eg                      open the TUI
//	eg daemon               run the supervisor in the foreground
//	eg ls [--json]          workspaces, threads, and agents with state
//	eg show AGENT           one agent in detail, with its recent events
//	eg log AGENT [N]        the last N entries of the agent's conversation
//	eg attention            threads and agents that need a person
//	eg focus AGENT          hand this terminal (or this tmux client) to the agent
//	eg back [TTY]           return a tmux client to its overview (bound to prefix+g)
//	eg launch NAME [-p PROFILE] [-w WORKSPACE] [-d DIR] [-- extra args]
//	eg resume NAME          launch NAME again, continuing its last session
//	eg new NAME [GIT_URL]   create ~/projects/NAME and launch an agent in it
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
//	eg hooks                install the Claude Code hook here (what egdir apply does on a box)
//	eg stop                 stop the on-demand supervisor on this machine
//	eg thread new NAME [-w WORKSPACE] [-p PROJECT]... [-c COMPONENT]... [-m MESSAGE] [--profile P]
//	eg thread ls [-a]       open threads with their rolled-up state
//	eg thread show THREAD   one thread in detail, with its windows
//	eg thread log THREAD [N]
//	eg thread close THREAD  close a thread; the branch stays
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
	"github.com/nornscode/egdir/internal/tui"
)

func main() {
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
			fmt.Println("hooks already installed; Claude Code sessions on this machine report their state to eg")
			return nil
		}
		fmt.Println("installed: " + strings.Join(changed, ", ") + "\nnew Claude Code sessions on this machine now report their state to eg")
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	case "stop":
		return cmdStop(cfg)
	case "thread":
		if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
			fmt.Print(threadUsage)
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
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
	case "launch", "resume":
		return cmdLaunch(ctx, c, cmd == "resume", args)
	case "new":
		return cmdNew(ctx, c, args)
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
	case "event":
		return cmdEvent(ctx, c, args)
	case "reconcile":
		return c.Call(ctx, "reconcile", nil, nil)
	}
	return fmt.Errorf("unknown command %q; eg help", cmd)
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
		return cfg.FindHost(want)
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
	return connectHost(cfg, h)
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
		return err
	}
	defer st.Close()
	svc := supervisor.New(cfg, st, logger)
	if os.Getenv("INVOCATION_ID") == "" { // not under systemd: an on-demand daemon, which leaves when unused
		svc.Idle = cfg.Supervisor.IdleExit.Duration
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err = supervisor.NewDaemon(svc, cfg.Paths.Socket).Serve(ctx)
	if err == supervisor.ErrAlreadyRunning {
		logger.Print("another daemon holds the lock; exiting")
		return nil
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
	if slices.Contains(strings.Fields(string(out)), "eg") {
		_, _ = t("select-window", "-t", "="+main+":eg")
	} else if _, err := t("new-window", "-n", "eg", "-t", "="+main+":", exe); err != nil {
		return fmt.Errorf("open eg's window: %w", err)
	}
	return syscall.Exec(tmuxPath, []string{"tmux", "-L", name, "attach", "-t", "=" + main}, os.Environ())
}

func runTUI(cfg config.Config) error {
	if err := insideRightTmux(cfg); err != nil {
		return err
	}
	var hosts []tui.Host
	var errs []string
	for _, h := range cfg.HostList() {
		h := h
		c, err := connectHost(cfg, h)
		if err != nil {
			errs = append(errs, h.Name+": "+err.Error())
			hosts = append(hosts, tui.Host{Name: h.Name, Box: boxOf(h), Err: err.Error(), Redial: func() (*client.Client, error) { return connectHost(cfg, h) }})
			continue
		}
		hosts = append(hosts, tui.Host{Name: h.Name, Client: c, Box: boxOf(h), Redial: func() (*client.Client, error) { return connectHost(cfg, h) }})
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
	return tui.Run(cfg, hosts)
}

func simple(ctx context.Context, c *client.Client, method string, args []string, usage string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg %s", usage)
	}
	return c.Call(ctx, method, proto.AgentRef{Agent: args[0]}, nil)
}

func cmdLs(ctx context.Context, c *client.Client, args []string) error {
	st, err := c.State(ctx)
	if err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "--json" {
		return json.NewEncoder(os.Stdout).Encode(st)
	}
	printAgents(os.Stdout, st, st.Agents)
	return nil
}

// printAgents lists windows grouped by workspace, then thread, then window.
// A thread line carries its rolled-up state and its windows sit indented
// beneath it; windows outside any thread list under the workspace as before.
func printAgents(w io.Writer, st proto.State, agents []proto.AgentView) {
	printRows(w, st, groupRows(st, agents))
}

// lsRow is one line of a listing: a thread, or a window, indented when it
// sits inside a thread.
type lsRow struct {
	thread *proto.ThreadView
	agent  *proto.AgentView
	indent bool
}

// groupRows orders windows by workspace, then thread, then window. Every
// open thread of a workspace comes first, by name, with its windows beneath
// it in the order given; windows outside any thread follow in the order
// given. A window whose thread is closed or unknown counts as outside one.
func groupRows(st proto.State, agents []proto.AgentView) []lsRow {
	open := openThreads(st)
	inThread := map[string][]*proto.AgentView{}
	var loose []*proto.AgentView
	for i := range agents {
		a := &agents[i]
		if _, ok := open[a.ThreadID]; ok {
			inThread[a.ThreadID] = append(inThread[a.ThreadID], a)
		} else {
			loose = append(loose, a)
		}
	}
	var rows []lsRow
	for _, ws := range workspaceOrder(st, agents) {
		var threads []*proto.ThreadView
		for _, t := range open {
			if t.WorkspaceID == ws {
				threads = append(threads, t)
			}
		}
		sort.Slice(threads, func(i, j int) bool { return threads[i].Name < threads[j].Name })
		for _, t := range threads {
			rows = append(rows, lsRow{thread: t})
			for _, a := range inThread[t.ID] {
				rows = append(rows, lsRow{agent: a, indent: true})
			}
		}
		for _, a := range loose {
			if a.WorkspaceID == ws {
				rows = append(rows, lsRow{agent: a})
			}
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

// workspaceOrder is the state's workspace order, then any workspace id a
// thread or window names that the state does not list.
func workspaceOrder(st proto.State, agents []proto.AgentView) []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, w := range st.Workspaces {
		add(w.ID)
	}
	for _, t := range st.Threads {
		if t.Open() {
			add(t.WorkspaceID)
		}
	}
	for _, a := range agents {
		add(a.WorkspaceID)
	}
	return ids
}

// printRows writes the listing table and its footer. The footer counts the
// windows in the rows, not the threads.
func printRows(w io.Writer, st proto.State, rows []lsRow) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKSPACE\tAGENT\tSTATE\tSINCE\tATTENTION\tLIFECYCLE\tDIR")
	windows, running := 0, 0
	for _, r := range rows {
		if t := r.thread; t != nil {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\tthread\t%s\n", threadWorkspace(*t), t.Name, threadState(*t), age(t.CreatedAt), t.Attention, t.Dir)
			continue
		}
		a := r.agent
		ws, name := a.Workspace, a.Name
		if r.indent {
			ws, name = "", "  "+name
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", ws, name, agentState(*a), since(*a), a.Attention, a.Lifecycle, a.Dir)
		windows++
		if a.Profile != "" || a.Observation.Source == model.SourceHook {
			running++
		}
	}
	tw.Flush()
	fmt.Fprintf(w, "%d windows on %s, %d running an agent; ? = reported long ago, ~ = inferred from tmux, not reported\n", windows, st.Host, running)
}

// agentState is the state column: the activity, ? when reported long ago,
// ~ when inferred from tmux rather than reported.
func agentState(a proto.AgentView) string {
	state := string(a.Activity)
	if a.Stale {
		state += "?"
	}
	if a.Inferred && a.Activity != model.ActivityUnknown {
		state += "~"
	}
	return state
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
	rows := attentionRows(st)
	if len(rows) == 0 {
		fmt.Println("nobody needs you")
		return nil
	}
	printRows(os.Stdout, st, rows)
	return nil
}

// attentionRows is the queue: threads that need a person first, the one
// with the oldest ask on top, each with its own windows that need one
// beneath it; then windows outside any thread, oldest first.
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
		if t.Attention != model.AttentionNone && byThread[t.ID] == nil {
			byThread[t.ID] = &queued{thread: t}
			threads = append(threads, byThread[t.ID])
		}
	}
	var rows []lsRow
	for _, q := range threads {
		rows = append(rows, lsRow{thread: q.thread})
		for _, a := range q.windows {
			rows = append(rows, lsRow{agent: a, indent: true})
		}
	}
	for _, a := range loose {
		rows = append(rows, lsRow{agent: a})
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
	return proto.ClientInfo{TTY: f[0], Overview: f[1]}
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
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: eg launch NAME [-p PROFILE] [-w WORKSPACE] [-d DIR] [-- args]")
	}
	var a proto.AgentView
	err := c.Call(ctx, "agent.launch", proto.LaunchParams{Workspace: *workspace, Name: rest[0], Profile: *profile, Dir: *dir, Resume: resume, Extra: rest[1:]}, &a)
	if err != nil {
		return err
	}
	fmt.Printf("%s/%s running in %s (%s)\n", a.Workspace, a.Name, a.Target, a.ID)
	return nil
}

func cmdNew(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: eg new NAME [GIT_URL]")
	}
	p := proto.CreateWorkspaceParams{Name: args[0]}
	if len(args) > 1 {
		p.GitURL = args[1]
	}
	var a proto.AgentView
	if err := c.Call(ctx, "workspace.create", p, &a); err != nil {
		return err
	}
	fmt.Printf("%s/%s running in %s\n", a.Workspace, a.Name, a.Dir)
	return nil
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
func flagsFirst(args []string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && i+1 < len(args) {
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
	case "ls":
		return cmdThreadLs(ctx, c, rest)
	case "show":
		return cmdThreadShow(ctx, c, rest)
	case "log":
		return cmdThreadLog(ctx, c, rest)
	case "close":
		return cmdThreadClose(ctx, c, rest)
	}
	return fmt.Errorf("unknown thread command %q; eg thread", sub)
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

const threadNewUsage = "usage: eg thread new NAME [-w WORKSPACE] [-p PROJECT]... [-c COMPONENT]... [-m MESSAGE] [--profile P]"

func threadNewParams(args []string) (proto.ThreadNewParams, error) {
	fs := flag.NewFlagSet("thread new", flag.ContinueOnError)
	workspace := fs.String("w", "", "workspace (default main)")
	var projects, components multi
	fs.Var(&projects, "p", "a project under [paths] projects, on main (repeatable)")
	fs.Var(&components, "c", "a recipe component, in a managed workspace (repeatable)")
	message := fs.String("m", "", "the agent's first prompt")
	profile := fs.String("profile", "", "profile")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return proto.ThreadNewParams{}, err
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return proto.ThreadNewParams{}, fmt.Errorf("%s", threadNewUsage)
	}
	return proto.ThreadNewParams{Workspace: *workspace, Name: rest[0], Projects: projects, Components: components, Profile: *profile, Message: *message}, nil
}

func cmdThreadNew(ctx context.Context, c *client.Client, args []string) error {
	p, err := threadNewParams(args)
	if err != nil {
		return err
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.new", p, &t); err != nil {
		return err
	}
	fmt.Printf("%s/%s open in %s (%s)\n", threadWorkspace(t), t.Name, t.Dir, t.ID)
	return nil
}

func cmdThreadClose(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread close THREAD")
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.close", proto.ThreadCloseParams{ThreadRef: proto.ThreadRef{Thread: args[0]}}, &t); err != nil {
		return err
	}
	fmt.Printf("%s/%s closed; branch %s kept\n", threadWorkspace(t), t.Name, orDash(t.Branch))
	return nil
}

func cmdThreadLs(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("thread ls", flag.ContinueOnError)
	all := fs.Bool("a", false, "closed threads too")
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
// and what it waits on. Closed threads show only with all.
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
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", threadWorkspace(t), t.Name, threadState(t), t.Attention, t.Agents, cut(oneLine(t.Waiting), 50), age(t.CreatedAt))
	}
	tw.Flush()
}

func threadWorkspace(t proto.ThreadView) string {
	if t.Workspace != "" {
		return t.Workspace
	}
	return t.WorkspaceID
}

// threadState is the rolled-up activity, done once closed.
func threadState(t proto.ThreadView) string {
	switch {
	case !t.Open():
		return string(model.ActivityDone)
	case t.Activity == "":
		return string(model.ActivityUnknown)
	}
	return string(t.Activity)
}

// findThread resolves a ref against the state: an id, a name, or
// workspace/name. An open thread wins over closed ones of the same name;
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
	if !t.ClosedAt.IsZero() {
		fmt.Fprintf(w, "  closed     %s\n", stamp(t.ClosedAt))
	}
	if t.Waiting != "" {
		fmt.Fprintf(w, "  waiting    %s\n", oneLine(t.Waiting))
	}
	if t.Ask != nil {
		fmt.Fprintf(w, "  ask        %s\n", askLine(*t.Ask))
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
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("usage: eg log AGENT [N]")
	}
	n, err := limitArg(args, 1)
	if err != nil {
		return err
	}
	return printTranscript(ctx, c, proto.AgentRef{Agent: args[0]}, n)
}

func cmdThreadLog(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("usage: eg thread log THREAD [N]")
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
	return printTranscript(ctx, c, proto.AgentRef{Agent: a.ID}, n)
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

func printTranscript(ctx context.Context, c *client.Client, ref proto.AgentRef, limit int) error {
	var res proto.TranscriptResult
	if err := c.Call(ctx, "transcript.read", proto.TranscriptParams{AgentRef: ref, Limit: limit}, &res); err != nil {
		return err
	}
	if len(res.Entries) == 0 {
		fmt.Println("nothing in the conversation yet")
		return nil
	}
	printEntries(os.Stdout, res.Entries, termWidth())
	return nil
}

// printEntries writes one line per entry, cut to width columns:
//
//	10:36 assistant  Hello. I'm here…
//	10:37 tool  Bash go test ./...
//	10:38 ask  permission Bash rm -rf build
func printEntries(w io.Writer, entries []proto.Entry, width int) {
	for _, e := range entries {
		fmt.Fprintln(w, cut(entryLine(e), width))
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

  eg thread new NAME [-w WORKSPACE] [-p PROJECT]... [-c COMPONENT]... [-m MESSAGE] [--profile P]
                            open a thread: a worktree per component on branch NAME, a window
                            group named NAME, and an agent given MESSAGE as its first prompt
  eg thread ls [-a]         open threads with their rolled-up state (-a: closed ones too)
  eg thread show THREAD     one thread in detail, with its windows
  eg thread log THREAD [N]  the last N entries of its agent's conversation (default 40)
  eg thread close THREAD    close it: its windows and worktrees go, the branch and transcript stay

On main, -p names projects under ~/projects. In a managed workspace, -c names recipe
components (default: all of them). THREAD is an id, a name, or workspace/name.
`

const usage = `eg: egdir's agent harness

  eg                      open the TUI
  eg daemon               run the supervisor in the foreground
  eg ls [--json]          workspaces, threads, and agents with state
  eg show AGENT           one agent in detail, with recent events
  eg log AGENT [N]        the last N entries of the agent's conversation (default 40)
  eg attention            threads and agents that need a person
  eg focus AGENT          hand this terminal (or tmux client) to the agent
  eg back [TTY]           return a tmux client to its overview (prefix+g)
  eg launch NAME [-p PROFILE] [-w WORKSPACE] [-d DIR] [-- extra args]
  eg resume NAME          launch NAME again, continuing its last session
  eg new NAME [GIT_URL]   create ~/projects/NAME and launch an agent in it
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
  eg hooks                install the Claude Code hook on this machine, so local sessions report state
  eg stop                 stop this machine's on-demand supervisor (it also leaves by itself after idle_exit)
  eg thread new NAME [-w WORKSPACE] [-p PROJECT]... [-c COMPONENT]... [-m MESSAGE] [--profile P]
  eg thread ls [-a]       open threads with their rolled-up state
  eg thread show THREAD   one thread in detail, with its windows
  eg thread log THREAD [N]
  eg thread close THREAD  close a thread; the branch stays (eg thread for more)

AGENT is an id, workspace/name, or a window name; THREAD is a thread id, workspace/name, or name. Config: ~/.config/egdir/eg.toml ($EG_CONFIG).
Hosts are [hosts.NAME] tables: this machine (no ssh =) and boxes (ssh = "user@host"). Each runs
its own supervisor; the TUI shows them all. The commands above talk to $EG_HOST, else
[defaults] host, else this machine; $EG_HOST may also be a user@host not in the file.
`
