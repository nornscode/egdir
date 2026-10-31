// eg is egdir's agent harness: a supervisor, a CLI, and a TUI over tmux.
//
//	eg                      open the TUI
//	eg daemon               run the supervisor in the foreground
//	eg ls [--json]          workspaces and agents with state
//	eg show AGENT           one agent in detail, with its recent events
//	eg attention            agents that need a person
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
//	eg stop                 stop the supervisor this command talks to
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
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
		args = args[1:]
	}
	switch cmd {
	case "", "tui":
		return runTUI(cfg)
	case "daemon":
		local, ok := cfg.LocalEnv()
		if !ok {
			return fmt.Errorf("no local environment is configured (only %s); the daemon runs there, not here", cliEnv(cfg).Host)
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
	case "attention":
		return cmdAttention(ctx, c)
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
	case "stop":
		// The daemon may close the connection before its reply gets out; that is the stop working.
		if err := c.Call(ctx, "daemon.stop", nil, nil); err != nil && !strings.Contains(err.Error(), "closed the connection") {
			return err
		}
		// Wait for it to let go of the socket, so the next command's daemon is not turned away by the lock.
		client.WaitGone(socketOf(cfg), 5*time.Second)
		fmt.Println("supervisor stopped; the next eg command starts a fresh one")
		return nil
	}
	return fmt.Errorf("unknown command %q; eg help", cmd)
}

// cliEnv is the environment CLI commands talk to: $EG_ENV by name, else the
// first remote one, else the local one.
func cliEnv(cfg config.Config) config.NamedEnvironment {
	envs := cfg.Envs()
	if want := os.Getenv("EG_ENV"); want != "" {
		for _, e := range envs {
			if e.Name == want {
				return e
			}
		}
	}
	for _, e := range envs {
		if e.Host != "" {
			return e
		}
	}
	return envs[0]
}

// box is the remote target of an environment, else nil.
func box(cfg config.Config) *remote.Target {
	return boxOf(cliEnv(cfg))
}

func boxOf(e config.NamedEnvironment) *remote.Target {
	if e.Host == "" {
		return nil
	}
	return &remote.Target{Host: e.Host}
}

func connect(cfg config.Config) (*client.Client, error) {
	return connectEnv(cfg, cliEnv(cfg))
}

func connectEnv(cfg config.Config, e config.NamedEnvironment) (*client.Client, error) {
	if t := boxOf(e); t != nil {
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

// socketOf is the socket the CLI's environment is reached on.
func socketOf(cfg config.Config) string {
	if t := boxOf(cliEnv(cfg)); t != nil {
		return t.Socket()
	}
	return cfg.Paths.Socket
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
	if _, local := cfg.LocalEnv(); name == "" || !local || os.Getenv("EG_TMUX") == "no" {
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
	var envs []tui.Env
	var errs []string
	for _, e := range cfg.Envs() {
		e := e
		c, err := connectEnv(cfg, e)
		if err != nil {
			errs = append(errs, e.Name+": "+err.Error())
			envs = append(envs, tui.Env{Name: e.Name, Box: boxOf(e), Err: err.Error(), Redial: func() (*client.Client, error) { return connectEnv(cfg, e) }})
			continue
		}
		envs = append(envs, tui.Env{Name: e.Name, Client: c, Box: boxOf(e), Redial: func() (*client.Client, error) { return connectEnv(cfg, e) }})
	}
	if len(envs) == len(errs) {
		return fmt.Errorf("no environment answered: %s", strings.Join(errs, "; "))
	}
	defer func() {
		for _, e := range envs {
			if e.Client != nil {
				e.Client.Close()
			}
		}
	}()
	return tui.Run(cfg, envs)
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

func printAgents(w io.Writer, st proto.State, agents []proto.AgentView) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKSPACE\tAGENT\tSTATE\tSINCE\tATTENTION\tLIFECYCLE\tDIR")
	for _, a := range agents {
		state := string(a.Activity)
		if a.Stale {
			state += "?"
		}
		if a.Inferred && a.Activity != model.ActivityUnknown {
			state += "~"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.Workspace, a.Name, state, since(a), a.Attention, a.Lifecycle, a.Dir)
	}
	tw.Flush()
	running := 0
	for _, a := range agents {
		if a.Profile != "" || a.Observation.Source == model.SourceHook {
			running++
		}
	}
	fmt.Fprintf(w, "%d windows on %s, %d running an agent; ? = reported long ago, ~ = inferred from tmux, not reported\n", len(agents), st.Host, running)
	if mc := st.Machine; mc != nil && mc.MemTotal > 0 {
		fmt.Fprintf(w, "load %.2f  mem %.1fG/%.1fG  disk %.0fG/%.0fG  %d procs  up %s\n", mc.Load1,
			float64(mc.MemUsed)/(1<<30), float64(mc.MemTotal)/(1<<30), float64(mc.DiskUsed)/(1<<30), float64(mc.DiskTotal)/(1<<30), mc.Procs, model.FormatAge(mc.Uptime))
	}
}

func since(a proto.AgentView) string {
	if a.Observation.At.IsZero() {
		return "-"
	}
	return model.FormatAge(time.Since(a.Observation.At))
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
	var need []proto.AgentView
	for _, a := range st.Agents {
		if a.Attention != model.AttentionNone {
			need = append(need, a)
		}
	}
	sort.SliceStable(need, func(i, j int) bool { return need[i].Observation.At.Before(need[j].Observation.At) })
	if len(need) == 0 {
		fmt.Println("nobody needs you")
		return nil
	}
	printAgents(os.Stdout, st, need)
	return nil
}

// clientInfo describes the tmux client we are running in, if any. On a
// laptop driving a box, the local tmux is not the box's: always the
// ordinary-terminal path.
func clientInfo(cfg config.Config) proto.ClientInfo {
	if os.Getenv("TMUX") == "" || cfg.Remote.Host != "" {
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

const usage = `eg: egdir's agent harness

  eg                      open the TUI
  eg daemon               run the supervisor in the foreground
  eg ls [--json]          workspaces and agents with state
  eg show AGENT           one agent in detail, with recent events
  eg attention            agents that need a person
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
  eg stop                 stop the supervisor (an on-demand one also leaves by itself after idle_exit)

AGENT is an id, workspace/name, or a window name. Config: ~/.config/egdir/eg.toml ($EG_CONFIG).
From a laptop, set [remote] host (or $EG_HOST) to the box: the supervisor runs there and
every command above drives it over ssh. [environments.NAME] tables list several places
(this machine with no host, boxes with one); the TUI shows them all, the CLI talks to
$EG_ENV or the first remote one.
`
