package supervisor

import (
	"context"
	"hash/fnv"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// watch streams an agent's rendered pane to one client until stop is called:
// a snapshot every tick, pushed only when it differs from the last. tmux on
// the box answers in a few milliseconds; a container's tmux costs a docker
// exec, so it is polled less often. The client never asks for frames, so
// no round trip sits between a keystroke and its echo.
func (s *Service) watch(ctx context.Context, p proto.WatchParams, push func(proto.ScreenResult) bool) (func(), *proto.Error) {
	s.mu.Lock()
	a, perr := s.resolve(p.Agent)
	if perr != nil {
		s.mu.Unlock()
		return nil, perr
	}
	server, pane, perr := s.liveTarget(a)
	id, window := a.ID, a.WindowID
	managed := false
	if w := s.workspaces[a.WorkspaceID]; w != nil {
		managed = w.Kind == "managed"
	}
	s.mu.Unlock()
	if perr != nil {
		return nil, perr
	}
	interval := 50 * time.Millisecond
	if managed {
		interval = 120 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		var last uint64
		sized := false
		for {
			sc, err := server.CaptureScreen(ctx, pane)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				// The pane may be gone; say so once and keep trying slowly.
				if !push(proto.ScreenResult{Agent: id, Lines: []string{"(" + err.Error() + ")"}}) {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
				continue
			}
			if p.Width > 0 && p.Height > 0 && !sized && sc.Clients == 0 && (sc.Width != p.Width || sc.Height != p.Height) {
				if server.ResizeWindow(ctx, window, p.Width, p.Height) == nil {
					sized = true
					continue // next tick shows the laid-out pane
				}
			}
			sized = true
			h := fnv.New64a()
			h.Write([]byte(strings.Join(sc.Lines, "\n")))
			h.Write([]byte{byte(sc.CursorX), byte(sc.CursorX >> 8), byte(sc.CursorY), byte(sc.CursorY >> 8)})
			if sum := h.Sum64(); sum != last {
				last = sum
				if !push(proto.ScreenResult{Agent: id, Lines: sc.Lines, CursorX: sc.CursorX, CursorY: sc.CursorY, Width: sc.Width, Height: sc.Height, InMode: sc.InMode, Clients: sc.Clients}) {
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()
	return cancel, nil
}

var _ = model.LifecycleLive
