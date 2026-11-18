// Package tui is eg's pane on the desk: a prompt, and above it the threads
// and windows that exist. An agent is looked at in its own pane, pulled in
// beside this one; eg draws no second view of it.
// It keeps presentation state only; the supervisor owns the facts and
// streams changes to it. Nothing is drawn that a person or an agent did not
// cause: an empty box is a prompt and nothing else.
package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/remote"
)

type mode int

const (
	modeNav     mode = iota // the list, the panel, and the prompt share the screen
	modeFilter              // the footer line edits the filter
	modePalette             // the body is the palette
	modePrompt              // the footer line asks one question (a name, a confirm)
	modeHelp
)

// focus says which part of the screen keys go to in navigate mode.
type focus int

const (
	focusList   focus = iota
	focusPrompt       // keys are text for the prompt line
)

type promptKind int

const (
	promptRename promptKind = iota
	promptKill
	promptCloseThread
	promptThreadProject // a thread on main needs a project before it can open
	promptStopWorkspace
	promptRmWorkspace
	promptComment // a review comment for the thread's agent
	promptHold    // a note to hold the thread in review with
	promptLaunch  // a text step of the launcher, in eg's pane (launcher.go)
)

// Host is one place agents live, with its own supervisor: this machine or a
// box over ssh. The TUI shows them all, each under its name. A box arrives
// with no Client and Err "connecting"; Init dials it and the screen does not
// wait.
type Host struct {
	Name   string
	Client *client.Client // nil while unreachable
	Box    *remote.Target // nil for this machine
	Err    string         // why it is unreachable, if it is
	Redial func() (*client.Client, error)
}

// env is a Host plus what the TUI knows about it.
type env struct {
	Host
	idx       int
	state     proto.State
	collapsed bool
	client    proto.ClientInfo // the tmux client we run in, for the local env
}

// row is one line of the list: a host header, a workspace header,
// a thread, an agent (any window), a server or tunnel, or a note such as
// "2 gone".
type row struct {
	env       *env
	envHeader bool
	header    string
	wsID      string // set on a workspace header row
	thread    *proto.ThreadView
	agent     *proto.AgentView
	indent    bool // a thread's window, drawn beneath its thread
	item      *item
	note      string
	spacer    bool              // a blank line between groups; never selected
	state     string            // a workspace header's rolled-up state
	act       model.Activity    // the activity that state names, for its colour
	dim       bool              // a stopped workspace, or a thread of one
	group     string            // by state: a group's heading, "needs you", "working", or "settled"
	count     int               // by state: how many the group holds
	card      *proto.ThreadView // by state: a card's thread, on its lines after the first; never selected
	part      string            // by state: which of those lines (sidebar.go)
	many      bool              // by state: a card names its host, there being several
}

// item is a selectable non-window entry: a service the recipe runs, a
// listening server nobody declared, a tunnel, or the one row that two or
// more shells, or the listeners, fold into.
type item struct {
	kind    string // "service", "server", "tunnel", "shells", or "listening"
	host    string // the host's name
	ws      string // workspace id
	wsName  string
	managed bool          // the workspace is a container: its own ports are not the host's
	thread  string        // a thread's own service: the thread's name
	own     model.Service // kind service
	service proto.Service // kind server
	tunnel  proto.Tunnel
	// kind "shells" or "listening": a fold of count rows, by key in Model.opened.
	fold  string
	count int
	open  bool
}

func (r row) selectable() bool {
	return r.agent != nil || r.thread != nil || r.item != nil || r.envHeader || r.wsID != "" || r.group != ""
}

// caller sends one method to a supervisor. nil means unreachable.
type caller func(method string, params, out any) error

type Model struct {
	cfg  config.Config
	envs []*env
	keys map[string][]string

	width, height int
	rows          []row
	cursor        int
	selKey        string // rowKey of the selected thread or agent, kept across rebuilds
	lastFocused   string
	attentionOnly bool
	byState       bool // the list by state (sidebar.go), not by host and workspace
	// The panel (panel.go): its pane and file, whether it is wanted, and
	// the cursor while it is in there; each thread's distance from main.
	panelPane, panelFile, panelLast string
	panelOpening, panelOff, inPanel bool
	panelSel                        int
	stats                           map[string]statEntry
	statPending                     map[string]bool
	openPanel                       func(pane, command string, width int) (string, error)
	// The drawer (drawer.go): its pane and file, open or folded, its tab,
	// and the shells' last lines as read.
	drawerPane, drawerFile, drawerLast, drawerTab string
	// the drawer's live shell (drawershell.go): its pane, the shell it
	// shows as "host/agent id", and the viewer it attaches to
	shellPane, shellKey, shellHost, shellSession string
	shellBusy                                    bool
	respawnPane                                  func(pane, command string) error
	selectPane                                   func(pane string) error
	fitDrawer                                    func(want map[string]int)
	drawerOpening, drawerUp                      bool
	// The tracker (ping.go): how many needed a person when last looked,
	// and the frames of the ping left.
	attnSeen, pingLeft int
	attnKnown          bool
	openDrawer         func(stage, command string, height int) (string, error)
	resizeHeight       func(pane string, height int) error
	killPane           func(pane string) error
	opened             map[string]bool // fold rows (shells, listeners) Enter has opened, by key
	places             map[string]int  // "host/agent id" -> its place among windows, given the first time eg sees it
	kinds              map[string]bool // "host/agent id" -> a shell, decided the first time it could be
	folded             map[string]bool // "env/ws" or "env/th:id" -> folded
	filter             string
	flash              string
	flashAt            time.Time
	errText            string                   // the error above the prompt, until the next key
	messages           []message                // the last errors and flashes, oldest first
	paged              func(width int) []string // what the pane shows in modeHelp when no popup can
	mode               mode
	focus              focus
	pendingKey         string
	column             bool   // eg's pane is folded to a column on the desk
	wide               int    // its width before it folded
	stageAsked         bool   // the stage has been asked for (stage.go)
	stage              string // the stage's pane beside eg, "" in a shared window or before the answer
	prefsPath          string // where column and wide are remembered; "" remembers nothing
	resizePane         func(pane string, width int) error
	popup              func(client proto.ClientInfo, lines []string) error   // help over the whole window; nil draws it in eg's pane
	windowWidth        func(client proto.ClientInfo) int                     // the client's width, the popup's bound; nil is eg's own
	modal              func(client proto.ClientInfo, kind, dir string) error // the palette and long-line popup; nil draws in eg's pane
	popupDir           string                                                // set while one opens or is open
	pendingThread      string                                                // a thread just asked for; its row is selected when it appears
	pendingText        string                                                // the first prompt of a thread that still needs its project
	pendingLater       bool                                                  // and that thread is to be planned, not started
	launch             *launcher                                             // the act of making the launcher is asking for (launcher.go)

	line       textinput.Model // the prompt: the one permanent element
	input      textinput.Model // the footer line for the filter, the palette, and named prompts
	prompt     promptKind
	paletteIdx int
	palette    []Action
	choices    []Action // when set, the palette is a list to pick one of (a profile), not the actions

	dial func(e *env) caller // how a method reaches a host's supervisor; tests swap it

	remoteDesk map[string]proto.DeskRemote // "host/agent" -> a box agent's attach on this desk
	pinned     map[string]bool             // agent id -> p keeps its pane on the desk; true once seen there
	coming     map[string]*comingPull      // agent id -> a box's attach on its way to the desk

	settleDelay time.Duration // how long the cursor rests before the desk follows
	settleSeq   int           // the rest timer that still counts
	noSettle    bool          // this input already decided the desk

	tunnels map[string]*tunnelState                                 // "host/ws/port" -> the ssh -L t opened, while eg runs
	forward func(box *remote.Target, port int) (*liveTunnel, error) // how t opens one; tests swap it
}

// attachCmd is a handoff's command run in this terminal, recorded by pid
// while it runs so `eg back` can end it with no supervisor to ask.
type attachCmd struct {
	*exec.Cmd
	key string
}

func (c *attachCmd) SetStdin(r io.Reader)  { c.Stdin = r }
func (c *attachCmd) SetStdout(w io.Writer) { c.Stdout = w }
func (c *attachCmd) SetStderr(w io.Writer) { c.Stderr = w }

func (c *attachCmd) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	remote.RecordAttach(c.key, c.Process.Pid)
	defer remote.ClearAttach(c.key)
	return c.Wait()
}

// attachKey names this terminal's attach record: the tmux client eg runs
// in, as eg back is told it by '#{client_tty}'.
func (m *Model) attachKey() string {
	if e := m.localEnv(); e != nil && e.Box == nil {
		return remote.AttachKey(e.client.TTY)
	}
	return remote.AttachKey(tmuxClient(m.cfg).TTY)
}

// Messages.
type (
	stateMsg struct {
		env int
		st  proto.State
	}
	eventMsg struct {
		env int
		ev  proto.Event
	}
	redialed struct {
		env int
		c   *client.Client
		err error
	}
	redialNow struct{ env int } // dial a host that has no connection yet, quietly
	flashMsg  string
	// shellOpened is a thread's shell, open, for its keys.
	shellOpened struct {
		env   int
		agent proto.AgentView
	}
	errMsg  struct{ err error }
	tickMsg time.Time
	execMsg struct {
		env int
		res proto.FocusResult
	}
	execDone struct {
		env     int
		session string
	}
	disconnect   struct{ env int }
	remotePulled struct {
		r     proto.DeskRemote
		flash string
		pull  *comingPull
		how   pullHow
	}
	deskListMsg proto.DeskListResult
)

// Run shows the overview until the person quits. Each Host has its own
// supervisor; one that is unreachable is shown as such and redialed.
func Run(cfg config.Config, envs []Host) error {
	m := newModel(cfg)
	m.prefsPath = filepath.Join(filepath.Dir(cfg.Paths.Socket), "tui.json")
	p := readPrefs(m.prefsPath)
	m.column, m.wide = p.Column, p.Wide
	m.panelOff = p.PanelOff
	m.drawerUp = p.DrawerOpen
	m.openPanel = openPanelTmux(cfg.Tmux.SocketName)
	m.openDrawer = openDrawerTmux(cfg.Tmux.SocketName)
	m.resizeHeight = resizeHeightTmux(cfg.Tmux.SocketName)
	m.respawnPane = respawnTmux(cfg.Tmux.SocketName)
	m.selectPane = selectPaneTmux(cfg.Tmux.SocketName)
	m.fitDrawer = fitDrawerTmux(cfg.Tmux.SocketName)
	m.killPane = killPaneTmux(cfg.Tmux.SocketName)
	m.resizePane = resizeTmux(cfg.Tmux.SocketName)
	m.popup = popupTmux(cfg.Tmux.SocketName)
	m.modal = modalTmux(cfg.Tmux.SocketName)
	m.windowWidth = windowWidthTmux(cfg.Tmux.SocketName)
	for i, e := range envs {
		ev := &env{Host: e, idx: i}
		if e.Box == nil {
			ev.client = tmuxClient(cfg)
		}
		m.envs = append(m.envs, ev)
	}
	_, err := tea.NewProgram(m).Run()
	m.closePanel()
	m.closeDrawer()
	m.closeTunnels()
	for _, r := range m.remoteDesk {
		// desk.clear below closes the panes; the boxes drop their viewers.
		for _, e := range m.envs {
			if e.Name == r.Host && e.Client != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = e.Client.Call(ctx, "focus.release", proto.ReleaseParams{Session: r.Session}, nil)
				cancel()
			}
		}
	}
	for _, e := range m.envs {
		if e.client.TTY != "" && e.Client != nil {
			// The desk's panes go back to their windows, then the client goes home.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = e.Client.Call(ctx, "desk.clear", proto.DeskClearParams{Client: e.client, Quit: true}, nil)
			_ = e.Client.Call(ctx, "client.leave", proto.BackParams{TTY: e.client.TTY}, nil)
			cancel()
		}
	}
	return err
}

// newModel is a Model with no hosts: the prompt, focused.
func newModel(cfg config.Config) *Model {
	line := textinput.New()
	line.Prompt = "> "
	line.SetStyles(inputStyles())
	line.SetVirtualCursor(false)
	input := textinput.New()
	input.Prompt = "> "
	input.SetStyles(inputStyles())
	input.SetVirtualCursor(false)
	m := &Model{cfg: cfg, keys: bindings(cfg.Keys), line: line, input: input, focus: focusPrompt, dial: dialEnv, forward: forwardSSH, settleDelay: settleDelay}
	m.byState = cfg.Tmux.Sidebar == "state"
	m.line.Focus()
	return m
}

// dialEnv reaches a host's supervisor over its client, with a
// timeout long enough for a launch.
func dialEnv(e *env) caller {
	if e == nil || e.Client == nil {
		return nil
	}
	c := e.Client
	return func(method string, params, out any) error {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return c.Call(ctx, method, params, out)
	}
}

// env is the host of the selected row, else this machine.
func (m *Model) env() *env {
	if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].env != nil {
		return m.rows[m.cursor].env
	}
	return m.localEnv()
}

// localEnv is this machine's host, else the first one configured.
func (m *Model) localEnv() *env {
	for _, e := range m.envs {
		if e.Box == nil {
			return e
		}
	}
	if len(m.envs) > 0 {
		return m.envs[0]
	}
	return nil
}

// tmuxClient identifies the tmux client we run in: its tty and our window.
func tmuxClient(cfg config.Config) proto.ClientInfo {
	if os.Getenv("TMUX") == "" {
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
	// Our pane is the desk's: `eg back` finds it, and the sweep knows the desk is manned.
	_ = exec.Command("tmux", append(args, "set-option", "-p", "-t", pane, "@eg_desk", "1")...).Run()
	return proto.ClientInfo{TTY: f[0], Overview: f[1], Pane: pane}
}

func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{tick()}
	for _, e := range m.envs {
		if e.Client == nil && e.Redial != nil {
			idx := e.idx
			cmds = append(cmds, func() tea.Msg { return redialNow{idx} })
			continue
		}
		cmds = append(cmds, m.reloadEnv(e, false), m.listenEnv(e))
	}
	return tea.Batch(cmds...)
}

// tick redraws once a second so ages stay current and a selected shell's glance is refreshed.
func tick() tea.Cmd { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }

// reload fetches every host's state.
func (m *Model) reload(force bool) tea.Cmd {
	var cmds []tea.Cmd
	for _, e := range m.envs {
		cmds = append(cmds, m.reloadEnv(e, force))
	}
	return tea.Batch(cmds...)
}

// reloadEnv fetches one host's state (and subscribes to its changes).
func (m *Model) reloadEnv(e *env, force bool) tea.Cmd {
	c, idx := e.Client, e.idx
	if c == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var st proto.State
		method := "state"
		if force {
			method = "reconcile"
		}
		if err := c.Call(ctx, method, nil, &st); err != nil {
			return errMsg{err}
		}
		if _, err := c.Subscribe(ctx, st.Seq); err != nil {
			return errMsg{err}
		}
		return stateMsg{idx, st}
	}
}

// listenEnv waits for one event from a host's supervisor.
func (m *Model) listenEnv(e *env) tea.Cmd {
	c, idx := e.Client, e.idx
	if c == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case ev := <-c.Events:
			return eventMsg{idx, ev}
		case <-c.Done():
			return disconnect{idx}
		}
	}
}

// listWidth is the list: eg's pane, less two columns of air before the
// border of the pane beside it on the desk.
// listWidth leaves two columns of air before the border, but not for the
// cards of the list by state, which run to it.
func (m *Model) listWidth() int {
	if m.byState {
		return max(10, m.width)
	}
	return max(10, m.width-2)
}

// Selection.

// selected is the agent under the cursor, if the row is a window.
func (m *Model) selected() *proto.AgentView {
	if p := m.panelSelected(); p != nil {
		return p.agent
	}
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		return m.rows[m.cursor].agent
	}
	return nil
}

// selectedThread is the thread under the cursor, if the row is one.
func (m *Model) selectedThread() *proto.ThreadView {
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		return m.rows[m.cursor].thread
	}
	return nil
}

func (m *Model) selectedItem() *item {
	if p := m.panelSelected(); p != nil {
		return p.item
	}
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		return m.rows[m.cursor].item
	}
	return nil
}

// target is the agent the prompt and the panel address: the selected
// window, or the selected thread's agent.
func (m *Model) target() *proto.AgentView {
	if a := m.selected(); a != nil {
		return a
	}
	if th := m.selectedThread(); th != nil {
		return m.threadAgent(m.rows[m.cursor].env, th)
	}
	return nil
}

// threadAgent is the window that speaks for a thread: the one named after
// it, else its first window running an agent.
func (m *Model) threadAgent(e *env, th *proto.ThreadView) *proto.AgentView {
	var first *proto.AgentView
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.ThreadID != th.ID || a.Lifecycle == model.LifecycleGone {
			continue
		}
		if a.Name == th.Name {
			return a
		}
		if first == nil && isAgent(*a) {
			first = a
		}
	}
	return first
}

// isShell says whether a window is a terminal rather than an agent: at a
// shell prompt, or running a profile with no command of its own. Its panel
// is a glance at the pane, since it writes no transcript.
func (m *Model) isShell(a *proto.AgentView) bool {
	if a.Lifecycle == model.LifecycleShell {
		return true
	}
	if a.Lifecycle != model.LifecycleLive {
		return false
	}
	if a.Profile != "" {
		p, known := m.cfg.Profiles[a.Profile]
		return known && len(p.Command) == 0
	}
	return a.Observation.Source != model.SourceHook
}

func (m *Model) selectedRef() proto.AgentRef {
	if a := m.target(); a != nil {
		return proto.AgentRef{Agent: a.ID}
	}
	return proto.AgentRef{}
}

// snap moves the cursor off non-selectable rows in direction dir.
func (m *Model) snap(dir int) {
	for m.cursor >= 0 && m.cursor < len(m.rows) && !m.rows[m.cursor].selectable() {
		m.cursor += dir
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
		for m.cursor >= 0 && !m.rows[m.cursor].selectable() {
			m.cursor--
		}
	}
	if m.cursor < 0 {
		m.cursor = 0
		for m.cursor < len(m.rows) && !m.rows[m.cursor].selectable() {
			m.cursor++
		}
	}
	if m.cursor >= len(m.rows) {
		m.cursor = -1 // nothing selectable: nothing selected
	}
}

func (m *Model) move(delta int) {
	if m.inPanel {
		m.panelMove(delta)
		return
	}
	if len(m.rows) == 0 {
		return
	}
	dir := 1
	if delta < 0 {
		dir = -1
	}
	m.cursor += delta
	m.cursor = max(0, min(len(m.rows)-1, m.cursor))
	m.snap(dir)
	m.afterMove()
}

func (m *Model) moveTo(i int) {
	m.inPanel = false
	if len(m.rows) == 0 {
		return
	}
	m.cursor = max(0, min(len(m.rows)-1, i))
	if i <= 0 {
		m.snap(1)
	} else {
		m.snap(-1)
	}
	m.afterMove()
}

// afterMove records what is selected so a rebuild can find it again.
func (m *Model) afterMove() {
	m.selKey = ""
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		r := m.rows[m.cursor]
		if r.agent != nil || r.thread != nil {
			m.selKey = rowKey(r)
		}
	}
}

// firstSelectable is the index of the first row the cursor can rest on, or -1.
func (m *Model) firstSelectable() int {
	for i, r := range m.rows {
		if r.selectable() {
			return i
		}
	}
	return -1
}

func (m *Model) selectID(id string) {
	for i, r := range m.rows {
		if r.agent != nil && r.agent.ID == id {
			m.cursor = i
			m.afterMove()
			return
		}
	}
}

// setFocus moves the keyboard between the list, the panel, and the prompt.
func (m *Model) setFocus(f focus) tea.Cmd {
	if f != focusPrompt && len(m.rows) == 0 {
		f = focusPrompt // with nothing listed there is only the prompt
	}
	m.focus = f
	if f == focusPrompt {
		return m.line.Focus()
	}
	if m.cursor < 0 {
		m.moveTo(0) // the list always has a row under the cursor
	}
	m.line.Blur()
	return nil
}

// Calls.

// call runs a supervisor method off the UI thread and flashes the outcome;
// an empty okf flashes nothing on success.
func (m *Model) call(e *env, method string, params, out any, okf string) tea.Cmd {
	name := "host"
	if e != nil {
		name = e.Name
	}
	c := m.dial(e)
	if c == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", name)} }
	}
	return func() tea.Msg {
		if err := c(method, params, out); err != nil {
			return errMsg{err}
		}
		if okf == "" {
			return nil
		}
		return flashMsg(okf)
	}
}

// focus hands this client to the target's real pane.
func (m *Model) focusAgent() tea.Cmd {
	a := m.target()
	e := m.env()
	if a == nil || e == nil {
		return nil
	}
	m.holdSettle() // the pane must not move out from under the attach
	m.lastFocused = a.ID
	c := m.dial(e)
	if c == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", e.Name)} }
	}
	id, ci, idx, ret := a.ID, e.client, e.idx, m.cfg.Tmux.ReturnKey
	return func() tea.Msg {
		var res proto.FocusResult
		if err := c("agent.focus", proto.FocusParams{AgentRef: proto.AgentRef{Agent: id}, Client: ci}, &res); err != nil {
			return errMsg{err}
		}
		if res.Switched {
			return flashMsg("in " + res.Target + "; prefix+" + ret + " comes back")
		}
		return execMsg{idx, res}
	}
}

// focusService hands this client to a service's window, which is its log,
// the way focusAgent does to an agent's pane.
func (m *Model) focusService(it *item) tea.Cmd {
	e := m.env()
	if e == nil || it.own.Window == "" {
		return nil
	}
	if it.managed {
		return func() tea.Msg {
			return errMsg{fmt.Errorf("%s's services live inside its container; f on an agent there attaches", it.wsName)}
		}
	}
	c := m.dial(e)
	if c == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", e.Name)} }
	}
	ws, win, ci, idx, ret := it.ws, it.own.Window, e.client, e.idx, m.cfg.Tmux.ReturnKey
	return func() tea.Msg {
		var res proto.FocusResult
		if err := c("agent.focus", proto.FocusParams{Workspace: ws, Window: win, Client: ci}, &res); err != nil {
			return errMsg{err}
		}
		if res.Switched {
			return flashMsg("in " + res.Target + "; prefix+" + ret + " comes back")
		}
		return execMsg{idx, res}
	}
}

// submitLine is Enter at the prompt. The line and the selection decide what
// it means: a line starting with ":" is a command; a folder or a git URL
// makes a workspace; text goes to the selected agent (or thread's agent);
// text with a workspace, or one of its rows, selected starts a thread there;
// anything else is an error that says what would work.
func (m *Model) submitLine() tea.Cmd {
	text := strings.TrimSpace(m.line.Value())
	if text == "" {
		return nil
	}
	m.line.SetValue("")
	if rest, ok := strings.CutPrefix(text, ":"); ok {
		rest = strings.TrimSpace(rest)
		// Review's two commands take the rest of the line.
		// :later plans a thread from the rest of the line.
		if rest == "messages" {
			return m.showMessages()
		}
		if verb, arg, _ := strings.Cut(rest, " "); verb == "later" {
			if strings.TrimSpace(arg) == "" {
				return func() tea.Msg { return errMsg{fmt.Errorf(":later needs the thread's prompt")} }
			}
			return m.startThread(strings.TrimSpace(arg), true)
		}
		if verb, arg, _ := strings.Cut(rest, " "); verb == "comment" || verb == "hold" {
			th := m.reviewThread()
			if th == nil {
				return func() tea.Msg { return errMsg{fmt.Errorf(":%s needs a thread selected", verb)} }
			}
			if verb == "hold" {
				return m.hold(m.env(), th, strings.TrimSpace(arg))
			}
			if strings.TrimSpace(arg) == "" {
				return m.openPrompt(promptComment)
			}
			return m.comment(m.env(), th, arg)
		}
		return m.openPalette(rest)
	}
	e := m.env()
	// A line to a thread in review is a comment on its diff: it marks the
	// diff seen, and may start with the file:line it is about.
	if th := m.reviewThread(); th != nil && th.Review && m.target() != nil {
		m.lastFocused = m.target().ID
		return m.comment(e, th, text)
	}
	if a := m.target(); a != nil {
		m.lastFocused = a.ID
		return m.call(e, "agent.send", proto.SendParams{AgentRef: proto.AgentRef{Agent: a.ID}, Text: text}, nil, "")
	}
	// No agent to talk to: what the line could make opens in the launcher
	// with it filled in, and nothing starts until the launcher says so.
	if isPath(text) || isGitURL(text) {
		return m.newWorkspaceLauncher(workspaceName(text), text)
	}
	if th := m.selectedThread(); th != nil {
		if th.Planned {
			return func() tea.Msg { return errMsg{fmt.Errorf("%s is planned; enter starts it", th.Name)} }
		}
		if ws := m.selectedWorkspace(); ws != nil && stopped(*ws) {
			return func() tea.Msg { return errMsg{fmt.Errorf("%s is stopped; enter on %s resumes it", ws.Name, th.Name)} }
		}
		if ok, why := actionNamed(m, "thread.launch").Enabled(m); !ok {
			return func() tea.Msg { return errMsg{fmt.Errorf("%s", why)} }
		}
		return m.newAgentLauncher(th, text)
	}
	if ok, why := m.canStartThread(); !ok {
		return func() tea.Msg { return errMsg{why} }
	}
	return m.newThreadLauncher(text)
}

// canStartThread says whether a thread can start in the workspace the
// prompt names, and why not.
func (m *Model) canStartThread() (bool, error) {
	e, wsID := m.promptWorkspace()
	ws := m.workspace(e, wsID)
	if ws == nil {
		if m.workspaceCount() == 0 {
			return false, fmt.Errorf("a folder or git URL makes a workspace; a thread needs one")
		}
		return false, fmt.Errorf("select a workspace to start a thread in it; a folder or git URL makes a new one")
	}
	if stopped(*ws) {
		return false, fmt.Errorf("%s is stopped; enter on its row starts it", ws.Name)
	}
	return true, nil
}

// startThread starts a thread with text as its first prompt in the
// workspace the prompt names, or with later plans it: the record and the
// prompt, started with enter when you are ready for it.
func (m *Model) startThread(text string, later bool) tea.Cmd {
	e, wsID := m.promptWorkspace()
	ws := m.workspace(e, wsID)
	if ws == nil {
		return func() tea.Msg {
			if m.workspaceCount() == 0 {
				return errMsg{fmt.Errorf("a folder or git URL makes a workspace; a thread needs one")}
			}
			return errMsg{fmt.Errorf("select a workspace to start a thread in it; a folder or git URL makes a new one")}
		}
	}
	if stopped(*ws) {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is stopped; enter on its row starts it", ws.Name)} }
	}
	if ws.ID == "main" {
		// main's folder is every checkout under ~/projects, so its thread
		// needs to know which one it is about. Any other workspace's thread
		// covers the whole folder.
		m.pendingText, m.pendingLater = text, later
		return m.openPrompt(promptThreadProject)
	}
	p := proto.ThreadNewParams{Workspace: wsID, Name: m.threadName(e, text), Message: text, Later: later}
	m.pendingThread = p.Name
	return m.call(e, "thread.new", p, nil, threadFlash(p))
}

// threadFlash is what the flash says once thread.new answers.
func threadFlash(p proto.ThreadNewParams) string {
	if p.Later {
		return "planned " + p.Name + "; enter starts it"
	}
	return "opened " + p.Name
}

// workspaceKind is "host" or "managed" for a workspace id, or "".
func (m *Model) workspaceKind(e *env, wsID string) string {
	if ws := m.workspace(e, wsID); ws != nil {
		return ws.Kind
	}
	return ""
}

// workspace finds a host's workspace by id.
func (m *Model) workspace(e *env, wsID string) *model.Workspace {
	if e == nil || wsID == "" {
		return nil
	}
	for i := range e.state.Workspaces {
		if e.state.Workspaces[i].ID == wsID {
			return &e.state.Workspaces[i]
		}
	}
	return nil
}

// selectedWorkspace is the workspace the row under the cursor belongs to.
func (m *Model) selectedWorkspace() *model.Workspace {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	r := m.rows[m.cursor]
	return m.workspace(r.env, m.rowWorkspace(r))
}

// workspaceCount is how many workspaces every host has between them.
func (m *Model) workspaceCount() int {
	n := 0
	for _, e := range m.envs {
		n += len(e.state.Workspaces)
	}
	return n
}

// stopped says whether a workspace has no session to work in: a host
// workspace whose session is gone, or a managed one whose container is.
func stopped(w model.Workspace) bool {
	if w.Kind == "managed" {
		return w.State == "stopped"
	}
	return !w.Running
}

// isPath says whether a line is a folder: absolute, or under ~.
func isPath(text string) bool {
	if strings.ContainsAny(text, " \t") {
		return false
	}
	return strings.HasPrefix(text, "/") || text == "~" || strings.HasPrefix(text, "~/")
}

// isGitURL says whether a line is a repository to clone: git@…, https://…,
// or anything ending in .git.
func isGitURL(text string) bool {
	if strings.ContainsAny(text, " \t") {
		return false
	}
	return strings.HasPrefix(text, "git@") || strings.HasPrefix(text, "https://") || strings.HasSuffix(text, ".git")
}

// workspaceName is the last path element of a folder or a repository URL,
// without .git: ~/work/egdir and git@github.com:nornscode/egdir.git both
// name egdir.
func workspaceName(text string) string {
	s := strings.TrimRight(text, "/")
	s = strings.TrimSuffix(s, ".git")
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// expandHome puts this machine's home in for ~ on a path bound for its own
// supervisor; a box's supervisor is sent the path as typed.
func expandHome(e *env, path string) string {
	if e == nil || e.Box != nil || !strings.HasPrefix(path, "~") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~"))
}

// newWorkspaceFrom makes a workspace from a line at the prompt, on the
// selected row's host, else this machine. A git URL is cloned into a folder
// named after the repository under [paths] work. A folder is the workspace
// itself, unless it is a checkout on this machine, which is linked into a
// new folder of its name instead: a workspace is never itself a repository.
func (m *Model) newWorkspaceFrom(e *env, text, name string) tea.Cmd {
	p := proto.WorkspaceNewParams{Name: name}
	switch {
	case isGitURL(text):
		p.Repos = []string{text}
	default:
		dir := expandHome(e, text)
		if e != nil && e.Box == nil {
			if st, err := os.Stat(filepath.Join(dir, ".git")); err == nil && st.IsDir() {
				p.Repos = []string{dir}
				break
			}
		}
		p.Dir = dir
	}
	if p.Name == "" {
		return func() tea.Msg { return errMsg{fmt.Errorf("cannot name a workspace from %q", text)} }
	}
	return m.call(e, "workspace.new", p, nil, "workspace "+p.Name+" open")
}

// startWorkspace opens the selected workspace's session again.
func (m *Model) startWorkspace() tea.Cmd {
	ws := m.selectedWorkspace()
	if ws == nil {
		return nil
	}
	return m.call(m.env(), "workspace.start", proto.WorkspaceRef{Workspace: ws.ID}, nil, ws.Name+" started")
}

// threadPR pushes the selected thread's branch and opens its draft pull
// requests; the row shows ↗ once the thread changes.
func (m *Model) threadPR() tea.Cmd {
	th := m.selectedThread()
	if th == nil {
		return nil
	}
	c := m.dial(m.env())
	if c == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", m.env().Name)} }
	}
	m.setFlash(th.Name + ": pushing and opening pull requests")
	name, id := th.Name, th.ID
	return func() tea.Msg {
		var v proto.ThreadView
		if err := c("thread.pr", proto.ThreadPRParams{ThreadRef: proto.ThreadRef{Thread: id}}, &v); err != nil {
			return errMsg{err}
		}
		var urls []string
		for _, pr := range v.PRs {
			urls = append(urls, pr.URL)
		}
		return flashMsg(name + " ↗ " + strings.Join(urls, "  "))
	}
}

// serveThread gives the selected thread its own copy of every service its
// worktrees hold; the rows appear under it as they start.
func (m *Model) serveThread() tea.Cmd {
	th := m.selectedThread()
	if th == nil {
		return nil
	}
	c := m.dial(m.env())
	if c == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", m.env().Name)} }
	}
	m.setFlash(th.Name + ": starting its own services")
	name, id := th.Name, th.ID
	return func() tea.Msg {
		var w model.Workspace
		if err := c("thread.serve", proto.ThreadServeParams{ThreadRef: proto.ThreadRef{Thread: id}, Wait: -1}, &w); err != nil {
			return errMsg{err}
		}
		var ports []string
		for _, s := range w.Services {
			if s.ThreadID == id {
				ports = append(ports, fmt.Sprintf("%s :%d", s.Component, s.Port))
			}
		}
		return flashMsg(name + " serves " + strings.Join(ports, ", "))
	}
}

// resumeThread starts the selected thread's workspace if it is stopped and
// continues its agent's conversation in a new window.
func (m *Model) resumeThread() tea.Cmd {
	th := m.selectedThread()
	if th == nil {
		return nil
	}
	m.pendingThread = th.Name
	if th.Planned {
		return m.call(m.env(), "thread.start", proto.ThreadStartParams{ThreadRef: proto.ThreadRef{Thread: th.ID}}, nil, "started "+th.Name)
	}
	return m.call(m.env(), "thread.resume", proto.ThreadResumeParams{ThreadRef: proto.ThreadRef{Thread: th.ID}}, nil, th.Name+" resumed")
}

// guessProject is the project to offer for a new thread on main: the one
// the last focused window of that workspace lives in, when it is a checkout
// under [paths] projects.
func (m *Model) guessProject(e *env, wsID string) string {
	if e == nil || m.lastFocused == "" {
		return ""
	}
	root := filepath.Clean(m.cfg.Paths.Projects) + string(filepath.Separator)
	for _, a := range e.state.Agents {
		if a.ID != m.lastFocused || a.WorkspaceID != wsID || !strings.HasPrefix(a.Dir, root) {
			continue
		}
		rest := strings.TrimPrefix(a.Dir, root)
		if i := strings.IndexByte(rest, filepath.Separator); i >= 0 {
			rest = rest[:i]
		}
		return rest
	}
	return ""
}

// threadName derives a thread's name from its first prompt: the first three
// words, lowercased, letters and digits only, dashed; a number is added
// when the host already has a thread of that name.
func (m *Model) threadName(e *env, text string) string {
	base := deriveName(text)
	taken := map[string]bool{}
	if e != nil {
		for _, th := range e.state.Threads {
			if th.Open() {
				taken[th.Name] = true
			}
		}
	}
	name := base
	for n := 2; taken[name]; n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	return name
}

func deriveName(text string) string {
	var words []string
	for _, w := range strings.Fields(strings.ToLower(text)) {
		var b strings.Builder
		for _, r := range w {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			}
		}
		if b.Len() > 0 {
			words = append(words, b.String())
		}
		if len(words) == 3 {
			break
		}
	}
	if len(words) == 0 {
		return "thread"
	}
	return strings.Join(words, "-")
}

// answerKey answers an open permission ask on the target: the digits as
// Claude numbers its options, y and n for the first and last.
func (m *Model) answerKey(k string) (tea.Cmd, bool) {
	a := m.target()
	if a == nil || a.Ask == nil || a.Ask.Kind != "permission" {
		return nil, false
	}
	ans := map[string]string{"1": "1", "2": "2", "3": "3", "y": "1", "n": "3"}[k]
	if ans == "" {
		return nil, false
	}
	return m.call(m.env(), "agent.send", proto.SendParams{AgentRef: proto.AgentRef{Agent: a.ID}, Text: ans}, nil, "answered "+a.Name), true
}

// enter is Enter on a row: fold a heading, attach to a shell or to an agent
// whose question is answered in its pane, otherwise type to the agent.
func (m *Model) enter() tea.Cmd {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	r := m.rows[m.cursor]
	switch {
	case r.group != "":
		return m.toggleEnv()
	case r.envHeader:
		return nil // Tab and z fold; Enter on a host does nothing
	case r.wsID != "":
		if ws := m.workspace(r.env, r.wsID); ws != nil && stopped(*ws) {
			return m.startWorkspace()
		}
		return m.toggleEnv()
	}
	if r.item != nil && r.item.kind == "service" {
		return m.focusService(r.item)
	}
	if r.item != nil && r.item.fold != "" {
		if m.opened == nil {
			m.opened = map[string]bool{}
		}
		m.opened[r.item.fold] = !m.opened[r.item.fold]
		m.rebuild()
		return nil
	}
	a := m.target()
	if a == nil {
		if r.thread != nil {
			if !r.thread.Planned && m.threadHasWindows(r.env, r.thread) {
				return m.setFocus(focusPrompt) // its shell is up and no agent: a line launches one
			}
			return m.resumeThread() // no window speaks for it: start its workspace if need be and continue its conversation
		}
		return nil
	}
	// The desk is the only way to look at an agent. The pane is normally
	// there already, having followed the cursor, and the keys just move to
	// it. Where it cannot come (outside tmux, inside this machine's
	// container), attach is the handoff.
	if ok, _ := m.deskable(a); ok {
		m.holdSettle()
		return m.bring(a, pullHow{keys: true, replace: !m.atDesk(a)})
	}
	return m.attachOrExplain()
}

// attachOrExplain is the handoff when a pane cannot come onto the desk.
// On a desk whose own supervisor is away for a moment, taking the whole
// screen would be a surprise: say so, and the next Enter tries again.
func (m *Model) attachOrExplain() tea.Cmd {
	if d := m.deskEnv(); d != nil && m.dial(d) == nil {
		return func() tea.Msg {
			return errMsg{fmt.Errorf("the desk's supervisor is unreachable; it restarts on its own, try again in a moment")}
		}
	}
	return m.focusAgent()
}

// deskable says whether an agent can be pulled onto this desk: eg runs
// inside tmux on this machine with its supervisor, and the agent has a
// pane, here in a host workspace or on a box, where it comes as the ssh
// attach f runs. The reason is for the palette when it cannot.
func (m *Model) deskable(a *proto.AgentView) (bool, string) {
	e := m.env()
	if e == nil || a == nil {
		return false, "no agent selected"
	}
	d := m.deskEnv()
	if d == nil {
		return false, "the desk is eg's own tmux window; run eg inside tmux"
	}
	if a.Lifecycle == model.LifecycleGone || a.Lifecycle == model.LifecycleUnknown {
		return false, a.Name + " has no pane"
	}
	if e.Box != nil {
		if m.dial(d) == nil {
			return false, "the desk needs eg's supervisor on this machine; it is unreachable"
		}
		return true, ""
	}
	if m.workspaceKind(e, a.WorkspaceID) == "managed" {
		return false, a.Name + " lives inside a container; f attaches to it"
	}
	if a.PaneID == "" {
		return false, a.Name + " has no pane"
	}
	return true, ""
}

// deskEnv is this machine's host when eg runs inside tmux here: the one
// whose supervisor keeps the desk.
func (m *Model) deskEnv() *env {
	for _, e := range m.envs {
		if e.Box == nil && e.client.Overview != "" {
			return e
		}
	}
	return nil
}

// pull brings the agent's pane onto the desk beside what is there; with
// keys, the keys go with it.
func (m *Model) pull(a *proto.AgentView, keys bool) tea.Cmd {
	return m.bring(a, pullHow{keys: keys})
}

// remoteKey names a box agent on the desk.
func remoteKey(host, agent string) string { return host + "/" + agent }

// pullRemote puts a box's agent on the desk: the box hands out a viewer
// session as it does for f, and this machine's supervisor opens a desk pane
// running the ssh attach to it.
func (m *Model) pullRemote(e *env, a *proto.AgentView, how pullHow, flash string) tea.Cmd {
	d := m.deskEnv()
	boxc, local := m.dial(e), m.dial(d)
	if boxc == nil || local == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", e.Name)} }
	}
	if have, ok := m.remoteDesk[remoteKey(e.Name, a.ID)]; ok {
		// Already on the desk: at most the keys move to it.
		if !how.keys {
			if how.replace {
				return m.dropFollowing(a.ID)
			}
			return nil
		}
		ci := d.client
		return func() tea.Msg {
			r := have
			r.Argv = []string{"true"} // not run: the pane is found first
			if err := local("desk.pull", proto.DeskParams{Client: ci, Select: true, Remote: &r}, nil); err != nil {
				return errMsg{err}
			}
			return flashMsg(flash)
		}
	}
	if t := m.coming[a.ID]; t != nil {
		t.keys = t.keys || how.keys // it is on its way; the keys meet it there
		return nil
	}
	t := &comingPull{}
	if m.coming == nil {
		m.coming = map[string]*comingPull{}
	}
	m.coming[a.ID] = t
	box, id, name, ci := e.Box, a.ID, a.Name, d.client
	return func() tea.Msg {
		failed := func(err error) tea.Msg { return pullFailed{agent: id, pull: t, follow: how.follow, err: err} }
		var res proto.FocusResult
		if err := boxc("agent.focus", proto.FocusParams{AgentRef: proto.AgentRef{Agent: id}, Bare: true, Follow: how.follow}, &res); err != nil {
			return failed(err)
		}
		if len(res.Argv) == 0 || res.Session == "" {
			return failed(fmt.Errorf("%s handed out no attach for %s", e.Name, name))
		}
		if t.cancelled.Load() { // the cursor moved on while the box answered
			_ = boxc("focus.release", proto.ReleaseParams{Session: res.Session}, nil)
			return failed(nil)
		}
		r := proto.DeskRemote{Host: e.Name, Agent: id, Name: name, Session: res.Session, Argv: box.Wrap(res.Argv)}
		var dr proto.DeskResult
		sent := r
		if err := local("desk.pull", proto.DeskParams{Client: ci, Select: how.keys, Follow: how.follow, Remote: &sent, Replace: how.room}, &dr); err != nil {
			_ = boxc("focus.release", proto.ReleaseParams{Session: res.Session}, nil)
			return failed(err)
		}
		if dr.Session != "" { // it was already on the desk; the new viewer is spare
			_ = boxc("focus.release", proto.ReleaseParams{Session: dr.Session}, nil)
			r.Session = ""
		}
		r.Argv = nil
		return remotePulled{r: r, flash: flash, pull: t, how: how}
	}
}

// releaseRemote closes a box agent's desk pane and drops its viewer on the box.
func (m *Model) releaseRemote(e *env, a *proto.AgentView) tea.Cmd {
	return m.releaseBox(e.Name, a.ID, a.Name+" is off the desk", false)
}

// releaseBox closes the pane of a box's agent by its host and id; a
// following one goes quietly and spreads what stays. okf is the flash.
func (m *Model) releaseBox(host, id, okf string, follow bool) tea.Cmd {
	d := m.deskEnv()
	if d == nil {
		return nil
	}
	var e *env
	for _, x := range m.envs {
		if x.Name == host {
			e = x
		}
	}
	boxc, local := m.dial(e), m.dial(d)
	if local == nil {
		if follow {
			return nil
		}
		return func() tea.Msg { return errMsg{fmt.Errorf("this machine's supervisor is unreachable")} }
	}
	delete(m.remoteDesk, remoteKey(host, id))
	ci := d.client
	return func() tea.Msg {
		var dr proto.DeskResult
		if err := local("desk.release", proto.DeskParams{Client: ci, Remote: &proto.DeskRemote{Host: host, Agent: id}, Follow: follow}, &dr); err != nil {
			if follow {
				return nil
			}
			return errMsg{err}
		}
		if boxc != nil && dr.Session != "" {
			_ = boxc("focus.release", proto.ReleaseParams{Session: dr.Session}, nil)
		}
		if okf == "" {
			return nil
		}
		return flashMsg(okf)
	}
}

// syncRemoteDesk asks what the desk still holds from boxes, while it holds
// anything: an ssh that ended closed its pane, and its viewer goes too.
func (m *Model) syncRemoteDesk() tea.Cmd {
	d := m.deskEnv()
	if len(m.remoteDesk) == 0 || d == nil {
		return nil
	}
	local := m.dial(d)
	if local == nil {
		return nil
	}
	ci := d.client
	return func() tea.Msg {
		var res proto.DeskListResult
		if err := local("desk.list", proto.DeskClearParams{Client: ci}, &res); err != nil {
			return nil
		}
		return deskListMsg(res)
	}
}

// onDesk says whether anything is on this machine's desk.
func (m *Model) onDesk() bool {
	if len(m.remoteDesk) > 0 {
		return true
	}
	for _, e := range m.envs {
		if e.Box != nil {
			continue
		}
		for _, a := range e.state.Agents {
			if a.Desk != "" && a.Lifecycle != model.LifecycleGone {
				return true
			}
		}
	}
	return false
}

// atDesk says whether the agent is on the desk: its own pane, or a box's attach to it.
func (m *Model) atDesk(a *proto.AgentView) bool {
	if a.Desk != "" {
		return true
	}
	for _, r := range m.remoteDesk {
		if r.Agent == a.ID {
			return true
		}
	}
	return false
}

// closeThread asks before closing the selected thread.
func (m *Model) closeThread() tea.Cmd {
	th := m.selectedThread()
	if th == nil {
		return nil
	}
	return m.openPrompt(promptCloseThread)
}

// promptWorkspace is the workspace a new window or thread goes in, with its
// host: the one under the cursor (on a host's row, its only workspace), else
// with nothing selected the only workspace there is. "" when none decides it.
func (m *Model) promptWorkspace() (*env, string) {
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		r := m.rows[m.cursor]
		if ws := m.rowWorkspace(r); ws != "" {
			return r.env, ws
		}
		if r.envHeader && len(r.env.state.Workspaces) == 1 {
			return r.env, r.env.state.Workspaces[0].ID
		}
		return r.env, ""
	}
	var only *env
	id := ""
	for _, e := range m.envs {
		for _, w := range e.state.Workspaces {
			only, id = e, w.ID
		}
	}
	if m.workspaceCount() == 1 {
		return only, id
	}
	return m.env(), ""
}

func (m *Model) promptWorkspaceName() string {
	e, id := m.promptWorkspace()
	if ws := m.workspace(e, id); ws != nil {
		return ws.Name
	}
	return id
}

// shellPlace is where c opens a shell: the selected thread's worktree (on
// a thread's row or one of its windows), else the folder of the workspace
// a new window would go in. where names it for the flash.
func (m *Model) shellPlace() (e *env, ws, dir, where, thread string) {
	if th := m.reviewThread(); th != nil && !th.Planned && th.Dir != "" {
		return m.env(), th.WorkspaceID, th.Dir, th.Name, th.Name
	}
	e, ws = m.promptWorkspace()
	if w := m.workspace(e, ws); w != nil {
		return e, ws, w.Location, w.Name, ""
	}
	return e, ws, "", ws, ""
}

// newShell opens a shell, asking nothing: in the selected thread, a second
// one beside the thread's own, <thread>/shell-2 (the row reads shell 2);
// else in the selected workspace, named shell. A name in use gets the next
// number.
func (m *Model) newShell() tea.Cmd {
	e, ws, dir, where, thread := m.shellPlace()
	if e == nil || ws == "" {
		return nil
	}
	taken := map[string]bool{}
	for _, a := range e.state.Agents {
		if a.WorkspaceID == ws && a.Lifecycle != model.LifecycleGone {
			taken[a.Name] = true
		}
	}
	c := m.dial(e)
	if c == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", e.Name)} }
	}
	return func() tea.Msg {
		// A name the list does not show can still be in use (eg's own window, say):
		// the supervisor refuses it, and the next number is tried.
		for n := 1; n <= 20; n++ {
			name := "shell"
			switch {
			case thread != "" && n == 1:
				continue // <thread>/shell is the thread's own, which t opens
			case thread != "":
				name = fmt.Sprintf("%s/shell-%d", thread, n)
			case n > 1:
				name = fmt.Sprintf("shell%d", n)
			}
			if taken[name] {
				continue
			}
			err := c("agent.launch", proto.LaunchParams{Name: name, Workspace: ws, Profile: "shell", Dir: dir}, nil)
			if err == nil {
				return flashMsg("opened " + name + " in " + where)
			}
			if !strings.Contains(err.Error(), "already") {
				return errMsg{err}
			}
		}
		return errMsg{fmt.Errorf("no free shell name")}
	}
}

// threadShell opens the selected thread's shell if need be; once it is
// there, it comes onto the desk with the keys in it (shellOpened).
func (m *Model) threadShell() tea.Cmd {
	th := m.selectedThread()
	if th == nil || m.enterShell() {
		return nil
	}
	e := m.env()
	c := m.dial(e)
	if c == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s is unreachable", e.Name)} }
	}
	return func() tea.Msg {
		var a proto.AgentView
		if err := c("thread.shell", proto.ThreadShellParams{ThreadRef: proto.ThreadRef{Thread: th.ID}}, &a); err != nil {
			return errMsg{err}
		}
		return shellOpened{env: e.idx, agent: a}
	}
}

// shellOpened puts the keys in a thread's shell: pulled onto the desk
// where it can be, else attached.
func (m *Model) shellOpened(msg shellOpened) tea.Cmd {
	if msg.env < 0 || msg.env >= len(m.envs) {
		return nil
	}
	e := m.envs[msg.env]
	m.applyEvent(e, proto.Event{Type: "agent.changed", Agent: &msg.agent})
	m.rebuild()
	m.selectID(msg.agent.ID)
	a := m.selected()
	if a == nil || a.ID != msg.agent.ID {
		// Its row is folded among the thread's shells: the cursor stays,
		// and the pane still comes.
		a = &msg.agent
	}
	if ok, _ := m.deskable(a); ok {
		return m.pull(a, true)
	}
	if m.selected() != nil && m.selected().ID == a.ID {
		return m.attachOrExplain()
	}
	return func() tea.Msg { return flashMsg(a.Name + " is open; f on its row attaches") }
}

// moveWindow swaps the selected window with its neighbour d places along.
func (m *Model) moveWindow(d int) tea.Cmd {
	a := m.selected()
	if a == nil {
		return nil
	}
	return m.call(m.env(), "window.move", proto.MoveParams{AgentRef: proto.AgentRef{Agent: a.ID}, Delta: d}, nil, "")
}

// rowWorkspace is the workspace a row belongs to, or "" for a host header.
func (m *Model) rowWorkspace(r row) string {
	switch {
	case r.wsID != "":
		return r.wsID
	case r.thread != nil:
		return r.thread.WorkspaceID
	case r.agent != nil:
		return r.agent.WorkspaceID
	case r.item != nil:
		return r.item.ws
	}
	return ""
}

// foldAll folds every host and workspace except the path to the row
// under the cursor, which stays open as a breadcrumb; when nothing else is
// open it unfolds everything instead (org-mode's global cycle).
func (m *Model) foldAll() tea.Cmd {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	r := m.rows[m.cursor]
	keepEnv, keepWS := r.env, m.rowWorkspace(r)
	if m.folded == nil {
		m.folded = map[string]bool{}
	}
	open := false
	for _, e := range m.envs {
		if !e.collapsed && e != keepEnv {
			open = true
		}
		for _, ws := range e.state.Workspaces {
			if !m.folded[e.Name+"/"+ws.ID] && !(e == keepEnv && ws.ID == keepWS) {
				open = true
			}
		}
	}
	for _, e := range m.envs {
		e.collapsed = open && e != keepEnv
		for _, ws := range e.state.Workspaces {
			m.folded[e.Name+"/"+ws.ID] = open && !(e == keepEnv && ws.ID == keepWS)
		}
	}
	key := rowKey(r)
	m.selKey = ""
	m.rebuild()
	for i, row := range m.rows {
		if rowKey(row) == key {
			m.cursor = i
		}
	}
	m.snap(-1)
	m.afterMove()
	return nil
}

// pickEnv jumps to host n, unfolds it, and folds the others when it
// was the only one asked for (press the same digit again to see all).
func (m *Model) pickEnv(n int) tea.Cmd {
	if n >= len(m.envs) {
		return nil
	}
	target := m.envs[n]
	alreadySolo := !target.collapsed
	for _, e := range m.envs {
		if e != target && !e.collapsed {
			alreadySolo = false
		}
	}
	for _, e := range m.envs {
		if alreadySolo {
			e.collapsed = false // a second press shows everything again
		} else {
			e.collapsed = e != target // show this one alone
		}
	}
	m.selKey = ""
	m.rebuild()
	for i, r := range m.rows {
		if r.envHeader && r.env == target {
			m.cursor = i
			m.snap(1)
			m.afterMove()
			break
		}
	}
	return nil
}

// wsFolded says whether a workspace's rows are hidden under its heading. A
// stopped workspace starts folded: one dim row until someone opens it.
func (m *Model) wsFolded(e *env, wsID string) bool {
	if v, ok := m.folded[e.Name+"/"+wsID]; ok {
		return v
	}
	ws := m.workspace(e, wsID)
	return ws != nil && stopped(*ws)
}

// foldKey is what a row folds: a workspace or a thread.
func (m *Model) foldKey(r row) string {
	switch {
	case r.wsID != "":
		return r.env.Name + "/" + r.wsID
	case r.thread != nil:
		return r.env.Name + "/th:" + r.thread.ID
	}
	return ""
}

// toggleEnv folds or unfolds the host, workspace, or thread under
// the cursor; on a window, the thread or workspace it is in.
func (m *Model) toggleEnv() tea.Cmd {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	r := m.rows[m.cursor]
	if m.folded == nil {
		m.folded = map[string]bool{}
	}
	switch {
	case r.group != "":
		m.toggleGroup(r.group)
	case r.thread != nil && m.byState:
		return nil // a card does not open; its windows are the right panel's
	case r.envHeader:
		r.env.collapsed = !r.env.collapsed
	case r.wsID != "":
		m.folded[m.foldKey(r)] = !m.wsFolded(r.env, r.wsID)
	case r.thread != nil:
		key := m.foldKey(r)
		m.folded[key] = !m.folded[key]
	default:
		// On a window's row: fold what holds it and land on that header.
		var key string
		var find func(row) bool
		if r.agent != nil && r.indent {
			key = r.env.Name + "/th:" + r.agent.ThreadID
			find = func(x row) bool { return x.thread != nil && x.thread.ID == r.agent.ThreadID && x.env == r.env }
		} else {
			ws := m.rowWorkspace(r)
			if r.env == nil || ws == "" {
				return nil
			}
			key = r.env.Name + "/" + ws
			find = func(x row) bool { return x.wsID == ws && x.env == r.env }
		}
		m.folded[key] = true
		m.selKey = ""
		m.rebuild()
		for i, x := range m.rows {
			if find(x) {
				m.cursor = i
			}
		}
		m.snap(-1)
		m.afterMove()
		return nil
	}
	m.selKey = ""
	cur := m.cursor
	m.rebuild()
	m.cursor = min(cur, len(m.rows)-1)
	m.snap(-1)
	m.afterMove()
	return nil
}

func (m *Model) quit() tea.Cmd { m.closeTunnels(); return tea.Quit }

// Update.

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	mm, cmd := m.update(msg)
	if m.inPanel && m.panelSelected() == nil {
		m.inPanel = false // its thread left the cursor, or its window went
	}
	m.writePanel()
	shell := m.syncShell()
	m.writeDrawer()
	return mm, tea.Batch(cmd, shell, m.maybeStat(), m.maybePing())
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case statMsg:
		m.gotStat(msg)
		return m, nil
	case panelOpened:
		return m, m.panelOpened(msg)
	case drawerOpened:
		return m, m.drawerOpened(msg)
	case shellShown:
		return m, m.shellShown(msg)
	case pingTick:
		return m, m.pinged()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.line.SetWidth(max(10, m.width-4))
		m.input.SetWidth(max(10, m.width-6))
		var panel tea.Cmd
		if pane, resize, width := m.panelPane, m.resizePane, m.panelW(); pane != "" && resize != nil {
			panel = func() tea.Msg { _ = resize(pane, width); return nil }
		}
		return m, tea.Batch(m.keepDeskWidth(), panel, m.refitDrawer(), m.ensureSides())
	case stateMsg:
		if msg.env < len(m.envs) {
			m.envs[msg.env].state = msg.st
			m.envs[msg.env].Err = ""
		}
		m.rebuild()
		return m, m.askStage()
	case stagedMsg:
		cmd := m.staged(msg)
		return m, tea.Batch(cmd, m.ensureSides())
	case eventMsg:
		if msg.env >= len(m.envs) {
			return m, nil
		}
		e, ev := m.envs[msg.env], msg.ev
		switch ev.Type {
		case "extras":
			if ev.Extras != nil && !extrasEqual(e.state.Extras, ev.Extras) {
				e.state.Extras = ev.Extras
				m.rebuild()
			}
			return m, m.listenEnv(e)
		case "transcript":
			return m, m.listenEnv(e) // eg log reads conversations; the TUI does not
		}
		before := m.onDesk()
		m.applyEvent(e, ev)
		if ev.Type == "resync" {
			return m, tea.Batch(m.reloadEnv(e, false), m.listenEnv(e))
		}
		return m, tea.Batch(m.listenEnv(e), m.deskChanged(before))
	case disconnect:
		if msg.env >= len(m.envs) {
			return m, nil
		}
		e := m.envs[msg.env]
		e.Err = "connection lost; reconnecting"
		m.rebuild()
		m.setFlash(e.Name + ": connection lost; reconnecting")
		if e.Redial == nil {
			return m, nil
		}
		redial, idx := e.Redial, e.idx
		return m, func() tea.Msg {
			c, err := redial()
			return redialed{idx, c, err}
		}
	case redialNow:
		if msg.env >= len(m.envs) {
			return m, nil
		}
		e := m.envs[msg.env]
		if e.Client != nil || e.Redial == nil {
			return m, nil
		}
		redial, idx := e.Redial, e.idx
		return m, func() tea.Msg {
			c, err := redial()
			return redialed{idx, c, err}
		}
	case redialed:
		if msg.env >= len(m.envs) {
			return m, nil
		}
		e := m.envs[msg.env]
		if msg.err != nil {
			e.Err = "unreachable: " + msg.err.Error()
			m.rebuild() // the row carries the reason
			idx := e.idx
			return m, tea.Tick(5*time.Second, func(time.Time) tea.Msg { return redialNow{idx} })
		}
		word := "reconnected"
		if e.Err == "connecting" {
			word = "connected"
		}
		e.Client, e.Err = msg.c, ""
		m.setFlash(e.Name + ": " + word)
		return m, tea.Batch(m.reloadEnv(e, false), m.listenEnv(e))
	case tea.MouseClickMsg:
		return m.settling(func() (tea.Model, tea.Cmd) { return m.click(msg.Mouse()) })
	case tea.PasteMsg:
		if m.popupDir != "" {
			appendAhead(m.popupDir, strings.ReplaceAll(msg.Content, "\n", " "))
			return m, nil
		}
		if m.mode == modeNav && m.focus == focusPrompt {
			m.line.SetValue(m.line.Value() + strings.ReplaceAll(msg.Content, "\n", " "))
			m.line.CursorEnd()
			if m.lineOutgrown() {
				return m, m.openEditor()
			}
		}
		return m, nil
	case flashMsg:
		m.setFlash(string(msg))
		return m, nil
	case helpFallback:
		m.mode = modeHelp
		return m, nil
	case popupDone:
		return m, m.popupClosed(msg)
	case shellOpened:
		return m, m.shellOpened(msg)
	case tunnelMsg:
		return m, m.tunnelOpened(msg)
	case errMsg:
		m.fail(msg.err.Error())
		return m, nil
	case tickMsg:
		m.reapTunnels()
		return m, tea.Batch(tick(), m.syncRemoteDesk())
	case remotePulled:
		return m, m.remoteArrived(msg)
	case deskPulled:
		if msg.flash != "" {
			m.setFlash(msg.flash)
		}
		if msg.how.replace {
			return m, m.replaced(msg.agent, msg.how)
		}
		return m, nil
	case pullFailed:
		m.pullEnded(msg)
		return m, nil
	case settleMsg:
		if int(msg) != m.settleSeq {
			return m, nil
		}
		return m, m.follow()
	case deskListMsg:
		return m, m.adoptRemoteDesk(msg.Remote)
	case execMsg:
		res := msg.res
		if len(res.Argv) == 0 || msg.env >= len(m.envs) {
			return m, nil
		}
		e := m.envs[msg.env]
		argv := res.Argv
		if e.Box != nil {
			argv = e.Box.Wrap(argv)
			e.Box.SetLastFocus(res.Session)
		}
		cmd := &attachCmd{Cmd: exec.Command(argv[0], argv[1:]...), key: m.attachKey()}
		return m, tea.Exec(cmd, func(err error) tea.Msg { return execDone{msg.env, res.Session} })
	case execDone:
		if msg.env >= len(m.envs) {
			return m, nil
		}
		e := m.envs[msg.env]
		if e.Box != nil {
			e.Box.SetLastFocus("")
		}
		if msg.session != "" && e.Client != nil {
			c := e.Client
			return m, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = c.Call(ctx, "focus.release", proto.ReleaseParams{Session: msg.session}, nil)
				return flashMsg("back")
			}
		}
		return m, nil
	case tea.KeyPressMsg:
		m.errText = "" // held until a key, which still does what it does
		if m.popupDir != "" {
			appendAhead(m.popupDir, msg.Text)
			return m, nil
		}
		return m.settling(func() (tea.Model, tea.Cmd) { return m.key(msg) })
	}
	return m, nil
}

// adoptRemoteDesk keeps the box agents the desk really holds: one whose
// ssh ended has no pane, and its viewer is released on its box.
func (m *Model) adoptRemoteDesk(on []proto.DeskRemote) tea.Cmd {
	here := map[string]proto.DeskRemote{}
	for _, r := range on {
		here[remoteKey(r.Host, r.Agent)] = r
	}
	var cmds []tea.Cmd
	for key, r := range m.remoteDesk {
		if now, ok := here[key]; ok {
			r.Pane = now.Pane
			m.remoteDesk[key] = r
			continue
		}
		delete(m.remoteDesk, key)
		for _, e := range m.envs {
			if e.Name == r.Host {
				cmds = append(cmds, m.call(e, "focus.release", proto.ReleaseParams{Session: r.Session}, nil, ""))
			}
		}
	}
	m.prunePins()
	return tea.Batch(cmds...)
}

func (m *Model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch m.mode {
	case modeHelp:
		if k == "esc" || k == "q" || k == "?" {
			m.mode = modeNav
		}
		return m, nil
	case modeFilter:
		switch k {
		case "esc":
			m.filter, m.mode = "", modeNav
			m.rebuild()
			return m, nil
		case "enter":
			m.mode = modeNav
			return m, nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.filter = m.input.Value()
		m.rebuild()
		return m, cmd
	case modePalette:
		switch k {
		case "esc":
			m.mode, m.choices, m.launch = modeNav, nil, nil
			return m, nil
		case "down", "ctrl+n", "tab":
			if m.paletteIdx < len(m.palette)-1 {
				m.paletteIdx++
			}
			return m, nil
		case "up", "ctrl+p", "shift+tab":
			if m.paletteIdx > 0 {
				m.paletteIdx--
			}
			return m, nil
		case "enter":
			if m.paletteIdx < len(m.palette) {
				a := m.palette[m.paletteIdx]
				m.mode, m.choices = modeNav, nil
				return m, m.runAction(a)
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.palette = m.paletteItems(m.input.Value())
		m.paletteIdx = 0
		return m, cmd
	case modePrompt:
		switch k {
		case "esc":
			m.mode, m.launch = modeNav, nil
			return m, nil
		case "enter":
			m.mode = modeNav
			return m, m.submitPrompt(m.input.Value())
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	if m.focus == focusPrompt {
		return m.promptKey(msg)
	}
	// An open permission ask takes the answer keys first.
	if cmd, ok := m.answerKey(k); ok {
		return m, cmd
	}
	// A digit picks a host: 1 is the first group, and so on.
	if len(k) == 1 && k[0] >= '1' && k[0] <= '9' && m.pendingKey == "" {
		return m, m.pickEnv(int(k[0] - '1'))
	}
	// Two-key chords ("g g") wait for their second key.
	if m.pendingKey != "" {
		k = m.pendingKey + " " + k
		m.pendingKey = ""
	} else {
		for bound := range m.keys {
			if strings.HasPrefix(bound, k+" ") {
				m.pendingKey = k
				return m, nil
			}
		}
	}
	ids, ok := m.keys[k]
	if !ok {
		if strings.HasPrefix(k, "alt+") {
			// Escape then a key, faster than the terminal distinguishes: treat as the key.
			return m.key(tea.KeyPressMsg{Code: msg.Code, Text: strings.TrimPrefix(k, "alt+")})
		}
		return m, nil
	}
	id := m.keyAction(ids)
	for _, a := range m.actions() {
		if a.ID == id {
			return m, m.runAction(a)
		}
	}
	return m, nil
}

// keyAction is the action a key's bindings mean on the selected row: a
// shared key is the first of its actions that is for this row.
func (m *Model) keyAction(ids []string) string {
	for _, cand := range ids {
		if rows := actionRows[cand]; rows == nil || rows(m) {
			return cand
		}
	}
	return ids[len(ids)-1]
}

// runAction runs an action, or says in the error block why it does not apply.
func (m *Model) runAction(a Action) tea.Cmd {
	if ok, why := a.Enabled(m); !ok {
		m.fail(shortTitle(a.Title) + ": " + why)
		return nil
	}
	return a.Run(m)
}

// actionRows says which rows an action that shares its key is for; an
// action not listed is for any row.
var actionRows = map[string]func(m *Model) bool{
	"service.tunnel": func(m *Model) bool { return m.selectedItem() != nil },
}

// promptKey is a key while the prompt has focus: text, with a few keys
// kept for the screen. Up and down move the selection without leaving the
// line, so the next line can go to another agent.
func (m *Model) promptKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch k {
	case "ctrl+c":
		return m, tea.Quit
	case "ctrl+p":
		return m, m.openPalette("")
	case "esc":
		if m.line.Value() != "" {
			m.line.SetValue("")
			return m, nil
		}
		return m, m.setFocus(focusList)
	case "enter":
		return m, m.submitLine()
	case "up", "down":
		// Up above the first row selects nothing, so a line can start a
		// thread in the only workspace even when every row is a thread.
		switch {
		case k == "down" && m.cursor < 0:
			m.moveTo(0)
		case k == "up" && m.cursor >= 0 && m.firstSelectable() == m.cursor:
			m.cursor = -1
			m.afterMove()
		case k == "up":
			m.move(-1)
		default:
			m.move(1)
		}
		return m, nil
	case "?":
		if m.line.Value() == "" {
			return m, m.openHelp()
		}
	case "q":
		if m.line.Value() == "" && len(m.rows) == 0 {
			return m, tea.Quit // with nothing listed there is no list for the key to live in
		}
	case ":":
		if m.line.Value() == "" {
			return m, m.openPalette("")
		}
	case "1", "2", "3":
		// A digit does not start a sentence: on an empty line it answers an open permission ask.
		if m.line.Value() == "" {
			if cmd, ok := m.answerKey(k); ok {
				return m, cmd
			}
		}
	}
	var cmd tea.Cmd
	before := len(m.line.Value())
	m.line, cmd = m.line.Update(msg)
	if len(m.line.Value()) > before && m.lineOutgrown() {
		return m, tea.Batch(cmd, m.openEditor())
	}
	return m, cmd
}

// lineOutgrown says the prompt line no longer fits eg's pane and a popup
// could hold it.
func (m *Model) lineOutgrown() bool {
	return m.width > 0 && m.canPopup() && ansi.StringWidth(m.promptText())+ansi.StringWidth(m.line.Value())+1 > m.width
}

// openEditor moves the line into the popup, where it wraps.
func (m *Model) openEditor() tea.Cmd {
	return m.startModal(popupReq{Kind: popupEditor, Prompt: m.promptText(), Text: m.line.Value(), Cursor: m.line.Position()}, nil)
}

func (m *Model) openFilter() tea.Cmd {
	m.mode = modeFilter
	m.input.Prompt = "/ "
	m.input.Placeholder = "filter by workspace, thread, agent, state"
	m.input.SetValue(m.filter)
	return m.input.Focus()
}

// openPalette shows every action, narrowed by query when one is given:
// over the whole window in a popup, else in eg's pane.
func (m *Model) openPalette(query string) tea.Cmd {
	if m.canPopup() {
		return m.startModal(popupReq{Kind: popupPalette, Prompt: "> ", Query: query, Items: m.popupItems(m.actions())}, nil)
	}
	return m.paletteHere(query, "> ", nil)
}

// openChoice shows choices in the palette's place, to pick one with the
// same keys: type to narrow, up and down, enter, esc.
func (m *Model) openChoice(prompt string, choices []Action) tea.Cmd {
	if m.canPopup() {
		return m.startModal(popupReq{Kind: popupPalette, Prompt: prompt, Items: m.popupItems(choices)}, choices)
	}
	return m.paletteHere("", prompt, choices)
}

// paletteHere is the palette in eg's pane: choices when there are any.
func (m *Model) paletteHere(query, prompt string, choices []Action) tea.Cmd {
	m.mode, m.choices = modePalette, choices
	m.input.Prompt = prompt
	m.input.Placeholder = ""
	if choices == nil {
		m.input.Placeholder = "action"
	}
	m.input.SetValue(query)
	m.input.CursorEnd()
	m.palette = m.paletteItems(query)
	m.paletteIdx = 0
	return m.input.Focus()
}

// confirmFor is a question answered y or n: what it asks, what follows a
// yes, and the verb y stands for. ok is false for a prompt that wants text.
func (m *Model) confirmFor(kind promptKind) (ask, what, verb string, ok bool) {
	switch kind {
	case promptStopWorkspace:
		return "stop workspace " + m.selectedWorkspace().Name + "?", "its session closes; the folder and its threads stay.", "stop", true
	case promptRmWorkspace:
		return "forget workspace " + m.selectedWorkspace().Name + "?", "its session closes and eg drops it; the folder stays.", "forget", true
	case promptKill:
		return "close " + m.selected().Name + "?", "what runs in it ends.", "close", true
	case promptCloseThread:
		return "close thread " + m.selectedThread().Name + "?", "its windows close and its worktrees go; the branch stays.", "close", true
	}
	return "", "", "", false
}

// openPrompt asks for kind: a yes or no in a popup over the desk where
// one can open, anything else on the footer line.
func (m *Model) openPrompt(kind promptKind) tea.Cmd {
	if ask, what, verb, ok := m.confirmFor(kind); ok && m.canPopup() {
		m.prompt = kind
		return m.startModal(popupReq{Kind: popupConfirm, Prompt: ask, Text: what, Query: verb}, nil)
	}
	return m.promptHere(kind)
}

// promptHere asks for kind on the footer line.
func (m *Model) promptHere(kind promptKind) tea.Cmd {
	m.mode, m.prompt = modePrompt, kind
	m.input.SetValue("")
	if ask, what, verb, ok := m.confirmFor(kind); ok {
		m.input.Prompt = ask + " " + what + " "
		m.input.Placeholder = "y to " + verb + ", anything else keeps it"
		return m.input.Focus()
	}
	switch kind {
	case promptRename:
		m.input.Prompt = "rename " + m.selected().Name + " to: "
		m.input.Placeholder = "a tmux window name"
	case promptComment:
		m.input.Prompt = "comment on " + m.reviewThread().Name + ": "
		m.input.Placeholder = "[file:line] what to change    e.g. demo/store.go:42 keep the old name"
	case promptHold:
		m.input.Prompt = "hold " + m.reviewThread().Name + " in review: "
		m.input.Placeholder = "a note for when you come back"
	case promptThreadProject:
		m.input.Prompt = "project for this thread: "
		m.input.Placeholder = "a checkout under " + m.cfg.Paths.Projects + ", e.g. egdir; several: egdir norns"
		m.input.SetValue(m.guessProject(m.promptWorkspace()))
	}
	return m.input.Focus()
}

func (m *Model) submitPrompt(text string) tea.Cmd {
	text = strings.TrimSpace(text)
	if m.prompt == promptLaunch {
		return m.launchAnswer(text)
	}
	if text == "" {
		return nil
	}
	f := strings.Fields(text)
	yes := strings.ToLower(f[0]) == "y" || strings.ToLower(f[0]) == "yes"
	e := m.env()
	switch m.prompt {
	case promptRename:
		return m.call(e, "window.rename", proto.RenameParams{AgentRef: m.selectedRef(), Name: f[0]}, nil, "renamed to "+f[0])
	case promptKill:
		if !yes {
			return nil
		}
		return m.call(e, "window.kill", m.selectedRef(), nil, m.selected().Name+" closed")
	case promptCloseThread:
		th := m.selectedThread()
		if !yes || th == nil {
			return nil
		}
		return m.call(e, "thread.close", proto.ThreadCloseParams{ThreadRef: proto.ThreadRef{Thread: th.ID}}, nil, th.Name+" closed")
	case promptStopWorkspace:
		ws := m.selectedWorkspace()
		if !yes || ws == nil {
			return nil
		}
		return m.call(e, "workspace.stop", proto.WorkspaceRef{Workspace: ws.ID}, nil, ws.Name+" stopped")
	case promptRmWorkspace:
		ws := m.selectedWorkspace()
		if !yes || ws == nil {
			return nil
		}
		return m.call(e, "workspace.rm", proto.WorkspaceRef{Workspace: ws.ID}, nil, ws.Name+" forgotten")
	case promptComment:
		if th := m.reviewThread(); th != nil {
			return m.comment(e, th, text)
		}
		return nil
	case promptHold:
		if th := m.reviewThread(); th != nil {
			return m.hold(e, th, text)
		}
		return nil
	case promptThreadProject:
		text, later := m.pendingText, m.pendingLater
		m.pendingText, m.pendingLater = "", false
		pe, ws := m.promptWorkspace()
		if text == "" {
			return nil
		}
		p := proto.ThreadNewParams{Workspace: ws, Name: m.threadName(pe, text), Message: text, Projects: f, Later: later}
		m.pendingThread = p.Name
		return m.call(pe, "thread.new", p, nil, threadFlash(p))
	}
	return nil
}

// agentProfiles are the configured profiles that run an agent, the
// default first.
func (m *Model) agentProfiles() []string {
	var out []string
	for _, n := range m.cfg.ProfileNames() {
		if len(m.cfg.Profiles[n].Command) > 0 && n != m.cfg.Defaults.Profile {
			out = append(out, n)
		}
	}
	if p, ok := m.cfg.Profiles[m.cfg.Defaults.Profile]; ok && len(p.Command) > 0 {
		out = append([]string{m.cfg.Defaults.Profile}, out...)
	}
	return out
}

// threadHasWindows says whether a thread has any window open: a shell, a
// service, or an agent.
func (m *Model) threadHasWindows(e *env, th *proto.ThreadView) bool {
	for _, a := range e.state.Agents {
		if a.ThreadID == th.ID && a.Lifecycle != model.LifecycleGone && a.Lifecycle != model.LifecycleUnknown {
			return true
		}
	}
	return false
}

func extrasEqual(a, b map[string]proto.Extras) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// click selects a row, or focuses the prompt, by where it lands; a click
// on the selected heading folds it.
func (m *Model) click(mo tea.Mouse) (tea.Model, tea.Cmd) {
	if m.mode != modeNav || mo.Button != tea.MouseLeft {
		return m, nil
	}
	if mo.Y == m.height-1 {
		return m, m.setFocus(focusPrompt)
	}
	if !m.inBody(mo.Y) {
		return m, nil
	}
	m.inPanel = false
	row := mo.Y - m.bodyTop() + m.scroll()
	if row >= 0 && row < len(m.rows) && m.rows[row].selectable() {
		r := m.rows[row]
		if row == m.cursor && (r.envHeader || r.wsID != "" || r.thread != nil || r.group != "") {
			return m, m.toggleEnv()
		}
		m.cursor = row
		m.afterMove()
	}
	return m, nil
}

// scroll is the first visible row of the list.
func (m *Model) scroll() int {
	h := m.bodyHeight()
	if h > 0 && m.cursor >= h {
		return m.cursor - h + 1
	}
	return 0
}

// applyEvent folds one change into the state without losing the selection.
func (m *Model) applyEvent(e *env, ev proto.Event) {
	st := &e.state
	switch ev.Type {
	case "agent.changed":
		if ev.Agent == nil {
			return
		}
		if ev.Agent.ThreadID != "" && ev.Agent.Observation.Event == "Stop" {
			delete(m.stats, e.Name+"/"+ev.Agent.ThreadID) // the panel reads its distance from main again
		}
		replaced := false
		for i := range st.Agents {
			if st.Agents[i].ID == ev.Agent.ID {
				st.Agents[i] = *ev.Agent
				replaced = true
			}
		}
		if !replaced {
			st.Agents = append(st.Agents, *ev.Agent)
		}
	case "agent.removed":
		if ev.Agent == nil {
			return
		}
		out := st.Agents[:0]
		for _, a := range st.Agents {
			if a.ID != ev.Agent.ID {
				out = append(out, a)
			}
		}
		st.Agents = out
	case "thread.changed":
		if ev.Thread == nil {
			return
		}
		replaced := false
		for i := range st.Threads {
			if st.Threads[i].ID == ev.Thread.ID {
				st.Threads[i] = *ev.Thread
				replaced = true
			}
		}
		if !replaced {
			st.Threads = append(st.Threads, *ev.Thread)
		}
	case "thread.removed":
		if ev.Thread == nil {
			return
		}
		out := st.Threads[:0]
		for _, th := range st.Threads {
			if th.ID != ev.Thread.ID {
				out = append(out, th)
			}
		}
		st.Threads = out
	case "workspace.changed":
		if ev.Workspace == nil {
			return
		}
		found := false
		for i := range st.Workspaces {
			if st.Workspaces[i].ID == ev.Workspace.ID {
				st.Workspaces[i], found = *ev.Workspace, true
			}
		}
		if !found {
			st.Workspaces = append(st.Workspaces, *ev.Workspace)
		}
	case "workspace.removed":
		if ev.Workspace == nil {
			return
		}
		out := st.Workspaces[:0]
		for _, w := range st.Workspaces {
			if w.ID != ev.Workspace.ID {
				out = append(out, w)
			}
		}
		st.Workspaces = out
	}
	if ev.Seq > st.Seq {
		st.Seq = ev.Seq
	}
	m.rebuild()
}

// rebuild recomputes rows from every host's state, keeping the
// selected thread or agent selected.
func (m *Model) rebuild() {
	q := strings.ToLower(strings.TrimSpace(m.filter))
	var rows []row
	if m.byState {
		rows = m.stateRows(q)
	}
	// A host is a heading only when there are two or more to tell apart;
	// then every configured host has one, so a workspace can be made on it.
	headings := len(m.envs) >= 2
	for _, e := range m.envs {
		if m.byState {
			break
		}
		body := m.envRows(e, q)
		if len(body) == 0 && !headings {
			continue // nothing there: no heading for it
		}
		if len(rows) > 0 {
			rows = append(rows, row{env: e, spacer: true})
		}
		if headings {
			rows = append(rows, row{env: e, envHeader: true})
			if e.collapsed {
				continue
			}
		}
		rows = append(rows, body...)
	}
	// Keep the cursor on the same thing: the same thread or agent by key,
	// else the same header, server, or tunnel, else the same place. Only the
	// very first load picks a row by itself; a deliberate "nothing selected"
	// stays that way.
	firstLoad := len(m.rows) == 0
	var key string
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		key = rowKey(m.rows[m.cursor])
	}
	m.rows = rows
	defer m.adopt()
	if m.cursor < 0 && !firstLoad {
		return
	}
	if m.selKey != "" {
		for i, r := range rows {
			if rowKey(r) == m.selKey {
				m.cursor = i
				return
			}
		}
	}
	if key != "" {
		for i, r := range rows {
			if rowKey(r) == key {
				m.cursor = i
				return
			}
		}
	}
	if firstLoad {
		if i := firstInteresting(rows); i >= 0 {
			m.cursor = i // start on whoever needs you, else on a running agent
		}
		// A list that is there when eg opens gets the keys; a prompt with a
		// line in progress, or a thread just asked for, keeps them.
		if len(rows) > 0 && m.line.Value() == "" && m.pendingThread == "" {
			m.setFocus(focusList)
		}
	}
	m.cursor = min(m.cursor, len(rows)-1)
	m.snap(1)
	m.afterMove()
}

// adopt runs after every rebuild: a thread just asked for is selected when
// its row appears, and an empty list leaves only the prompt to focus.
func (m *Model) adopt() {
	if m.pendingThread != "" {
		for i, r := range m.rows {
			if r.thread != nil && r.thread.Name == m.pendingThread {
				m.cursor = i
				m.afterMove()
				m.pendingThread = ""
				break
			}
		}
	}
	if len(m.rows) == 0 && m.focus != focusPrompt {
		m.setFocus(focusPrompt)
	}
	m.prunePins()
}

// rowKey identifies a row across rebuilds.
func rowKey(r row) string {
	name := ""
	if r.env != nil {
		name = r.env.Name
	}
	switch {
	case r.agent != nil:
		return "agent:" + r.agent.ID
	case r.thread != nil:
		return "thread:" + name + "/" + r.thread.ID
	case r.group != "":
		return "group:" + r.group
	case r.envHeader:
		return "env:" + name
	case r.wsID != "":
		return "ws:" + name + "/" + r.wsID
	case r.item != nil && r.item.kind == "service":
		return fmt.Sprintf("service:%s/%s/%s/%s", name, r.item.ws, r.item.own.ThreadID, r.item.own.Component)
	case r.item != nil && r.item.fold != "":
		return "fold:" + r.item.fold
	case r.item != nil && r.item.kind == "server":
		return fmt.Sprintf("server:%s/%s/%d", name, r.item.ws, r.item.service.Port)
	case r.item != nil:
		return fmt.Sprintf("tunnel:%s/%s/%d", name, r.item.ws, r.item.tunnel.PID)
	case r.note != "":
		return "note:" + name + "/" + r.note
	}
	return ""
}

// envRows lists one host's workspaces, each with its threads and their
// windows, then the windows outside any thread, servers, and tunnels.
// A workspace heading is drawn only when the host has two or more
// workspaces to tell apart, or when the workspace is folded, stopped, or
// has nothing under it: then the row is the workspace. Closed threads are
// not shown. A stopped workspace's threads are dim, with no state.
func (m *Model) envRows(e *env, q string) []row {
	ws := append([]model.Workspace{}, e.state.Workspaces...)
	sort.SliceStable(ws, func(i, j int) bool {
		if (ws[i].ID == "main") != (ws[j].ID == "main") {
			return ws[i].ID == "main"
		}
		if stopped(ws[i]) != stopped(ws[j]) {
			return stopped(ws[j])
		}
		return ws[i].Name < ws[j].Name
	})
	if e.Err != "" && len(ws) == 0 {
		return []row{{env: e, note: e.Name + ": " + e.Err}}
	}
	type group struct {
		w    model.Workspace
		body []row
		act  model.Activity
		need bool
	}
	var groups []group
	for _, w := range ws {
		g := group{w: w}
		g.body, g.act, g.need = m.workspaceRows(e, w, q)
		if len(g.body) == 0 && (q != "" || m.attentionOnly) {
			continue // nothing of it matches
		}
		groups = append(groups, g)
	}
	headings := len(groups) >= 2
	var rows []row
	for _, g := range groups {
		w := g.w
		folded := m.wsFolded(e, w.ID) // one host is one block: no blank line between its workspaces
		if headings || folded || stopped(w) || len(g.body) == 0 {
			rows = append(rows, m.workspaceHeader(e, w, g.act, g.need, folded))
			if folded {
				continue
			}
		}
		rows = append(rows, g.body...)
	}
	return rows
}

// workspaceHeader is a workspace's row: its name and its rolled-up state,
// nothing else. A stopped workspace is dim and says so.
func (m *Model) workspaceHeader(e *env, w model.Workspace, act model.Activity, need bool, folded bool) row {
	arrow := "▾ "
	if folded {
		arrow = "▸ "
	}
	r := row{env: e, header: arrow + w.Name, wsID: w.ID, act: act}
	switch {
	case stopped(w):
		r.state, r.dim = "stopped", true
	case w.Kind == "managed" && w.State != "ready":
		r.state = w.State
	case act != model.ActivityUnknown && act != "":
		r.state = string(act)
	}
	if need && folded && !stopped(w) {
		r.state += "!" // the mark lives on the row that needs you; a parent carries it only while that row is hidden
	}
	return r
}

// workspaceRows lists what is under one workspace: its open threads, each
// with its windows beneath it, then the windows outside any thread, its
// services, listeners, and tunnels. Gone windows are not listed (eg ls -a
// and eg forget still know them). Two or more shells in one place fold
// into one row, and the listeners nobody declared into one dim line; Enter
// unfolds either. It returns the rolled-up activity of what it listed and
// whether any of it needs a person.
func (m *Model) workspaceRows(e *env, w model.Workspace, q string) ([]row, model.Activity, bool) {
	open := map[string]bool{}
	for _, th := range e.state.Threads {
		if th.Open() {
			open[th.ID] = true
		}
	}
	var threads []*proto.ThreadView
	for i := range e.state.Threads {
		th := &e.state.Threads[i]
		if th.WorkspaceID == w.ID && th.Open() {
			threads = append(threads, th)
		}
	}
	sort.SliceStable(threads, func(i, j int) bool {
		if !threads[i].CreatedAt.Equal(threads[j].CreatedAt) {
			return threads[i].CreatedAt.Before(threads[j].CreatedAt)
		}
		return threads[i].Name < threads[j].Name
	})
	byThread := map[string][]*proto.AgentView{}
	var loose []*proto.AgentView
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.WorkspaceID != w.ID || a.Lifecycle == model.LifecycleGone {
			continue
		}
		if m.attentionOnly && a.Attention == model.AttentionNone {
			continue
		}
		if q != "" && !matches(q, e.Name+" "+w.Name+" "+a.Name+" "+string(a.Activity)+" "+string(a.Attention)+" "+a.Dir) {
			continue
		}
		if a.ThreadID != "" && open[a.ThreadID] {
			byThread[a.ThreadID] = append(byThread[a.ThreadID], a)
		} else {
			loose = append(loose, a)
		}
	}
	m.place(e)
	// Rows keep the order their windows were made in: the record's age to
	// the second, as a supervisor started again reads it back, then the
	// place eg gave the window when it first saw it. tmux's index and
	// window id change with every pull and release, so they never decide.
	order := func(agents []*proto.AgentView) {
		sort.SliceStable(agents, func(i, j int) bool {
			ci, cj := agents[i].CreatedAt.Truncate(time.Second), agents[j].CreatedAt.Truncate(time.Second)
			if !ci.Equal(cj) {
				return ci.Before(cj)
			}
			return m.places[e.Name+"/"+agents[i].ID] < m.places[e.Name+"/"+agents[j].ID]
		})
	}
	order(loose)
	dim := stopped(w)
	actRank := map[model.Activity]int{model.ActivityWaiting: 5, model.ActivityFailed: 4, model.ActivityWorking: 3, model.ActivityInterrupted: 2, model.ActivityIdle: 1, model.ActivityDone: 1}
	act, need := model.ActivityUnknown, false
	roll := func(a model.Activity, at model.Attention) {
		if actRank[a] > actRank[act] {
			act = a
		}
		if at != model.AttentionNone {
			need = true
		}
	}
	var body []row
	// windows lists the windows outside any thread, two or more shells as
	// one row until it is opened.
	windows := func(agents []*proto.AgentView, key string) {
		key = e.Name + "/shells:" + key
		// A shell that needs you, or is on the desk, stays a row of its own;
		// in an open fold it is a row already and must not jump out from
		// under the cursor when the desk follows it.
		quiet := func(a *proto.AgentView) bool {
			return m.isShell(a) && a.Attention == model.AttentionNone && (!m.atDesk(a) || m.opened[key])
		}
		var shells []*proto.AgentView
		for _, a := range agents {
			if quiet(a) {
				shells = append(shells, a)
			}
		}
		fold := len(shells) >= 2 && q == ""
		placed := false
		for _, a := range agents {
			if fold && quiet(a) {
				if !placed {
					placed = true
					body = append(body, row{env: e, item: &item{kind: "shells", ws: w.ID, wsName: w.Name, fold: key, count: len(shells), open: m.opened[key]}})
				}
				if !m.opened[key] {
					continue
				}
			}
			body = append(body, row{env: e, agent: a})
		}
	}
	for _, th := range threads {
		wins := byThread[th.ID]
		order(wins)
		// Under a thread, its agents, then its shells, never folded.
		sort.SliceStable(wins, func(i, j int) bool { return !m.shellKind(e, wins[i]) && m.shellKind(e, wins[j]) })
		hit := q == "" || matches(q, e.Name+" "+w.Name+" "+th.Name+" "+th.Branch+" "+string(th.Activity)+" "+string(th.Attention)+" "+th.Waiting)
		if len(wins) == 0 && ((q != "" && !hit) || (m.attentionOnly && th.Attention == model.AttentionNone)) {
			continue
		}
		if !dim {
			roll(th.Activity, th.Attention)
		}
		if m.folded[e.Name+"/th:"+th.ID] {
			body = append(body, row{env: e, thread: th, header: "folded", dim: dim})
			continue
		}
		body = append(body, row{env: e, thread: th, dim: dim})
		for _, a := range wins {
			body = append(body, row{env: e, agent: a, indent: true})
		}
		for _, s := range w.Services {
			if s.ThreadID == th.ID {
				body = append(body, row{env: e, indent: true, item: &item{kind: "service", host: e.Name, managed: w.Kind == "managed", ws: w.ID, wsName: w.Name, thread: th.Name, own: s}})
			}
		}
	}
	for _, a := range loose {
		if a.Lifecycle == model.LifecycleLive {
			roll(a.Activity, a.Attention)
		}
	}
	windows(loose, w.ID)
	extras := e.state.Extras[w.ID]
	if q == "" && !m.attentionOnly {
		declared := map[int]bool{}
		for _, s := range w.Services {
			declared[s.Port] = true
			if s.ThreadID == "" {
				body = append(body, row{env: e, item: &item{kind: "service", host: e.Name, managed: w.Kind == "managed", ws: w.ID, wsName: w.Name, own: s}})
			}
		}
		var servers []row
		for _, svc := range extras.Services {
			svc := svc
			if declared[svc.Port] && svc.HostPort == 0 {
				continue // the recipe's service row says it
			}
			servers = append(servers, row{env: e, item: &item{kind: "server", host: e.Name, managed: w.Kind == "managed", ws: w.ID, wsName: w.Name, service: svc}})
		}
		if len(servers) > 0 {
			key := e.Name + "/listening:" + w.ID
			body = append(body, row{env: e, item: &item{kind: "listening", ws: w.ID, wsName: w.Name, fold: key, count: len(servers), open: m.opened[key]}})
			if m.opened[key] {
				body = append(body, servers...)
			}
		}
		for _, tn := range extras.Tunnels {
			tn := tn
			body = append(body, row{env: e, item: &item{kind: "tunnel", ws: w.ID, wsName: w.Name, tunnel: tn}})
		}
	}
	return body, act, need
}

func firstInteresting(rows []row) int {
	for _, want := range []func(row) bool{
		func(r row) bool { return r.thread != nil && r.thread.Attention != model.AttentionNone },
		func(r row) bool { return r.agent != nil && r.agent.Attention != model.AttentionNone },
		func(r row) bool { return r.thread != nil },
		func(r row) bool { return r.agent != nil && r.agent.Lifecycle == model.LifecycleLive },
	} {
		for i, r := range rows {
			if want(r) {
				return i
			}
		}
	}
	return -1
}

func matches(q, hay string) bool {
	hay = strings.ToLower(hay)
	for _, w := range strings.Fields(q) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// counts is windows and, among them, agents: windows running a known
// agent profile or that have reported through a hook.
func (m *Model) counts() (windows, agents int) {
	for _, e := range m.envs {
		for _, a := range e.state.Agents {
			if a.Lifecycle == model.LifecycleGone {
				continue
			}
			windows++
			if isAgent(a) {
				agents++
			}
		}
	}
	return windows, agents
}

func isAgent(a proto.AgentView) bool {
	return (a.Profile != "" && a.Profile != "shell") || a.Observation.Source == model.SourceHook
}

// attentionHits lists what needs a person, in the order n visits it:
// threads first, in list order across every host, then windows
// outside any thread. A thread in review is the other queue's (r).
func (m *Model) attentionHits() []row {
	var threads, loose []row
	for _, e := range m.envs {
		for _, r := range m.envRowsUnfolded(e) {
			switch {
			case r.thread != nil && r.thread.Attention != model.AttentionNone && !r.thread.Review:
				threads = append(threads, r)
			case r.agent != nil && !r.indent && r.agent.Attention != model.AttentionNone:
				loose = append(loose, r)
			}
		}
	}
	return append(threads, loose...)
}

func (m *Model) attentionCount() int { return len(m.attentionHits()) }

// reviewHits lists the threads in review, in list order across every host.
func (m *Model) reviewHits() []row {
	var out []row
	for _, e := range m.envs {
		for _, r := range m.envRowsUnfolded(e) {
			if r.thread != nil && r.thread.Review {
				out = append(out, r)
			}
		}
	}
	return out
}

// nextReview moves to the next thread in review after the cursor, wrapping
// around and unfolding what hides it, and returns it.
func (m *Model) nextReview() *proto.ThreadView {
	hits := m.reviewHits()
	if len(hits) == 0 {
		return nil
	}
	start := 0
	for i, h := range hits {
		if rowKey(h) == m.selKey {
			start = i + 1
			break
		}
	}
	h := hits[start%len(hits)]
	h.env.collapsed = false
	if m.folded != nil {
		delete(m.folded, h.env.Name+"/"+m.rowWorkspace(h))
	}
	m.selKey = rowKey(h)
	m.rebuild()
	return h.thread
}

// reviewThread is the thread a review key acts on: the thread under the
// cursor, or the thread of the selected window.
func (m *Model) reviewThread() *proto.ThreadView {
	if th := m.selectedThread(); th != nil {
		return th
	}
	a, e := m.selected(), m.env()
	if a == nil || e == nil || a.ThreadID == "" {
		return nil
	}
	for i := range e.state.Threads {
		if e.state.Threads[i].ID == a.ThreadID {
			return &e.state.Threads[i]
		}
	}
	return nil
}

// diffable says whether a thread's diff can open as a desk pane here.
func (m *Model) diffable(th *proto.ThreadView) (bool, string) {
	e := m.env()
	switch {
	case th == nil:
		return false, "no thread selected"
	case e == nil || e.Box != nil:
		return false, "the desk is this machine's; eg thread diff " + th.Name + " prints it"
	case e.client.Overview == "":
		return false, "the diff opens on the desk, eg's own tmux window; run eg inside tmux, or eg thread diff " + th.Name
	case m.workspaceKind(e, th.WorkspaceID) == "managed":
		return false, th.Name + " lives inside a container; eg thread diff " + th.Name + " prints it"
	}
	return true, ""
}

// openDiff puts the thread's diff in a pane on the desk.
func (m *Model) openDiff(th *proto.ThreadView) tea.Cmd {
	e := m.env()
	return m.call(e, "desk.diff", proto.DeskDiffParams{ThreadDiffParams: proto.ThreadDiffParams{ThreadRef: proto.ThreadRef{Thread: th.ID}}, Client: e.client}, nil, "the diff of "+th.Name+" is on the desk")
}

// review is r: the next thread in review, its agent pulled onto the desk and
// its diff beside it.
func (m *Model) review() tea.Cmd {
	th := m.nextReview()
	if th == nil {
		return nil
	}
	if ok, why := m.diffable(th); !ok {
		m.setFlash(th.Name + " is in review; " + why)
		return nil
	}
	m.holdSettle()
	var steps []tea.Cmd
	if a := m.threadAgent(m.env(), th); a != nil {
		if ok, _ := m.deskable(a); ok {
			steps = append(steps, m.bring(a, pullHow{replace: true}))
		}
	}
	return tea.Sequence(append(steps, m.openDiff(th))...)
}

// comment sends a review comment: "file:line text" names where.
func (m *Model) comment(e *env, th *proto.ThreadView, text string) tea.Cmd {
	file, line, rest := parseComment(text)
	p := proto.ThreadCommentParams{ThreadRef: proto.ThreadRef{Thread: th.ID}, File: file, Line: line, Text: rest}
	return m.call(e, "thread.comment", p, nil, "comment sent to "+th.Name)
}

// hold keeps a thread in review with a note.
func (m *Model) hold(e *env, th *proto.ThreadView, note string) tea.Cmd {
	return m.call(e, "thread.hold", proto.ThreadHoldParams{ThreadRef: proto.ThreadRef{Thread: th.ID}, Note: note}, nil, th.Name+" held in review")
}

// parseComment splits a leading "file:line" or "file:" off a comment.
func parseComment(text string) (file string, line int, rest string) {
	text = strings.TrimSpace(text)
	first, after, ok := strings.Cut(text, " ")
	if !ok || strings.TrimSpace(after) == "" || strings.Contains(first, "://") {
		return "", 0, text
	}
	name, num, found := strings.Cut(first, ":")
	if !found || name == "" || !strings.ContainsAny(name, "./") {
		return "", 0, text
	}
	if num != "" {
		n, err := strconv.Atoi(num)
		if err != nil || n <= 0 {
			return "", 0, text
		}
		line = n
	}
	return name, line, strings.TrimSpace(after)
}

// nextAttention moves to the next thread, then window, that needs a person,
// wrapping around; a folded host or workspace is unfolded to show it.
func (m *Model) nextAttention() {
	hits := m.attentionHits()
	if len(hits) == 0 {
		return
	}
	start := 0
	if m.selKey != "" {
		for i, h := range hits {
			if rowKey(h) == m.selKey {
				start = i + 1
				break
			}
		}
	}
	h := hits[start%len(hits)]
	h.env.collapsed = false
	if m.folded != nil {
		delete(m.folded, h.env.Name+"/"+m.rowWorkspace(h))
	}
	m.selKey = rowKey(h)
	m.rebuild()
}

// envRowsUnfolded lists a host's rows as if nothing were folded.
func (m *Model) envRowsUnfolded(e *env) []row {
	saved := m.folded
	m.folded = nil
	defer func() { m.folded = saved }()
	return m.envRows(e, "")
}

// debugf appends to $EG_DEBUG when set.
func debugf(format string, args ...any) {
	path := os.Getenv("EG_DEBUG")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, time.Now().Format("15:04:05.000 ")+format+"\n", args...)
}

// windowSeq is the window's place in creation order: tmux window ids count
// up as windows are made. An agent with no window sorts by its tmux index.
// place gives every window of a host eg has not seen before its place,
// after every window it has: those that arrive together by the record's
// age, then tmux's order as it is now. A place never changes after.
func (m *Model) place(e *env) {
	if m.places == nil {
		m.places = map[string]int{}
	}
	var fresh []*proto.AgentView
	for i := range e.state.Agents {
		if _, ok := m.places[e.Name+"/"+e.state.Agents[i].ID]; !ok {
			fresh = append(fresh, &e.state.Agents[i])
		}
	}
	sort.SliceStable(fresh, func(i, j int) bool {
		if ci, cj := fresh[i].CreatedAt, fresh[j].CreatedAt; !ci.Equal(cj) {
			return ci.Before(cj)
		}
		if si, sj := windowSeq(fresh[i]), windowSeq(fresh[j]); si != sj {
			return si < sj
		}
		return fresh[i].Name < fresh[j].Name
	})
	for _, a := range fresh {
		m.places[e.Name+"/"+a.ID] = len(m.places)
	}
}

// shellKind is isShell held still: a window with a profile is what its
// profile says; one without is judged once it is running or at a prompt,
// and keeps that judgment, so a pull that moves its pane, or a report
// that comes late, never moves its row between agents and shells.
func (m *Model) shellKind(e *env, a *proto.AgentView) bool {
	if p, known := m.cfg.Profiles[a.Profile]; known && a.Profile != "" {
		return len(p.Command) == 0
	}
	key := e.Name + "/" + a.ID
	if k, ok := m.kinds[key]; ok {
		return k
	}
	k := m.isShell(a)
	if a.Lifecycle == model.LifecycleLive || a.Lifecycle == model.LifecycleShell {
		if m.kinds == nil {
			m.kinds = map[string]bool{}
		}
		m.kinds[key] = k
	}
	return k
}

func windowSeq(a *proto.AgentView) int {
	if n, err := strconv.Atoi(strings.TrimPrefix(a.WindowID, "@")); err == nil && a.WindowID != "" {
		return n
	}
	return 1_000_000 + a.Index
}
