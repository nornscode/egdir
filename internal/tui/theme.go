package tui

// The look: neon on the terminal's own background, after Tokyo Night. Cyan
// is where the keys are (the cursor's edge, keys, the prompt), violet titles
// a section, amber is what needs you, and muted blue-grey is everything
// that can wait. The background is never painted but under the cursor.

import (
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/tmux"
)

var (
	cAccent = lipgloss.Color(tmux.ThemeAccent)
	cViolet = lipgloss.Color(tmux.ThemeViolet)
	cAmber  = lipgloss.Color("#e0af68")
	cGreen  = lipgloss.Color("#9ece6a")
	cRed    = lipgloss.Color("#f7768e")
	cMuted  = lipgloss.Color("#565f89")
	cText   = lipgloss.Color("#c0caf5")
	cSel    = lipgloss.Color("#283457")
	cLift   = lipgloss.Color("#343b4c") // under the selected card, a step above a dark background
	cOrange = lipgloss.Color("#ff9e64")
)

var (
	dim      = lipgloss.NewStyle().Foreground(cMuted)
	bold     = lipgloss.NewStyle().Bold(true)
	keySt    = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	titleSt  = lipgloss.NewStyle().Foreground(cViolet).Bold(true)
	nameSt   = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	headerSt = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	promptSt = lipgloss.NewStyle().Foreground(cAccent) // the prompt, and the lines a person typed
	cursorSt = lipgloss.NewStyle().Background(cSel).Foreground(cText).Bold(true)
	edgeSt   = lipgloss.NewStyle().Background(cSel).Foreground(cAccent)
	attnSt   = lipgloss.NewStyle().Foreground(cAmber).Bold(true)
	errSt    = lipgloss.NewStyle().Foreground(cRed)
	reviewSt = lipgloss.NewStyle().Foreground(cViolet).Bold(true)
	// cursorBlock is the prompt's cursor drawn into the drawer, whose pane
	// never has the keys.
	cursorBlock = lipgloss.NewStyle().Background(cAccent).Foreground(lipgloss.Color("#1a1b26"))
	claudeSt    = lipgloss.NewStyle().Foreground(cOrange)
	codexSt     = lipgloss.NewStyle().Foreground(cViolet)
	addSt       = lipgloss.NewStyle().Foreground(cGreen)
	delSt       = lipgloss.NewStyle().Foreground(cRed)
	colors      = map[model.Activity]lipgloss.Style{
		model.ActivityWorking:     lipgloss.NewStyle().Foreground(cAccent),
		model.ActivityWaiting:     lipgloss.NewStyle().Foreground(cAmber).Bold(true),
		model.ActivityIdle:        lipgloss.NewStyle().Foreground(cGreen),
		model.ActivityDone:        dim,
		model.ActivityFailed:      lipgloss.NewStyle().Foreground(cRed).Bold(true),
		model.ActivityUnknown:     dim,
		model.ActivityInterrupted: lipgloss.NewStyle().Foreground(cViolet),
	}
	glyphs = map[model.Activity]string{
		model.ActivityWorking: "●", model.ActivityWaiting: "◆", model.ActivityIdle: "○",
		model.ActivityDone: "·", model.ActivityFailed: "✕", model.ActivityUnknown: "·", model.ActivityInterrupted: "◌",
	}
)

// selRow is a row under the cursor, its text already plain: a bar of the
// selection's colour with a cyan edge where its leading space was.
func selRow(plain string) string {
	if rest, ok := cutSpace(plain); ok {
		return edgeSt.Render("▌") + cursorSt.Render(rest)
	}
	return cursorSt.Render(plain)
}

// onLift fills a line already styled with the selected card's colour,
// through each of its resets.
func onLift(s string) string {
	on := strings.TrimSuffix(lipgloss.NewStyle().Background(cLift).Render("x"), "x\x1b[m")
	s = strings.ReplaceAll(s, "\x1b[m", "\x1b[m"+on)
	s = strings.ReplaceAll(s, "\x1b[0m", "\x1b[0m"+on)
	return on + s + "\x1b[m"
}

func cutSpace(s string) (string, bool) {
	if len(s) > 0 && s[0] == ' ' && ansi.StringWidth(s) > 1 {
		return s[1:], true
	}
	return s, false
}

// inputStyles is a one-line input in the palette.
func inputStyles() textinput.Styles {
	s := textinput.DefaultDarkStyles()
	for _, st := range []*textinput.StyleState{&s.Focused, &s.Blurred} {
		st.Prompt = lipgloss.NewStyle().Foreground(cAccent)
		st.Placeholder = dim
		st.Suggestion = dim
	}
	s.Cursor.Color = cAccent
	return s
}

// areaStyles is a text area in the palette, with no bar under its line.
func areaStyles() textarea.Styles {
	s := textarea.DefaultDarkStyles()
	for _, st := range []*textarea.StyleState{&s.Focused, &s.Blurred} {
		st.CursorLine = lipgloss.NewStyle()
		st.Base = lipgloss.NewStyle()
		st.Text = lipgloss.NewStyle().Foreground(cText)
		st.Prompt = lipgloss.NewStyle().Foreground(cAccent)
		st.Placeholder = dim
		st.EndOfBuffer = dim
	}
	s.Cursor.Color = cAccent
	return s
}
