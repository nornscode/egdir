# Hosts, workspaces, and the blank screen: the plan

Status: done, 2026-10-31. All six slices are on main. A, B, and E were
built by sub-agents in worktrees; C and D were built as eg threads on the
Mac (`hosts-C`, `hosts-D`), the first work done through eg itself. Owned
services, cloned databases, and moving the box's `main` into per-stack
workspaces are phase 3. Phase 2 of the work
that began in [threads.md](threads.md). The decisions below were settled
in a design review the same day; the two that are hard to undo are
[ADR 0001](adr/0001-workspace-above-thread.md) and
[ADR 0002](adr/0002-workspace-folder-is-never-a-repository.md). Terms are
in [GLOSSARY.md](../GLOSSARY.md). The reasoning is in
[direction.md](direction.md): "Host, workspace, thread" and "Principle:
start empty, grow by use". This page is the implementation plan and the
brief for whoever takes a slice, person or agent.

Three changes, planned together because they share a vocabulary:

1. **Environment becomes host.** The config, the CLI, the TUI, and the
   docs say "host" for a machine.
2. **A workspace on a host is a folder with a tmux session.** The
   repositories sit side by side in the folder, `threads/` sits beside
   them, and the session is named after the folder. Creating a workspace
   is making or cloning into the folder and opening the session. The
   one `main` workspace that covered all of `~/projects` becomes one
   workspace among others.
3. **The screen starts blank.** A prompt, a footer saying `?` and `q`,
   and nothing else until a workspace exists. The prompt decides what
   you meant from what you typed.

## Decided

### Host

- A host is a machine with a tmux server and an eg supervisor. It is
  named in `eg.toml` as `[hosts.NAME]`. Its one field is `ssh`, an
  `user@host` or an ssh config `Host`; a host with no `ssh` is this
  machine. `session` stays as the name of the session that keeps the
  `main` id (below).
- `[environments.NAME]` and `[remote] host` are still read, each with a
  one-line warning on stderr naming the replacement, and are removed
  after a release.
- `$EG_HOST` picks the host a CLI command talks to. It is the name of a
  `[hosts]` entry. A value containing `@` and matching no entry is an ad
  hoc host reached by ssh. Any other unmatched value is an error that
  lists the configured names. This replaces both `$EG_ENV` (the switch)
  and the old `$EG_HOST` (an ssh-address override of `[remote] host`),
  which goes away; the two meanings cannot share a name, and the
  configured host is the one people type.
- Default host for the CLI: this machine, as every other CLI means it.
  `$EG_HOST` or `[defaults] host = "box"` picks another for someone who
  lives on the box. The TUI shows every host; both the Mac and the box
  are real hosts that run workspaces, neither is a mere viewer.
- Names in code and keys follow: `Hosts`, `Host`, `NamedHost`,
  `LocalHost()`, the action `host.toggle` (`env.toggle` keeps working as
  an alias in `[keys]` for a release).

### Workspace on a host

- A workspace is a folder and a tmux session of the same name on the
  same host. The folder holds the stack's repositories as direct
  children and a `threads/` directory beside them. This is the shape a
  managed container already has under `/workspace`, so one rule covers
  both kinds. The folder is never itself a repository (ADR 0002): a
  one-repository workspace is `~/work/egdir/egdir`.
- The name is the folder's name and is unique per host. The same name on
  two hosts is two workspaces.
- A workspace is **remembered**: a record in eg's SQLite with its name,
  host, and folder. It is *running* while its session exists and
  *stopped* otherwise, and it is listed either way. `workspace.start`
  opens the session again at the folder; `workspace.stop` kills the
  session and keeps the record; `workspace.rm` forgets the record and
  stops the session. Nothing eg does ever deletes the folder. A record
  whose folder is gone is forgotten on the next reconcile.
- **Discovery.** Every tmux session on the host is a workspace, eg's own
  (`eg-*`) excepted; a session with no record gets one, with its folder
  from `#{session_path}`. The session named by the host's `session`
  (today `[tmux] main_session`) keeps the workspace id `main`, which is
  what `egdir`, the hooks, and Fulla address; its folder is `[paths]
  projects`. `main` exists only where `session` is set: on the box. The
  Mac's config drops it, so eg there starts with no workspaces once its
  old `main` session is gone (a step the person takes by hand; nothing is
  migrated for them). Kinds become `host` and `managed`; the `main` and
  `session` kinds go.
- **Creation.** `workspace.new {name, dir, repos[]}` on the host: `dir`
  defaults to `<[paths] work>/<name>` (new key, default `~/work`);
  `repos` are git URLs cloned as children named after the repository, or
  paths to existing checkouts, which are symlinked in and never moved or
  re-cloned; the session opens with one shell window at the folder. No
  agent starts: a thread is what starts an agent. The existing
  `workspace.create` (a project directory plus an agent under `main`) is
  replaced; `eg new` and the `C` key move to the new meaning.
- **Which host.** A workspace is created on the host of the selected row,
  else on this machine.
- **Addressing.** `WORKSPACE/WINDOW` and `WORKSPACE:WINDOW` already name
  an agent; a host workspace's name is its session name.
- **Hooks** report the pane's session as `workspace` when
  `$EGDIR_WORKSPACE` is unset, so a report from any session lands on the
  right workspace instead of defaulting to `main`.

### Thread, revised

- **Every agent runs in a thread.** A workspace's checkouts are for
  shells and for merging; an agent always works in a thread's worktree,
  so "a window is in the thread whose directory holds it" has no
  exceptions and a workspace row never has a stray agent under it. A
  quick question is a thread named `q` that is closed a minute later.
  The one exception is the box's `main`, whose windows run agents in
  `~/projects/<repo>` with no thread until phase 3 moves them.
- **A thread remembers its conversation.** The thread record keeps its
  agent's last session id, so Enter on a thread whose workspace is
  stopped starts the session and resumes the agent in one step. Today
  only the window's agent record holds the id and it goes with the
  window.
- **Memory follows the repository.** Claude Code keeps per-project memory,
  transcripts, and local settings under a folder named after the working
  directory, so an agent in `<workspace>/threads/q/egdir` would start
  with none of what the agent in `<workspace>/egdir` learned: no
  `MEMORY.md`, no approved permissions. Confirmed on 2026-10-31: the
  thread `all-the-workspaces` has its own `~/.claude/projects/…` folder
  holding one transcript and no `memory`. So opening a thread gives each
  worktree the repository's memory: `~/.claude/projects/<worktree
  encoded>/memory` is a symlink to the repository checkout's `memory`
  (created when missing), and the checkout's `.claude/settings.local.json`
  and `CLAUDE.local.md`, when they exist, are symlinked into the worktree
  (both are gitignored, so nothing is committed). Transcripts stay per
  thread, since they are the thread's conversation. The encoding is
  `transcript.Encode`, already in the tree. Inside a managed container
  the same links are made by `docker exec`.
- Components default to every git repository that is a direct child of
  the workspace folder (symlinks included). `-r REPO` (host; `-p` kept
  for a release with a warning) and `-c` (managed) narrow the set and
  are no longer required. On the `main` workspace, whose folder is all
  of `~/projects`, the default would be every checkout, so there `-r`
  stays required with the same error as today.
- The name comes from the first words of the sentence typed at the
  prompt, `-2` on a clash, `e` to rename; unchanged.
- The thread directory is `<workspace folder>/threads/<name>/<component>`
  for both kinds. `[paths] threads` is still honoured for the `main`
  workspace, where it defaults to `~/threads` as now, so existing
  threads keep reconciling.
- A change that spans two workspaces is a thread of the same name in
  each. No object joins them.

### The screen

- Empty state: the prompt on the last line and a footer with `?` and
  `q`. No header, no hints, no empty panels. Today the footer leaves
  with the last row and shows nine key hints when rows exist. It becomes
  `?` and `q` always, plus a flash message while one is fresh; every
  other key is learned from `?`, and the ask card and the prompt say
  what Enter does when that matters.
- The prompt grammar, decided by the line and the selection:
  - an absolute or `~` path, or a git URL (`git@`, `https://…`, ends in
    `.git`): `workspace.create`, named after the last path element;
  - any other text with no selection and no workspace: an error line
    saying a folder or URL makes a workspace;
  - text with a workspace or one of its rows selected and no thread
    selected: `thread.new` in that workspace, as now;
  - text with a thread or its agent selected: `agent.send`, as now;
  - `:` runs a command.
- Grouping: host, then workspace, then thread, then windows not in a
  thread. A level with one member draws no heading: one host, no host
  row; one workspace, no workspace row. The screen is as tall as the
  work.
- A stopped workspace is one folded row, dim. Unfolding it shows its
  threads dim with no state. Enter on the workspace starts it; Enter on
  one of its threads starts the workspace and resumes that thread's
  agent.
- `C` opens the new-workspace prompt (name, folder or URL, repos). `D`
  on a workspace row is `workspace.stop` and asks; `workspace.rm` is in
  the palette and the CLI only.
- Help (`?`) is where every other key lives. Nothing else is printed
  for a new user.

### Services (phase 3, decided now so the rows have a place)

- Ports a workspace's processes listen on and tunnels that reach them
  are attributed to the host workspace whose panes own the process,
  not to `main` by default. They are rows under the workspace, present
  while the process is.
- Owned services per thread, allocated ports, and databases cloned by
  template are unchanged from threads.md's phase 2 list and follow
  after this plan lands.

## Slices

Each slice is one agent in its own worktree on branch `hosts/<slice>`.
Files listed are the ones the slice may change; a change needed
elsewhere goes in the hand-back note. Rules are at the end.

### A. The rename

Files: `internal/config/config.go` and its test, `cmd/eg/main.go`
(`cliEnv`, `box`, `connectEnv`, help text), `internal/tui/*.go` (names
and the action), `examples/eg.toml`, `docs/eg.md` ("Environments"
section becomes "Hosts"), `local/egdir.sh`.

- `Config.Hosts map[string]Host` with `Host{SSH, Session}`; `Hosts()`
  returns `[]NamedHost`; `LocalHost()`; `[defaults] host`.
- Load reads `[hosts]`; falls back to `[environments]` (mapping `host`
  to `ssh`) and then to `[remote] host`, each with one warning line.
- `$EG_HOST` as decided above; `$EG_ENV` read with a warning for a
  release. The CLI default becomes this machine.
- Action `host.toggle`; `env.toggle` in a `[keys]` table maps to it.

Tests: a config with `[hosts]`, one with `[environments]`, one with
`[remote]`; `EG_HOST` as a name, as `user@h`, and as nonsense. Done when
`go test ./...` passes and `eg --help` says host.

Done 2026-10-31. Every other slice branches from main after it.

### B. Workspaces as folders with sessions (supervisor)

Files: `internal/supervisor/discover.go`, `ops.go` (`NewWorkspace`,
`StartWorkspace`, `StopWorkspace`, `RemoveWorkspace`; `CreateWorkspace`
goes), `server.go` (the methods), `threads.go` (component defaults,
thread directory, the remembered session id), `internal/proto/proto.go`
(`WorkspaceNewParams{Name, Dir, Repos}`, `WorkspaceRef`), `internal/model`
(kinds; `Workspace.Running`; `Thread.Session`), `internal/store`
(workspace records persist; a `session` column on threads),
`internal/config` for `[paths] work`, and their tests.

- Discovery per "Workspace on a host": every session, folder from
  `#{session_path}`, kind `host`, `main` id kept where `session` is set;
  a remembered workspace with no session is `Running: false`, one whose
  folder is gone is forgotten.
- `NewWorkspace` clones each URL (or symlinks each path) into the folder,
  then `tmux new-session -d -s NAME -c DIR`. `Start` is the session
  command alone; `Stop` is `kill-session`; `Remove` is stop and delete
  the record.
- Threads: default components from the folder's child repositories;
  directory `<folder>/threads/<name>/<component>`; `main` keeps
  `[paths] threads`. On open, per component, the memory symlink and the
  two local-settings symlinks as decided under "Memory follows the
  repository"; reopening a thread repairs a missing link and never
  replaces a real directory or file. `Report` with a session id stores it on the thread
  as well as the agent; `thread.resume {thread}` starts the workspace if
  stopped and launches the profile's `resume_session` argv in the
  thread's agent window.
- `workspace.changed` events carry the folder as `Location` and
  `Running`.

Tests: the private tmux server. A session made by hand is discovered
with its folder; `workspace.create` with two repos (local bare repos as
URLs) yields a folder, two clones, a session with one shell window, and
a workspace event; `thread.new` in it with no `-p` makes two worktrees
under `threads/`, each with a `memory` symlink in its Claude project
folder (`userHome` overridden in the test) and the settings symlinks when
the checkout has the files; `workspace.stop` kills the session and leaves
the folder. Done when those pass and `eg ls` lists a hand-made session as a
workspace with its folder.

### C. CLI

Files: `cmd/eg/main.go` and its test, `AGENTS.md`'s `eg` paragraph, and
the removal of `proto.CreateWorkspaceParams` and the `workspace.create`
case in `internal/supervisor/server.go` once nothing calls them.

What B landed, to write against (`internal/proto/proto.go`):

```go
type WorkspaceRef struct { Workspace string `json:"workspace"` } // id or name
type WorkspaceNewParams struct {
    Name  string   `json:"name"`
    Dir   string   `json:"dir,omitempty"`   // default <[paths] work>/<name>
    Repos []string `json:"repos,omitempty"` // a git URL is cloned as a child named after the repo; a path to an existing checkout is symlinked in
}
type ThreadResumeParams struct { ThreadRef }
```

Methods: `workspace.new` (WorkspaceNewParams, returns model.Workspace),
`workspace.start`, `workspace.stop`, `workspace.rm` (WorkspaceRef, return
model.Workspace), `thread.resume` (ThreadResumeParams, returns
ThreadView). Host workspace ids are `host:<session>`; `main` stays
`main`. `model.Workspace.Kind` is `host` or `managed` and `Running` says
whether its session exists. `workspace.create` now answers bad_request;
`eg new` must move to `workspace.new`. On a host workspace `-r` fills
`Projects` (`Components` narrows the same set).

- `eg workspace new NAME [--dir DIR] [URL|PATH...]`, `eg workspace ls`,
  `start`, `stop`, `rm`. `eg new` becomes an alias of `workspace new`.
- `eg thread new` takes `-r REPO` (`-p` with a warning) and needs
  neither except on `main`; `eg thread resume NAME`.
- `eg ls` groups by host, then workspace, printing a heading only for a
  level with more than one member.

Done when the commands work against B's supervisor and the Python tests
in F still pass.

### D. The screen

Files: `internal/tui/tui.go`, `view.go`, `actions.go`, `open.go`,
`tui_test.go`, `docs/eg.md` ("The prompt, threads, and the conversation"
and the key table).

What B landed, to write against: the types and methods listed under C.
In the TUI, `tui.go` ranks workspace kinds as `main`, `session`,
`managed` and `workspaceKind` names those kinds; they are now `host` and
`managed`, with `ID == "main"` for the box's main and `Running` for a
stopped row. The `C` key's `promptNew` calls `workspace.create`, which
now fails; it becomes `workspace.new`.

- Empty state as decided: prompt and a footer of `?` and `q`, and the
  footer stays those two keys (plus a flash, and since desk slice I the
  row's own keys) once rows exist.
- The prompt grammar as decided; a workspace is created on the selected
  row's host, else this machine; `guessProject` and the
  `promptThreadProject` step stay only for `main`.
- Grouping with headings only above a level of two or more; stopped
  workspaces dim and folded; Enter starts a workspace or resumes a
  thread as decided.
- `C` is the new-workspace prompt; `D` on a workspace row stops it after
  a confirmation.
- The workspace row: name, state rolled up from its threads and
  windows, and nothing else.

Tests: the `tui_test.go` pattern. Empty state renders exactly a prompt
and the two-key footer; a path at the prompt yields `workspace.create`;
a URL likewise, named after the repository; text with a workspace
selected yields `thread.new`; one host draws no host row; two do.
Done when a fresh `eg` on a host with no sessions is two lines, and a
typed path becomes a workspace row with its session open.

### E. Hooks and the box

Files: `internal/hook/egdir-notify`, `box/egdir`, `box/runtime.py`,
`box/workspace.py`, `tests/*.py`, `AGENTS.md`'s layout and CLI
sections. Not the Go code.

- The hook sends the pane's `#{session_name}` as `workspace` when
  `$EGDIR_WORKSPACE` is unset.
- `egdir status` lists every tmux session on the box, not only `main`,
  as `workspace:window` rows the way it lists containers; `egdir tail`
  and `egdir send` accept `SESSION:WINDOW` for host sessions.
- `egdir threads` reads `threads/` under each workspace folder as well
  as `~/threads`.
- AGENTS.md's layout paragraph says: a workspace is a folder with a
  tmux session of its name; `main` is the one at `~/projects`.

Tests: `python3 -m unittest discover -s tests -v`. Done when `egdir
status` on the box shows a window in a second session with its state.

### F. Docs and the migration note

Files: `docs/eg.md` (a final pass), `docs/workspaces.md` ("Model"
paragraph: host and folder workspaces beside managed ones),
`examples/eg.toml`, `README.md` if it names environments, the memory
notes.

- A short "Upgrading" section in `docs/eg.md`: rename `[environments]`
  to `[hosts]` and `host` to `ssh`; `EG_ENV` to `EG_HOST`; the CLI now
  defaults to this machine; on a laptop, drop `session` from the local
  host and kill the old `main` session on `tmux -L eg` for a blank start;
  existing threads under `~/threads` keep working.

Done last, after the others merged.

## Merge order

A first. Then B and E in parallel; they share no files, and E's hook
field is read by code B does not touch (`ops.go` `Report` already
accepts `workspace`). C and D branch after A and are written against
this page's contract for `workspace.create`; they merge after B. F
last.

## Rules for every slice

The rules in [threads.md](threads.md) apply unchanged: branch per slice
in its own worktree, stay inside the slice's files, nothing on screen
that a person or agent did not cause, `go vet ./... && go test ./...`
clean, the private tmux server only, never the user's `tmux -L eg`
session `main` on this Mac, never a `*.secret` or a credential, commit
titles in the existing style with the Co-Authored-By trailer and
nothing else in the footer.

One more for this phase: `main` keeps working throughout. The box's
`egdir`, its hooks, and Fulla address the `main` workspace by that id,
and a slice that breaks it is not done.
