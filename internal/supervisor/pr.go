package supervisor

// Export as pull requests: `eg thread pr`. In each repository whose branch
// has commits its default branch lacks, the thread's branch is pushed and
// one draft pull request opened with gh, titled after the thread, the
// agent's last message as its body for the person to edit. The URLs are
// kept on the thread. See docs/services.md.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// ThreadPR pushes the thread's branch and opens a draft pull request in
// every repository it changed. A repository that already has the thread's
// pull request gets the push and keeps its URL. It works on a closed thread
// too: the branch outlives the worktrees, and the push is made from the
// workspace's checkout, which shares the branch.
func (s *Service) ThreadPR(ctx context.Context, p proto.ThreadPRParams) (proto.ThreadView, *proto.Error) {
	s.mu.Lock()
	t, perr := s.resolveThread(p.Thread)
	if perr != nil {
		s.mu.Unlock()
		return proto.ThreadView{}, perr
	}
	w := s.workspaces[t.WorkspaceID]
	if w == nil {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of thread " + t.Name + " is gone"}
	}
	if t.Planned {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s is planned and has no branch yet; eg thread start %s", t.Name, t.Name)}
	}
	if len(t.Components) == 0 {
		s.mu.Unlock()
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s has no repositories", t.Name)}
	}
	comps, perr := s.components(w, t.Components, t.Components)
	if perr != nil {
		s.mu.Unlock()
		return proto.ThreadView{}, perr
	}
	id, name, branch, have := t.ID, t.Name, t.Branch, append([]model.PR{}, t.PRs...)
	agent := s.threadAgentID(t)
	ws := *w
	s.mu.Unlock()
	if branch == "" {
		branch = name
	}

	body := name
	if agent != "" {
		if res, perr := s.Transcript(ctx, proto.TranscriptParams{AgentRef: proto.AgentRef{Agent: agent}, Limit: ringEntries}); perr == nil {
			if last := lastAssistant(res.Entries); last != "" {
				body = last
			}
		}
	}

	var opened []model.PR
	var failed, unchanged []string
	for _, c := range comps {
		base, err := s.defaultBranch(ctx, &ws, c.checkout)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", c.name, err))
			continue
		}
		n, err := s.ahead(ctx, &ws, c.checkout, base, branch)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", c.name, err))
			continue
		}
		if n == 0 {
			unchanged = append(unchanged, c.name)
			continue
		}
		if _, err := s.gitIn(ctx, &ws, c.checkout, "push", "--set-upstream", "origin", branch); err != nil {
			failed = append(failed, fmt.Sprintf("%s: push: %v", c.name, err))
			continue
		}
		if url := prFor(have, c.name); url != "" {
			opened = append(opened, model.PR{Component: c.name, URL: url})
			continue
		}
		out, err := s.ghIn(ctx, &ws, c.checkout, "pr", "create", "--draft", "--base", base, "--head", branch, "--title", name, "--body", body)
		url := prURL(out)
		if err != nil && url == "" {
			url = existingPR(err.Error()) // gh refuses a second PR for a branch and names the first
		}
		if url == "" {
			if err == nil {
				err = fmt.Errorf("gh printed no URL: %q", strings.TrimSpace(out))
			}
			failed = append(failed, fmt.Sprintf("%s: gh pr create: %v", c.name, err))
			continue
		}
		opened = append(opened, model.PR{Component: c.name, URL: url})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	t = s.threads[id]
	if t == nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: "thread vanished while its pull requests opened"}
	}
	if len(opened) > 0 {
		t.PRs = mergePRs(t.PRs, opened)
		s.putThread(ctx, t)
		forgetPRs(s, t.ID)
	}
	switch {
	case len(failed) > 0:
		msg := strings.Join(failed, "; ")
		for _, pr := range opened {
			msg += "; " + pr.Component + ": " + pr.URL
		}
		return s.threadView(t), &proto.Error{Code: proto.ErrInternal, Message: msg}
	case len(opened) == 0:
		return s.threadView(t), &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("thread %s has no commits beyond the default branch in %s; commit first", name, strings.Join(unchanged, ", "))}
	}
	return s.threadView(t), nil
}

// threadAgentID is the thread's agent: the window named after the thread,
// else any window in it. Call with s.mu held.
func (s *Service) threadAgentID(t *model.Thread) string {
	other := ""
	for _, a := range s.agents {
		if a.ThreadID != t.ID {
			continue
		}
		if a.Name == t.Name {
			return a.ID
		}
		if other == "" || a.ExternalSession != "" {
			other = a.ID
		}
	}
	return other
}

// lastAssistant is the text of the last thing the agent said.
func lastAssistant(entries []proto.Entry) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.Role == "assistant" && strings.TrimSpace(e.Text) != "" {
			return strings.TrimSpace(e.Text)
		}
	}
	return ""
}

// defaultBranch is the branch origin's HEAD names, else main or master,
// whichever the checkout knows.
func (s *Service) defaultBranch(ctx context.Context, w *model.Workspace, checkout string) (string, error) {
	if ref, err := s.gitIn(ctx, w, checkout, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		return strings.TrimPrefix(ref, "origin/"), nil
	}
	for _, b := range []string{"main", "master"} {
		for _, ref := range []string{"refs/remotes/origin/" + b, "refs/heads/" + b} {
			if _, err := s.gitIn(ctx, w, checkout, "rev-parse", "--verify", "--quiet", ref); err == nil {
				return b, nil
			}
		}
	}
	return "", fmt.Errorf("no default branch: origin/HEAD is not set and there is no main or master")
}

// ahead counts the branch's commits that the default branch lacks, on
// origin when the checkout has fetched it, else locally.
func (s *Service) ahead(ctx context.Context, w *model.Workspace, checkout, base, branch string) (int, error) {
	against := base
	if _, err := s.gitIn(ctx, w, checkout, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+base); err == nil {
		against = "origin/" + base
	}
	out, err := s.gitIn(ctx, w, checkout, "rev-list", "--count", against+".."+branch)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

// ghIn runs gh in a checkout, where it reads the repository from the
// checkout's remotes: here, or inside the managed workspace's container.
func (s *Service) ghIn(ctx context.Context, w *model.Workspace, dir string, args ...string) (string, error) {
	var argv []string
	if w.Kind == "managed" {
		argv = append([]string{"docker", "exec", "-w", dir, w.Container, "gh"}, args...)
	} else {
		argv = append([]string{"sh", "-c", `cd "$1" && shift && exec "$@"`, "sh", dir, "gh"}, args...)
	}
	return runner.Run(ctx, argv)
}

var prURLRE = regexp.MustCompile(`https?://\S+/pull/\d+`)

// prURL is the pull request URL gh printed, its last line.
func prURL(out string) string {
	m := prURLRE.FindAllString(out, -1)
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1]
}

// existingPR reads the URL out of gh's "a pull request for branch … already exists: URL".
func existingPR(msg string) string {
	if !strings.Contains(msg, "already exists") {
		return ""
	}
	return prURL(msg)
}

func prFor(prs []model.PR, component string) string {
	return model.Thread{PRs: prs}.PRFor(component)
}

// mergePRs keeps one pull request per component, the newer winning.
func mergePRs(old, add []model.PR) []model.PR {
	out := append([]model.PR{}, old...)
	for _, pr := range add {
		found := false
		for i := range out {
			if out[i].Component == pr.Component {
				out[i].URL, found = pr.URL, true
			}
		}
		if !found {
			out = append(out, pr)
		}
	}
	return out
}
