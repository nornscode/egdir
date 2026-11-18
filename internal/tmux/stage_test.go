package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// liveServer is a private tmux server for one test, gone when it ends.
func liveServer(t *testing.T) Server {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	s := Server{SocketName: fmt.Sprintf("eg-test-tmux-%s-%d", t.Name(), os.Getpid())}
	_ = exec.Command("tmux", "-L", s.SocketName, "kill-server").Run()
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", s.SocketName, "kill-server").Run() })
	return s
}

// The drawer opens under the lowest pane of the stage's column: not eg's,
// not the panel at the right, and the leftmost of two side by side.
func TestStageBottom(t *testing.T) {
	s, ctx := liveServer(t), context.Background()
	if _, err := s.NewSession(ctx, "desk", "eg", "", "sleep 300"); err != nil {
		t.Fatal(err)
	}
	eg, _ := s.Display(ctx, "desk:eg", "#{pane_id}")
	_ = s.SetPaneOption(ctx, eg, OptDesk, "1")
	split := func(target string, args ...string) string {
		t.Helper()
		out, err := s.run(ctx, append(append([]string{"split-window", "-d", "-P", "-F", "#{pane_id}", "-t", target}, args...), "sleep 300")...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	stage := split(eg, "-h", "-l", "60")
	panel, err := s.OpenPanel(ctx, "desk:eg", "sleep 300", 20)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.StageBottom(ctx, eg); got != stage {
		t.Fatalf("alone: %s, want the stage %s (panel %s)", got, stage, panel)
	}
	below := split(stage, "-v")
	if got := s.StageBottom(ctx, eg); got != below {
		t.Fatalf("stacked: %s, want %s", got, below)
	}
	beside := split(below, "-h")
	if got := s.StageBottom(ctx, eg); got != below {
		t.Fatalf("side by side: %s, want the leftmost %s (not %s)", got, below, beside)
	}
}

// The desk's border: nothing over the stage, the hint at the right over a
// pane of eg's, the name and state over an agent's, "eg" over eg's own.
func TestDeskBorder(t *testing.T) {
	s, ctx := liveServer(t), context.Background()
	if _, err := s.NewSession(ctx, "desk", "eg", "", "sleep 300"); err != nil {
		t.Fatal(err)
	}
	panes := []string{}
	first, _ := s.Display(ctx, "desk:eg", "#{pane_id}")
	panes = append(panes, first)
	for range 3 {
		out, err := s.run(ctx, "split-window", "-d", "-P", "-F", "#{pane_id}", "-t", first, "sleep 300")
		if err != nil {
			t.Fatal(err)
		}
		panes = append(panes, strings.TrimSpace(out))
	}
	eg, stage, drawer, agent := panes[0], panes[1], panes[2], panes[3]
	_ = s.SetPaneOption(ctx, eg, OptDesk, "1")
	_ = s.SetPaneOption(ctx, stage, OptStage, "1")
	_ = s.SetPaneOption(ctx, drawer, "@eg_panel", "1")
	_ = s.SetPaneOption(ctx, drawer, OptHint, DrawerHint)
	_ = s.SetPaneOption(ctx, agent, "@eg_name", "t/claude")
	_ = s.SetPaneOption(ctx, agent, "@eg_state", "working")
	if err := s.SetWindowOption(ctx, "desk:eg", "pane-border-format", DeskBorder); err != nil {
		t.Fatalf("tmux refuses the format: %v", err)
	}
	for pane, want := range map[string]string{
		stage:  "",
		drawer: "#[align=right]" + DrawerHint,
		agent:  "t/claude",
		eg:     "eg#[default]",
	} {
		got, err := s.Display(ctx, pane, DeskBorder)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Fatalf("%s: %q, want %q", pane, got, want)
		}
	}
}
