package supervisor

// The conversation view: an agent's transcript, the JSONL Claude Code
// writes, tailed and served as entries. The plan is in docs/threads.md.
// These are the stubs the contract ships with; the transcript slice
// replaces them.

import (
	"context"

	"github.com/nornscode/egdir/internal/proto"
)

// Transcript serves the last entries of an agent's conversation.
func (s *Service) Transcript(ctx context.Context, p proto.TranscriptParams) (proto.TranscriptResult, *proto.Error) {
	return proto.TranscriptResult{}, notImplemented("transcript.read")
}

// pollTranscripts runs on every fast tick: it tails each live agent's
// transcript from its saved offset and publishes "transcript" events.
func (s *Service) pollTranscripts(ctx context.Context) {}
