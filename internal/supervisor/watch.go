package supervisor

import (
	"context"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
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
	if w.stop != nil {
		w.stop()
	}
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
		var last, pendingSum uint64
		var prev []string
		sized := p.Width == 0 || p.Height == 0
		resized := false
		defer func() {
			if resized {
				// Let the window follow its clients again once nobody watches it through eg.
				bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = server.UnsizeWindow(bg, window)
			}
		}()
		for ctx.Err() == nil {
			err := server.StreamScreen(ctx, pane, interval, func(sc tmuxScreen, err error) bool {
				if err != nil {
					prev = nil
					return push(proto.ScreenResult{Agent: id, Lines: []string{"(" + err.Error() + ")"}})
				}
				// Size the pane to the panel only when no client is attached to its session:
				// an attached client owns the window size, and fighting it makes the program
				// redraw endlessly.
				if !sized && sc.Attached == 0 && (sc.Width != p.Width || sc.Height != p.Height) {
					sized = true
					if server.ResizeWindow(ctx, window, p.Width, p.Height) == nil {
						resized = true
					}
					return true // the next frame shows the laid-out pane
				}
				sized = true
				h := fnv.New64a()
				h.Write([]byte(strings.Join(sc.Lines, "\n")))
				h.Write([]byte{byte(sc.CursorX), byte(sc.CursorX >> 8), byte(sc.CursorY), byte(sc.CursorY >> 8)})
				sum := h.Sum64()
				if sum == last {
					pendingSum = 0
					return true
				}
				// A full-screen program repaints in several writes; a sample taken between
				// them is half a screen. Push a frame only once two consecutive samples agree.
				if sum != pendingSum {
					pendingSum = sum
					return true
				}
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

// watchWorkspace streams the tail of every window in a workspace: one
// capture per tick for the whole workspace, a frame per window when its
// tail changed. For a board, not for typing: the rate is a few times a second.
func (s *Service) watchWorkspace(ctx context.Context, p proto.WatchParams, push func(proto.ScreenResult) bool) (*Watch, *proto.Error) {
	s.mu.Lock()
	w, perr := s.workspace(p.Workspace)
	if perr != nil {
		s.mu.Unlock()
		return nil, perr
	}
	server := s.server(w)
	wsID := w.ID
	s.mu.Unlock()
	rows := p.Rows
	if rows <= 0 {
		rows = 12
	}
	interval := 400 * time.Millisecond
	if len(server.Prefix) > 0 {
		interval = 800 * time.Millisecond
	}
	if p.Agent != "" {
		// Someone is typing into one of the windows: keep the echo close behind the keys.
		interval = 120 * time.Millisecond
		if len(server.Prefix) > 0 {
			interval = 300 * time.Millisecond
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	wt := &Watch{stop: cancel}
	go func() {
		last := map[string]uint64{}
		for ctx.Err() == nil {
			s.mu.Lock()
			var ids, targets []string
			cursorFor := ""
			for _, a := range s.agents {
				if a.WorkspaceID == wsID && a.PaneID != "" && a.Lifecycle != model.LifecycleGone && a.Lifecycle != model.LifecycleUnknown {
					ids = append(ids, a.ID)
					targets = append(targets, a.PaneID)
					if a.ID == p.Agent {
						cursorFor = a.PaneID // the window being typed into: its cursor travels with the frame
					}
				}
			}
			s.mu.Unlock()
			if caps, err := server.CapturePanes(ctx, targets, rows, cursorFor); err == nil {
				for i, id := range ids {
					c := caps[targets[i]]
					h := fnv.New64a()
					h.Write([]byte(strings.Join(c.Lines, "\n")))
					fmt.Fprintf(h, "|%d,%d,%v", c.CursorX, c.CursorY, c.HasCursor)
					if sum := h.Sum64(); sum != last[id] {
						last[id] = sum
						fr := proto.ScreenResult{Agent: id, Lines: c.Lines}
						if c.HasCursor {
							fr.CursorX, fr.CursorY, fr.Height = c.CursorX, c.CursorY, len(c.Lines)
						}
						if !push(fr) {
							return
						}
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()
	return wt, nil
}
