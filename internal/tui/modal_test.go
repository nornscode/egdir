package tui

import (
	"errors"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
)

// popupModel is mixedModel inside tmux, 48 wide on the desk, its popups run
// by script instead of tmux: the request and result files are the real ones.
func popupModel(t *testing.T, script func(p *modal)) (*Model, *fake) {
	t.Helper()
	m, f := testModel(mixedState())
	m.width = 48
	m.envs[0].client = proto.ClientInfo{TTY: "/dev/pts/1", Overview: "@1", Pane: "%1"}
	m.modal = func(c proto.ClientInfo, kind, dir string) error {
		if c.Pane != "%1" {
			t.Fatalf("popup on %+v", c)
		}
		p, err := loadModal(dir)
		if err != nil {
			return err
		}
		p.Update(tea.WindowSizeMsg{Width: 60, Height: 12})
		script(p)
		return nil
	}
	return m, f
}

func popupType(p *modal, text string) {
	for _, r := range text {
		p.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func popupPress(p *modal, k string) { p.Update(keyMsg(k)) }

func popupScreen(p *modal) []string {
	return strings.Split(ansi.Strip(p.View().Content), "\n")
}

// : opens the popup, the filter line over the matches; Enter runs through
// the popup's result, on eg's side, and the pane is left alone.
func TestPaletteFiltersAndRunsThroughThePopup(t *testing.T) {
	var screen []string
	m, f := popupModel(t, func(p *modal) {
		if p.req.Kind != popupPalette || len(p.shown) == 0 {
			t.Fatalf("request: %+v", p.req)
		}
		for _, it := range p.shown {
			if it.Off {
				t.Fatalf("blank, the palette is what applies: %+v", it)
			}
		}
		popupType(p, "interrupt")
		screen = popupScreen(p)
		if len(p.shown) == 0 || p.shown[0].ID != "agent.interrupt" {
			t.Fatalf("filtered: %+v", p.shown)
		}
		popupPress(p, "enter")
		if !p.closed {
			t.Fatal("enter closes")
		}
	})
	m.selectID("a3")
	press(m, "esc")
	press(m, ":")
	if m.mode != modeNav || m.popupDir != "" {
		t.Fatalf("mode %v, dir %q", m.mode, m.popupDir)
	}
	if c, ok := f.last("agent.interrupt"); !ok || c.params.(proto.AgentRef).Agent != "a3" {
		t.Fatalf("not run: %v", f.methods())
	}
	if !strings.Contains(screen[0], "interrupt") || !strings.Contains(screen[1], "Interrupt the agent") {
		t.Fatalf("filter on top, matches below: %q", screen)
	}
}

// Esc closes and nothing runs; typing finds what does not apply, and Enter
// on it says why in the error block.
func TestPaletteEscAndRefusal(t *testing.T) {
	keys := func(p *modal) { popupPress(p, "esc") }
	m, f := popupModel(t, func(p *modal) { keys(p) })
	m.selectID("a3")
	press(m, "esc")
	press(m, ":")
	if len(f.calls) != 0 || m.errText != "" || m.mode != modeNav {
		t.Fatalf("esc: %v %q %v", f.methods(), m.errText, m.mode)
	}
	keys = func(p *modal) {
		popupType(p, "thread.shell")
		if len(p.shown) != 1 || !p.shown[0].Off {
			t.Fatalf("found: %+v", p.shown)
		}
		popupPress(p, "enter")
	}
	press(m, ":")
	if len(f.calls) != 0 || !strings.Contains(m.errText, "no thread selected") {
		t.Fatalf("refused: %v %q", f.methods(), m.errText)
	}
}

// A list longer than the popup scrolls with the selection.
func TestPaletteScrolls(t *testing.T) {
	m, _ := popupModel(t, func(p *modal) {
		for i := 0; i < 15; i++ {
			popupPress(p, "down")
		}
		sel := p.shown[p.idx].Title
		found := false
		for _, l := range popupScreen(p)[1:] {
			found = found || strings.Contains(l, ansi.Truncate(sel, 15, ""))
		}
		if !found || p.top == 0 {
			t.Fatalf("selection %q off screen: top %d", sel, p.top)
		}
		popupPress(p, "esc")
	})
	press(m, "esc")
	press(m, ":")
}

// A popup that never ran leaves the palette in eg's pane.
func TestPaletteFallsBackToThePane(t *testing.T) {
	m, _ := popupModel(t, func(*modal) {})
	m.modal = func(proto.ClientInfo, string, string) error { return errors.New("no popups here") }
	press(m, "esc")
	press(m, ":")
	if m.mode != modePalette || len(m.palette) == 0 {
		t.Fatalf("mode %v", m.mode)
	}
}

// A profile picker is the palette popup too, picking from its own list.
func TestChoiceGoesThroughThePopup(t *testing.T) {
	m, f := popupModel(t, func(p *modal) {
		if len(p.shown) != 2 || p.req.Prompt != "agent in fix-login: " {
			t.Fatalf("%q %+v", p.req.Prompt, p.shown)
		}
		popupType(p, "codex")
		popupPress(p, "enter")
	})
	m.selectID("th1")
	for _, r := range m.rows {
		if r.thread != nil {
			m.moveTo(indexOfThread(m, r.thread.ID))
		}
	}
	press(m, "esc")
	press(m, "A")
	if c, ok := f.last("agent.launch"); !ok || c.params.(proto.LaunchParams).Profile != "codex" {
		t.Fatalf("launch: %v", f.methods())
	}
}

func indexOfThread(m *Model, id string) int {
	for i, r := range m.rows {
		if r.thread != nil && r.thread.ID == id {
			return i
		}
	}
	return -1
}

// A line that outgrows the pane moves to the editor at the character that
// did it; Enter there sends it, one line.
func TestLongLineOpensTheEditor(t *testing.T) {
	var seen string
	var cursor int
	m, f := popupModel(t, func(p *modal) {
		if p.req.Kind != popupEditor || !strings.Contains(popupScreen(p)[0], "egdir >") {
			t.Fatalf("request %+v, %q", p.req, popupScreen(p))
		}
		seen, cursor = p.area.Value(), p.req.Cursor
		popupType(p, " and more")
		popupPress(p, "enter")
	})
	m.selectID("a3")
	press(m, "i")
	text := strings.Repeat("x", 48-len("egdir > ")-1)
	typeText(m, text)
	if len(f.calls) != 0 || seen != "" {
		t.Fatal("it fit, and the prompt keeps a line that fits")
	}
	press(m, "y")
	if seen != text+"y" || cursor != len(seen) {
		t.Fatalf("editor opened with %q at %d", seen, cursor)
	}
	if c, ok := f.last("agent.send"); !ok || c.params.(proto.SendParams).Text != text+"y and more" {
		t.Fatalf("sent: %v", f.calls)
	}
	if m.line.Value() != "" {
		t.Fatalf("the line stays: %q", m.line.Value())
	}
}

// Esc in the editor hands the line back to the prompt, unsent; a shorter
// line does not reopen it, a longer one does.
func TestEditorEscKeepsTheLine(t *testing.T) {
	opened := 0
	m, f := popupModel(t, func(p *modal) {
		opened++
		popupPress(p, "esc")
	})
	m.selectID("a3")
	press(m, "i")
	text := strings.Repeat("x", 40)
	typeText(m, text)
	if opened != 1 || len(f.calls) != 0 || m.line.Value() != text {
		t.Fatalf("opened %d, %v, %q", opened, f.methods(), m.line.Value())
	}
	press(m, "backspace")
	if opened != 1 {
		t.Fatal("a shrinking line stays at the prompt")
	}
	press(m, "z")
	if opened != 2 {
		t.Fatal("a growing line reopens the editor")
	}
}

// A long paste opens the editor as typing does.
func TestPasteOpensTheEditor(t *testing.T) {
	var seen string
	m, _ := popupModel(t, func(p *modal) { seen = p.area.Value(); popupPress(p, "esc") })
	m.selectID("a3")
	press(m, "i")
	_, cmd := m.Update(tea.PasteMsg{Content: strings.Repeat("p\n", 40)})
	run(m, cmd)
	if strings.Contains(seen, "\n") || len(seen) != 80 {
		t.Fatalf("pasted: %q", seen)
	}
}

// Keys that reach eg while the popup opens are not actions: they are text
// the popup starts with.
func TestKeysWhileThePopupOpensGoToIt(t *testing.T) {
	var query string
	var opening string
	hold := make(chan struct{})
	m, f := popupModel(t, func(p *modal) { query = p.filter.Value(); popupPress(p, "esc") })
	real := m.modal
	m.modal = func(c proto.ClientInfo, kind, dir string) error {
		<-hold
		return real(c, kind, dir)
	}
	press2 := func(k string) tea.Cmd { _, cmd := m.Update(keyMsg(k)); return cmd }
	press(m, "esc")
	cmd := press2(":")
	opening = m.popupDir
	if opening == "" {
		t.Fatal("no popup in flight")
	}
	press2("x") // the interrupt key, on the list
	press2("y")
	if len(f.calls) != 0 || m.mode != modeNav {
		t.Fatalf("a key acted: %v", f.methods())
	}
	if m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); m.popupDir != opening {
		t.Fatal("enter while opening")
	}
	close(hold)
	run(m, cmd)
	if query != "xy" || m.popupDir != "" {
		t.Fatalf("query %q, dir %q", query, m.popupDir)
	}
	if _, err := os.Stat(opening); !os.IsNotExist(err) {
		t.Fatalf("left behind: %v", err)
	}
}
