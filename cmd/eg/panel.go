package main

// eg panel FILE PID is the pane at the right of the desk: it shows what eg
// wrote to FILE, the selected thread's repositories, windows, and
// services, cut to its width, and redraws when the file or its size
// changes. It takes no keys; eg's cursor moves through it. It ends when eg
// (PID) does, or when eg removes the file.

import (
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

func runPanel(args []string) error {
	if len(args) != 2 {
		return nil
	}
	path := args[0]
	pid, _ := strconv.Atoi(args[1])
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	if term.IsTerminal(os.Stdin.Fd()) {
		if st, err := term.MakeRaw(os.Stdin.Fd()); err == nil {
			defer func() { _ = term.Restore(os.Stdin.Fd(), st) }()
		}
		go func() { _, _ = io.Copy(io.Discard, os.Stdin) }()
	}
	_, _ = os.Stdout.WriteString("\x1b[?25l\x1b[H\x1b[2J")
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	last := ""
	for {
		select {
		case <-sigs:
			return nil
		case <-tick.C:
		}
		if pid > 0 && syscall.Kill(pid, 0) != nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return nil
		}
		w, h, _ := term.GetSize(os.Stdout.Fd())
		key := strconv.Itoa(w) + "x" + strconv.Itoa(h) + "\n" + string(data)
		if key == last || w <= 0 || h <= 0 {
			continue
		}
		last = key
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) > h {
			lines = lines[:h]
		}
		var b strings.Builder
		b.WriteString("\x1b[H\x1b[2J")
		for i, l := range lines {
			if i > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(ansi.Truncate(l, w, "…"))
		}
		_, _ = os.Stdout.WriteString(b.String())
	}
}
