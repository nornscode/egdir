package tui

// The look: neon on the terminal's own background, after Tokyo Night. Cyan
// is where the keys are (the cursor's edge, keys), violet titles
// a section, amber is what needs you, and muted blue-grey is everything
// that can wait. The background is never painted but under the cursor.

import (
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/tmux"
)

var (
	cAccent = lipgloss.Color(tmux.ThemeAccent)
	cViolet = lipgloss.Color(tmux.ThemeViolet)
	cAmber  = lipgloss.Color(tmux.ThemeAmber)
	cGreen  = lipgloss.Color("#9ece6a")
	cRed    = lipgloss.Color("#f7768e")
	cMuted  = lipgloss.Color(tmux.ThemeMuted)
	cText   = lipgloss.Color("#c0caf5")
	cSel    = lipgloss.Color("#364a82") // reads on a grey terminal background as well as a dark one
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
	cursorSt = lipgloss.NewStyle().Background(cSel).Foreground(cText).Bold(true)
	edgeSt   = lipgloss.NewStyle().Background(cAccent).Foreground(cSel)
	attnSt   = lipgloss.NewStyle().Foreground(cAmber).Bold(true)
	errSt    = lipgloss.NewStyle().Foreground(cRed)
	reviewSt = lipgloss.NewStyle().Foreground(cViolet).Bold(true)
	claudeSt = lipgloss.NewStyle().Foreground(cOrange)
	codexSt  = lipgloss.NewStyle().Foreground(cViolet)
	addSt    = lipgloss.NewStyle().Foreground(cGreen)
	delSt    = lipgloss.NewStyle().Foreground(cRed)
	colors   = map[model.Activity]lipgloss.Style{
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
// selection's colour whose first cell is cyan. That cell keeps what was in
// it, so the desk's bar (▌ pinned, ▏ following, ┆ coming) still reads.
func selRow(plain string) string {
	if first, rest, ok := cutEdge(plain); ok {
		return edgeSt.Render(first) + cursorSt.Render(rest)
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

// cutEdge splits off a row's first cell when it is a space or the desk's bar.
func cutEdge(s string) (first, rest string, ok bool) {
	for _, lead := range []string{" ", "▌", "▏", "┆"} {
		if r, found := strings.CutPrefix(s, lead); found && r != "" {
			return lead, r, true
		}
	}
	return "", s, false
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
