package main

import (
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/term"

	"github.com/nornscode/egdir/internal/tmux"
)

// runStage is `eg stage`, the blank placeholder beside eg on its desk
// (docs/desk.md, "The stage"): it draws nothing, reads and drops every key
// so none echoes, and ends on SIGTERM or SIGHUP, which is what tmux sends
// when the pane is killed or respawned. It marks its own pane @eg_stage,
// so it is the stage however it was started.
//
// With --then it follows another command in a desk pane (a diff's pager, a
// box's ssh) and keeps the pane only when it is the last one beside eg;
// otherwise it ends, and the pane closes as it always did.
//
// It runs before eg's config is read: a warning printed here would be on
// screen, and the stage shows nothing.
func runStage(args []string) error {
	pane := os.Getenv("TMUX_PANE")
	t := func(args ...string) (string, error) {
		// $TMUX names the server this pane lives on; the tmux client finds it.
		out, err := exec.Command("tmux", args...).Output()
		return string(out), err
	}
	if len(args) > 0 && args[0] == "--then" {
		if pane == "" || !lastBesideEg(t, pane) {
			return nil
		}
		for _, opt := range []string{"@eg_home", "@eg_name", "@eg_state", "@eg_next", "@eg_remote", "@eg_diff"} {
			_, _ = t("set-option", "-p", "-u", "-t", pane, opt)
		}
	}
	if pane != "" {
		_, _ = t("set-option", "-p", "-t", pane, tmux.OptStage, "1")
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	if term.IsTerminal(os.Stdin.Fd()) {
		if st, err := term.MakeRaw(os.Stdin.Fd()); err == nil {
			defer func() { _ = term.Restore(os.Stdin.Fd(), st) }()
		}
		// Blank: what ran before in the pane (a pager's last screen, an ssh's
		// goodbye) goes, and the cursor would be the only thing drawn.
		_, _ = os.Stdout.WriteString("\x1b[H\x1b[2J\x1b[3J\x1b[?25l")
		if pane != "" {
			_, _ = t("clear-history", "-t", pane)
		}
		go func() { _, _ = io.Copy(io.Discard, os.Stdin) }()
	}
	<-sigs
	return nil
}

// lastBesideEg says whether pane shares its window with eg's pane and nothing else.
func lastBesideEg(t func(...string) (string, error), pane string) bool {
	out, err := t("list-panes", "-t", pane, "-F", "#{pane_id} #{@eg_desk}")
	if err != nil {
		return false
	}
	eg := false
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case len(f) > 1 && f[1] != "":
			eg = true
		case f[0] != pane:
			return false
		}
	}
	return eg
}
