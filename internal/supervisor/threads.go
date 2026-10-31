package supervisor

// Threads: one piece of work inside a workspace, with a worktree per
// component, an agent, and a window group. The plan and the contract are in
// docs/threads.md. These are the stubs the contract ships with; the thread
// slice replaces them.

import (
	"context"

	"github.com/nornscode/egdir/internal/proto"
)

func notImplemented(what string) *proto.Error {
	return &proto.Error{Code: proto.ErrUnavailable, Message: what + " is not implemented yet (docs/threads.md)"}
}

// ThreadNew opens a thread: worktrees on branch p.Name, the record, the state
// file, and the agent window, given p.Message as its first prompt when set.
func (s *Service) ThreadNew(ctx context.Context, p proto.ThreadNewParams) (proto.ThreadView, *proto.Error) {
	return proto.ThreadView{}, notImplemented("thread.new")
}

// ThreadClose kills the thread's windows and removes its worktrees, keeping
// the branch and the transcript.
func (s *Service) ThreadClose(ctx context.Context, p proto.ThreadCloseParams) (proto.ThreadView, *proto.Error) {
	return proto.ThreadView{}, notImplemented("thread.close")
}

// Threads lists every thread with its rolled-up state.
func (s *Service) Threads(ctx context.Context) ([]proto.ThreadView, *proto.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadViews(), nil
}

// threadViews derives every thread's view. Call with s.mu held. Until the
// thread slice lands there are no threads, and State carries none.
func (s *Service) threadViews() []proto.ThreadView {
	return nil
}
