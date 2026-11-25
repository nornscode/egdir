package supervisor

// Review: the second queue on the desk (docs/desk.md, "Two queues"). A
// thread is in review when its agent has stopped, its diff against main is
// not empty, and the diff moved since the person last looked, or when the
// person held it there with a note. Nothing about it is set by the agent:
// the supervisor reads each repository's tree after a Stop, and the mark is
// the trees the person saw when they last commented or held.
//
// A tree here is the worktree as it stands, uncommitted and untracked files
// included: `git add -A` into a throwaway index, then `git write-tree`. The
// real index is never touched. The base is the tree of the merge base with
// the default branch (origin/HEAD, else main, else master).

import (
	"context"
	"fmt"
	"os/exec"
	pathpkg "path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
)

// emptyTree is git's tree with nothing in it: the base of a repository
// with no default branch to compare against.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// optDiff marks a diff pane on a desk with its thread's id.
const optDiff = "@eg_diff"

// repoTree is one repository of a thread: its tree now and its base.
type repoTree struct{ tree, base string }

// reviewSnap is what the supervisor last read of a thread's trees.
type reviewSnap struct {
	trees map[string]repoTree // component -> trees
	at    time.Time           // when it was read
}

// changed says whether any repository differs from main.
func (r *reviewSnap) changed() bool {
	for _, t := range r.trees {
		if t.tree != t.base {
			return true
		}
	}
	return false
}

// moved says whether any repository differs from the mark.
func (r *reviewSnap) moved(mark map[string]string) bool {
	for name, t := range r.trees {
		if mark[name] != t.tree {
			return true
		}
	}
	return false
}

// current is the trees as a mark.
func (r *reviewSnap) current() map[string]string {
	out := map[string]string{}
	for name, t := range r.trees {
		out[name] = t.tree
	}
	return out
}

// reviewer holds the snapshots, beside the Service like the tailer.
type reviewer struct {
	mu    sync.Mutex
	snaps map[string]*reviewSnap       // thread id -> last read
	shown map[string]map[string]string // thread id -> the trees the last diff showed
}

var (
	reviewersMu sync.Mutex
	reviewers   = map[*Service]*reviewer{}
)

func (s *Service) reviews() *reviewer {
	reviewersMu.Lock()
	defer reviewersMu.Unlock()
	r := reviewers[s]
	if r == nil {
		r = &reviewer{snaps: map[string]*reviewSnap{}, shown: map[string]map[string]string{}}
		reviewers[s] = r
	}
	return r
}

func (r *reviewer) snap(id string) *reviewSnap {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snaps[id]
}

// inReview derives a thread's review state. Call with s.mu held.
func (s *Service) inReview(t *model.Thread, v proto.ThreadView) bool {
	if !t.Open() || t.Planned || t.Settled() {
		return false // settling a thread is the decision review asks for
	}
	switch v.Activity {
	case model.ActivityWorking, model.ActivityWaiting, model.ActivityFailed:
		return false // running or blocked; the other queue
	}
	snap := s.reviews().snap(t.ID)
	if snap == nil || !snap.changed() {
		return false
	}
	return t.Held || snap.moved(t.Reviewed)
}

// treeScript prints "component tree base" for each repository of a thread.
func treeScript(dir string, components []string) string {
	var b strings.Builder
	for _, c := range components {
		fmt.Fprintf(&b, "( cd %s || exit 0\n", q(pathpkg.Join(dir, c)))
		b.WriteString(`d=$(mktemp -d) || exit 0; trap 'rm -rf "$d"' EXIT
idx=$(git rev-parse --git-path index) || exit 0
case "$idx" in /*) ;; *) idx="$PWD/$idx" ;; esac
[ -f "$idx" ] && cp "$idx" "$d/index"
GIT_INDEX_FILE="$d/index" git add -A >/dev/null 2>&1 || exit 0
tree=$(GIT_INDEX_FILE="$d/index" git write-tree) || exit 0
base=` + emptyTree + `
for b in $(git symbolic-ref -q --short refs/remotes/origin/HEAD 2>/dev/null) main master; do
  if git rev-parse -q --verify "$b^{commit}" >/dev/null 2>&1; then
    m=$(git merge-base HEAD "$b" 2>/dev/null) && base=$(git rev-parse "$m^{tree}")
    break
  fi
done
`)
		fmt.Fprintf(&b, "echo %s \"$tree\" \"$base\" )\n", q(c))
	}
	return b.String()
}

// shIn runs a shell script on the workspace's machine: here, or in its container.
func (s *Service) shIn(ctx context.Context, w *model.Workspace, script string) (string, error) {
	var argv []string
	if w.Kind == "managed" {
		argv = append(argv, "docker", "exec", w.Container)
	}
	argv = append(argv, "sh", "-c", script)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return runner.Run(ctx, argv)
}

// readTrees reads a thread's trees now and keeps them as its snapshot.
func (s *Service) readTrees(ctx context.Context, w *model.Workspace, t model.Thread) (*reviewSnap, error) {
	at := s.now() // before the read, so a Stop during it is read again next time
	out, err := s.shIn(ctx, w, treeScript(t.Dir, t.Components))
	if err != nil {
		return nil, err
	}
	snap := &reviewSnap{trees: map[string]repoTree{}, at: at}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 3 {
			snap.trees[f[0]] = repoTree{tree: f[1], base: f[2]}
		}
	}
	r := s.reviews()
	r.mu.Lock()
	r.snaps[t.ID] = snap
	r.mu.Unlock()
	return snap, nil
}

// pollReviews reads the trees of each open thread whose agent has stopped
// since they were last read, and publishes the threads whose review state
// changed. A thread nobody touched costs nothing.
func (s *Service) pollReviews(ctx context.Context) {
	type job struct {
		w      model.Workspace
		t      model.Thread
		review bool
	}
	var jobs []job
	s.mu.Lock()
	r := s.reviews()
	for _, t := range s.threads {
		w := s.workspaces[t.WorkspaceID]
		if !t.Open() || t.Planned || w == nil || len(t.Components) == 0 {
			continue
		}
		v := s.threadView(t)
		if v.Activity == model.ActivityWorking || v.Activity == model.ActivityWaiting {
			continue
		}
		var last time.Time
		for _, a := range s.agents {
			if a.ThreadID == t.ID && a.Observation.At.After(last) {
				last = a.Observation.At
			}
		}
		if snap := r.snap(t.ID); snap != nil && !last.After(snap.at) {
			continue
		}
		jobs = append(jobs, job{w: *w, t: *t, review: v.Review})
	}
	s.mu.Unlock()
	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		if _, err := s.readTrees(ctx, &j.w, j.t); err != nil {
			s.log.Printf("review %s: %v", j.t.Name, err)
			continue
		}
		s.mu.Lock()
		if t := s.threads[j.t.ID]; t != nil {
			if v := s.threadView(t); v.Review != j.review {
				s.hub.Publish(proto.Event{Type: "thread.changed", At: s.now(), Thread: &v})
			}
		}
		s.mu.Unlock()
	}
}

// reviewTarget resolves a thread for review and copies what the work needs.
func (s *Service) reviewTarget(ref string) (model.Workspace, model.Thread, *proto.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, perr := s.resolveThread(ref)
	if perr != nil {
		return model.Workspace{}, model.Thread{}, perr
	}
	if !t.Open() {
		return model.Workspace{}, model.Thread{}, &proto.Error{Code: proto.ErrUnavailable, Message: t.Name + " is closed"}
	}
	if t.Planned {
		return model.Workspace{}, model.Thread{}, &proto.Error{Code: proto.ErrUnavailable, Message: t.Name + " is planned and has no diff yet"}
	}
	w := s.workspaces[t.WorkspaceID]
	if w == nil {
		return model.Workspace{}, model.Thread{}, &proto.Error{Code: proto.ErrNotFound, Message: "workspace of " + t.Name + " is gone"}
	}
	return *w, *t, nil
}

// diffScript prints the thread's diff, each repository's paths under its
// name: from the mark when there is one and full is false, else from the
// base, to the tree now. A repository with nothing to show is left out.
func diffScript(t model.Thread, snap *reviewSnap, full bool, color bool) (script string, empty bool) {
	names := make([]string, 0, len(snap.trees))
	for name := range snap.trees {
		names = append(names, name)
	}
	sort.Strings(names)
	flag := "--no-color"
	if color {
		flag = "--color=always"
	}
	var b strings.Builder
	empty = true
	for _, name := range names {
		tr := snap.trees[name]
		from := tr.base
		if mark := t.Reviewed[name]; mark != "" && !full {
			from = mark
		}
		if from == tr.tree {
			continue
		}
		empty = false
		fmt.Fprintf(&b, "( cd %s && f=%s; git cat-file -e \"$f^{tree}\" 2>/dev/null || f=%s; git diff %s %s %s \"$f\" %s )\n",
			q(pathpkg.Join(t.Dir, name)), q(from), q(tr.base), flag, q("--src-prefix=a/"+name+"/"), q("--dst-prefix=b/"+name+"/"), q(tr.tree))
	}
	return b.String(), empty
}

// ThreadDiff returns the thread's diff as text, for eg thread diff.
func (s *Service) ThreadDiff(ctx context.Context, p proto.ThreadDiffParams) (proto.ThreadDiffResult, *proto.Error) {
	w, t, perr := s.reviewTarget(p.Thread)
	if perr != nil {
		return proto.ThreadDiffResult{}, perr
	}
	snap, err := s.readTrees(ctx, &w, t)
	if err != nil {
		return proto.ThreadDiffResult{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	script, empty := diffScript(t, snap, p.Full, false)
	if empty {
		return proto.ThreadDiffResult{}, nil
	}
	out, err := s.shIn(ctx, &w, script)
	if err != nil {
		return proto.ThreadDiffResult{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	s.remember(t.ID, snap)
	return proto.ThreadDiffResult{Text: out}, nil
}

// ThreadStat counts the lines each repository of the thread added and
// removed against main, for the panel beside the desk.
func (s *Service) ThreadStat(ctx context.Context, p proto.ThreadRef) (proto.ThreadStatResult, *proto.Error) {
	w, t, perr := s.reviewTarget(p.Thread)
	if perr != nil {
		return proto.ThreadStatResult{}, perr
	}
	snap, err := s.readTrees(ctx, &w, t)
	if err != nil {
		return proto.ThreadStatResult{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	out, err := s.shIn(ctx, &w, statScript(t, snap))
	if err != nil {
		return proto.ThreadStatResult{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	return parseStat(out), nil
}

// statScript prints "NAME ADDED REMOVED" for each repository that moved.
func statScript(t model.Thread, snap *reviewSnap) string {
	names := make([]string, 0, len(snap.trees))
	for name := range snap.trees {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		tr := snap.trees[name]
		if tr.base == tr.tree {
			continue
		}
		fmt.Fprintf(&b, "( cd %s && git diff --numstat %s %s | awk -v n=%s '{a+=$1; d+=$2} END {print n, a+0, d+0}' )\n",
			q(pathpkg.Join(t.Dir, name)), q(tr.base), q(tr.tree), q(name))
	}
	return b.String()
}

func parseStat(out string) proto.ThreadStatResult {
	var res proto.ThreadStatResult
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		a, _ := strconv.Atoi(f[1])
		d, _ := strconv.Atoi(f[2])
		res.Repos = append(res.Repos, proto.RepoStat{Name: f[0], Added: a, Removed: d})
	}
	return res
}

// remember keeps the trees a diff showed, so a comment or hold marks what
// the person saw rather than what is there by then.
func (s *Service) remember(id string, snap *reviewSnap) {
	r := s.reviews()
	r.mu.Lock()
	r.shown[id] = snap.current()
	r.mu.Unlock()
}

// pager is what the diff pane pipes into, and whether the diff is coloured
// for it: the configured one as given, else delta when installed, else less.
func (s *Service) pager() (string, bool) {
	if p := strings.TrimSpace(s.cfg.Defaults.Pager); p != "" {
		return p, false
	}
	if _, err := exec.LookPath("delta"); err == nil {
		return "delta --paging=always", false
	}
	return "less -R", true
}

// DeskDiff opens the thread's diff in a pane on the caller's desk: below the
// lowest pane there, or beside eg when it is alone, the way a pull places
// an agent. A second diff of the same thread replaces the first. The pane is
// the pager; quitting it closes the pane.
func (s *Service) DeskDiff(ctx context.Context, p proto.DeskDiffParams) (proto.DeskResult, *proto.Error) {
	desk, egPane, perr := s.deskOf(ctx, p.Client)
	if perr != nil {
		return proto.DeskResult{}, perr
	}
	w, t, perr := s.reviewTarget(p.Thread)
	if perr != nil {
		return proto.DeskResult{}, perr
	}
	if w.Kind == "managed" {
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: t.Name + " lives inside a container; eg thread diff " + t.Name + " prints its diff"}
	}
	snap, err := s.readTrees(ctx, &w, t)
	if err != nil {
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
	}
	pager, color := s.pager()
	script, empty := diffScript(t, snap, p.Full, color)
	if empty {
		since := "main"
		if len(t.Reviewed) > 0 && !p.Full {
			since = "the review mark"
		}
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrUnavailable, Message: fmt.Sprintf("%s has no changes since %s", t.Name, since)}
	}
	s.remember(t.ID, snap)
	if panes, err := s.local.WindowPanes(ctx, desk); err == nil {
		for _, pane := range panes {
			if pane.Diff == t.ID {
				_ = s.vacate(ctx, desk, pane.PaneID)
			}
		}
	}
	pane, err := s.openOnDesk(ctx, desk, egPane, t.Dir, "{ "+script+"} | "+pager)
	if err != nil {
		return proto.DeskResult{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	_ = s.local.SetPaneOption(ctx, pane, optDiff, t.ID)
	_ = s.local.SetPaneOption(ctx, pane, optName, t.Name)
	_ = s.local.SetPaneOption(ctx, pane, optState, "diff")
	return proto.DeskResult{Pulled: true, Target: pane}, nil
}

// markReviewed records what the person saw as the thread's review mark:
// the trees the last diff showed, else the trees now.
func (s *Service) markReviewed(ctx context.Context, w model.Workspace, t model.Thread, held bool, note string) (proto.ThreadView, *proto.Error) {
	r := s.reviews()
	r.mu.Lock()
	mark := r.shown[t.ID]
	delete(r.shown, t.ID)
	r.mu.Unlock()
	if mark == nil {
		snap, err := s.readTrees(ctx, &w, t)
		if err != nil {
			return proto.ThreadView{}, &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
		}
		mark = snap.current()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.threads[t.ID]
	if cur == nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrNotFound, Message: t.Name + " is gone"}
	}
	cur.Reviewed, cur.ReviewedAt, cur.Held, cur.Note = mark, s.now(), held, note
	s.putThread(ctx, cur)
	return s.threadView(cur), nil
}

// threadAgent is the live agent of a thread a comment goes to: the window
// named after the thread, as one opened before windows were named for what
// they are, else the thread's first live agent by name, never its shell.
// Call with s.mu held.
func (s *Service) threadAgent(t model.Thread) *model.Agent {
	var first *model.Agent
	for _, a := range s.agents {
		if a.ThreadID != t.ID || a.Lifecycle != model.LifecycleLive || isThreadShell(a.Name, t.Name) {
			continue
		}
		if a.Name == t.Name {
			return a
		}
		if first == nil || a.Name < first.Name {
			first = a
		}
	}
	return first
}

// reviewComment is what the agent reads: where, then what.
func reviewComment(p proto.ThreadCommentParams) string {
	text := strings.Join(strings.Fields(p.Text), " ")
	switch {
	case p.File != "" && p.Line > 0:
		return fmt.Sprintf("Review comment on %s:%d: %s", p.File, p.Line, text)
	case p.File != "":
		return fmt.Sprintf("Review comment on %s: %s", p.File, text)
	}
	return text
}

// ThreadComment sends a review comment to the thread's agent through its
// prompt line, and marks what the person saw as reviewed.
func (s *Service) ThreadComment(ctx context.Context, p proto.ThreadCommentParams) (proto.ThreadView, *proto.Error) {
	if strings.TrimSpace(p.Text) == "" {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrBadRequest, Message: "nothing to say"}
	}
	w, t, perr := s.reviewTarget(p.Thread)
	if perr != nil {
		return proto.ThreadView{}, perr
	}
	s.mu.Lock()
	a := s.threadAgent(t)
	var server tmux.Server
	var pane string
	if a != nil {
		server, pane, perr = s.liveTarget(a)
	}
	s.mu.Unlock()
	if a == nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrUnavailable, Message: t.Name + " has no live agent; eg thread resume " + t.Name}
	}
	if perr != nil {
		return proto.ThreadView{}, perr
	}
	if err := server.SendText(ctx, pane, reviewComment(p)); err != nil {
		return proto.ThreadView{}, &proto.Error{Code: proto.ErrTmux, Message: err.Error()}
	}
	return s.markReviewed(ctx, w, t, false, "")
}

// ThreadHold keeps the thread in review with a note.
func (s *Service) ThreadHold(ctx context.Context, p proto.ThreadHoldParams) (proto.ThreadView, *proto.Error) {
	w, t, perr := s.reviewTarget(p.Thread)
	if perr != nil {
		return proto.ThreadView{}, perr
	}
	return s.markReviewed(ctx, w, t, true, strings.TrimSpace(p.Note))
}
