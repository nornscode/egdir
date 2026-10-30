package supervisor

import (
	"context"
	"hash/fnv"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
)

type tmuxScreen = tmux.Screen

// nonBlank counts rows with any visible character.
func nonBlank(lines []string) int {
	n := 0
	for _, l := range lines {
		if strings.TrimSpace(stripSGR(l)) != "" {
			n++
		}
	}
	return n
}

// stripSGR removes CSI escape sequences for a blankness check.
func stripSGR(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !(s[j] >= 0x40 && s[j] <= 0x7e) {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// watch streams an agent's rendered pane to one client until stop is called:
// one long-lived capture loop next to the pane (inside the container for a
// container agent), a frame every 30ms, pushed only when it differs from the
// last. The client never asks for frames, so no round trip sits between a
// keystroke and its echo.
// Watch is a running watch: frames flow to the client; keys for the agent
// go through Sink, one process for the watch's lifetime.
type Watch struct {
	AgentID string
	Sink    *tmux.KeySink
	stop    func()
}

func (w *Watch) Stop() {
	if w.Sink != nil {
		w.Sink.Close()
	}
	w.stop()
}

func (s *Service) watch(ctx context.Context, p proto.WatchParams, push func(proto.ScreenResult) bool) (*Watch, *proto.Error) {
	s.mu.Lock()
	a, perr := s.resolve(p.Agent)
	if perr != nil {
		s.mu.Unlock()
		return nil, perr
	}
	server, pane, perr := s.liveTarget(a)
	id, window := a.ID, a.WindowID
	s.mu.Unlock()
	if perr != nil {
		return nil, perr
	}
	// Sampling: the box's own tmux answers in a millisecond or two; a container's
	// tmux is reached through one docker exec held open, cheap too, but keep it gentler.
	interval := 15 * time.Millisecond
	if len(server.Prefix) > 0 {
		interval = 40 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(ctx)
	w := &Watch{AgentID: id, stop: cancel}
	if sink, err := server.OpenKeySink(ctx, pane); err == nil {
		w.Sink = sink
	}
	go func() {
		var last, heldSum uint64
		var prev []string
		sized := p.Width == 0 || p.Height == 0
		for ctx.Err() == nil {
			err := server.StreamScreen(ctx, pane, interval, func(sc tmuxScreen, err error) bool {
				if err != nil {
					prev = nil
					return push(proto.ScreenResult{Agent: id, Lines: []string{"(" + err.Error() + ")"}})
				}
				if !sized && sc.Clients == 0 && (sc.Width != p.Width || sc.Height != p.Height) {
					sized = true
					_ = server.ResizeWindow(ctx, window, p.Width, p.Height)
					return true // the next frame shows the laid-out pane
				}
				sized = true
				h := fnv.New64a()
				h.Write([]byte(strings.Join(sc.Lines, "\n")))
				h.Write([]byte{byte(sc.CursorX), byte(sc.CursorX >> 8), byte(sc.CursorY), byte(sc.CursorY >> 8)})
				sum := h.Sum64()
				if sum == last {
					return true
				}
				// A full-screen program repaints by clearing and redrawing; a sample taken in
				// between is mostly blank. Hold such a frame until the next sample agrees, so
				// the panel does not flash black for a repaint.
				if prev != nil && nonBlank(sc.Lines)*2 < nonBlank(prev) {
					if sum != heldSum {
						heldSum = sum
						return true
					}
				}
				heldSum = 0
				last = sum
				frame := proto.ScreenResult{Agent: id, CursorX: sc.CursorX, CursorY: sc.CursorY, Width: sc.Width, Height: sc.Height, InMode: sc.InMode, Clients: sc.Clients}
				if prev != nil && len(prev) == len(sc.Lines) {
					frame.Delta, frame.Rows = map[int]string{}, len(sc.Lines)
					for i, l := range sc.Lines {
						if l != prev[i] {
							frame.Delta[i] = l
						}
					}
					if len(frame.Delta) > len(sc.Lines)/2 {
						frame.Delta, frame.Lines = nil, sc.Lines // most rows changed: a full frame is smaller
					}
				} else {
					frame.Lines = sc.Lines
				}
				prev = sc.Lines
				return push(frame)
			})
			if ctx.Err() != nil {
				return
			}
			// The stream ended (the pane or its container went away): say so, wait, try again.
			msg := "pane stream ended"
			if err != nil {
				msg = err.Error()
			}
			if !push(proto.ScreenResult{Agent: id, Lines: []string{"(" + msg + ")"}}) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
	return w, nil
}
