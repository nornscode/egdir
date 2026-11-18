package tui

// The popups a person types into: the palette and the editor for a long
// prompt line. eg writes what the popup needs to a private directory and
// tmux runs `eg popup DIR` over the whole window; what was chosen comes back
// as a file there. Keys typed in the moment before the popup is up reach eg,
// which appends them to the directory's ahead file for the popup to start with.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	popupPalette = "palette"
	popupEditor  = "editor"
	popupConfirm = "confirm"
)

// popupItem is one line of the palette.
type popupItem struct {
	ID, Title, Keys, Why string
	Off                  bool // does not apply now; Why says so
}

// popupReq is what a popup is opened with.
type popupReq struct {
	Kind   string
	Prompt string
	Query  string       // palette: the filter it opens with; confirm: the verb y stands for
	Items  []popupItem  // palette
	Text   string       // editor: the line; confirm: what follows a yes
	Cursor int          // editor: where in it, in runes
	Steps  []launchStep // launcher: its questions, in order; Prompt is its title
}

// popupResult is how it closed. A palette with no ID was dismissed; an
// editor without Submit hands the line back unsent.
type popupResult struct {
	ID      string
	Text    string
	Submit  bool
	Answers map[string]string // launcher: by step key, with Submit when it was finished
}

func newPopupDir(req popupReq) (string, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "eg-popup-*")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "req.json"), data, 0o600); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// appendAhead keeps text typed while the popup opens.
func appendAhead(dir, text string) {
	if text == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "ahead"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(text)
}

func readPopupResult(dir string) (popupResult, bool) {
	var res popupResult
	data, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil || json.Unmarshal(data, &res) != nil {
		return popupResult{}, false
	}
	return res, true
}

// RunPopup is `eg popup DIR`, what tmux runs inside the popup.
func RunPopup(dir string) error {
	p, err := loadModal(dir)
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(p).Run()
	return err
}

// modal is the program inside the popup.
type modal struct {
	dir           string
	req           popupReq
	filter        textinput.Model
	area          textarea.Model
	shown         []popupItem
	idx, top      int
	width, height int
	closed        bool
	ls            *launchStepper // the launcher's steps (launcher.go)
}

func loadModal(dir string) (*modal, error) {
	data, err := os.ReadFile(filepath.Join(dir, "req.json"))
	if err != nil {
		return nil, err
	}
	p := &modal{dir: dir}
	if err := json.Unmarshal(data, &p.req); err != nil {
		return nil, err
	}
	ahead, _ := os.ReadFile(filepath.Join(dir, "ahead"))
	if p.req.Kind == popupLauncher {
		if len(p.req.Steps) == 0 {
			return nil, fmt.Errorf("a launcher with no steps")
		}
		p.startLauncher(string(ahead))
		return p, nil
	}
	if p.req.Kind == popupEditor {
		p.area = textarea.New()
		p.area.Prompt = ""
		p.area.ShowLineNumbers = false
		p.area.SetStyles(areaStyles())
		p.area.CharLimit = 0
		p.area.KeyMap.InsertNewline.SetEnabled(false) // Enter sends; the prompt is one line
		p.area.SetVirtualCursor(false)
		r := []rune(p.req.Text)
		cur := max(0, min(p.req.Cursor, len(r)))
		add := []rune(string(ahead))
		p.area.SetValue(string(r[:cur]) + string(add) + string(r[cur:]))
		p.area.SetCursorColumn(cur + len(add))
		p.area.Focus()
		return p, nil
	}
	p.filter = textinput.New()
	p.filter.Prompt = p.req.Prompt
	p.filter.SetStyles(inputStyles())
	p.filter.SetVirtualCursor(false)
	p.filter.SetValue(p.req.Query + string(ahead))
	p.filter.CursorEnd()
	p.filter.Focus()
	p.refilter()
	return p, nil
}

func (p *modal) Init() tea.Cmd {
	if p.closed {
		return tea.Quit // a launcher whose every step answered itself
	}
	return nil
}

// finish leaves the result where eg looks for it and closes the popup.
func (p *modal) finish(res popupResult) (tea.Model, tea.Cmd) {
	if data, err := json.Marshal(res); err == nil {
		_ = os.WriteFile(filepath.Join(p.dir, "result.json"), data, 0o600)
	}
	p.closed = true
	return p, tea.Quit
}

func (p *modal) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = msg.Width, msg.Height
		if p.req.Kind == popupConfirm {
			return p, nil
		}
		if p.ls != nil {
			p.sizeLauncher()
			return p, nil
		}
		if p.req.Kind == popupEditor {
			p.area.SetWidth(p.width)
			p.area.SetHeight(max(1, p.height-2))
		} else {
			p.filter.SetWidth(max(10, p.width-ansi.StringWidth(p.req.Prompt)-1))
			p.keepVisible()
		}
		return p, nil
	case tea.PasteMsg:
		msg.Content = strings.ReplaceAll(msg.Content, "\n", " ")
		var cmd tea.Cmd
		if p.ls != nil {
			if p.req.Steps[p.ls.idx].choice() {
				p.filter, cmd = p.filter.Update(msg)
				p.refilterStep()
			} else {
				p.area, cmd = p.area.Update(msg)
			}
			return p, cmd
		}
		if p.req.Kind == popupEditor {
			p.area, cmd = p.area.Update(msg)
			return p, cmd
		}
		p.filter, cmd = p.filter.Update(msg)
		p.refilter()
		return p, cmd
	case tea.KeyPressMsg:
		if p.req.Kind == popupConfirm {
			return p.confirmKey(msg)
		}
		if p.ls != nil {
			return p.launcherKey(msg)
		}
		if p.req.Kind == popupEditor {
			return p.editorKey(msg)
		}
		return p.paletteKey(msg)
	}
	return p, nil
}

func (p *modal) editorKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		return p.finish(popupResult{Text: p.text(), Submit: true})
	case "esc", "ctrl+c":
		return p.finish(popupResult{Text: p.text()})
	}
	var cmd tea.Cmd
	p.area, cmd = p.area.Update(msg)
	return p, cmd
}

// confirmKey: y says yes, anything else no; Enter too, as on the footer,
// so a reflex never closes anything.
func (p *modal) confirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y":
		return p.finish(popupResult{Submit: true})
	}
	return p.finish(popupResult{})
}

// confirmView: the question, what follows a yes, and the two answers.
func (p *modal) confirmView(v tea.View) tea.View {
	w := max(10, p.width-2)
	out := []string{"", " " + nameSt.Render(ansi.Truncate(p.req.Prompt, w, "…"))}
	for _, l := range strings.Split(ansi.Wrap(p.req.Text, w, ""), "\n") {
		out = append(out, " "+dim.Render(l))
	}
	out = append(out, "", " "+keySt.Render("y")+" "+p.req.Query+"   "+keySt.Render("n")+dim.Render(" keep it"))
	v.SetContent(strings.Join(out, "\n"))
	return v
}

func (p *modal) text() string { return strings.ReplaceAll(p.area.Value(), "\n", " ") }

func (p *modal) paletteKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		return p.finish(popupResult{})
	case "enter":
		if p.idx < len(p.shown) {
			return p.finish(popupResult{ID: p.shown[p.idx].ID})
		}
		return p, nil
	case "down", "ctrl+n", "tab":
		p.idx = min(p.idx+1, max(0, len(p.shown)-1))
		p.keepVisible()
		return p, nil
	case "up", "ctrl+p", "shift+tab":
		p.idx = max(p.idx-1, 0)
		p.keepVisible()
		return p, nil
	}
	var cmd tea.Cmd
	p.filter, cmd = p.filter.Update(msg)
	p.refilter()
	return p, cmd
}

func (p *modal) refilter() {
	p.shown = rankBy(p.req.Items, func(it popupItem) (string, string, bool) { return it.ID, it.Title, !it.Off }, p.filter.Value())
	p.idx, p.top = 0, 0
}

// rows is how many matches the popup has room for, under the filter line.
func (p *modal) rows() int { return max(1, p.height-1) }

func (p *modal) keepVisible() {
	if p.idx < p.top {
		p.top = p.idx
	}
	if p.idx >= p.top+p.rows() {
		p.top = p.idx - p.rows() + 1
	}
}

func (p *modal) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	if p.height == 0 || p.closed {
		return v
	}
	if p.ls != nil {
		return p.launcherView(v)
	}
	if p.req.Kind == popupConfirm {
		return p.confirmView(v)
	}
	if p.req.Kind == popupEditor {
		v.SetContent(strings.Join([]string{
			dim.Render(ansi.Truncate(p.req.Prompt, p.width, "…")),
			p.area.View(),
			dim.Render(ansi.Truncate("enter runs · esc keeps the line", p.width, "…")),
		}, "\n"))
		if cur := p.area.Cursor(); cur != nil {
			cur.Y++
			v.Cursor = cur
		}
		return v
	}
	out := []string{p.filter.View()}
	end := min(len(p.shown), p.top+p.rows())
	for i := p.top; i < end; i++ {
		out = append(out, p.row(p.shown[i], i == p.idx))
	}
	v.SetContent(strings.Join(out, "\n"))
	if cur := p.filter.Cursor(); cur != nil {
		cur.Y = 0
		v.Cursor = cur
	}
	return v
}

// row is one match: its title, its keys, and its id where the popup is wide
// enough. One that does not apply reads its short title and why.
func (p *modal) row(it popupItem, selected bool) string {
	var plain string
	if it.Off {
		plain = " " + shortTitle(it.Title) + "  (" + it.Why + ")"
	} else {
		keysW, idW := 0, 0
		for _, o := range p.shown {
			keysW = max(keysW, ansi.StringWidth(o.Keys))
			idW = max(idW, ansi.StringWidth(o.ID))
		}
		keysW = min(keysW, 12)
		id := ""
		if p.width < 72 {
			idW = 0
		} else {
			id = " " + it.ID
			idW++
		}
		titleW := max(10, p.width-3-keysW-idW)
		plain = fmt.Sprintf(" %-*s %-*s%s", titleW, ansi.Truncate(it.Title, titleW, "…"), keysW, ansi.Truncate(it.Keys, keysW, ""), id)
	}
	plain = ansi.Truncate(plain, p.width, "…")
	switch {
	case selected:
		return selRow(plain + strings.Repeat(" ", max(0, p.width-ansi.StringWidth(plain))))
	case it.Off:
		return dim.Render(plain)
	}
	return plain
}
