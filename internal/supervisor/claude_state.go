package supervisor

// Memory follows the repository. Claude Code keeps a project's memory,
// transcripts, and local settings under a folder named after the working
// directory, so an agent in a thread's worktree would start with none of
// what the agent in the checkout learned: no MEMORY.md, no approved
// permissions. Opening a thread links each worktree to its checkout's:
// ~/.claude/projects/<worktree>/memory points at the checkout's memory
// directory (made when missing), and the checkout's .claude/settings.local.json
// and CLAUDE.local.md, when they exist, are linked into the worktree.
// Transcripts stay per thread; they are the thread's conversation. The
// worktree is also marked trusted (claude_trust.go). A link
// that is missing or points elsewhere is made again; a real file or
// directory in the way is left alone.

import (
	"context"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/tmux"
	"github.com/nornscode/egdir/internal/transcript"
)

// localSettings are the gitignored files Claude Code reads from a checkout
// that a worktree should share with it.
var localSettings = []string{".claude/settings.local.json", "CLAUDE.local.md"}

// linkClaudeState gives a thread's worktree the checkout's memory and local
// settings, on this machine or inside the workspace's container, and on this
// machine marks it trusted so its agent does not stop at Claude Code's
// trust dialog.
func (s *Service) linkClaudeState(ctx context.Context, w *model.Workspace, checkout, worktree string) error {
	if w.Kind == "managed" {
		return linkClaudeStateIn(ctx, w.Container, checkout, worktree)
	}
	home, err := userHome()
	if err != nil {
		return err
	}
	linkErr := linkClaudeState(home, checkout, worktree)
	if err := trustClaudeFolder(claudeConfigPath(home), worktree); err != nil {
		return errors.Join(linkErr, err)
	}
	return linkErr
}

// linkClaudeState makes the links on this machine. Both paths are resolved
// first: Claude Code names a project by the real working directory.
func linkClaudeState(home, checkout, worktree string) error {
	checkout, worktree = realPath(checkout), realPath(worktree)
	projects := filepath.Join(home, ".claude", "projects")
	src := filepath.Join(projects, transcript.Encode(checkout), "memory")
	if err := os.MkdirAll(src, 0o755); err != nil {
		return err
	}
	if err := ensureSymlink(src, filepath.Join(projects, transcript.Encode(worktree), "memory")); err != nil {
		return err
	}
	for _, rel := range localSettings {
		from := filepath.Join(checkout, rel)
		if _, err := os.Stat(from); err != nil {
			continue
		}
		if err := ensureSymlink(from, filepath.Join(worktree, rel)); err != nil {
			return err
		}
	}
	return nil
}

// ensureSymlink makes dst a symlink to src: made when missing, made again
// when it points elsewhere, left alone when something real is there.
func ensureSymlink(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	fi, err := os.Lstat(dst)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return err
	case fi.Mode()&os.ModeSymlink == 0:
		return nil
	default:
		if cur, err := os.Readlink(dst); err == nil && cur == src {
			return nil
		}
		if err := os.Remove(dst); err != nil {
			return err
		}
	}
	return os.Symlink(src, dst)
}

// linkClaudeStateIn makes the same links inside a managed workspace with one
// docker exec, as the user Claude runs as there. Paths under /workspace are
// already real, so none is resolved.
func linkClaudeStateIn(ctx context.Context, container, checkout, worktree string) error {
	projects := containerHome + "/.claude/projects"
	src := pathpkg.Join(projects, transcript.Encode(checkout), "memory")
	dst := pathpkg.Join(projects, transcript.Encode(worktree), "memory")
	var b strings.Builder
	fmt.Fprintf(&b, "mkdir -p %s %s && ", q(src), q(pathpkg.Dir(dst)))
	b.WriteString(relink(src, dst))
	for _, rel := range localSettings {
		from, to := pathpkg.Join(checkout, rel), pathpkg.Join(worktree, rel)
		fmt.Fprintf(&b, " && { [ ! -e %s ] || { mkdir -p %s && %s; }; }", q(from), q(pathpkg.Dir(to)), relink(from, to))
	}
	_, err := runner.Run(ctx, []string{"docker", "exec", "-u", "workspace", container, "sh", "-c", b.String()})
	return err
}

// relink is the shell for ensureSymlink: a link is replaced, anything real stays.
func relink(src, dst string) string {
	return fmt.Sprintf("{ [ ! -L %s ] || rm %s; [ -e %s ] || ln -s %s %s; }", q(dst), q(dst), q(dst), q(src), q(dst))
}

func q(s string) string { return tmux.Quote([]string{s}) }

// realPath resolves the symlinks in p as far as it exists: tmux reports a
// pane's cwd and Claude Code names a project by the real path, and threads
// compare against both.
func realPath(p string) string {
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	parent := filepath.Dir(p)
	if parent == p || parent == "." {
		return p
	}
	return filepath.Join(realPath(parent), filepath.Base(p))
}
