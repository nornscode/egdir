package supervisor

import (
	"context"
	"regexp"
	"strings"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/store"
	"github.com/nornscode/egdir/internal/tmux"
)

// Servers and other long-running commands have no hooks, so their output
// is the only evidence. A window that is live, not a shell, and not an
// agent is scanned for the usual signs of trouble; a new one raises an
// alert that needs a person until acknowledged.

var errorLine = regexp.MustCompile(`(Traceback \(most recent call last\)|panic: |\bFATAL\b|Fatal error|Unhandled(Promise)?Rejection|Unhandled exception|Exception in |ECONNREFUSED|EADDRINUSE|Segmentation fault|out of memory|\[error\]|\bERROR[: ]|^\s*Error: |\*\* \(.*Error\)|exited with code [1-9])`)

// findAlert returns the last error line in a screen and the lines around it.
func findAlert(lines []string) (line string, context []string, found bool) {
	last := -1
	for i, l := range lines {
		if errorLine.MatchString(l) {
			last = i
		}
	}
	if last < 0 {
		return "", nil, false
	}
	from, to := max(0, last-3), min(len(lines), last+4)
	ctx := make([]string, 0, to-from)
	for _, l := range lines[from:to] {
		ctx = append(ctx, strings.TrimRight(l, " "))
	}
	return strings.TrimSpace(lines[last]), ctx, true
}

// isServer says whether a window is worth scanning: running something that
// is neither a shell nor a known agent.
func (s *Service) isServer(a *model.Agent) bool {
	return a.Lifecycle == model.LifecycleLive && a.Command != "" && !model.Shells[a.Command] && s.profileFor(a.Command) == ""
}

// pollAlerts scans server windows of one workspace kind: main on the fast
// tick, containers on the slow one.
func (s *Service) pollAlerts(ctx context.Context, managed bool) {
	type target struct {
		id     string
		server tmux.Server
		pane   string
	}
	s.mu.Lock()
	var targets []target
	for _, a := range s.agents {
		w := s.workspaces[a.WorkspaceID]
		if w == nil || (w.Kind == "managed") != managed || !s.isServer(a) || a.PaneID == "" {
			continue
		}
		targets = append(targets, target{a.ID, s.server(w), a.PaneID})
	}
	s.mu.Unlock()
	for _, t := range targets {
		out, err := t.server.Capture(ctx, t.pane, 80)
		if err != nil {
			continue
		}
		line, context, found := findAlert(strings.Split(strings.TrimRight(out, "\n"), "\n"))
		s.mu.Lock()
		a := s.agents[t.id]
		if a != nil && found && (a.Alert == nil || a.Alert.Line != line) {
			now := s.now()
			a.Alert = &model.Alert{Line: line, At: now, Context: context}
			s.record(ctx, store.EventRecord{AgentID: a.ID, WorkspaceID: a.WorkspaceID, Window: a.Name, Kind: "alert", Source: model.SourceTmux,
				At: now, ReceivedAt: now, Message: line})
			s.save(ctx, a)
		}
		s.mu.Unlock()
	}
}
