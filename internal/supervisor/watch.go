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

// watch streams an agent's rendered pane to one client until stop is called:
// one long-lived capture loop next to the pane (inside the container for a
// container agent), a frame every 30ms, pushed only when it differs from the
// last. The client never asks for frames, so no round trip sits between a
// keystroke and its echo.
func (s *Service) watch(ctx context.Context, p proto.WatchParams, push func(proto.ScreenResult) bool) (func(), *proto.Error) {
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
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		var last uint64
		var prev []string
		sized := p.Width == 0 || p.Height == 0
		for ctx.Err() == nil {
			err := server.StreamScreen(ctx, pane, 30*time.Millisecond, func(sc tmuxScreen, err error) bool {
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
	return cancel, nil
}
