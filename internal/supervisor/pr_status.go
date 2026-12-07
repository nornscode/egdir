package supervisor

// Pull request status for the panel: `thread.prs`. For each repository of
// the thread, gh is asked for the pull request whose head is the branch its
// worktree has out now, and the thread's own branch when that differs; then
// for each pull request the thread's agents opened (read from their
// transcripts, model.Thread.Opened) or thread.pr opened, whatever branch it
// came from. Its state, review, and checks are summed up. A repository
// without one, or a host without gh, says nothing. Readings are kept for
// prTTL, so every desk polling one thread costs GitHub one call per pull
// request at most that often; a merged or closed one is read once.

import (
	"context"
	"encoding/json"
	pathpkg "path"
	"sort"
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
	prDone    = map[*Service]map[string]proto.PRStatus{} // merged or closed, by URL: they do not change
)

// forgetPRs makes the thread's next reading ask gh again.
func forgetPRs(s *Service, threadID string) {
	prCacheMu.Lock()
	delete(prCache[s], threadID)
	prCacheMu.Unlock()
}

// ThreadPRs reads the thread's pull requests, open ones first.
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
	id, branch, dir, open, ws := t.ID, t.Branch, t.Dir, t.Open(), *w
	if branch == "" {
		branch = t.Name
	}
	urls := append([]string{}, t.Opened...)
	for _, pr := range t.PRs {
		urls = append(urls, pr.URL)
	}
	s.mu.Unlock()

	prCacheMu.Lock()
	if r, ok := prCache[s][id]; ok && time.Since(r.at) < prTTL {
		prCacheMu.Unlock()
		return r.res, nil
	}
	prCacheMu.Unlock()

	var res proto.ThreadPRsResult
	seen := map[string]bool{}
	add := func(st proto.PRStatus) {
		if !seen[st.URL] {
			seen[st.URL] = true
			res.PRs = append(res.PRs, st)
		}
	}
	for _, c := range comps {
		heads := []string{branch}
		if open {
			// The agent may have moved its worktree to a branch of its own.
			if cur, err := s.gitIn(ctx, &ws, pathpkg.Join(dir, c.name), "rev-parse", "--abbrev-ref", "HEAD"); err == nil && cur != "" && cur != "HEAD" && cur != branch {
				heads = []string{cur, branch}
			}
		}
		for _, h := range heads {
			out, err := s.ghIn(ctx, &ws, c.checkout, "pr", "view", h, "--json", prFields)
			if err != nil {
				continue // no pull request, no gh, or no network: nothing to show
			}
			if st, ok := parsePRView(c.name, out); ok {
				add(st)
			}
		}
	}
	for _, u := range urls {
		if seen[u] {
			continue
		}
		prCacheMu.Lock()
		done, ok := prDone[s][u]
		prCacheMu.Unlock()
		if ok {
			add(done)
			continue
		}
		repo := prRepo(u)
		in := comps[0].checkout
		for _, c := range comps {
			if c.name == repo {
				repo, in = c.name, c.checkout
			}
		}
		out, err := s.ghIn(ctx, &ws, in, "pr", "view", u, "--json", prFields)
		if err != nil {
			continue
		}
		if st, ok := parsePRView(repo, out); ok {
			add(st)
		}
	}
	sort.SliceStable(res.PRs, func(i, j int) bool { return res.PRs[i].State == "open" && res.PRs[j].State != "open" })

	prCacheMu.Lock()
	if prCache[s] == nil {
		prCache[s] = map[string]prReading{}
	}
	prCache[s][id] = prReading{at: time.Now(), res: res}
	if prDone[s] == nil {
		prDone[s] = map[string]proto.PRStatus{}
	}
	for _, pr := range res.PRs {
		if pr.State == "merged" || pr.State == "closed" {
			prDone[s][pr.URL] = pr
		}
	}
	prCacheMu.Unlock()
	return res, nil
}

// prRepo is the repository name in a pull request URL.
func prRepo(url string) string {
	parts := strings.Split(strings.TrimPrefix(url, "https://github.com/"), "/")
	if len(parts) >= 2 {
		return parts[1]
	}
	return url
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
