// Package tui is the overview: every agent on the box, who needs you, and a
// keystroke into any of their real terminals. It keeps presentation state
// only; the supervisor owns the facts and streams changes to it.
package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/remote"
)

type mode int

const (
	modeNav mode = iota
	modeFilter
	modePalette
	modePrompt
	modeHelp
	modeInteract // keys go to the agent's pane, shown live in the right panel
)

// leaveKey ends interact mode. Chosen because no agent uses it.
const leaveKey = "ctrl+]"

type promptKind int

const (
	promptSend promptKind = iota
	promptLaunch
	promptNew
	promptRename
	promptKill
)

// Env is one place agents live, with its own supervisor: this machine, a
// box over ssh, a cloud box. The TUI shows them all, each under its name.
type Env struct {
	Name   string
	Client *client.Client // nil while unreachable
	Box    *remote.Target // nil for this machine
	Err    string         // why it is unreachable, if it is
	Redial func() (*client.Client, error)
}

// env is an Env plus what the TUI knows about it.
type env struct {
	Env
	idx       int
	state     proto.State
	collapsed bool
	client    proto.ClientInfo // the tmux client we run in, for the local env

	// hist is one sample per machine event (every poll), newest last, by series:
	// load, cpu, mem, rx, tx, dio, and "c:<container>" for container cpu.
	hist map[string][]float64
}

func (e *env) sample(name string, v float64) {
	if e.hist == nil {
		e.hist = map[string][]float64{}
	}
	e.hist[name] = push(e.hist[name], v)
}

const histLen = 180 // samples kept: six minutes at a two-second poll

func push(h []float64, v float64) []float64 {
	h = append(h, v)
	if len(h) > histLen {
		h = h[len(h)-histLen:]
	}
	return h
}

// row is one line of the list: an environment header, a workspace header,
// an agent (any window), a server or tunnel, or a note such as "2 gone".
type row struct {
	env       *env
	envHeader bool
	header    string
	wsID      string // set on a workspace header row
	agent     *proto.AgentView
	item      *item
	note      string
}

// tileSpan is one board tile's place on screen.
type tileSpan struct {
	y0, y1 int
	x0, x1 int // columns within the panel; 0..0 means the full width
	panel  string
	agent  *proto.AgentView
}

// tabSpan is one tab in a board panel's heading, for clicks.
type tabSpan struct {
	y      int
	x0, x1 int
	panel  string
	agent  *proto.AgentView
}

// item is a selectable non-window entry: a listening server or a tunnel.
type item struct {
	kind    string // "server" or "tunnel"
	ws      string // workspace id
	wsName  string
	service proto.Service
	tunnel  proto.Tunnel
}

func (r row) selectable() bool { return r.agent != nil || r.item != nil || r.envHeader || r.wsID != "" }

type Model struct {
	cfg  config.Config
	envs []*env
	keys map[string]string

	width, height int
	rows          []row
	cursor        int
	selectedID    string
	lastFocused   string
	attentionOnly bool
	showGone      bool
	folded        map[string]bool // "env/workspace" -> folded
	showPreview   bool
	filter        string
	flash         string
	flashAt       time.Time
	mode          mode
	pendingKey    string

	input      textinput.Model
	prompt     promptKind
	paletteIdx int
	palette    []Action

	screen     proto.ScreenResult // the selected agent's pane, pushed by the supervisor as it changes
	screenFor  string
	paneTop    int                           // screen row where the live pane starts in interact mode
	paneSkip   int                           // pane rows above the panel when the pane is taller
	tiles      map[string]proto.ScreenResult // a workspace board: window id -> tail
	tileSpans  []tileSpan                    // where each tile was drawn, for clicks
	tabSpans   []tabSpan                     // where each board tab was drawn
	boardTab   map[string]string             // "workspace/panel" -> window id shown in that panel
	boardCur   [2]int                        // screen column and row of the cursor in the board's typed-into window; -1 when unknown
	boardFocus string                        // the board panel keys act on: agents, shells, servers
	watching   string                        // agent id the supervisor streams frames for on this connection
	listW      int                           // width of the list column at last render

	listPref int  // list width the person chose (keys or drag); 0 is automatic
	dragging bool // the divider is being dragged
	fitOnce  bool // next watch resizes the pane to the panel even with other viewers (agent.fit)
	redial   func() (*client.Client, error)
	send     func(*env, proto.KeysParams) error // how keystrokes leave; tests swap it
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
	previewMsg struct {
		id, text string
	}
	flashMsg string
	errMsg   struct{ err error }
	tickMsg  time.Time
	execMsg  struct {
		env int
		res proto.FocusResult
	}
	execDone struct {
		env     int
		session string
	}
	disconnect struct{ env int }
)

// Run shows the overview until the person quits. Each Env has its own
// supervisor; one that is unreachable is shown as such and redialed.
func Run(cfg config.Config, envs []Env) error {
	ti := textinput.New()
	ti.Prompt = "> "
	ti.SetStyles(textinput.DefaultDarkStyles())
	m := &Model{cfg: cfg, keys: bindings(cfg.Keys), input: ti, showPreview: true, listPref: loadPrefs().ListWidth}
	for i, e := range envs {
		ev := &env{Env: e, idx: i}
		if e.Box == nil {
			ev.client = tmuxClient(cfg)
		}
		m.envs = append(m.envs, ev)
	}
	m.send = func(e *env, p proto.KeysParams) error {
		if e.Client == nil {
			return fmt.Errorf("%s is unreachable", e.Name)
		}
		return e.Client.Notify("agent.keys", p)
	}
	_, err := tea.NewProgram(m).Run()
	for _, e := range m.envs {
		if e.client.TTY != "" && e.Client != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = e.Client.Call(ctx, "client.leave", proto.BackParams{TTY: e.client.TTY}, nil)
			cancel()
		}
	}
	return err
}

// env is the environment of the selected row, else the first one.
func (m *Model) env() *env {
	if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].env != nil {
		return m.rows[m.cursor].env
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
	out, err := exec.Command("tmux", append(args, "display-message", "-p", "-t", os.Getenv("TMUX_PANE"), "#{client_tty}|||#{window_id}")...).Output()
	if err != nil {
		return proto.ClientInfo{}
	}
	f := strings.Split(strings.TrimSpace(string(out)), "|||")
	if len(f) != 2 {
		return proto.ClientInfo{}
	}
	return proto.ClientInfo{TTY: f[0], Overview: f[1]}
}

func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{tick()}
	for _, e := range m.envs {
		cmds = append(cmds, m.reloadEnv(e, false), m.listenEnv(e))
	}
	return tea.Batch(cmds...)
}

// tick redraws once a second so ages in the list stay current.

func tick() tea.Cmd { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }

// reload fetches every environment's state.
func (m *Model) reload(force bool) tea.Cmd {
	var cmds []tea.Cmd
	for _, e := range m.envs {
		cmds = append(cmds, m.reloadEnv(e, force))
	}
	return tea.Batch(cmds...)
}

// reloadEnv fetches one environment's state (and subscribes to its changes).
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

// listenEnv waits for one event from an environment's supervisor.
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

// watch tells the supervisor which agent to stream frames for: the selected
// one, sized to the panel when nobody else is attached to its window. Frames
// arrive as "screen" events only when the pane changed, so nothing is asked
// for and nothing waits.
func (m *Model) watch() tea.Cmd {
	a := m.selected()
	e := m.env()
	want, wantWS, focus := "", "", ""
	if a != nil && e != nil && e.Client != nil && hasPane(a) && (m.showPreview || m.mode == modeInteract) {
		want = a.ID
	} else if e != nil && e.Client != nil && m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != "" && (m.showPreview || m.mode == modeInteract) {
		wantWS = m.rows[m.cursor].wsID
		if t := m.target(); t != nil && m.mode == modeInteract {
			focus = t.ID // the board streams faster while you type into one of its windows
		}
	}
	key := want
	if want != "" {
		key = e.Name + "/" + want
	} else if wantWS != "" {
		key = e.Name + "/ws:" + wantWS + "/" + focus
	}
	if key == m.watching && !m.fitOnce {
		return nil
	}
	// Stop the stream on the environment we leave, start it on the one we watch.
	var cmds []tea.Cmd
	if prevEnv, _, ok := strings.Cut(m.watching, "/"); ok && prevEnv != "" && ((want == "" && wantWS == "") || e == nil || prevEnv != e.Name) {
		for _, pe := range m.envs {
			if pe.Name == prevEnv && pe.Client != nil {
				pc := pe.Client
				cmds = append(cmds, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = pc.Call(ctx, "screen.watch", proto.WatchParams{}, nil)
					return nil
				})
			}
		}
	}
	sameBoard := wantWS != "" && strings.HasPrefix(m.watching, e.Name+"/ws:"+wantWS+"/")
	m.watching = key
	if a != nil && a.ID != m.screenFor {
		m.screen = proto.ScreenResult{}
	}
	if wantWS != "" && (m.tiles == nil || !sameBoard) {
		m.tiles = map[string]proto.ScreenResult{} // another workspace: its frames are not ours
	}
	if want == "" && wantWS == "" {
		return tea.Batch(cmds...)
	}
	p := proto.WatchParams{AgentRef: proto.AgentRef{Agent: want}, Workspace: wantWS, Rows: max(14, m.listHeight()-4)}
	if wantWS != "" {
		p.Agent = focus
	}
	if m.width >= 100 && want != "" {
		p.Width, p.Height = m.panelSize()
	}
	force := m.fitOnce
	m.fitOnce = false
	c := e.Client
	cmds = append(cmds, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if force && p.Workspace == "" && p.Agent != "" {
			_ = c.Call(ctx, "agent.screen", proto.ScreenParams{AgentRef: p.AgentRef, Width: p.Width, Height: p.Height, Force: true}, nil)
		}
		if err := c.Call(ctx, "screen.watch", p, nil); err != nil {
			return errMsg{err}
		}
		return nil
	})
	return tea.Batch(cmds...)
}

// hasPane says whether there is a pane to show: live, at a shell, or dead but kept.
func hasPane(a *proto.AgentView) bool {
	return a.Lifecycle == model.LifecycleLive || a.Lifecycle == model.LifecycleShell || a.Lifecycle == model.LifecycleExited
}

// panelSize is the pane area of the right panel in interact mode.
func (m *Model) panelSize() (int, int) {
	w := m.width - m.listWidth() - 1
	h := m.listHeight() - 1 // minus the banner
	if a := m.selected(); a != nil {
		h -= len(m.detailHeader(a, w))
	}
	return max(10, w), max(3, h)
}

// listWidth is the same in every mode, so the panel (and the pane sized to
// it) does not change shape when you enter or leave interact mode.
func (m *Model) listWidth() int {
	if m.width < 100 {
		return m.width
	}
	if m.listPref > 0 {
		return max(20, min(m.listPref, m.width-40))
	}
	return min(30, m.width/3)
}

// setListWidth changes the list width, keeps it on disk, and re-sizes the pane.
func (m *Model) setListWidth(w int) tea.Cmd {
	m.listPref = max(20, min(w, m.width-40))
	savePrefs(prefs{ListWidth: m.listPref})
	return m.rewatch()
}

// prefs are the small things the TUI remembers between runs.
type prefs struct {
	ListWidth int `json:"list_width,omitempty"`
}

func prefsPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local/state/egdir/tui.json")
}

func loadPrefs() prefs {
	var p prefs
	if b, err := os.ReadFile(prefsPath()); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	return p
}

func savePrefs(p prefs) {
	_ = os.MkdirAll(filepath.Dir(prefsPath()), 0o700)
	if b, err := json.Marshal(p); err == nil {
		_ = os.WriteFile(prefsPath(), b, 0o600)
	}
}

// interactStart puts the keyboard into the selected agent's pane.
func (m *Model) interactStart() tea.Cmd {
	a := m.target()
	if a == nil {
		return nil
	}
	m.mode = modeInteract
	m.lastFocused = a.ID
	return tea.Batch(m.watch(), m.call("agent.ack", proto.AgentRef{Agent: a.ID}, nil, ""))
}

// target is the window keys go to: the selected row's window, or on a
// workspace row the tab shown in the board's focused panel.
func (m *Model) target() *proto.AgentView {
	if a := m.selected(); a != nil {
		return a
	}
	if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != "" {
		for _, p := range m.boardPanels(m.rows[m.cursor].env, m.rows[m.cursor].wsID) {
			if p.name == m.boardFocus || m.boardFocus == "" {
				return p.sel
			}
		}
		if ps := m.boardPanels(m.rows[m.cursor].env, m.rows[m.cursor].wsID); len(ps) > 0 {
			return ps[0].sel
		}
	}
	return nil
}

// pickTab shows window a in its board panel and, when typing is asked for,
// starts sending keys there without leaving the board.
func (m *Model) pickTab(wsID, panel string, a *proto.AgentView, typeInto bool) tea.Cmd {
	if m.boardTab == nil {
		m.boardTab = map[string]string{}
	}
	m.boardTab[wsID+"/"+panel] = a.ID
	m.boardFocus = panel
	if typeInto && (a.Lifecycle == model.LifecycleLive || a.Lifecycle == model.LifecycleShell) {
		m.mode = modeInteract
		m.lastFocused = a.ID
		return tea.Batch(m.watch(), m.call("agent.ack", proto.AgentRef{Agent: a.ID}, nil, ""))
	}
	return m.watch()
}

// cycleTab moves the focused panel's tab by d; cyclePanel moves the focus.
func (m *Model) cycleTab(d int) tea.Cmd {
	if m.cursor < 0 || m.cursor >= len(m.rows) || m.rows[m.cursor].wsID == "" {
		return nil
	}
	r := m.rows[m.cursor]
	for _, p := range m.boardPanels(r.env, r.wsID) {
		if p.name != m.boardFocus && m.boardFocus != "" {
			continue
		}
		idx := 0
		for i, a := range p.wins {
			if a == p.sel {
				idx = i
			}
		}
		n := len(p.wins)
		return m.pickTab(r.wsID, p.name, p.wins[((idx+d)%n+n)%n], false)
	}
	return nil
}

func (m *Model) cyclePanel(d int) tea.Cmd {
	if m.cursor < 0 || m.cursor >= len(m.rows) || m.rows[m.cursor].wsID == "" {
		return nil
	}
	r := m.rows[m.cursor]
	ps := m.boardPanels(r.env, r.wsID)
	if len(ps) == 0 {
		return nil
	}
	idx := 0
	for i, p := range ps {
		if p.name == m.boardFocus {
			idx = i
		}
	}
	n := len(ps)
	p := ps[((idx+d)%n+n)%n]
	return m.pickTab(r.wsID, p.name, p.sel, false)
}

// promptWorkspace is the workspace a new window goes in: the one under the
// cursor, else the environment's main one.
func (m *Model) promptWorkspace() string {
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		if ws := m.rowWorkspace(m.rows[m.cursor]); ws != "" {
			return ws
		}
	}
	return "main"
}

func (m *Model) promptWorkspaceName() string {
	id := m.promptWorkspace()
	if e := m.env(); e != nil {
		for _, ws := range e.state.Workspaces {
			if ws.ID == id {
				return ws.Name
			}
		}
	}
	return id
}

// newShell opens a shell window in the workspace under the cursor, named
// shell, shell2, shell3 as needed.
func (m *Model) newShell() tea.Cmd {
	e := m.env()
	if e == nil {
		return nil
	}
	ws := m.promptWorkspace()
	taken := map[string]bool{}
	for _, a := range e.state.Agents {
		if a.WorkspaceID == ws && a.Lifecycle != model.LifecycleGone {
			taken[a.Name] = true
		}
	}
	name := "shell"
	for n := 2; taken[name]; n++ {
		name = fmt.Sprintf("shell%d", n)
	}
	return m.call("agent.launch", proto.LaunchParams{Name: name, Workspace: ws, Profile: "shell"}, nil, "opened "+name)
}

// moveWindow swaps the selected window with its neighbour d places along.
func (m *Model) moveWindow(d int) tea.Cmd {
	a := m.selected()
	if a == nil {
		return nil
	}
	m.selectedID = a.ID // follow the row to its new place
	return m.call("window.move", proto.MoveParams{AgentRef: m.selectedRef(), Delta: d}, nil, "")
}

// rowWorkspace is the workspace a row belongs to, or "" for an environment header.
func (m *Model) rowWorkspace(r row) string {
	switch {
	case r.wsID != "":
		return r.wsID
	case r.agent != nil:
		return r.agent.WorkspaceID
	case r.item != nil:
		return r.item.ws
	}
	return ""
}

// foldAll folds every environment and workspace except the path to the row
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
	m.selectedID = ""
	m.rebuild()
	for i, row := range m.rows {
		if rowKey(row) == key {
			m.cursor = i
		}
	}
	m.snap(-1)
	m.afterMove()
	return m.watch()
}

// pickEnv jumps to environment n, unfolds it, and folds the others when it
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
	m.selectedID = ""
	m.rebuild()
	for i, r := range m.rows {
		if r.envHeader && r.env == target {
			m.cursor = i
			m.snap(1)
			m.afterMove()
			break
		}
	}
	return m.watch()
}

// toggleEnv folds or unfolds the environment or workspace under the cursor.
func (m *Model) toggleEnv() tea.Cmd {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	r := m.rows[m.cursor]
	switch {
	case r.envHeader:
		r.env.collapsed = !r.env.collapsed
	case r.wsID != "":
		if m.folded == nil {
			m.folded = map[string]bool{}
		}
		key := r.env.Name + "/" + r.wsID
		m.folded[key] = !m.folded[key]
	default:
		// On a window's row: fold the workspace it is in and land on its header.
		ws := m.rowWorkspace(r)
		if r.env == nil || ws == "" {
			return nil
		}
		if m.folded == nil {
			m.folded = map[string]bool{}
		}
		m.folded[r.env.Name+"/"+ws] = true
		m.selectedID = ""
		m.rebuild()
		for i, row := range m.rows {
			if row.wsID == ws && row.env == r.env {
				m.cursor = i
			}
		}
		m.snap(-1)
		m.afterMove()
		return m.watch()
	}
	m.selectedID = ""
	cur := m.cursor
	m.rebuild()
	m.cursor = min(cur, len(m.rows)-1)
	m.snap(-1)
	return nil
}

// sendKey writes one keystroke to the agent without waiting for a reply.
// It is a write to a local socket, done here so keys keep their order; the
// echo comes back as the next pushed frame.
func (m *Model) sendKey(text, key string) {
	a := m.target()
	if a == nil {
		return
	}
	p := proto.KeysParams{AgentRef: proto.AgentRef{Agent: a.ID}, Text: text}
	if key != "" {
		p.Keys = []string{key}
	}
	if m.send == nil || m.env() == nil {
		return
	}
	if err := m.send(m.env(), p); err != nil {
		m.flash, m.flashAt = "error: "+err.Error(), time.Now()
	}
}

// call runs a supervisor method off the UI thread and flashes the outcome.
func (m *Model) call(method string, params any, out any, okf string) tea.Cmd {
	e := m.env()
	if e == nil || e.Client == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("environment unreachable")} }
	}
	c := e.Client
	name := ""
	if a := m.selected(); a != nil {
		name = a.Name
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := c.Call(ctx, method, params, out); err != nil {
			return errMsg{err}
		}
		if strings.Contains(okf, "%s") {
			return flashMsg(fmt.Sprintf(okf, name))
		}
		return flashMsg(okf)
	}
}

func (m *Model) selectedRef() proto.AgentRef {
	if a := m.selected(); a != nil {
		return proto.AgentRef{Agent: a.ID}
	}
	return proto.AgentRef{}
}

// focus hands this client to the selected agent.
func (m *Model) focus() tea.Cmd {
	a := m.selected()
	if a == nil {
		return nil
	}
	m.lastFocused = a.ID
	e := m.env()
	if e == nil || e.Client == nil {
		return nil
	}
	c, id, ci, idx := e.Client, a.ID, e.client, e.idx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var res proto.FocusResult
		if err := c.Call(ctx, "agent.focus", proto.FocusParams{AgentRef: proto.AgentRef{Agent: id}, Client: ci}, &res); err != nil {
			return errMsg{err}
		}
		if res.Switched {
			return flashMsg("in " + res.Target + "; prefix+" + m.cfg.Tmux.ReturnKey + " comes back")
		}
		return execMsg{idx, res}
	}
}

func (m *Model) quit() tea.Cmd { return tea.Quit }

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input.SetWidth(max(10, m.width-6))
		m.watching = "" // the panel changed shape; watch again at the new size
		return m, m.watch()
	case stateMsg:
		if msg.env < len(m.envs) {
			m.envs[msg.env].state = msg.st
			m.envs[msg.env].Err = ""
		}
		m.rebuild()
		return m, m.watch()
	case eventMsg:
		if msg.env >= len(m.envs) {
			return m, nil
		}
		e, ev := m.envs[msg.env], msg.ev
		if ev.Type == "machine" {
			if ev.Machine != nil {
				mc := ev.Machine
				e.state.Machine = mc
				e.sample("load", mc.Load1)
				e.sample("cpu", mc.CPU)
				e.sample("mem", float64(mc.MemUsed))
				e.sample("rx", float64(mc.NetRx))
				e.sample("tx", float64(mc.NetTx))
				e.sample("dio", float64(mc.DiskRead+mc.DiskWrite))
			}
			if ev.Containers != nil {
				e.state.Containers = ev.Containers
				for name, cs := range ev.Containers {
					e.sample("c:"+name, cs.CPU)
				}
			}
			if ev.Extras != nil && !extrasEqual(e.state.Extras, ev.Extras) {
				e.state.Extras = ev.Extras
				m.rebuild()
			}
			return m, m.listenEnv(e)
		}
		if ev.Type == "screen" && ev.Screen != nil {
			if strings.Contains(m.watching, "/ws:") {
				if m.tiles != nil && m.env() == e {
					m.tiles[ev.Screen.Agent] = *ev.Screen
				}
				return m, m.listenEnv(e)
			}
			if a := m.selected(); a != nil && a.ID == ev.Screen.Agent && m.env() == e {
				if m.applyFrame(*ev.Screen) {
					return m, tea.Batch(m.listenEnv(e), m.rewatch())
				}
			}
			return m, m.listenEnv(e)
		}
		m.applyEvent(e, ev)
		if ev.Type == "resync" {
			return m, tea.Batch(m.reloadEnv(e, false), m.listenEnv(e))
		}
		return m, tea.Batch(m.listenEnv(e), m.watch())
	case disconnect:
		if msg.env >= len(m.envs) {
			return m, nil
		}
		e := m.envs[msg.env]
		e.Err = "connection lost; reconnecting"
		m.flash, m.flashAt = e.Name+": connection lost; reconnecting", time.Now()
		if e.Redial == nil {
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
			idx := e.idx
			return m, tea.Tick(5*time.Second, func(time.Time) tea.Msg { return disconnect{idx} })
		}
		e.Client, e.Err = msg.c, ""
		m.watching = ""
		m.flash, m.flashAt = e.Name+": reconnected", time.Now()
		return m, tea.Batch(m.reloadEnv(e, false), m.listenEnv(e))
	case tea.MouseClickMsg:
		mo := msg.Mouse()
		if mo.Button == tea.MouseLeft && m.width >= 100 && (mo.X == m.listWidth() || mo.X == m.listWidth()-1) && mo.Y > 0 && mo.Y < m.height-1 {
			m.dragging = true // the divider: drag to resize the list
			return m, nil
		}
		return m.click(mo)
	case tea.MouseMotionMsg:
		if m.dragging {
			m.listPref = max(20, min(msg.Mouse().X, m.width-40))
		}
		return m, nil
	case tea.MouseReleaseMsg:
		if m.dragging {
			m.dragging = false
			return m, m.setListWidth(msg.Mouse().X)
		}
		return m, nil
	case tea.PasteMsg:
		if m.mode == modeInteract {
			m.sendKey(msg.Content, "") // one request for the whole paste
		}
		return m, nil
	case previewMsg:
		return m, nil
	case flashMsg:
		m.flash, m.flashAt = string(msg), time.Now()
		return m, nil
	case errMsg:
		m.flash, m.flashAt = "error: "+msg.err.Error(), time.Now()
		return m, nil
	case tickMsg:
		return m, tick()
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
		cmd := exec.Command(argv[0], argv[1:]...)
		return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return execDone{msg.env, res.Session} })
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
		return m.key(msg)
	}
	return m, nil
}

func (m *Model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch m.mode {
	case modeInteract:
		if k == leaveKey {
			m.mode = modeNav
			return m, nil
		}
		if text, key, ok := tmuxKey(msg); ok {
			m.sendKey(text, key)
		}
		return m, nil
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
		return m, tea.Batch(cmd, m.watch())
	case modePalette:
		switch k {
		case "esc":
			m.mode = modeNav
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
				m.mode = modeNav
				if ok, why := a.Enabled(m); !ok {
					m.flash, m.flashAt = a.Title+": "+why, time.Now()
					return m, nil
				}
				return m, tea.Batch(a.Run(m), m.watch())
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
			m.mode = modeNav
			return m, nil
		case "enter":
			m.mode = modeNav
			return m, m.submitPrompt(m.input.Value())
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	// Navigate mode. A digit picks an environment: 1 is the first group, and so on.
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
	id, ok := m.keys[k]
	if !ok {
		if strings.HasPrefix(k, "alt+") {
			// Escape then a key, faster than the terminal distinguishes: treat as the key.
			return m.key(tea.KeyPressMsg{Code: msg.Code, Text: strings.TrimPrefix(k, "alt+")})
		}
		return m, nil
	}
	for _, a := range m.actions() {
		if a.ID == id {
			if ok, why := a.Enabled(m); !ok {
				m.flash, m.flashAt = a.Title+": "+why, time.Now()
				return m, nil
			}
			return m, tea.Batch(a.Run(m), m.watch())
		}
	}
	return m, nil
}

func (m *Model) openFilter() tea.Cmd {
	m.mode = modeFilter
	m.input.Prompt = "/ "
	m.input.Placeholder = "filter by workspace, agent, state"
	m.input.SetValue(m.filter)
	return m.input.Focus()
}

func (m *Model) openPalette() tea.Cmd {
	m.mode = modePalette
	m.input.Prompt = "> "
	m.input.Placeholder = "action"
	m.input.SetValue("")
	m.palette = m.paletteItems("")
	m.paletteIdx = 0
	return m.input.Focus()
}

func (m *Model) openPrompt(kind promptKind) tea.Cmd {
	m.mode, m.prompt = modePrompt, kind
	m.input.SetValue("")
	switch kind {
	case promptSend:
		m.input.Prompt = "send to " + m.selected().Name + ": "
		m.input.Placeholder = "one line, Enter sends"
	case promptLaunch:
		m.input.Prompt = "new window in " + m.promptWorkspaceName() + ": "
		m.input.Placeholder = "name [claude|codex|shell] [dir]    e.g. api codex"
	case promptNew:
		m.input.Prompt = "new project: "
		m.input.Placeholder = "name [git-url]"
	case promptRename:
		m.input.Prompt = "rename " + m.selected().Name + " to: "
		m.input.Placeholder = "a tmux window name"
	case promptKill:
		m.input.Prompt = "close " + m.selected().Workspace + "/" + m.selected().Name + " and end what runs in it? "
		m.input.Placeholder = "y to close, anything else keeps it"
	}
	return m.input.Focus()
}

func (m *Model) submitPrompt(text string) tea.Cmd {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	f := strings.Fields(text)
	switch m.prompt {
	case promptSend:
		return m.call("agent.send", proto.SendParams{AgentRef: m.selectedRef(), Text: text}, nil, "sent to %s")
	case promptLaunch:
		p := proto.LaunchParams{Name: f[0], Workspace: m.promptWorkspace()}
		if len(f) > 1 {
			p.Profile = f[1]
		}
		if len(f) > 2 {
			p.Dir = f[2]
		}
		return m.call("agent.launch", p, nil, "opened "+p.Name)
	case promptRename:
		return m.call("window.rename", proto.RenameParams{AgentRef: m.selectedRef(), Name: f[0]}, nil, "renamed to "+f[0])
	case promptKill:
		if strings.ToLower(f[0]) != "y" && strings.ToLower(f[0]) != "yes" {
			return nil
		}
		return m.call("window.kill", m.selectedRef(), nil, "%s closed")
	case promptNew:
		p := proto.CreateWorkspaceParams{Name: f[0]}
		if len(f) > 1 {
			p.GitURL = f[1]
		}
		return m.call("workspace.create", p, nil, "created "+p.Name)
	}
	return nil
}

// applyFrame folds a pushed frame into the screen: a full frame replaces
// it, a delta patches the rows that changed. A delta with no base to patch
// (a full frame was missed while the selection moved) returns true: the
// caller restarts the stream, whose first frame is always full.
func (m *Model) applyFrame(f proto.ScreenResult) (needFull bool) {
	debugf("frame agent=%s for=%s delta=%d rows=%d have=%d full=%d", f.Agent, m.screenFor, len(f.Delta), f.Rows, len(m.screen.Lines), len(f.Lines))
	if f.Delta != nil && m.screenFor == f.Agent && len(m.screen.Lines) == f.Rows {
		lines := append([]string{}, m.screen.Lines...)
		for i, l := range f.Delta {
			if i >= 0 && i < len(lines) {
				lines[i] = l
			}
		}
		f.Lines, f.Delta = lines, nil
	} else if f.Delta != nil {
		return true
	}
	m.screen, m.screenFor = f, f.Agent
	return false
}

// rewatch restarts the stream for the selected agent.
func (m *Model) rewatch() tea.Cmd {
	m.watching = ""
	return m.watch()
}

func extrasEqual(a, b map[string]proto.Extras) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func maxOf(vs []float64, floor float64) float64 {
	m := floor
	for _, v := range vs {
		if v > m {
			m = v
		}
	}
	return m
}

// fmtBytes renders bytes as G, M, or K with one decimal where it matters.
func fmtBytes(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%dM", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%dK", n>>10)
	}
	return fmt.Sprintf("%dB", n)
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

// click selects a row in the list or enters the agent's pane.
func (m *Model) click(mo tea.Mouse) (tea.Model, tea.Cmd) {
	if m.mode == modeHelp || m.mode == modePalette || m.mode == modePrompt {
		return m, nil
	}
	if mo.Button != tea.MouseLeft {
		return m, nil
	}
	listW := m.listWidth()
	if mo.X < listW {
		row := mo.Y - 1 + m.scroll()
		if row >= 0 && row < len(m.rows) && m.rows[row].selectable() {
			r := m.rows[row]
			if row == m.cursor && (r.envHeader || r.wsID != "") {
				return m, m.toggleEnv() // clicking a selected header folds it
			}
			m.cursor = row
			m.afterMove()
			return m, m.watch()
		}
		return m, nil
	}
	if listW < m.width {
		px := mo.X - listW - 1 // column within the panel
		if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != "" {
			wsID := m.rows[m.cursor].wsID
			// A board tab: show that window in its panel. A tile: type into it, in place.
			for _, ts := range m.tabSpans {
				if mo.Y == ts.y && px >= ts.x0 && px < ts.x1 {
					return m, m.pickTab(wsID, ts.panel, ts.agent, m.mode == modeInteract)
				}
			}
			for _, ts := range m.tileSpans {
				if mo.Y >= ts.y0-1 && mo.Y <= ts.y1 && (ts.x1 == 0 || (px >= ts.x0 && px < ts.x1)) {
					return m, m.pickTab(wsID, ts.panel, ts.agent, true)
				}
			}
			return m, nil
		}
		if m.mode != modeInteract {
			if a := m.selected(); a != nil && (a.Lifecycle == model.LifecycleLive || a.Lifecycle == model.LifecycleShell) {
				return m, m.interactStart()
			}
		}
	}
	return m, nil
}

// scroll is the first visible row of the list.
func (m *Model) scroll() int {
	h := m.listHeight()
	if m.cursor >= h {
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

// rebuild recomputes rows from every environment's state, keeping the
// selected agent selected.
func (m *Model) rebuild() {
	q := strings.ToLower(strings.TrimSpace(m.filter))
	var rows []row
	for _, e := range m.envs {
		rows = append(rows, row{env: e, envHeader: true})
		if e.collapsed {
			continue
		}
		rows = append(rows, m.envRows(e, q)...)
	}
	// Keep the cursor on the same thing: the same agent by id, else the same
	// header, server, or tunnel by key, else the same place. Only the very
	// first load picks a row by itself.
	firstLoad := len(m.rows) == 0
	var key string
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		key = rowKey(m.rows[m.cursor])
	}
	m.rows = rows
	if m.selectedID != "" {
		for i, r := range rows {
			if r.agent != nil && r.agent.ID == m.selectedID {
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
	}
	m.cursor = min(m.cursor, len(rows)-1)
	m.snap(1)
	if a := m.selected(); a != nil {
		m.selectedID = a.ID
	}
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
	case r.envHeader:
		return "env:" + name
	case r.wsID != "":
		return "ws:" + name + "/" + r.wsID
	case r.item != nil && r.item.kind == "server":
		return fmt.Sprintf("server:%s/%s/%d", name, r.item.ws, r.item.service.Port)
	case r.item != nil:
		return fmt.Sprintf("tunnel:%s/%s/%d", name, r.item.ws, r.item.tunnel.PID)
	case r.note != "":
		return "note:" + name + "/" + r.note
	}
	return ""
}

// envRows lists one environment's workspaces, windows, servers, and tunnels.
func (m *Model) envRows(e *env, q string) []row {
	ws := append([]model.Workspace{}, e.state.Workspaces...)
	rank := map[string]int{"main": 0, "session": 1, "managed": 2}
	sort.SliceStable(ws, func(i, j int) bool {
		if rank[ws[i].Kind] != rank[ws[j].Kind] {
			return rank[ws[i].Kind] < rank[ws[j].Kind]
		}
		return ws[i].Name < ws[j].Name
	})
	var rows []row
	if e.Err != "" && len(ws) == 0 {
		rows = append(rows, row{env: e, note: e.Err})
		return rows
	}
	for _, w := range ws {
		var agents []*proto.AgentView
		gone := 0
		for i := range e.state.Agents {
			a := &e.state.Agents[i]
			if a.WorkspaceID != w.ID {
				continue
			}
			if m.attentionOnly && a.Attention == model.AttentionNone {
				continue
			}
			if q != "" && !matches(q, e.Name+" "+w.Name+" "+a.Name+" "+string(a.Activity)+" "+string(a.Attention)+" "+a.Dir) {
				continue
			}
			if a.Lifecycle == model.LifecycleGone && !m.showGone && a.Attention == model.AttentionNone && q == "" {
				gone++
				continue
			}
			agents = append(agents, a)
		}
		sort.SliceStable(agents, func(i, j int) bool {
			gi, gj := agents[i].Lifecycle == model.LifecycleGone, agents[j].Lifecycle == model.LifecycleGone
			if gi != gj {
				return gj
			}
			if agents[i].Index != agents[j].Index {
				return agents[i].Index < agents[j].Index // tmux's own order, so moving a window moves its row
			}
			return agents[i].Name < agents[j].Name
		})
		extras := e.state.Extras[w.ID]
		if len(agents) == 0 && gone == 0 && (q != "" || m.attentionOnly) {
			continue
		}
		head := w.Name
		if w.Kind == "managed" {
			head += "  " + w.State
			if cs, ok := e.state.Containers[w.Container]; ok {
				head += fmt.Sprintf("  %.0f%% %s", cs.CPU, strings.TrimSuffix(strings.TrimSuffix(cs.Mem, "iB"), "B"))
			}
		}
		if m.folded[e.Name+"/"+w.ID] {
			need := 0
			for _, a := range agents {
				if a.Attention != model.AttentionNone {
					need++
				}
			}
			head = "▸ " + head + fmt.Sprintf("  %d", len(agents)+len(extras.Services)+len(extras.Tunnels))
			if need > 0 {
				head += fmt.Sprintf(" · %d!", need)
			}
			rows = append(rows, row{env: e, header: head, wsID: w.ID})
			continue
		}
		rows = append(rows, row{env: e, header: head, wsID: w.ID})
		for _, a := range agents {
			rows = append(rows, row{env: e, agent: a})
		}
		if q == "" && !m.attentionOnly {
			for _, svc := range extras.Services {
				svc := svc
				rows = append(rows, row{env: e, item: &item{kind: "server", ws: w.ID, wsName: w.Name, service: svc}})
			}
			for _, tn := range extras.Tunnels {
				tn := tn
				rows = append(rows, row{env: e, item: &item{kind: "tunnel", ws: w.ID, wsName: w.Name, tunnel: tn}})
			}
			if gone > 0 {
				rows = append(rows, row{env: e, note: fmt.Sprintf("%d gone  (%s shows)", gone, m.cfg.KeyFor("view.gone"))})
			}
		}
	}
	return rows
}

func firstInteresting(rows []row) int {
	for _, want := range []func(*proto.AgentView) bool{
		func(a *proto.AgentView) bool { return a.Attention != model.AttentionNone },
		func(a *proto.AgentView) bool { return a.Lifecycle == model.LifecycleLive },
	} {
		for i, r := range rows {
			if r.agent != nil && want(r.agent) {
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

func (m *Model) selected() *proto.AgentView {
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		return m.rows[m.cursor].agent
	}
	return nil
}

func (m *Model) selectedItem() *item {
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		return m.rows[m.cursor].item
	}
	return nil
}

// snap moves the cursor off header rows in direction dir.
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
}

func (m *Model) move(delta int) {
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

func (m *Model) afterMove() {
	if a := m.selected(); a != nil {
		m.selectedID = a.ID
		if a.ID != m.screenFor {
			m.screen = proto.ScreenResult{}
		}
	} else {
		m.selectedID = ""
	}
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

func (m *Model) attentionCount() int {
	n := 0
	for _, e := range m.envs {
		for _, a := range e.state.Agents {
			if a.Attention != model.AttentionNone {
				n++
			}
		}
	}
	return n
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

// nextAttention moves to the next agent that needs a person, in list order
// across every environment, wrapping around; a folded environment or
// workspace is unfolded to show it.
func (m *Model) nextAttention() {
	type hit struct {
		e  *env
		ws string
		a  *proto.AgentView
	}
	var hits []hit
	for _, e := range m.envs {
		for _, r := range m.envRowsUnfolded(e) {
			if r.agent != nil && r.agent.Attention != model.AttentionNone {
				hits = append(hits, hit{e, r.agent.WorkspaceID, r.agent})
			}
		}
	}
	if len(hits) == 0 {
		return
	}
	start := 0
	if cur := m.selected(); cur != nil {
		for i, h := range hits {
			if h.a.ID == cur.ID {
				start = i + 1
				break
			}
		}
	}
	h := hits[start%len(hits)]
	h.e.collapsed = false
	if m.folded != nil {
		delete(m.folded, h.e.Name+"/"+h.ws)
	}
	m.selectedID = h.a.ID
	m.rebuild()
	m.afterMove()
}

// envRowsUnfolded lists an environment's rows as if nothing were folded.
func (m *Model) envRowsUnfolded(e *env) []row {
	saved := m.folded
	m.folded = nil
	defer func() { m.folded = saved }()
	return m.envRows(e, "")
}

func (m *Model) listHeight() int { return max(1, m.height-2) }

// Rendering.

var (
	dim         = lipgloss.NewStyle().Faint(true)
	bold        = lipgloss.NewStyle().Bold(true)
	headerSt    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("4"))
	cursorSt    = lipgloss.NewStyle().Reverse(true)
	attnSt      = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	interactBar = lipgloss.NewStyle().Background(lipgloss.Color("3")).Foreground(lipgloss.Color("0")).Bold(true)
	errSt       = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	colors      = map[model.Activity]lipgloss.Style{
		model.ActivityWorking:     lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		model.ActivityWaiting:     lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true),
		model.ActivityIdle:        lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		model.ActivityDone:        lipgloss.NewStyle().Faint(true),
		model.ActivityFailed:      lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true),
		model.ActivityUnknown:     lipgloss.NewStyle().Faint(true),
		model.ActivityInterrupted: lipgloss.NewStyle().Foreground(lipgloss.Color("5")),
	}
	glyphs = map[model.Activity]string{
		model.ActivityWorking: "●", model.ActivityWaiting: "◆", model.ActivityIdle: "○",
		model.ActivityDone: "·", model.ActivityFailed: "✕", model.ActivityUnknown: "·", model.ActivityInterrupted: "◌",
	}
)

func (m *Model) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.width == 0 {
		v.SetContent("loading")
		return v
	}
	var body string
	switch m.mode {
	case modeHelp:
		body = m.viewHelp()
	case modePalette:
		body = m.viewPalette()
	default:
		body = m.viewMain()
	}
	content := lipgloss.JoinVertical(lipgloss.Left, m.viewHeader(), body, m.viewFooter())
	v.SetContent(content)
	onBoard := m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != ""
	switch {
	case m.mode == modeInteract && onBoard:
		if x, y := m.boardCur[0], m.boardCur[1]; x >= 0 && x < m.width && y > 0 && y < m.height-1 {
			v.Cursor = tea.NewCursor(x, y)
		}
	case m.mode == modeInteract && m.selected() != nil && m.screenFor == m.selected().ID && m.screen.Height > 0:
		// The agent's own cursor, placed where tmux says it is, inside the panel.
		x, y := m.listW+1+m.screen.CursorX, m.paneTop+m.screen.CursorY-m.paneSkip
		if x < m.width && y >= m.paneTop && y < m.height-1 {
			v.Cursor = tea.NewCursor(x, y)
		}
	}
	if m.mode == modeFilter || m.mode == modePrompt || m.mode == modePalette {
		if cur := m.input.Cursor(); cur != nil {
			if m.mode == modePalette {
				cur.Y = 2
			} else {
				cur.Y = m.height - 1
			}
			v.Cursor = cur
		}
	}
	return v
}

func (m *Model) viewHeader() string {
	n := m.attentionCount()
	windows, agents := m.counts()
	left := bold.Render(" eg ") + dim.Render(fmt.Sprintf(" %d agents · %d windows", agents, windows))
	if n > 0 {
		left += "  " + attnSt.Render(fmt.Sprintf("%d need you", n))
	}
	if m.attentionOnly {
		left += dim.Render("  [attention only]")
	}
	if m.filter != "" {
		left += dim.Render("  /" + m.filter)
	}
	right := dim.Render(time.Now().Format("15:04:05") + " ")
	if e := m.env(); e != nil {
		if mc := e.state.Machine; mc != nil && mc.MemTotal > 0 {
			stats := fmt.Sprintf("%s: cpu %s load %.2f  mem %s/%s  disk %s/%s  %d procs  up %s  ", e.Name,
				spark(e.hist["cpu"], 12, 100), mc.Load1, fmtBytes(mc.MemUsed), fmtBytes(mc.MemTotal), fmtBytes(mc.DiskUsed), fmtBytes(mc.DiskTotal), mc.Procs, model.FormatAge(mc.Uptime))
			if m.width-ansi.StringWidth(left)-ansi.StringWidth(right) > len(stats)+2 {
				right = dim.Render(stats) + right
			}
		}
	}
	gap := m.width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *Model) viewMain() string {
	h := m.listHeight()
	listW := m.listWidth()
	showPanel := m.mode == modeInteract || (m.showPreview && m.width >= 100)
	if !showPanel {
		listW = m.width
	}
	m.listW = listW
	list := m.viewList(listW, h)
	if !showPanel {
		return list
	}
	right := m.viewDetail(m.width-listW-1, h)
	divider := dim.Render(strings.Repeat("│\n", h-1) + "│")
	if m.dragging {
		divider = headerSt.Render(strings.Repeat("┃\n", h-1) + "┃")
	}
	if m.mode == modeInteract {
		// Unmistakable: the list fades, the frame turns the attention colour.
		list = dim.Render(ansi.Strip(list))
		divider = attnSt.Render(strings.Repeat("┃\n", h-1) + "┃")
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, list, divider, right)
}

func (m *Model) viewList(w, h int) string {
	lines := make([]string, 0, h)
	if len(m.rows) == 0 {
		msg := "no agents yet"
		if m.filter != "" || m.attentionOnly {
			msg = "nothing matches"
		}
		lines = append(lines, dim.Render("  "+msg))
	}
	// Scroll so the cursor stays visible.
	start := 0
	if m.cursor >= h {
		start = m.cursor - h + 1
	}
	for i := start; i < len(m.rows) && len(lines) < h; i++ {
		r := m.rows[i]
		switch {
		case r.agent != nil:
			lines = append(lines, m.renderAgent(r.agent, w, i == m.cursor))
		case r.item != nil:
			lines = append(lines, m.renderItem(r.item, w, i == m.cursor))
		case r.note != "":
			lines = append(lines, dim.Render(ansi.Truncate("     · "+r.note, w, "…")))
		case r.envHeader:
			lines = append(lines, m.renderEnv(r.env, w, i == m.cursor))
		default:
			line := ansi.Truncate(" "+r.header, w, "…")
			if i == m.cursor {
				lines = append(lines, cursorSt.Render(line+strings.Repeat(" ", max(0, w-ansi.StringWidth(line)))))
			} else {
				lines = append(lines, headerSt.Render(line))
			}
		}
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, w, "") + strings.Repeat(" ", max(0, w-ansi.StringWidth(l)))
	}
	return strings.Join(lines, "\n")
}

func (m *Model) renderAgent(a *proto.AgentView, w int, selected bool) string {
	st := colors[a.Activity]
	glyph := glyphs[a.Activity]
	state := string(a.Activity)
	if a.Lifecycle != model.LifecycleLive {
		state, glyph, st = string(a.Lifecycle), "·", dim
		if a.Lifecycle == model.LifecycleShell {
			glyph = "$"
		}
		if a.Activity == model.ActivityFailed {
			state, glyph, st = "failed", "✕", colors[model.ActivityFailed]
		}
	}
	if a.Stale {
		state += "?"
	}
	if a.Inferred && a.Lifecycle == model.LifecycleLive && a.Activity != model.ActivityUnknown {
		state += "~"
	}
	// Age is how old the agent's own last report is; an inference has no age worth a column.
	age := ""
	if !a.Observation.At.IsZero() && a.Observation.Source == model.SourceHook {
		age = model.FormatAge(time.Since(a.Observation.At))
	}
	mark := " "
	if a.Attention != model.AttentionNone {
		mark = "!"
	}
	if state == string(model.ActivityInterrupted) {
		state = "halted" // the list is narrow; the detail block says "interrupted"
	}
	if a.Lifecycle == model.LifecycleLive && len(a.Serving) > 0 && (a.Activity == model.ActivityUnknown || a.Observation.Source != model.SourceHook) {
		state, glyph, st = fmt.Sprintf(":%d", a.Serving[0]), "⇄", headerSt // a server: what it listens on
	} else if a.Lifecycle == model.LifecycleLive && a.Activity == model.ActivityUnknown {
		// Nothing reported: say nothing, not "unknown". What runs is the only fact, when it adds one.
		state, glyph, st = "", "·", dim
		switch {
		case a.Profile != "" && !strings.HasPrefix(a.Name, a.Profile):
			state = a.Profile
		case a.Profile == "" && a.Command != "" && a.Command != a.Name && !strings.HasPrefix(a.Name, a.Command):
			state = ansi.Truncate(a.Command, 8, "…")
		}
	}
	if a.Lifecycle == model.LifecycleShell {
		state = ""
	}
	// Columns: " ! g name… state age" with the name taking what is left.
	const stateW, ageW = 8, 3
	nameW := max(6, w-5-1-stateW-1-ageW)
	name := ansi.Truncate(a.Name, nameW, "…")
	name += strings.Repeat(" ", nameW-ansi.StringWidth(name))
	stateCol := fmt.Sprintf("%-*s", stateW, ansi.Truncate(state, stateW, ""))
	ageCol := fmt.Sprintf("%*s", ageW, age)
	if selected {
		plain := " " + mark + " " + glyph + " " + name + " " + stateCol + " " + ageCol
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	if mark == "!" {
		mark = attnSt.Render(mark)
	}
	return " " + mark + " " + st.Render(glyph) + " " + name + " " + st.Render(stateCol) + " " + dim.Render(ageCol)
}

// renderEnv draws an environment's header row.
func (m *Model) renderEnv(e *env, w int, selected bool) string {
	arrow := "▾"
	if e.collapsed {
		arrow = "▸"
	}
	label := arrow + " " + e.Name
	if e.state.Host != "" {
		label += "  " + e.state.Host
	}
	n, need := 0, 0
	for _, a := range e.state.Agents {
		if a.Lifecycle == model.LifecycleGone {
			continue
		}
		n++
		if a.Attention != model.AttentionNone {
			need++
		}
	}
	right := fmt.Sprintf("%d", n)
	if need > 0 {
		right = fmt.Sprintf("%d!", need)
	}
	if e.Err != "" {
		right = "off"
	}
	pad := max(1, w-ansi.StringWidth(label)-ansi.StringWidth(right))
	plain := label + strings.Repeat(" ", pad) + right
	if selected {
		return cursorSt.Render(ansi.Truncate(plain, w, "…"))
	}
	out := bold.Render(label) + strings.Repeat(" ", pad)
	if need > 0 {
		return out + attnSt.Render(right)
	}
	return out + dim.Render(right)
}

// viewEnv is the detail pane for an environment: the machine itself.
func (m *Model) viewEnv(e *env, w, h int) string {
	var b strings.Builder
	title := " " + e.Name
	if e.state.Host != "" {
		title += "  " + e.state.Host
	}
	if e.Box != nil {
		title += dim.Render("  via ssh " + e.Box.Host)
	} else {
		title += dim.Render("  this machine")
	}
	b.WriteString(bold.Render(title) + "\n")
	if e.Err != "" {
		b.WriteString(errSt.Render(" "+e.Err) + "\n")
	}
	for _, l := range m.statsLines(e, w) {
		b.WriteString(l + "\n")
	}
	windows, agents := 0, 0
	for _, a := range e.state.Agents {
		if a.Lifecycle != model.LifecycleGone {
			windows++
			if isAgent(a) {
				agents++
			}
		}
	}
	b.WriteString(fmt.Sprintf(" windows   %d in %d workspaces, %d running an agent\n", windows, len(e.state.Workspaces), agents))
	b.WriteString("\n" + dim.Render(" Enter folds or unfolds this environment in the list"))
	out := strings.Split(b.String(), "\n")
	for len(out) < h {
		out = append(out, "")
	}
	for i, l := range out[:h] {
		t := ansi.Truncate(l, w, "…")
		out[i] = t + strings.Repeat(" ", max(0, w-ansi.StringWidth(t)))
	}
	return strings.Join(out[:h], "\n")
}

// renderItem draws a server or tunnel row.
func (m *Model) renderItem(it *item, w int, selected bool) string {
	var plain string
	switch it.kind {
	case "server":
		svc := it.service
		label := fmt.Sprintf(":%d", svc.Port)
		if svc.HostPort > 0 {
			label += fmt.Sprintf("→%d", svc.HostPort)
		}
		proc := svc.Proc
		if proc == "" {
			proc = "?"
		}
		plain = fmt.Sprintf("   ⇄ %-14s %s", ansi.Truncate(proc, 14, "…"), label)
	case "tunnel":
		plain = "   ⇅ " + ansi.Truncate(strings.TrimPrefix(it.tunnel.Command, "ssh "), w-6, "…")
	}
	plain = ansi.Truncate(plain, w, "…")
	if selected {
		return cursorSt.Render(plain + strings.Repeat(" ", max(0, w-ansi.StringWidth(plain))))
	}
	return dim.Render(plain)
}

// viewItem is the detail pane for a server or tunnel.
func (m *Model) viewItem(it *item, w, h int) string {
	var b strings.Builder
	switch it.kind {
	case "server":
		svc := it.service
		b.WriteString(bold.Render(fmt.Sprintf(" %s  server on :%d", it.wsName, svc.Port)) + "\n")
		if svc.Proc != "" {
			b.WriteString(fmt.Sprintf(" process   %s (pid %d)\n", svc.Proc, svc.PID))
		}
		if svc.Bind != "" {
			b.WriteString(dim.Render(" bound to  "+svc.Bind) + "\n")
		}
		if svc.HostPort > 0 {
			b.WriteString(fmt.Sprintf(" on box    127.0.0.1:%d (docker maps it)\n", svc.HostPort))
			b.WriteString(dim.Render(fmt.Sprintf(" from here ssh -N -L %d:localhost:%d BOX, or bin/egdir-remote tunnel %s", svc.Port, svc.HostPort, it.wsName)) + "\n")
		} else if it.ws == "main" {
			b.WriteString(dim.Render(fmt.Sprintf(" from here ssh -N -L %d:localhost:%d BOX", svc.Port, svc.Port)) + "\n")
		}
	case "tunnel":
		tn := it.tunnel
		b.WriteString(bold.Render(" "+it.wsName+"  tunnel") + "\n")
		b.WriteString(" command   " + tn.Command + "\n")
		b.WriteString(fmt.Sprintf(" pid       %d\n", tn.PID))
		if len(tn.Ports) > 0 {
			b.WriteString(fmt.Sprintf(" ports     %v\n", tn.Ports))
		}
	}
	b.WriteString("\n" + dim.Render(" observed, not managed: eg lists what is listening and what forwards; it does not start or stop these yet"))
	out := strings.Split(b.String(), "\n")
	for len(out) < h {
		out = append(out, "")
	}
	for i, l := range out[:h] {
		out[i] = ansi.Truncate(l, w, "…") + strings.Repeat(" ", max(0, w-ansi.StringWidth(ansi.Truncate(l, w, "…"))))
	}
	return strings.Join(out[:h], "\n")
}

// boardPanel sorts a window into a board panel: agents (any profile),
// servers (something listening), or shells, which also holds tools such
// as editors.
func boardPanel(a *proto.AgentView) string {
	switch {
	case a.Profile != "" && a.Profile != "shell":
		return "agents"
	case a.Lifecycle == model.LifecycleShell:
		return "shells"
	case len(a.Serving) > 0:
		return "servers"
	default:
		return "shells"
	}
}

var panelOrder = []string{"agents", "shells", "servers"}

// boardPanelView is one panel of the board: its windows and the tab shown.
type boardPanelView struct {
	name string
	wins []*proto.AgentView
	sel  *proto.AgentView
}

// boardPanels is a workspace's windows by panel, windows that need you first.
func (m *Model) boardPanels(e *env, wsID string) []boardPanelView {
	by := map[string][]*proto.AgentView{}
	for i := range e.state.Agents {
		a := &e.state.Agents[i]
		if a.WorkspaceID == wsID && hasPane(a) {
			k := boardPanel(a)
			by[k] = append(by[k], a)
		}
	}
	var out []boardPanelView
	for _, name := range panelOrder {
		wins := by[name]
		if len(wins) == 0 {
			continue
		}
		sort.SliceStable(wins, func(i, j int) bool {
			ai, aj := wins[i].Attention != model.AttentionNone, wins[j].Attention != model.AttentionNone
			if ai != aj {
				return ai
			}
			if wins[i].Index != wins[j].Index {
				return wins[i].Index < wins[j].Index
			}
			return wins[i].Name < wins[j].Name
		})
		p := boardPanelView{name: name, wins: wins}
		want := m.boardTab[wsID+"/"+name]
		for _, a := range wins {
			if a.ID == want {
				p.sel = a
			}
		}
		if p.sel == nil {
			p.sel = wins[0]
		}
		out = append(out, p)
	}
	return out
}

// viewBoard is a workspace as panels: agents, shells, servers, each a row of
// tabs over the window shown, and the machine's stats down the right side.
// Click a tab to show that window, click the window to type into it.
func (m *Model) viewBoard(e *env, wsID string, w, h int) string {
	m.tileSpans, m.tabSpans = nil, nil
	m.boardCur = [2]int{-1, -1}
	panels := m.boardPanels(e, wsID)
	if len(panels) == 0 {
		return m.viewWorkspace(e, wsID, w, h)
	}
	if m.boardFocus == "" {
		m.boardFocus = panels[0].name
	}
	statsW := 0
	if w >= 100 {
		statsW = min(44, w/3)
	}
	leftW := w - statsW
	if statsW > 0 {
		leftW--
	}
	body := h - 1
	weight := func(name string) int {
		if name == "agents" {
			return 2
		}
		return 1
	}
	total := 0
	for _, p := range panels {
		total += weight(p.name)
	}
	pad := func(l string, width int) string {
		l = ansi.Truncate(l, width, "")
		return l + strings.Repeat(" ", max(0, width-ansi.StringWidth(l)))
	}
	left := make([]string, 0, body)
	y := 0
	typing := m.mode == modeInteract
	for i, p := range panels {
		ph := body * weight(p.name) / max(1, total)
		if i == len(panels)-1 {
			ph = body - y
		}
		ph = max(4, ph)
		if y+ph > body {
			ph = body - y
		}
		if ph < 2 {
			break
		}
		// The heading: the panel's name, then a tab per window.
		focused := p.name == m.boardFocus
		var hb strings.Builder
		title := " " + p.name + " "
		switch {
		case focused && typing:
			title = interactBar.Render(" TYPING INTO " + p.sel.Name + " ")
		case focused:
			title = headerSt.Render(title)
		default:
			title = dim.Render(title)
		}
		hb.WriteString(title + " ")
		x := ansi.StringWidth(title) + 1
		for _, a := range p.wins {
			lab := " " + a.Name + " "
			if a.Attention != model.AttentionNone {
				lab = " !" + a.Name + " "
			}
			lw := ansi.StringWidth(lab)
			if x+lw > leftW {
				break
			}
			st := dim
			switch {
			case a == p.sel && focused:
				st = cursorSt
			case a == p.sel:
				st = bold
			case a.Attention != model.AttentionNone:
				st = attnSt
			}
			m.tabSpans = append(m.tabSpans, tabSpan{y: y + 2, x0: x, x1: x + lw, panel: p.name, agent: a})
			hb.WriteString(st.Render(lab) + " ")
			x += lw + 1
		}
		hb.WriteString(dim.Render(strings.Repeat("─", max(0, leftW-x))))
		left = append(left, pad(hb.String(), leftW))
		// The window itself: the bottom of its pane, as many rows as the panel has.
		frame := m.tiles[p.sel.ID]
		tail := frame.Lines
		if len(tail) > ph-1 {
			tail = tail[len(tail)-(ph-1):]
		}
		if focused && typing && frame.Height > 0 {
			// Where the pane's cursor lands on screen: its row in the frame, less the rows cut from the top.
			row := frame.CursorY - (len(frame.Lines) - len(tail))
			if row >= 0 && row < len(tail) {
				m.boardCur = [2]int{m.listW + 1 + 1 + frame.CursorX, y + 3 + row}
			}
		}
		for k := 0; k < ph-1; k++ {
			l := ""
			if k < len(tail) {
				l = " " + tail[k] + "\x1b[0m"
			}
			left = append(left, pad(l, leftW))
		}
		m.tileSpans = append(m.tileSpans, tileSpan{y0: y + 3, y1: y + ph + 1, x0: 0, x1: leftW, panel: p.name, agent: p.sel})
		y += ph
	}
	for len(left) < body {
		left = append(left, strings.Repeat(" ", leftW))
	}
	var stats []string
	if statsW > 0 {
		head := bold.Render(" " + e.Name)
		if e.state.Host != "" {
			head += dim.Render("  " + e.state.Host)
		}
		stats = append([]string{head}, m.statsLines(e, statsW)...)
	}
	out := []string{ansi.Truncate(m.workspaceTitle(e, wsID), w, "…")}
	for yy := 0; yy < body; yy++ {
		line := left[yy]
		if statsW > 0 {
			sl := ""
			if yy < len(stats) {
				sl = stats[yy]
			}
			line += dim.Render("│") + pad(sl, statsW)
		}
		out = append(out, line)
	}
	return strings.Join(out[:h], "\n")
}

// statsLines is the machine block: cpu, memory, network and disk, each as
// its numbers now and a chart of the last minutes, then the containers.
func (m *Model) statsLines(e *env, w int) []string {
	mc := e.state.Machine
	if mc == nil || mc.MemTotal == 0 {
		return []string{dim.Render(" no stats yet")}
	}
	cw := max(10, min(w-2, histLen))
	var out []string
	add := func(l string) { out = append(out, l) }
	label := func(name, val string) string { return bold.Render(" "+name) + dim.Render("  "+val) }
	span := model.FormatAge(time.Duration(min(len(e.hist["cpu"]), cw)) * m.cfg.Supervisor.Poll.Duration)
	add(label("cpu", fmt.Sprintf("%.0f%% · load %.2f · last %s", mc.CPU, mc.Load1, span)))
	for _, r := range chart(e.hist["cpu"], cw, 3, 100) {
		add(" " + headerSt.Render(r))
	}
	add(label("memory", fmt.Sprintf("%s of %s", fmtBytes(mc.MemUsed), fmtBytes(mc.MemTotal))))
	for _, r := range chart(e.hist["mem"], cw, 2, float64(mc.MemTotal)) {
		add(" " + colors[model.ActivityIdle].Render(r))
	}
	add(label("network", fmt.Sprintf("↓ %s/s  ↑ %s/s", fmtBytes(mc.NetRx), fmtBytes(mc.NetTx))))
	add(" " + colors[model.ActivityWorking].Render(spark(e.hist["rx"], cw, 1)))
	add(" " + colors[model.ActivityWaiting].Render(spark(e.hist["tx"], cw, 1)))
	add(label("disk", fmt.Sprintf("%s of %s", fmtBytes(mc.DiskUsed), fmtBytes(mc.DiskTotal))))
	add(" " + bar(float64(mc.DiskUsed)/float64(max(1, mc.DiskTotal)), cw))
	if mc.OS == "linux" {
		add(label("disk io", fmt.Sprintf("r %s/s  w %s/s", fmtBytes(mc.DiskRead), fmtBytes(mc.DiskWrite))))
		add(" " + colors[model.ActivityDone].Render(spark(e.hist["dio"], cw, 1)))
	}
	add(dim.Render(fmt.Sprintf(" %d procs · up %s", mc.Procs, model.FormatAge(mc.Uptime))))
	if len(e.state.Containers) > 0 {
		add("")
		add(bold.Render(" containers"))
		names := make([]string, 0, len(e.state.Containers))
		for n := range e.state.Containers {
			names = append(names, n)
		}
		sort.Strings(names)
		nw := max(8, w-2-18-8)
		for _, n := range names {
			cs := e.state.Containers[n]
			add(fmt.Sprintf(" %-*s %s %3.0f%% %s", nw, ansi.Truncate(n, nw, "…"), headerSt.Render(spark(e.hist["c:"+n], 10, 100)), cs.CPU, cs.Mem))
		}
	}
	return out
}

func (m *Model) workspaceTitle(e *env, wsID string) string {
	for _, ws := range e.state.Workspaces {
		if ws.ID == wsID {
			t := bold.Render(" "+ws.Name) + dim.Render("  on "+e.Name+" · click a tile to type into it")
			if ws.Kind == "managed" {
				if cs, ok := e.state.Containers[ws.Container]; ok {
					t += dim.Render(fmt.Sprintf(" · %.0f%% cpu %s", cs.CPU, cs.Mem))
				}
			}
			return t
		}
	}
	return " " + wsID
}

// viewWorkspace is the detail pane for a workspace header.
func (m *Model) viewWorkspace(e *env, wsID string, w, h int) string {
	var ws *model.Workspace
	for i := range e.state.Workspaces {
		if e.state.Workspaces[i].ID == wsID {
			ws = &e.state.Workspaces[i]
		}
	}
	var b strings.Builder
	if ws == nil {
		b.WriteString(" (gone)\n")
	} else {
		b.WriteString(bold.Render(" "+ws.Name) + dim.Render("  "+ws.Kind+" on "+e.Name) + "\n")
		if ws.Kind == "managed" {
			b.WriteString(fmt.Sprintf(" state     %s\n container %s\n", ws.State, ws.Container))
			if cs, ok := e.state.Containers[ws.Container]; ok {
				b.WriteString(fmt.Sprintf(" cpu       %.1f%%\n mem       %s\n", cs.CPU, cs.Mem))
			}
		} else {
			b.WriteString(" session   " + ws.Session + "\n")
			if ws.Location != "" {
				b.WriteString(" projects  " + ws.Location + "\n")
			}
		}
		n, need := 0, 0
		for _, a := range e.state.Agents {
			if a.WorkspaceID == wsID && a.Lifecycle != model.LifecycleGone {
				n++
				if a.Attention != model.AttentionNone {
					need++
				}
			}
		}
		ex := e.state.Extras[wsID]
		b.WriteString(fmt.Sprintf(" windows   %d (%d need you)\n servers   %d\n tunnels   %d\n", n, need, len(ex.Services), len(ex.Tunnels)))
	}
	b.WriteString("\n" + dim.Render(" Enter or "+m.keysFor("env.toggle")+" folds or unfolds this workspace"))
	out := strings.Split(b.String(), "\n")
	for len(out) < h {
		out = append(out, "")
	}
	for i, l := range out[:h] {
		tl := ansi.Truncate(l, w, "…")
		out[i] = tl + strings.Repeat(" ", max(0, w-ansi.StringWidth(tl)))
	}
	return strings.Join(out[:h], "\n")
}

// detailHeader is what eg knows about a window: the block above its pane,
// shown whether you are reading the pane or typing into it.
func (m *Model) detailHeader(a *proto.AgentView, w int) []string {
	var b strings.Builder
	title := bold.Render(" "+a.Workspace+"/"+a.Name) + dim.Render("  "+a.Target)
	b.WriteString(ansi.Truncate(title, w, "…") + "\n")
	st := colors[a.Activity]
	line := " " + st.Render(string(a.Activity))
	if a.Stale {
		line += errSt.Render(" stale")
	}
	b.WriteString(ansi.Truncate(line, w, "…") + "\n")
	// Evidence: where the state came from and how old it is. Unknown and stale states say so.
	ev := " evidence  "
	switch {
	case a.Observation.At.IsZero():
		ev += "none yet: no hook has reported for this window"
	default:
		src := string(a.Observation.Source)
		if src == "" {
			src = "unknown"
		}
		if a.Inferred {
			src += " (inferred, not reported by the agent)"
		}
		ev += src + ", " + model.FormatAge(time.Since(a.Observation.At)) + " ago"
		if a.Observation.Event != "" {
			ev += ", " + a.Observation.Event
		}
		if a.Stale {
			ev += "; no fresh report, the turn may have ended without a Stop hook"
		}
	}
	b.WriteString(ansi.Truncate(dim.Render(ev), w, "…") + "\n")
	lc := " " + string(a.Lifecycle)
	if a.Command != "" {
		lc += dim.Render("  running " + a.Command)
	}
	if a.Dead {
		lc += dim.Render("  (pane kept after exit)")
	}
	if a.Lifecycle == model.LifecycleShell && a.Observation.At.IsZero() {
		lc += dim.Render("  a terminal; Enter or click to use it")
	}
	if a.Lifecycle == model.LifecycleGone {
		lc += dim.Render("  the window closed; " + m.cfg.KeyFor("agent.resume") + " reopens it")
	}
	b.WriteString(ansi.Truncate(lc, w, "…") + "\n")
	if a.Proc != nil {
		b.WriteString(ansi.Truncate(dim.Render(fmt.Sprintf(" process   pid %d · %.1f%% cpu · %s · %d procs · up %s", a.Proc.PID, a.Proc.CPU, fmtBytes(a.Proc.RSS), a.Proc.Count, model.FormatAge(a.Proc.Up))), w, "…") + "\n")
	}
	if len(a.Serving) > 0 {
		ports := make([]string, len(a.Serving))
		for i, p := range a.Serving {
			ports[i] = fmt.Sprintf(":%d", p)
		}
		b.WriteString(ansi.Truncate(" serving   "+strings.Join(ports, " "), w, "…") + "\n")
	}
	if a.Git != nil {
		g := " git       " + a.Git.Branch
		if a.Git.Changed > 0 {
			g += fmt.Sprintf(" · %d changed", a.Git.Changed)
		} else {
			g += " · clean"
		}
		if a.Git.Worktree != "" {
			g += " · worktree of " + filepath.Base(a.Git.Worktree)
		}
		b.WriteString(ansi.Truncate(dim.Render(g), w, "…") + "\n")
	}
	if a.Attention != model.AttentionNone {
		b.WriteString(ansi.Truncate(" "+attnSt.Render("needs you  "+attentionWhy(a.Attention)), w, "…") + "\n")
	}
	if a.Observation.Message != "" {
		b.WriteString(ansi.Truncate(" it said   "+a.Observation.Message, w, "…") + "\n")
	}
	b.WriteString(ansi.Truncate(dim.Render(" "+a.Dir), w, "…") + "\n")
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}

func (m *Model) viewDetail(w, h int) string {
	if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].envHeader {
		return m.viewEnv(m.rows[m.cursor].env, w, h)
	}
	if m.cursor >= 0 && m.cursor < len(m.rows) && m.rows[m.cursor].wsID != "" {
		return m.viewBoard(m.rows[m.cursor].env, m.rows[m.cursor].wsID, w, h)
	}
	if it := m.selectedItem(); it != nil {
		return m.viewItem(it, w, h)
	}
	a := m.selected()
	if a == nil {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, dim.Render("select an agent"))
	}
	header := m.detailHeader(a, w)
	var b strings.Builder
	for _, l := range header {
		b.WriteString(l + "\n")
	}
	used := strings.Count(b.String(), "\n")
	if a.Lifecycle == model.LifecycleGone {
		b.WriteString(dim.Render(strings.Repeat("─", max(0, w))) + "\n")
		b.WriteString(dim.Render(" no window to show. "+m.cfg.KeyFor("agent.resume")+" opens a new one here, the same way it ran before.") + "\n")
	} else if m.mode == modeInteract {
		// The banner replaces the rule; below it the pane, live, with its cursor.
		banner := interactBar.Render(" TYPING INTO "+a.Workspace+"/"+a.Name+" ") + dim.Render("  every key goes to this window · "+leaveKey+" back to the list")
		b.WriteString(ansi.Truncate(banner, w, "…") + "\n")
		used++
		m.paneTop = 1 + used // screen row of the pane's first line (the header row is 0)
		avail := h - used
		rows := m.screen.Lines
		if m.screenFor != a.ID {
			rows = []string{dim.Render("…")}
		}
		m.paneSkip = 0
		if len(rows) > avail {
			m.paneSkip = len(rows) - avail
			rows = rows[m.paneSkip:]
		}
		for i := 0; i < avail; i++ {
			l := ""
			if i < len(rows) {
				l = rows[i] + "\x1b[0m"
			}
			b.WriteString(ansi.Truncate(l, w, "") + "\n")
		}
	} else if m.showPreview && h-used > 2 {
		// A labelled rule in the header colour: above it is what eg knows, below it the pane itself.
		label := " " + a.Target + " "
		b.WriteString(headerSt.Render("━━"+label+strings.Repeat("━", max(0, w-2-ansi.StringWidth(label)))) + "\n")
		used++
		avail := h - used
		lines := m.screen.Lines
		if m.screenFor != a.ID {
			lines = []string{dim.Render("…")}
		}
		for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[len(lines)-1])) == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) > avail {
			lines = lines[len(lines)-avail:]
		}
		for _, l := range lines {
			// Same column as interact mode, so entering the pane does not shift it.
			b.WriteString(ansi.Truncate(l+"\x1b[0m", w, "") + "\n")
		}
	}
	out := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	for len(out) < h {
		out = append(out, "")
	}
	if len(out) > h {
		out = out[:h]
	}
	for i, l := range out {
		out[i] = l + strings.Repeat(" ", max(0, w-ansi.StringWidth(l)))
	}
	return strings.Join(out, "\n")
}

// attentionWhy says what an attention kind means without claiming more than
// the agent reported: "waiting" covers a question, a permission ask, or any
// other dialog, and only its screen tells which.
func attentionWhy(a model.Attention) string {
	switch a {
	case model.AttentionWaiting:
		return "waiting for input: a question, a permission ask, or a dialog; its screen says which"
	case model.AttentionFailed:
		return "failed: the process left mid-turn or reported an error"
	case model.AttentionCompleted:
		return "a turn finished since you last looked"
	case model.AttentionExited:
		return "the process exited; the window shows a shell or its last screen"
	}
	return string(a)
}

func (m *Model) viewPalette() string {
	h := m.listHeight()
	var b strings.Builder
	b.WriteString(" " + m.input.View() + "\n")
	b.WriteString(dim.Render(" "+strings.Repeat("─", max(0, m.width-2))) + "\n")
	shown := 0
	for i, a := range m.palette {
		if shown >= h-2 {
			break
		}
		ok, why := a.Enabled(m)
		keys := m.keysFor(a.ID)
		line := fmt.Sprintf(" %-44s %-14s %s", ansi.Truncate(a.Title, 44, "…"), dim.Render(keys), dim.Render(a.ID))
		if !ok {
			line = dim.Render(fmt.Sprintf(" %-44s %-14s %s", ansi.Truncate(a.Title, 44, "…"), keys, "("+why+")"))
		}
		if i == m.paletteIdx {
			plain := ansi.Strip(line)
			line = cursorSt.Render(plain + strings.Repeat(" ", max(0, m.width-ansi.StringWidth(plain))))
		}
		b.WriteString(ansi.Truncate(line, m.width, "…") + "\n")
		shown++
	}
	for shown < h-2 {
		b.WriteString("\n")
		shown++
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *Model) viewHelp() string {
	ids := make([]string, 0, len(m.cfg.Keys))
	titles := map[string]string{}
	for _, a := range m.actions() {
		titles[a.ID] = a.Title
		ids = append(ids, a.ID)
	}
	var b strings.Builder
	b.WriteString(bold.Render(" keys") + dim.Render("  (edit [keys] in "+config.Path()+")") + "\n\n")
	for _, id := range ids {
		b.WriteString(fmt.Sprintf(" %-16s %-44s %s\n", m.keysFor(id), titles[id], dim.Render(id)))
	}
	b.WriteString("\n" + bold.Render(" in the right pane ("+m.keysFor("agent.interact")+", or click it)") + "\n")
	b.WriteString(" every key goes to the agent; " + leaveKey + " returns to the list\n")
	b.WriteString("\n" + bold.Render(" inside an agent (attached full screen)") + "\n")
	if e := m.env(); e != nil && e.Box != nil {
		b.WriteString(" prefix+" + m.cfg.Tmux.ReturnKey + " in your own tmux, bound to `eg back`, or the box's prefix+d: back to this overview\n")
	} else {
		b.WriteString(" prefix+" + m.cfg.Tmux.ReturnKey + "          back to this overview (runs `eg back`)\n")
	}
	b.WriteString(dim.Render(" the agent's own keys work as usual; eg is not in the way") + "\n\n")
	b.WriteString(bold.Render(" states") + "\n")
	b.WriteString(" " + colors[model.ActivityWorking].Render("● working") + "  " + colors[model.ActivityWaiting].Render("◆ waiting") + "  " +
		colors[model.ActivityIdle].Render("○ idle") + "  " + colors[model.ActivityFailed].Render("✕ failed") + "  " + dim.Render("$ shell  · done/exited/gone") + "\n")
	b.WriteString(dim.Render(" ? = reported long ago (not refreshed)   ~ = inferred from tmux, not reported by the agent   ! = needs you") + "\n")
	lines := strings.Split(b.String(), "\n")
	for len(lines) < m.listHeight() {
		lines = append(lines, "")
	}
	return strings.Join(lines[:m.listHeight()], "\n")
}

func (m *Model) viewFooter() string {
	switch m.mode {
	case modeFilter, modePrompt:
		return " " + m.input.View()
	case modePalette:
		return dim.Render(" enter runs, esc closes")
	case modeHelp:
		return dim.Render(" esc closes help")
	case modeInteract:
		return interactBar.Render(" "+leaveKey+" back to the list ") + dim.Render("  every other key goes to the window · click a row to switch")
	}
	if m.flash != "" && time.Since(m.flashAt) < 6*time.Second {
		if strings.HasPrefix(m.flash, "error") {
			return " " + errSt.Render(ansi.Truncate(m.flash, m.width-2, "…"))
		}
		return " " + ansi.Truncate(m.flash, m.width-2, "…")
	}
	hint := func(id, label string) string {
		return bold.Render(m.cfg.KeyFor(id)) + dim.Render(" "+label)
	}
	parts := []string{hint("nav.down", "move"), hint("agent.interact", "type into"), hint("agent.focus", "full screen"), hint("agent.next_attention", "next!"), hint("agent.last", "last"),
		hint("agent.send", "send"), hint("agent.interrupt", "interrupt"), hint("agent.ack", "ack"), hint("palette.open", "palette"), hint("help.toggle", "help"), hint("app.quit", "quit")}
	return ansi.Truncate(" "+strings.Join(parts, "  "), m.width, "…")
}
