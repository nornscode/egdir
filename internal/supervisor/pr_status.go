package supervisor

// Pull request status for the panel: `thread.prs`. For each repository of
// the thread, gh is asked for the pull request whose head is the thread's
// branch, whoever opened it, and its state, review, and checks are
// summed up. A repository without one, or a host without gh, says nothing.
// Readings are kept for prTTL, so every desk polling one thread costs
// GitHub one call per repository at most that often.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

const prTTL = 30 * time.Second

type prReading struct {
	at  time.Time
	res proto.ThreadPRsResult
}

var (
	prCacheMu sync.Mutex
	prCache   = map[*Service]map[string]prReading{}
)

// ThreadPRs reads the pull requests open, merged, or closed from the
// thread's branch, one per repository at most.
func (s *Service) ThreadPRs(ctx context.Context, p proto.ThreadRef) (proto.ThreadPRsResult, *proto.Error) {
	s.mu.Lock()
	t, perr := s.resolveThread(p.Thread)
	if perr != nil {
		s.mu.Unlock()
		return proto.ThreadPRsResult{}, perr
	}
	if t.Planned || len(t.Components) == 0 {
		s.mu.Unlock()
		return proto.ThreadPRsResult{}, nil
	}
	w := s.workspaces[t.WorkspaceID]
	if w == nil {
		s.mu.Unlock()
		return proto.ThreadPRsResult{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	comps, perr := s.components(w, t.Components, t.Components)
	if perr != nil {
		s.mu.Unlock()
		return proto.ThreadPRsResult{}, perr
	}
	id, branch, ws := t.ID, t.Branch, *w
	if branch == "" {
		branch = t.Name
	}
	s.mu.Unlock()

	prCacheMu.Lock()
	if r, ok := prCache[s][id]; ok && time.Since(r.at) < prTTL {
		prCacheMu.Unlock()
		return r.res, nil
	}
	prCacheMu.Unlock()

	var res proto.ThreadPRsResult
	for _, c := range comps {
		out, err := s.ghIn(ctx, &ws, c.checkout, "pr", "view", branch, "--json", prFields)
		if err != nil {
			continue // no pull request, no gh, or no network: nothing to show
		}
		if st, ok := parsePRView(c.name, out); ok {
			res.PRs = append(res.PRs, st)
		}
	}

	prCacheMu.Lock()
	if prCache[s] == nil {
		prCache[s] = map[string]prReading{}
	}
	prCache[s][id] = prReading{at: time.Now(), res: res}
	prCacheMu.Unlock()
	return res, nil
}

const prFields = "number,url,title,state,isDraft,reviewDecision,statusCheckRollup"

// parsePRView sums up gh pr view --json: a check run counts by its
// conclusion once completed, a status context by its state.
func parsePRView(repo, out string) (proto.PRStatus, bool) {
	var v struct {
		Number         int    `json:"number"`
		URL            string `json:"url"`
		Title          string `json:"title"`
		State          string `json:"state"`
		IsDraft        bool   `json:"isDraft"`
		ReviewDecision string `json:"reviewDecision"`
		Checks         []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			State      string `json:"state"`
		} `json:"statusCheckRollup"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Number == 0 {
		return proto.PRStatus{}, false
	}
	st := proto.PRStatus{Repo: repo, Number: v.Number, URL: v.URL, Title: v.Title, State: strings.ToLower(v.State), Draft: v.IsDraft, Review: strings.ToLower(v.ReviewDecision)}
	for _, c := range v.Checks {
		verdict := c.State  // a status context
		if c.Status != "" { // a check run
			verdict = c.Conclusion
			if c.Status != "COMPLETED" {
				verdict = "PENDING"
			}
		}
		switch verdict {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
			st.Passed++
		case "PENDING", "EXPECTED", "":
			st.Pending++
		default: // FAILURE, ERROR, CANCELLED, TIMED_OUT, ACTION_REQUIRED, STARTUP_FAILURE, STALE
			st.Failed++
		}
	}
	return st, true
}
