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

// popupTmux opens the help in a tmux popup on the client eg runs in.
func popupTmux(socket string) func(client proto.ClientInfo, lines []string) error {
	tmux := func(args ...string) *exec.Cmd {
		if socket != "" {
			args = append([]string{"-L", socket}, args...)
		}
		return exec.Command("tmux", args...)
	}
	return func(client proto.ClientInfo, lines []string) error {
		// A popup is bounded by the client, which may be smaller than the window.
		ww, wh := 160, 48
		if out, err := tmux("display-message", "-p", "-c", client.TTY, "#{client_width} #{client_height}").Output(); err == nil {
			if f := strings.Fields(string(out)); len(f) == 2 {
				ww, _ = strconv.Atoi(f[0])
				wh, _ = strconv.Atoi(f[1])
			}
		}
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
		w, h := popupWidth(ww), max(10, min(wh-4, len(lines)+2))
		args := []string{"display-popup", "-E", "-w", strconv.Itoa(w), "-h", strconv.Itoa(h), "-T", " eg "}
		if client.TTY != "" {
			args = append(args, "-c", client.TTY)
		}
		// The pager removes the file once it has read it. display-popup
		// returns when the popup closes; this runs off the TUI's loop.
		args = append(args, fmt.Sprintf("%q pager --rm %q", self, f.Name()))
		if out, err := tmux(args...).CombinedOutput(); err != nil {
			os.Remove(f.Name())
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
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
