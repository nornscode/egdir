package tui

// Help as a modal: eg cannot draw over the panes beside it, but tmux can.
// eg always runs inside tmux, on its own server unless EG_TMUX=no, so ?
// opens a popup centred over eg's window, as wide as the client allows, running eg's own pager on the help laid out for it.

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
	tmuxpkg "github.com/nornscode/egdir/internal/tmux"
)

// popupWidth is the help popup's width for a window this wide.
func popupWidth(window int) int { return max(40, min(window-8, 120)) }

// openHelp shows help: in a popup over the window inside tmux, else in
// eg's own pane, which is also where it falls back when the popup fails.
func (m *Model) openHelp() tea.Cmd { return m.openPager(m.helpLines) }

// openPager shows lines laid out for a width the way help is shown.
func (m *Model) openPager(lines func(width int) []string) tea.Cmd {
	m.paged = lines
	d := m.deskEnv()
	if d == nil || d.client.Pane == "" || m.popup == nil {
		m.mode = modeHelp
		return nil
	}
	client, popup := d.client, m.popup
	window := m.windowWidth
	if window == nil {
		window = func(proto.ClientInfo) int { return m.width }
	}
	w := popupWidth(window(client))
	text := lines(w - 2)
	return func() tea.Msg {
		if err := popup(client, text); err != nil {
			return helpFallback{}
		}
		return nil
	}
}

// helpFallback is a popup that could not open: help goes in eg's pane.
type helpFallback struct{}

// canPopup says whether a popup can open over eg's window.
func (m *Model) canPopup() bool {
	d := m.deskEnv()
	return d != nil && d.client.Pane != "" && m.modal != nil
}

// popupDone is a palette or editor popup closed. ok is false when it never
// ran, and what it was for falls back to eg's pane.
type popupDone struct {
	req     popupReq
	actions []Action // the choices it picked from; nil for the actions
	res     popupResult
	ok      bool
}

// startModal opens a popup off the TUI's loop. While it is opening or open
// the keys that still reach eg are text for it.
func (m *Model) startModal(req popupReq, actions []Action) tea.Cmd {
	dir, err := newPopupDir(req)
	if err != nil {
		return func() tea.Msg { return popupDone{req: req, actions: actions} }
	}
	m.popupDir = dir
	client, modal := m.deskEnv().client, m.modal
	return func() tea.Msg {
		_ = modal(client, req.Kind, dir)
		res, ok := readPopupResult(dir)
		os.RemoveAll(dir)
		return popupDone{req, actions, res, ok}
	}
}

// popupClosed acts on what the popup chose.
func (m *Model) popupClosed(msg popupDone) tea.Cmd {
	m.popupDir = ""
	if msg.req.Kind == popupLauncher {
		return m.launcherClosed(msg)
	}
	if msg.req.Kind == popupConfirm {
		if !msg.ok {
			return m.promptHere(m.prompt) // the popup never opened: ask on the footer
		}
		if msg.res.Submit {
			return m.submitPrompt("y")
		}
		return nil
	}
	if msg.req.Kind == popupEditor {
		if !msg.ok {
			return nil // the line never left the prompt
		}
		m.line.SetValue(msg.res.Text)
		m.line.CursorEnd()
		if msg.res.Submit {
			return m.submitLine()
		}
		return nil
	}
	if !msg.ok {
		return m.paletteHere(msg.req.Query, msg.req.Prompt, msg.actions)
	}
	all := msg.actions
	if all == nil {
		all = m.actions()
	}
	for _, a := range all {
		if a.ID == msg.res.ID {
			return m.runAction(a)
		}
	}
	return nil
}

// popupItems is actions as the popup lists them, applicable or not.
func (m *Model) popupItems(all []Action) []popupItem {
	items := make([]popupItem, len(all))
	for i, a := range all {
		ok, why := a.Enabled(m)
		items[i] = popupItem{ID: a.ID, Title: a.Title, Keys: m.keysFor(a.ID), Off: !ok, Why: why}
	}
	return items
}

// displayPopup runs command in a popup on the client eg runs in, height
// chosen for the client's. It returns when the popup closes, so it runs off
// the TUI's loop.
func displayPopup(socket string, client proto.ClientInfo, width, height func(client int) int, command string) error {
	tmux := func(args ...string) *exec.Cmd {
		if socket != "" {
			args = append([]string{"-L", socket}, args...)
		}
		return exec.Command("tmux", args...)
	}
	// A popup is bounded by the client, which may be smaller than the window.
	ww, wh := 160, 48
	if out, err := tmux("display-message", "-p", "-c", client.TTY, "#{client_width} #{client_height}").Output(); err == nil {
		if f := strings.Fields(string(out)); len(f) == 2 {
			ww, _ = strconv.Atoi(f[0])
			wh, _ = strconv.Atoi(f[1])
		}
	}
	args := []string{"display-popup", "-E", "-w", strconv.Itoa(width(ww)), "-h", strconv.Itoa(height(wh)), "-T", "#[fg=" + tmuxpkg.ThemeViolet + ",bold] eg "}
	if client.TTY != "" {
		args = append(args, "-c", client.TTY)
	}
	if out, err := tmux(append(args, command)...).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// popupTmux opens lines in eg's pager in a popup.
func popupTmux(socket string) func(client proto.ClientInfo, lines []string) error {
	return func(client proto.ClientInfo, lines []string) error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		f, err := os.CreateTemp("", "eg-help-*.txt")
		if err != nil {
			return err
		}
		_, _ = f.WriteString(strings.Join(lines, "\n") + "\n")
		f.Close()
		// The pager removes the file once it has read it.
		height := func(wh int) int { return max(10, min(wh-4, len(lines)+2)) }
		if err := displayPopup(socket, client, popupWidth, height, fmt.Sprintf("%q pager --rm %q", self, f.Name())); err != nil {
			os.Remove(f.Name())
			return err
		}
		return nil
	}
}

// modalTmux opens the popup whose request is in dir.
func modalTmux(socket string) func(client proto.ClientInfo, kind, dir string) error {
	return func(client proto.ClientInfo, kind, dir string) error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		tall, wide := 26, popupWidth
		switch kind {
		case popupConfirm:
			tall = 8
			wide = func(cw int) int { return min(60, popupWidth(cw)) }
		case popupEditor:
			tall = 12
		case popupLauncher:
			tall = 14
		}
		height := func(wh int) int { return max(8, min(wh-4, tall)) }
		return displayPopup(socket, client, wide, height, fmt.Sprintf("%q popup %q", self, dir))
	}
}

// Pager shows a file in the terminal until a key closes it: what the help
// popup runs. j k, the arrows, space, ctrl+d and ctrl+u, g and G scroll;
// q, esc, ?, and enter close.
func Pager(path string, rm bool) error {
	data, err := os.ReadFile(path)
	if rm {
		os.Remove(path)
	}
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(&pager{lines: strings.Split(strings.TrimRight(string(data), "\n"), "\n")}).Run()
	return err
}

type pager struct {
	lines         []string
	top           int
	width, height int
}

func (p *pager) Init() tea.Cmd { return nil }

func (p *pager) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		page := max(1, p.height-1)
		switch msg.String() {
		case "q", "esc", "?", "enter", "ctrl+c":
			return p, tea.Quit
		case "j", "down":
			p.top++
		case "k", "up":
			p.top--
		case "space", " ", "pgdown", "ctrl+d", "f":
			p.top += page
		case "pgup", "ctrl+u", "b":
			p.top -= page
		case "g", "home":
			p.top = 0
		case "G", "end":
			p.top = len(p.lines)
		}
	}
	p.top = max(0, min(p.top, len(p.lines)-p.body()))
	return p, nil
}

// body is the rows the text gets; the last is the footer when it scrolls.
func (p *pager) body() int {
	if len(p.lines) > p.height {
		return max(1, p.height-1)
	}
	return p.height
}

func (p *pager) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	if p.height == 0 {
		return v
	}
	end := min(len(p.lines), p.top+p.body())
	out := make([]string, 0, p.height)
	for _, l := range p.lines[p.top:end] {
		out = append(out, ansi.Truncate(l, p.width, "…"))
	}
	if len(p.lines) > p.height {
		for len(out) < p.body() {
			out = append(out, "")
		}
		out = append(out, dim.Render(fmt.Sprintf(" %d–%d of %d · j k space scroll · q closes", p.top+1, end, len(p.lines))))
	}
	v.SetContent(strings.Join(out, "\n"))
	return v
}

// windowWidthTmux asks tmux how wide eg's client is: the popup's bound.
func windowWidthTmux(socket string) func(client proto.ClientInfo) int {
	return func(client proto.ClientInfo) int {
		args := []string{}
		if socket != "" {
			args = append(args, "-L", socket)
		}
		out, err := exec.Command("tmux", append(args, "display-message", "-p", "-c", client.TTY, "#{client_width}")...).Output()
		if n, e := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && e == nil {
			return n
		}
		return 160
	}
}
