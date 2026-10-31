# A workspace folder is never itself a repository

Most work is one repository at a time, so the obvious layout is to make
that checkout the workspace. We decided, 2026-10-31, that a workspace is
always a folder with its repositories as children and `threads/` beside
them, so a single-repository workspace is `~/work/egdir/egdir`. One rule
covers one repository, a stack, and a managed container (whose
`/workspace` already has this shape); a thread's worktrees never sit
inside a checkout, so nothing needs ignoring; and a repository can join
a workspace by symlink without moving. An existing checkout is adopted
by linking it into the folder, not by moving or re-cloning it.

Consequence: adopting `~/projects/egdir` makes `~/work/egdir/egdir` a
symlink; the shells and editors that point at the old path keep working.
