package tui

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/supervisor"
	"github.com/nornscode/egdir/internal/tmux"
)

// A real supervisor on a private tmux server, named with the test's pid,
// and eg's model talking to it over its socket: the desk follows the
// cursor with real pulls and releases, and the rows are read back from
// the supervisor's state after every step.
type liveDesk struct {
	t   *testing.T
	ctx context.Context
	srv tmux.Server
	svc *supervisor.Service
	c   *client.Client
	m   *Model
	// reloaded reads the state as a supervisor started again would send it.
	reloaded bool
}

func newLiveDesk(t *testing.T) *liveDesk {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := tmux.Server{SocketName: fmt.Sprintf("eg-test-tui-%s-%d", strings.NewReplacer("/", "-", "=", "-").Replace(t.Name()), os.Getpid())}
	tm := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", append([]string{"-L", srv.SocketName}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v %s", args, err, out)
		}
	}
	_ = exec.Command("tmux", "-L", srv.SocketName, "kill-server").Run()
	dir, err := os.MkdirTemp("", "egt")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Tmux.SocketName = srv.SocketName
	for _, p := range []*string{&cfg.Paths.Events, &cfg.Paths.Workspaces, &cfg.Paths.Projects, &cfg.Paths.Threads, &cfg.Paths.Work} {
		*p = filepath.Join(dir, filepath.Base(*p))
	}
	cfg.Paths.Database, cfg.Paths.Socket, cfg.Paths.Log = filepath.Join(dir, "eg.db"), filepath.Join(dir, "s"), filepath.Join(dir, "eg.log")
	cfg.Profiles["sleeper"] = config.Profile{Command: []string{"sleep", "300"}, Interrupt: []string{"C-c"}}
	demo := filepath.Join(cfg.Paths.Projects, "demo")
	if err := os.MkdirAll(demo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", demo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	tm("new-session", "-d", "-x", "200", "-y", "50", "-s", "main", "-n", "eg", "-c", dir, "sleep 600")
	egWin, _ := srv.Display(ctx, "main:eg", "#{window_id}")
	egPane, _ := srv.Display(ctx, "main:eg", "#{pane_id}")
	tm("set-option", "-p", "-t", egPane, tmux.OptDesk, "1")

	st, err := store.Open(cfg.Paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	svc := supervisor.New(cfg, st, log.New(io.Discard, "", 0))
	svc.SetStageCommand(func(bool) string { return "exec sleep 600" })
	done := make(chan struct{})
	go func() {
		_ = supervisor.NewDaemon(svc, cfg.Paths.Socket).Serve(ctx)
		close(done)
	}()
	var c *client.Client
	for i := 0; i < 100 && c == nil; i++ {
		c, _ = client.Dial(cfg.Paths.Socket)
		time.Sleep(20 * time.Millisecond)
	}
	if c == nil {
		t.Fatal("no supervisor")
	}
	t.Cleanup(func() {
		c.Close()
		cancel()
		<-done
		st.Close()
		_ = exec.Command("tmux", "-L", srv.SocketName, "kill-server").Run()
		os.RemoveAll(dir)
	})

	cfg.Keys["desk.pull"], cfg.Keys["desk.release"] = []string{"p"}, []string{"P"}
	m := newModel(cfg)
	m.width, m.height = 48, 40
	m.panelPane = "%p" // as if eg panel were up beside the stage
	m.opened = map[string]bool{"group:" + groupSettled: true}
	m.envs = []*env{{Host: Host{Name: "local", Client: c}, client: proto.ClientInfo{TTY: "/dev/pts/none", Overview: egWin, Pane: egPane}}}
	m.dial = func(*env) caller {
		return func(method string, params, out any) error { return c.Call(ctx, method, params, out) }
	}
	m.settleDelay = time.Millisecond
	return &liveDesk{t: t, ctx: ctx, srv: srv, svc: svc, c: c, m: m}
}

func (d *liveDesk) call(method string, params any) {
	d.t.Helper()
	if err := d.c.Call(d.ctx, method, params, nil); err != nil {
		d.t.Fatalf("%s: %v", method, err)
	}
}

// refresh reads the supervisor's state after a reconcile, as the TUI's
// stream would bring it.
func (d *liveDesk) refresh() {
	d.svc.Reconcile(d.ctx)
	st := d.svc.State()
	if d.reloaded {
		// What a supervisor started again reads back from its store: the
		// records' ages to the second.
		for i := range st.Agents {
			st.Agents[i].CreatedAt = st.Agents[i].CreatedAt.Truncate(time.Second)
		}
	}
	d.m.envs[0].state = st
	d.m.rebuild()
}

// under is the windows in the thread's panel, as the panel reads them.
func (d *liveDesk) under(thread string) []string {
	var out []string
	if e, th := d.m.panelThread(); th == nil || th.Name != thread || e == nil {
		return nil
	}
	for _, p := range d.m.panelEntries() {
		if p.agent != nil {
			out = append(out, rowLabel(d.m, row{agent: p.agent}))
		}
	}
	return out
}

func rowLabel(_ *Model, r row) string {
	name := r.agent.Name
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// A thread with two agents and three shells lists the agents first, then
// the shells, each in the order they were made, in its panel, and the
// cursor moving through them, the desk following with real pulls and
// releases, moves no line: checked after every step, down and back up, with a pin and its
// release on the way. Reloaded is the state as a supervisor started again
// sends it, the records' ages to the second, which is when the rows used to
// rotate with every follow, ordered by tmux window ids that each pull and
// release renew.
func TestRowsKeepTheirPlaceAsTheDeskFollows(t *testing.T) {
	for _, reloaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("reloaded=%v", reloaded), func(t *testing.T) {
			d := newLiveDesk(t)
			d.reloaded = reloaded
			// The shell first (thread.new), then the agents, then two more shells.
			d.call("thread.new", proto.ThreadNewParams{Workspace: "main", Name: "order", Projects: []string{"demo"}})
			d.call("agent.launch", proto.LaunchParams{Thread: "order", Profile: "sleeper"})
			d.call("agent.launch", proto.LaunchParams{Thread: "order", Profile: "sleeper"})
			d.call("agent.launch", proto.LaunchParams{Thread: "order", Profile: "shell", Name: "order/shell-2"})
			d.call("agent.launch", proto.LaunchParams{Thread: "order", Profile: "shell", Name: "order/shell-3"})
			d.refresh()
			run(d.m, d.m.askStage())
			if d.m.stage == "" {
				t.Fatal("no stage beside eg")
			}
			want := "sleeper sleeper-2 shell shell-2 shell-3"
			check := func(step string) {
				t.Helper()
				d.refresh()
				if got := strings.Join(d.under("order"), " "); got != want {
					for _, a := range d.m.envs[0].state.Agents {
						t.Logf("%s %s thread %s win %s pane %s desk %q life %s cmd %s dir %s", a.ID, a.Name, a.ThreadID, a.WindowID, a.PaneID, a.Desk, a.Lifecycle, a.Command, a.Dir)
					}
					out, _ := exec.Command("tmux", "-L", d.srv.SocketName, "list-panes", "-a", "-F", "#{session_name}:#{window_name} #{window_id} #{pane_id} home=#{@eg_home} name=#{@eg_name} stage=#{@eg_stage} desk=#{@eg_desk} hold=#{@eg_hold} #{pane_current_command}").CombinedOutput()
					t.Logf("%s", out)
					t.Fatalf("after %s the thread's panel lists %q, want %q", step, got, want)
				}
			}
			selectRow(t, d.m, "thread:local/"+d.svc.State().Threads[0].ID)
			check("opening")
			followed := 0
			for i, k := range []string{"l", "j", "j", "j", "j", "p", "k", "k", "k", "P", "k", "j", "j", "j", "j", "k"} {
				before := rowKey(d.m.rows[d.m.cursor])
				press(d.m, k)
				check(fmt.Sprintf("step %d, %s from %s", i, k, before))
				if a := d.m.selected(); a != nil && (k == "j" || k == "k" || k == "l") {
					if a.Desk == "" {
						t.Fatalf("step %d: the desk did not follow onto %s", i, a.Name)
					}
					followed++
				}
			}
			if followed < 10 {
				t.Fatalf("followed %d times", followed)
			}
		})
	}
}
