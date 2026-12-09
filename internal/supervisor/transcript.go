package supervisor

// The conversation view: an agent's transcript, the JSONL Claude Code
// writes, tailed and served as entries. The plan is in docs/threads.md.
//
// Per live agent whose hooks have named a session, the tailer keeps the
// file's path, how far it has read, and the last entries. Every fast tick
// it reads what the file grew by and publishes the new entries; a managed
// workspace's file is read through docker exec at the slower container
// cadence. Transcript answers transcript.read from that memory.

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
	"github.com/nornscode/egdir/internal/transcript"
)

// ringEntries is how much of a conversation stays in memory per agent.
const ringEntries = 200

// containerHome is where Claude runs inside a managed workspace, the same
// user and home the hook files are read from.
const containerHome = "/home/workspace"

// userHome is the daemon's home, where host sessions' transcripts live.
// Tests point it at a temp directory.
var userHome = os.UserHomeDir

// tailState is what the tailer remembers about one agent's file.
type tailState struct {
	session  string // the Claude session id the state was built for
	path     string
	offset   int64 // the first byte not yet read
	ring     []proto.Entry
	dropped  bool      // the ring has lost its oldest entries, so it is a tail, not the whole file
	primed   bool      // the file was read once; from now on growth is published
	lastRead time.Time // a managed file is read at the container cadence
}

// tailer holds the per-agent states. The Service struct is the contract's,
// so this lives beside it in a registry rather than as a field.
type tailer struct {
	mu     sync.Mutex
	states map[string]*tailState // agent id -> state
	run    tmux.Runner           // runs docker exec; tests substitute it
}

var (
	tailersMu sync.Mutex
	tailers   = map[*Service]*tailer{}
)

// tails returns the Service's tailer, made on first use.
func (s *Service) tails() *tailer {
	tailersMu.Lock()
	defer tailersMu.Unlock()
	t := tailers[s]
	if t == nil {
		t = &tailer{states: map[string]*tailState{}, run: tmux.ExecRunner{}}
		tailers[s] = t
	}
	return t
}

// tailJob is the copy of an agent the tailer works from, taken under s.mu so
// no file or docker I/O happens with the lock held.
type tailJob struct {
	id, name, workspaceID string
	dir, session          string
	prefix                []string // the docker exec a managed workspace is reached through; empty on the host
}

// tailJob describes an agent to the tailer, or says it is not one to tail:
// no session named yet, no directory, not running. Call with s.mu held.
func (s *Service) tailJob(a *model.Agent) (tailJob, bool) {
	if a.ExternalSession == "" || a.Dir == "" || a.Lifecycle != model.LifecycleLive {
		return tailJob{}, false
	}
	j := tailJob{id: a.ID, name: a.Name, workspaceID: a.WorkspaceID, dir: a.Dir, session: a.ExternalSession}
	if w := s.workspaces[a.WorkspaceID]; w != nil && w.Kind == "managed" {
		if w.State != "ready" || s.unreachable[w.ID] {
			return tailJob{}, false
		}
		j.prefix = s.server(w).Prefix
	}
	return j, true
}

// pollTranscripts runs on every fast tick: it tails each live agent's
// transcript from its saved offset and publishes "transcript" events.
func (s *Service) pollTranscripts(ctx context.Context) {
	s.mu.Lock()
	var jobs []tailJob
	for _, a := range s.agents {
		if j, ok := s.tailJob(a); ok {
			jobs = append(jobs, j)
		}
	}
	containers := s.cfg.Supervisor.Containers.Duration
	s.mu.Unlock()
	t := s.tails()
	now := s.now()

	t.mu.Lock()
	sessions := map[string]string{}
	for _, j := range jobs {
		sessions[j.id] = j.session
	}
	for id, st := range t.states {
		// Gone, no session any more, or a new session behind the same window.
		if sessions[id] != st.session {
			delete(t.states, id)
		}
	}
	t.mu.Unlock()

	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		t.mu.Lock()
		st := t.states[j.id]
		if st == nil {
			st = &tailState{session: j.session}
			t.states[j.id] = st
		}
		skip := len(j.prefix) > 0 && st.primed && now.Sub(st.lastRead) < containers
		snapshot := tailState{session: st.session, path: st.path, offset: st.offset}
		t.mu.Unlock()
		if skip {
			continue
		}
		entries, next, ok := s.readTranscript(ctx, j, &snapshot)
		t.mu.Lock()
		cur := t.states[j.id]
		if cur == nil || cur.session != j.session {
			t.mu.Unlock()
			continue
		}
		cur.lastRead = now
		if !ok {
			t.mu.Unlock()
			continue
		}
		cur.path = snapshot.path
		if next < cur.offset {
			// The file shrank: a new file behind the same name. Forget it and
			// read the new one from its start on the next tick, quietly.
			cur.ring, cur.dropped, cur.primed, cur.offset = nil, false, false, 0
			t.mu.Unlock()
			continue
		}
		cur.offset = next
		publish := cur.primed && len(entries) > 0
		var opened []string
		if namesPR(entries) {
			// The call is usually in the ring already, its result just read.
			opened = transcript.Opened(append(append([]proto.Entry{}, cur.ring...), entries...))
		}
		cur.append(entries)
		cur.primed = true
		t.mu.Unlock()
		s.failOnAPIError(ctx, j.id, entries)
		if len(opened) > 0 {
			s.recordOpened(ctx, j.id, opened)
		}
		if publish {
			s.hub.Publish(proto.Event{Type: "transcript", At: now,
				Agent:   &proto.AgentView{Agent: model.Agent{ID: j.id, Name: j.name, WorkspaceID: j.workspaceID}},
				Entries: entries})
		}
	}
}

// apiErrorEvent is the event a transcript-read failure's observation names.
const apiErrorEvent = "api_error"

// failOnAPIError is the session file's half of failed (docs/best-in-breed.md,
// "The event"): Claude Code ends a turn that died on an API error with an
// entry marked isApiErrorMessage. Where StopFailure is installed the hook
// has said so already; for an agent whose settings lack it, this does. Only
// an error that is the last thing the agent itself wrote, in a turn its
// hooks still call working, fails it: one the conversation moved past, one
// from before the prompt, and a subagent's are history.
func (s *Service) failOnAPIError(ctx context.Context, agentID string, entries []proto.Entry) {
	var last *proto.Entry
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Side == "" {
			last = &entries[i]
			break
		}
	}
	if last == nil || last.APIError == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agents[agentID]
	if a == nil || a.Observation.Activity != model.ActivityWorking {
		return
	}
	now := s.now()
	at := last.At
	if at.IsZero() {
		at = now
	}
	// The hook's time is in whole seconds, the file's is not.
	if at.Before(a.Observation.At.Truncate(time.Second)) {
		return
	}
	if at.Before(a.Observation.At) {
		at = a.Observation.At
	}
	a.Observation = model.Observation{Activity: model.ActivityFailed, Source: model.SourceTranscript, At: at, Event: apiErrorEvent, Message: last.APIError}
	s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: a.WorkspaceID, Window: a.Name, Kind: apiErrorEvent, Activity: model.ActivityFailed,
		Source: model.SourceTranscript, At: at, ReceivedAt: now, Message: last.APIError})
	s.log.Printf("%s/%s failed: %s", a.WorkspaceID, a.Name, last.APIError)
	s.save(ctx, a)
	if t := s.threads[a.ThreadID]; t != nil {
		s.hub.Publish(proto.Event{Type: "thread.changed", At: now, Thread: ptr(s.threadView(t))})
	}
}

// namesPR says whether any entry is a result naming a pull request.
func namesPR(entries []proto.Entry) bool {
	for _, e := range entries {
		if len(e.PRLinks) > 0 {
			return true
		}
	}
	return false
}

// recordOpened keeps on the agent's thread the pull requests it opened, so
// the panel shows them whatever branch they came from and after the
// session is gone.
func (s *Service) recordOpened(ctx context.Context, agentID string, urls []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agents[agentID]
	if a == nil || a.ThreadID == "" {
		return
	}
	t := s.threads[a.ThreadID]
	if t == nil {
		return
	}
	have := map[string]bool{}
	for _, u := range t.Opened {
		have[u] = true
	}
	added := false
	for _, u := range urls {
		if !have[u] {
			have[u] = true
			t.Opened = append(t.Opened, u)
			added = true
		}
	}
	if !added {
		return
	}
	s.putThread(ctx, t)
	forgetPRs(s, t.ID)
}

// append adds entries to the ring, keeping the last ringEntries. An ask the
// conversation moved past was a guess that did not hold; it becomes plain
// assistant text.
func (st *tailState) append(entries []proto.Entry) {
	if len(entries) == 0 {
		return
	}
	if n := len(st.ring); n > 0 && st.ring[n-1].Role == transcript.RoleAsk {
		st.ring[n-1].Role = transcript.RoleAssistant
	}
	st.ring = append(st.ring, entries...)
	if len(st.ring) > ringEntries {
		st.ring = append([]proto.Entry(nil), st.ring[len(st.ring)-ringEntries:]...)
		st.dropped = true
	}
}

// readTranscript reads what the agent's file holds past st.offset, on the
// host or through docker exec, filling st.path. ok is false when the file
// is not there or could not be read; next is the new offset.
func (s *Service) readTranscript(ctx context.Context, j tailJob, st *tailState) (entries []proto.Entry, next int64, ok bool) {
	if len(j.prefix) > 0 {
		return s.readContainerTranscript(ctx, j, st)
	}
	home, err := userHome()
	if err != nil {
		return nil, st.offset, false
	}
	path, exists := transcript.Locate(home, j.dir, j.session)
	if !exists {
		return nil, st.offset, false
	}
	st.path = path
	if fi, err := os.Stat(path); err != nil {
		return nil, st.offset, false
	} else if fi.Size() < st.offset {
		return nil, 0, true // shrank
	}
	entries, next, err = transcript.Tail(path, st.offset)
	if err != nil {
		return nil, st.offset, false
	}
	return entries, next, true
}

// readContainerTranscript does the same inside a managed workspace with one
// docker exec: the file's size, then its bytes from the offset. tail is
// one-based, so the offset is shifted by one. A missing file fails the
// command, which is the not-there answer.
func (s *Service) readContainerTranscript(ctx context.Context, j tailJob, st *tailState) ([]proto.Entry, int64, bool) {
	path := transcript.Path(containerHome, j.dir, j.session)
	st.path = path
	q := tmux.Quote([]string{path})
	script := fmt.Sprintf("stat -c %%s %s 2>/dev/null; tail -c +%d %s", q, st.offset+1, q)
	argv := append(append([]string{}, j.prefix...), "sh", "-c", script)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := s.tails().run.Run(ctx, argv)
	if err != nil {
		return nil, st.offset, false
	}
	sizeLine, rest, found := strings.Cut(out, "\n")
	if !found {
		return nil, st.offset, false
	}
	size, err := strconv.ParseInt(strings.TrimSpace(sizeLine), 10, 64)
	if err != nil {
		return nil, st.offset, false
	}
	if size < st.offset {
		// The file shrank: read it from the start next time.
		return nil, 0, true
	}
	entries, next := transcript.Parse([]byte(rest), st.offset)
	if next == size {
		transcript.MarkAsk(entries)
	}
	return entries, next, true
}

// Transcript serves the last entries of an agent's conversation from the
// tailer's memory, reading the file's tail when the agent has not been
// tailed yet.
func (s *Service) Transcript(ctx context.Context, p proto.TranscriptParams) (proto.TranscriptResult, *proto.Error) {
	s.mu.Lock()
	a, perr := s.resolve(p.Agent)
	if perr != nil {
		s.mu.Unlock()
		return proto.TranscriptResult{}, perr
	}
	if a.ExternalSession == "" {
		s.mu.Unlock()
		return proto.TranscriptResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s has no transcript: its hooks have not named a session", a.Name)}
	}
	j, ok := s.tailJob(a)
	if !ok {
		// Not live, or its workspace is not reachable: read the file once, in place.
		j = tailJob{id: a.ID, name: a.Name, workspaceID: a.WorkspaceID, dir: a.Dir, session: a.ExternalSession}
		if w := s.workspaces[a.WorkspaceID]; w != nil && w.Kind == "managed" {
			j.prefix = s.server(w).Prefix
		}
	}
	s.mu.Unlock()
	limit := p.Limit
	if limit <= 0 {
		limit = ringEntries
	}
	t := s.tails()
	t.mu.Lock()
	st := t.states[j.id]
	if st != nil && st.session == j.session && st.primed {
		res := tailResult(st.ring, st.dropped, limit)
		t.mu.Unlock()
		return res, nil
	}
	t.mu.Unlock()

	// Cold: read the file now, and keep what was read so the tailer starts
	// where this left off.
	fresh := &tailState{session: j.session}
	entries, next, found := s.readTranscript(ctx, j, fresh)
	if !found {
		return proto.TranscriptResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("no transcript for %s yet (session %s)", a.Name, j.session)}
	}
	fresh.offset = next
	fresh.append(entries)
	fresh.primed = true
	fresh.lastRead = s.now()
	if ok {
		t.mu.Lock()
		if cur := t.states[j.id]; cur == nil || cur.session != j.session || !cur.primed {
			t.states[j.id] = fresh
		}
		t.mu.Unlock()
	}
	return tailResult(fresh.ring, fresh.dropped, limit), nil
}

// tailResult is the last limit entries of ring, complete when that is the
// whole conversation.
func tailResult(ring []proto.Entry, dropped bool, limit int) proto.TranscriptResult {
	out := ring
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	res := proto.TranscriptResult{Entries: append([]proto.Entry{}, out...), Complete: !dropped && len(out) == len(ring)}
	return res
}
