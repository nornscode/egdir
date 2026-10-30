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
)

// row is one line of the list: a workspace header, an agent (any window),
// a server or tunnel, or a note such as "2 gone".
type row struct {
	header string
	agent  *proto.AgentView
	item   *item
	note   string
}

// item is a selectable non-window entry: a listening server or a tunnel.
type item struct {
	kind    string // "server" or "tunnel"
	ws      string // workspace id
	wsName  string
	service proto.Service
	tunnel  proto.Tunnel
}

func (r row) selectable() bool { return r.agent != nil || r.item != nil }

type Model struct {
	cfg    config.Config
	c      *client.Client
	box    *remote.Target   // the box we drive from here, or nil when this is the box
	client proto.ClientInfo // the tmux client we run in, if any
	keys   map[string]string

	width, height int
	state         proto.State
	rows          []row
	cursor        int
	selectedID    string
	lastFocused   string
	attentionOnly bool
	showGone      bool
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

	screen    proto.ScreenResult // the selected agent's pane, pushed by the supervisor as it changes
	screenFor string
	watching  string // agent id the supervisor streams frames for on this connection
	listW     int    // width of the list column at last render

	listPref int  // list width the person chose (keys or drag); 0 is automatic
	dragging bool // the divider is being dragged
	fitOnce  bool // next watch resizes the pane to the panel even with other viewers (agent.fit)
	redial   func() (*client.Client, error)
	send     func(proto.KeysParams) error // how keystrokes leave; tests swap it
}

// Messages.
type (
	stateMsg proto.State
	eventMsg proto.Event
	redialed struct {
		c   *client.Client
		err error
	}
	previewMsg struct {
		id, text string
	}
	flashMsg   string
	errMsg     struct{ err error }
	tickMsg    time.Time
	execMsg    proto.FocusResult
	execDone   struct{ session string }
	disconnect struct{}
)

// Run shows the overview until the person quits. redial reopens the
// supervisor connection after it drops (a laptop that slept, a restarted
// daemon).
func Run(cfg config.Config, c *client.Client, box *remote.Target, redial func() (*client.Client, error)) error {
	ti := textinput.New()
	ti.Prompt = "> "
	ti.SetStyles(textinput.DefaultDarkStyles())
	m := &Model{cfg: cfg, c: c, box: box, keys: bindings(cfg.Keys), input: ti, showPreview: true, redial: redial, listPref: loadPrefs().ListWidth}
	m.send = func(p proto.KeysParams) error { return m.c.Notify("agent.keys", p) }
	if box == nil {
		m.client = tmuxClient(cfg)
	}
	_, err := tea.NewProgram(m).Run()
	if m.client.TTY != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = c.Call(ctx, "client.leave", proto.BackParams{TTY: m.client.TTY}, nil)
		cancel()
	}
	return err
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
	return tea.Batch(m.reload(false), m.listen(), tick())
}

// tick redraws once a second so ages in the list stay current.

func tick() tea.Cmd { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }

// reload fetches the whole state (and subscribes on first load).
func (m *Model) reload(force bool) tea.Cmd {
	c := m.c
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
		return stateMsg(st)
	}
}

// listen waits for one event from the supervisor.
func (m *Model) listen() tea.Cmd {
	c := m.c
	return func() tea.Msg {
		select {
		case ev := <-c.Events:
			return eventMsg(ev)
		case <-c.Done():
			return disconnect{}
		}
	}
}

// watch tells the supervisor which agent to stream frames for: the selected
// one, sized to the panel when nobody else is attached to its window. Frames
// arrive as "screen" events only when the pane changed, so nothing is asked
// for and nothing waits.
func (m *Model) watch() tea.Cmd {
	a := m.selected()
	want := ""
	if a != nil && hasPane(a) && (m.showPreview || m.mode == modeInteract) {
		want = a.ID
	}
	if want == m.watching && !m.fitOnce {
		return nil
	}
	m.watching = want
	if a != nil && a.ID != m.screenFor {
		m.screen = proto.ScreenResult{}
	}
	p := proto.WatchParams{AgentRef: proto.AgentRef{Agent: want}}
	if m.width >= 100 && want != "" {
		p.Width, p.Height = m.panelSize()
	}
	force := m.fitOnce
	m.fitOnce = false
	c := m.c
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if force && p.Agent != "" {
			_ = c.Call(ctx, "agent.screen", proto.ScreenParams{AgentRef: p.AgentRef, Width: p.Width, Height: p.Height, Force: true}, nil)
		}
		if err := c.Call(ctx, "screen.watch", p, nil); err != nil {
			return errMsg{err}
		}
		return nil
	}
}

// hasPane says whether there is a pane to show: live, at a shell, or dead but kept.
func hasPane(a *proto.AgentView) bool {
	return a.Lifecycle == model.LifecycleLive || a.Lifecycle == model.LifecycleShell || a.Lifecycle == model.LifecycleExited
}

// panelSize is the pane area of the right panel in interact mode.
func (m *Model) panelSize() (int, int) {
	w := m.width - m.listWidth() - 1
	h := m.listHeight() - 1 // the panel's title row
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
	a := m.selected()
	if a == nil {
		return nil
	}
	m.mode = modeInteract
	m.lastFocused = a.ID
	return tea.Batch(m.watch(), m.call("agent.ack", proto.AgentRef{Agent: a.ID}, nil, ""))
}

// sendKey writes one keystroke to the agent without waiting for a reply.
// It is a write to a local socket, done here so keys keep their order; the
// echo comes back as the next pushed frame.
func (m *Model) sendKey(text, key string) {
	a := m.selected()
	if a == nil {
		return
	}
	p := proto.KeysParams{AgentRef: proto.AgentRef{Agent: a.ID}, Text: text}
	if key != "" {
		p.Keys = []string{key}
	}
	if m.send == nil {
		return
	}
	if err := m.send(p); err != nil {
		m.flash, m.flashAt = "error: "+err.Error(), time.Now()
	}
}

// call runs a supervisor method off the UI thread and flashes the outcome.
func (m *Model) call(method string, params any, out any, okf string) tea.Cmd {
	c := m.c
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
	c, id, ci := m.c, a.ID, m.client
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
		return execMsg(res)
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
		m.state = proto.State(msg)
		m.rebuild()
		return m, m.watch()
	case eventMsg:
		if msg.Type == "machine" {
			if msg.Machine != nil {
				m.state.Machine = msg.Machine
			}
			if msg.Containers != nil {
				m.state.Containers = msg.Containers
			}
			if msg.Extras != nil && !extrasEqual(m.state.Extras, msg.Extras) {
				m.state.Extras = msg.Extras
				m.rebuild()
			}
			return m, m.listen()
		}
		if msg.Type == "screen" && msg.Screen != nil {
			if a := m.selected(); a != nil && a.ID == msg.Screen.Agent {
				if m.applyFrame(*msg.Screen) {
					return m, tea.Batch(m.listen(), m.rewatch())
				}
			}
			return m, m.listen()
		}
		m.applyEvent(proto.Event(msg))
		if msg.Type == "resync" {
			return m, tea.Batch(m.reload(false), m.listen())
		}
		return m, tea.Batch(m.listen(), m.watch())
	case disconnect:
		m.flash, m.flashAt = "supervisor connection lost; reconnecting", time.Now()
		if m.redial == nil {
			return m, nil
		}
		redial := m.redial
		return m, func() tea.Msg {
			c, err := redial()
			return redialed{c, err}
		}
	case redialed:
		if msg.err != nil {
			m.flash, m.flashAt = "supervisor unreachable: "+msg.err.Error()+"; retrying", time.Now()
			return m, tea.Tick(3*time.Second, func(time.Time) tea.Msg { return disconnect{} })
		}
		m.c = msg.c
		m.send = func(p proto.KeysParams) error { return m.c.Notify("agent.keys", p) }
		m.watching = ""
		m.flash, m.flashAt = "reconnected", time.Now()
		return m, tea.Batch(m.reload(false), m.listen())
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
		res := proto.FocusResult(msg)
		if len(res.Argv) == 0 {
			return m, nil
		}
		argv := res.Argv
		if m.box != nil {
			argv = m.box.Wrap(argv)
			m.box.SetLastFocus(res.Session)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return execDone{res.Session} })
	case execDone:
		if m.box != nil {
			m.box.SetLastFocus("")
		}
		if msg.session != "" {
			c := m.c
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
	// Navigate mode. Two-key chords ("g g") wait for their second key.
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
		m.input.Prompt = "launch: "
		m.input.Placeholder = "name [profile] [dir]    e.g. norns claude"
	case promptNew:
		m.input.Prompt = "new project: "
		m.input.Placeholder = "name [git-url]"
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
		p := proto.LaunchParams{Name: f[0]}
		if len(f) > 1 {
			p.Profile = f[1]
		}
		if len(f) > 2 {
			p.Dir = f[2]
		}
		if a := m.selected(); a != nil {
			p.Workspace = a.WorkspaceID
		}
		return m.call("agent.launch", p, nil, "launched "+p.Name)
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
			m.cursor = row
			m.afterMove()
			return m, m.watch()
		}
		return m, nil
	}
	if m.mode != modeInteract && listW < m.width {
		if a := m.selected(); a != nil && (a.Lifecycle == model.LifecycleLive || a.Lifecycle == model.LifecycleShell) {
			return m, m.interactStart()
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
func (m *Model) applyEvent(ev proto.Event) {
	switch ev.Type {
	case "agent.changed":
		if ev.Agent == nil {
			return
		}
		replaced := false
		for i := range m.state.Agents {
			if m.state.Agents[i].ID == ev.Agent.ID {
				m.state.Agents[i] = *ev.Agent
				replaced = true
			}
		}
		if !replaced {
			m.state.Agents = append(m.state.Agents, *ev.Agent)
		}
	case "agent.removed":
		if ev.Agent == nil {
			return
		}
		out := m.state.Agents[:0]
		for _, a := range m.state.Agents {
			if a.ID != ev.Agent.ID {
				out = append(out, a)
			}
		}
		m.state.Agents = out
	case "workspace.changed":
		if ev.Workspace == nil {
			return
		}
		found := false
		for i := range m.state.Workspaces {
			if m.state.Workspaces[i].ID == ev.Workspace.ID {
				m.state.Workspaces[i], found = *ev.Workspace, true
			}
		}
		if !found {
			m.state.Workspaces = append(m.state.Workspaces, *ev.Workspace)
		}
	case "workspace.removed":
		if ev.Workspace == nil {
			return
		}
		out := m.state.Workspaces[:0]
		for _, w := range m.state.Workspaces {
			if w.ID != ev.Workspace.ID {
				out = append(out, w)
			}
		}
		m.state.Workspaces = out
	}
	if ev.Seq > m.state.Seq {
		m.state.Seq = ev.Seq
	}
	m.rebuild()
}

// rebuild recomputes rows from state, keeping the selected agent selected.
func (m *Model) rebuild() {
	ws := append([]model.Workspace{}, m.state.Workspaces...)
	sort.SliceStable(ws, func(i, j int) bool {
		if (ws[i].Kind == "main") != (ws[j].Kind == "main") {
			return ws[i].Kind == "main"
		}
		return ws[i].Name < ws[j].Name
	})
	q := strings.ToLower(strings.TrimSpace(m.filter))
	var rows []row
	// Who needs you, oldest ask first: pinned above everything.
	if !m.attentionOnly && q == "" {
		var need []*proto.AgentView
		for i := range m.state.Agents {
			if a := &m.state.Agents[i]; a.Attention != model.AttentionNone {
				need = append(need, a)
			}
		}
		sort.SliceStable(need, func(i, j int) bool { return need[i].Observation.At.Before(need[j].Observation.At) })
		if len(need) > 0 {
			rows = append(rows, row{header: "needs you"})
			for _, a := range need {
				rows = append(rows, row{agent: a})
			}
		}
	}
	for _, w := range ws {
		var agents []*proto.AgentView
		gone := 0
		for i := range m.state.Agents {
			a := &m.state.Agents[i]
			if a.WorkspaceID != w.ID {
				continue
			}
			if m.attentionOnly && a.Attention == model.AttentionNone {
				continue
			}
			if q != "" && !matches(q, w.Name+" "+a.Name+" "+string(a.Activity)+" "+string(a.Attention)+" "+a.Dir) {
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
			return agents[i].Name < agents[j].Name
		})
		extras := m.state.Extras[w.ID]
		if len(agents) == 0 && gone == 0 && (q != "" || m.attentionOnly) {
			continue
		}
		head := w.Name
		if w.Kind == "managed" {
			head += "  " + w.State
			if cs, ok := m.state.Containers[w.Container]; ok {
				head += fmt.Sprintf("  %.0f%% %s", cs.CPU, strings.TrimSuffix(strings.TrimSuffix(cs.Mem, "iB"), "B"))
			}
		}
		rows = append(rows, row{header: head})
		for _, a := range agents {
			rows = append(rows, row{agent: a})
		}
		if q == "" && !m.attentionOnly {
			for _, svc := range extras.Services {
				svc := svc
				rows = append(rows, row{item: &item{kind: "server", ws: w.ID, wsName: w.Name, service: svc}})
			}
			for _, tn := range extras.Tunnels {
				tn := tn
				rows = append(rows, row{item: &item{kind: "tunnel", ws: w.ID, wsName: w.Name, tunnel: tn}})
			}
			if gone > 0 {
				rows = append(rows, row{note: fmt.Sprintf("%d gone  (%s shows)", gone, m.cfg.KeyFor("view.gone"))})
			}
		}
	}
	m.rows = rows
	// Keep the selection on the same agent; else the nearest agent row.
	if m.selectedID != "" {
		for i, r := range rows {
			if r.agent != nil && r.agent.ID == m.selectedID {
				m.cursor = i
				return
			}
		}
	} else if i := firstInteresting(rows); i >= 0 {
		// First load: start on whoever needs you, else on a running agent.
		m.cursor = i
	}
	m.cursor = min(m.cursor, len(rows)-1)
	m.snap(1)
	if a := m.selected(); a != nil {
		m.selectedID = a.ID
	}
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
	} else if m.selectedItem() != nil {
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
	for _, a := range m.state.Agents {
		if a.Attention != model.AttentionNone {
			n++
		}
	}
	return n
}

// nextAttention moves to the next agent after the cursor that needs a person,
// wrapping around.
func (m *Model) nextAttention() {
	n := len(m.rows)
	for step := 1; step <= n; step++ {
		i := (m.cursor + step) % n
		if a := m.rows[i].agent; a != nil && a.Attention != model.AttentionNone {
			m.cursor = i
			m.afterMove()
			return
		}
	}
}

// listHeight is the body: everything between the header row and the footer row.
func (m *Model) listHeight() int { return max(1, m.height-2) }

// Rendering.

var (
	dim      = lipgloss.NewStyle().Faint(true)
	bold     = lipgloss.NewStyle().Bold(true)
	headerSt = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("4"))
	cursorSt = lipgloss.NewStyle().Reverse(true)
	attnSt   = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	errSt    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	colors   = map[model.Activity]lipgloss.Style{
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
	if m.mode == modeInteract && m.screenFor != "" && m.screen.Height > 0 {
		// The agent's own cursor, placed where tmux says it is, inside the panel.
		x, y := m.listW+1+m.screen.CursorX, 2+m.screen.CursorY-m.screenSkip(m.listHeight()-1)
		if x < m.width && y >= 2 && y < m.height-1 {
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
	host := m.state.Host
	if m.box != nil {
		host += dim.Render(" via ssh")
	}
	left := bold.Render(" eg ") + dim.Render(host) + fmt.Sprintf("  %d agents", len(m.state.Agents))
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
	if mc := m.state.Machine; mc != nil && mc.MemTotal > 0 {
		stats := fmt.Sprintf("load %.2f  mem %s/%s  disk %s/%s  %d procs  up %s  ",
			mc.Load1, fmtBytes(mc.MemUsed), fmtBytes(mc.MemTotal), fmtBytes(mc.DiskUsed), fmtBytes(mc.DiskTotal), mc.Procs, model.FormatAge(mc.Uptime))
		if m.width-ansi.StringWidth(left)-ansi.StringWidth(right) > len(stats)+2 {
			right = dim.Render(stats) + right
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
	var right string
	if m.mode == modeInteract {
		right = m.viewInteract(m.width-listW-1, h)
	} else {
		right = m.viewDetail(m.width-listW-1, h)
	}
	divider := dim.Render(strings.Repeat("│\n", h-1) + "│")
	if m.dragging {
		divider = headerSt.Render(strings.Repeat("┃\n", h-1) + "┃")
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, list, divider, right)
}

// screenSkip is how many top rows of the pane fall outside a panel of
// height rows: the bottom is shown, since that is where prompts live.
func (m *Model) screenSkip(rows int) int {
	if n := len(m.screen.Lines); n > rows {
		return n - rows
	}
	return 0
}

// viewInteract is the agent's pane as tmux renders it, one title line above.
func (m *Model) viewInteract(w, h int) string {
	a := m.selected()
	if a == nil {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, dim.Render("select an agent"))
	}
	title := attnSt.Render(" typing into "+a.Workspace+"/"+a.Name) + dim.Render("  "+leaveKey+" returns to the list")
	if pw, ph := m.panelSize(); m.screen.Width > 0 && (m.screen.Width != pw || m.screen.Height != ph) {
		title += dim.Render(fmt.Sprintf("  pane %dx%d, panel %dx%d (%d viewer%s): bottom shown; palette: fit",
			m.screen.Width, m.screen.Height, pw, ph, m.screen.Clients, map[bool]string{true: "", false: "s"}[m.screen.Clients == 1]))
	}
	lines := []string{ansi.Truncate(title, w, "…")}
	rows := m.screen.Lines
	if m.screenFor != a.ID {
		rows = []string{dim.Render("…")}
	}
	if skip := m.screenSkip(h - 1); skip > 0 {
		rows = rows[skip:]
	}
	for i := 0; i < h-1; i++ {
		l := ""
		if i < len(rows) {
			l = rows[i] + "\x1b[0m"
		}
		lines = append(lines, l)
	}
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, w, "") + strings.Repeat(" ", max(0, w-ansi.StringWidth(l)))
	}
	return strings.Join(lines, "\n")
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
		default:
			st := headerSt
			if r.header == "needs you" {
				st = attnSt
			}
			lines = append(lines, st.Render(ansi.Truncate(" "+r.header, w, "…")))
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
	age := ""
	if !a.Observation.At.IsZero() {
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

func (m *Model) viewDetail(w, h int) string {
	if it := m.selectedItem(); it != nil {
		return m.viewItem(it, w, h)
	}
	a := m.selected()
	if a == nil {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, dim.Render("select an agent"))
	}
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
	if a.Alert != nil && a.Attention == model.AttentionError {
		// The error, with the lines around it, before you decide to jump in.
		b.WriteString(errSt.Render(ansi.Truncate(" alert     "+a.Alert.Line, w, "…")) + "\n")
		for _, l := range a.Alert.Context {
			if strings.TrimSpace(l) == a.Alert.Line {
				continue
			}
			b.WriteString(ansi.Truncate(dim.Render("           "+l), w, "…") + "\n")
		}
	}
	b.WriteString(ansi.Truncate(dim.Render(" "+a.Dir), w, "…") + "\n")
	used := strings.Count(b.String(), "\n")
	if a.Lifecycle == model.LifecycleGone {
		b.WriteString(dim.Render(strings.Repeat("─", max(0, w))) + "\n")
		b.WriteString(dim.Render(" no window to show. "+m.cfg.KeyFor("agent.resume")+" opens a new one here, the same way it ran before.") + "\n")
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
	case model.AttentionError:
		return "its output shows an error; Enter puts you in the window at that spot"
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
	if m.box != nil {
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
		return " " + bold.Render(leaveKey) + dim.Render(" back to list   every other key goes to the agent   click a row to switch agent")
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
	parts := []string{hint("nav.down", "move"), hint("agent.interact", "type into"), hint("agent.focus", "attach"), hint("agent.next_attention", "next!"), hint("agent.last", "last"),
		hint("agent.send", "send"), hint("agent.interrupt", "interrupt"), hint("agent.ack", "ack"), hint("palette.open", "palette"), hint("help.toggle", "help"), hint("app.quit", "quit")}
	return ansi.Truncate(" "+strings.Join(parts, "  "), m.width, "…")
}
