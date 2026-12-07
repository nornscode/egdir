package tmux

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// The stage (docs/desk.md, "The stage: nothing moves"): eg's window always
// holds two panes, eg at desk_width on the left and the stage on the right.
// The stage is the pane being followed, or, with nothing there, a blank
// placeholder running `eg stage`, marked @eg_stage so discovery and the
// list skip it. The window carries @eg_staged while eg keeps a stage in it,
// so a stage that went away by accident is put back and an orphaned one is
// taken away.

const (
	OptDesk   = "@eg_desk"   // on eg's own pane
	OptStage  = "@eg_stage"  // on the placeholder
	OptStaged = "@eg_staged" // on eg's window, while it keeps a stage
	OptHeight = "@eg_height" // on a drawer pane: the height eg gave it
	OptHint   = "@eg_hint"   // on a pane of eg's: the keys for it, at the right of its border
	// DeskBorder shows the agent's name and state along the top of its pane,
	// the state in the attention colour while it ends in "!"; nothing over
	// the placeholder, its hint (@eg_hint) at the right over a pane of eg's
	// (the panel, the drawer's shell), "eg" over eg. The pane with the keys
	// says, at the right, how to get back to eg (@eg_return, the return key).
	DeskBorder = "#{?#{@eg_stage},,#{?#{@eg_panel},#[align=right]#{@eg_hint} , #{?#{@eg_name},#[fg=" + ThemeAccent + "#,bold]#{@eg_name}#[default]  #{?#{m:*!,#{@eg_state}},#[fg=" + ThemeAmber + "#,bold],#[fg=" + ThemeMuted + "]}#{@eg_state}#[default]#{?pane_active,#[align=right]#[fg=" + ThemeMuted + "]prefix #{?#{@eg_return},#{@eg_return},g} back to eg#[default] ,},#[fg=" + ThemeViolet + "#,bold]eg#[default]} }}"
	// DrawerHint is the drawer's shell's hint: s puts the keys in it, _ folds it.
	DrawerHint = "#[fg=" + ThemeAccent + "]s#[fg=" + ThemeMuted + "] types in it · #[fg=" + ThemeAccent + "]_#[fg=" + ThemeMuted + "] folds#[default]"
)

// StageBottom is the lowest pane of the column beside egPane: among its
// window's panes that are neither eg's (@eg_desk) nor eg's panel or drawer
// (@eg_panel), the one whose bottom edge is lowest, the leftmost of those
// that tie. The drawer opens under it, so it spans the stage's column.
func (s Server) StageBottom(ctx context.Context, egPane string) string {
	out, err := s.run(ctx, "list-panes", "-t", egPane, "-F",
		"#{pane_id}"+sep+"#{pane_top}"+sep+"#{pane_left}"+sep+"#{pane_height}"+sep+"#{@eg_desk}"+sep+"#{@eg_panel}")
	if err != nil {
		return ""
	}
	best, bottom, left := "", -1, 0
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Split(line, sep)
		if len(f) != 6 || f[0] == egPane || f[4] != "" || f[5] != "" {
			continue
		}
		top, _ := strconv.Atoi(f[1])
		l, _ := strconv.Atoi(f[2])
		h, _ := strconv.Atoi(f[3])
		if b := top + h; b > bottom || b == bottom && l < left {
			best, bottom, left = f[0], b, l
		}
	}
	return best
}

// StageCommand is the placeholder's command line for the eg at exe; with
// then, it runs after another command ends, and keeps the pane only when it
// is the last one beside eg.
func StageCommand(exe string, then bool) string {
	argv := []string{exe, "stage"}
	if then {
		argv = append(argv, "--then")
	}
	return Exec(Quote(argv))
}

// MarkDesk marks egPane as eg's and window as a desk with a stage: the
// border row along the top that every pane, the stage too, keeps.
func (s Server) MarkDesk(ctx context.Context, window, egPane string) {
	_ = s.SetPaneOption(ctx, egPane, OptDesk, "1")
	_ = s.SetWindowOption(ctx, window, OptStaged, "1")
	_ = s.SetWindowOption(ctx, window, "pane-border-status", "top")
	_ = s.SetWindowOption(ctx, window, "pane-border-format", DeskBorder)
}

// OpenStage splits the placeholder off to the right of eg's pane, leaving
// eg width columns, and marks the desk. It returns the stage's pane id.
func (s Server) OpenStage(ctx context.Context, egPane, command string, width int) (string, error) {
	out, err := s.Display(ctx, egPane, "#{window_id}"+sep+"#{window_width}")
	if err != nil {
		return "", err
	}
	window, ws, _ := strings.Cut(out, sep)
	ww, _ := strconv.Atoi(ws)
	size := ww - width - 1
	if size < 1 {
		return "", fmt.Errorf("the window is %d columns, too narrow for eg at %d and a stage beside it", ww, width)
	}
	pane, err := s.SplitPane(ctx, egPane, "", command, true, size)
	if err != nil {
		return "", err
	}
	_ = s.SetPaneOption(ctx, pane, OptStage, "1")
	s.MarkDesk(ctx, window, egPane)
	return pane, nil
}

// OpenStageOverDrawer brings the stage back over the drawer: when the last
// pane over it closed by itself, tmux gave its rows to the drawer, so the
// stage takes them back, leaving the drawer the height eg last gave it
// (@eg_height), else one row. It returns "" when the window has no drawer.
func (s Server) OpenStageOverDrawer(ctx context.Context, egPane, command string) (string, error) {
	stack := s.drawerStack(ctx, egPane)
	if len(stack) == 0 {
		return "", nil
	}
	top := stack[0]
	keep := 1
	if h, err := s.Display(ctx, top.id, "#{"+OptHeight+"}"); err == nil {
		if n, _ := strconv.Atoi(h); n > 0 {
			keep = n
		}
	}
	size := top.height - keep - 1
	if size < 1 {
		return "", fmt.Errorf("the drawer is %d rows, too short for a stage over it", top.height)
	}
	out, err := s.run(ctx, "split-window", "-d", "-b", "-v", "-l", strconv.Itoa(size), "-P", "-F", "#{pane_id}", "-t", top.id, command)
	if err != nil {
		return "", err
	}
	pane := strings.TrimSpace(out)
	_ = s.SetPaneOption(ctx, pane, OptStage, "1")
	_, _ = s.run(ctx, "resize-pane", "-t", top.id, "-y", strconv.Itoa(keep)) // a border row can go either way
	return pane, nil
}

// OpenDeskWindow opens eg's window in session with the stage already beside
// eg: the window starts as the stage, and eg is split off to its left at
// width columns, so eg never draws wider than it will stay. The window is
// selected and the keys are in eg. It returns eg's pane id.
func (s Server) OpenDeskWindow(ctx context.Context, session, name, exe string, width int) (string, error) {
	out, err := s.run(ctx, "new-window", "-P", "-F", "#{window_id}"+sep+"#{pane_id}", "-t", "="+session+":", "-n", name, StageCommand(exe, false))
	if err != nil {
		return "", err
	}
	window, stage, _ := strings.Cut(strings.TrimSpace(out), sep)
	_ = s.SetPaneOption(ctx, stage, OptStage, "1")
	egCmd := Exec(Quote([]string{exe}))
	out, err = s.run(ctx, "split-window", "-b", "-h", "-l", strconv.Itoa(width), "-P", "-F", "#{pane_id}", "-t", stage, egCmd)
	if err != nil {
		// Too narrow for both: eg alone, the stage made on its first draw if it can be.
		if err := s.RespawnPane(ctx, stage, "", egCmd, nil); err != nil {
			return "", err
		}
		_ = s.UnsetPaneOption(ctx, stage, OptStage)
		return stage, nil
	}
	pane := strings.TrimSpace(out)
	s.MarkDesk(ctx, window, pane)
	return pane, nil
}

// StagePane is the placeholder in window, or "".
func (s Server) StagePane(ctx context.Context, window string) string {
	panes, err := s.WindowPanes(ctx, window)
	if err != nil {
		return ""
	}
	for _, p := range panes {
		if p.Stage {
			return p.PaneID
		}
	}
	return ""
}

// SwapPane exchanges two panes, in one window or across two; each takes the
// other's place and size and keeps its id and options. The keys stay where
// they were.
func (s Server) SwapPane(ctx context.Context, a, b string) error {
	_, err := s.run(ctx, "swap-pane", "-d", "-s", a, "-t", b)
	return err
}

// AllPanes lists every pane on the server.
func (s Server) AllPanes(ctx context.Context) ([]Pane, error) {
	out, err := s.run(ctx, "list-panes", "-a", "-F", paneFormat)
	if err != nil {
		if strings.Contains(err.Error(), "no server running") || strings.Contains(err.Error(), "No such file") {
			return nil, nil
		}
		return nil, err
	}
	return ParsePanes(out), nil
}
