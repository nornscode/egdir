# Hosts, workspaces, and the blank screen: the plan

Status: planned, 2026-10-31. Phase 2 of the work that began in
[threads.md](threads.md). The reasoning is in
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
- Default host for the CLI: the first host with `ssh`, else this
  machine, as now. The TUI shows every host.
- Names in code and keys follow: `Hosts`, `Host`, `NamedHost`,
  `LocalHost()`, the action `host.toggle` (`env.toggle` keeps working as
  an alias in `[keys]` for a release).

### Workspace on a host

- A workspace is a folder and a tmux session of the same name on the
  same host. The folder holds the stack's repositories as direct
  children and a `threads/` directory beside them. This is the shape a
  managed container already has under `/workspace`, so one rule covers
  both kinds.
- **Discovery.** Every tmux session on the host is a workspace, eg's own
  (`eg-*`) excepted. Its folder is the session's `#{session_path}`. The
  session named by `[tmux] main_session` keeps the workspace id `main`,
  which is what `egdir`, the hooks, and Fulla address today; its folder
  is `[paths] projects`. Kinds become `host` and `managed`; the `main`
  and `session` kinds go.
- **Creation.** `workspace.create {name, dir, repos[]}` on the host:
  `dir` defaults to `<[paths] workspaces_root>/<name>` (new key, default
  `~/work`); `repos` are git URLs cloned as children named after the
  repository, or paths to existing checkouts that are symlinked in; the
  session opens with one shell window at the folder. No agent starts: a
  thread is what starts an agent. The existing `workspace.create` (a
  project directory plus an agent under `main`) is replaced; `eg new`
  and the `C` key move to the new meaning.
- **Closing.** `workspace.close` kills the session and leaves the folder.
  Removing the folder is a shell's job.
- **Addressing.** `WORKSPACE/WINDOW` and `WORKSPACE:WINDOW` already name
  an agent; a host workspace's name is its session name.
- **Hooks** report the pane's session as `workspace` when
  `$EGDIR_WORKSPACE` is unset, so a report from any session lands on the
  right workspace instead of defaulting to `main`.

### Thread, revised

- Components default to every git repository that is a direct child of
  the workspace folder. `-p` (host) and `-c` (managed) narrow the set
  and are no longer required. On the `main` workspace, whose folder is
  all of `~/projects`, the default would be every project, so there `-p`
  stays required with the same error as today.
- The thread directory is `<workspace folder>/threads/<name>/<component>`
  for both kinds. `[paths] threads` is still honoured for the `main`
  workspace, where it defaults to `~/threads` as now, so existing
  threads keep reconciling.
- A change that spans two workspaces is a thread of the same name in
  each. No object joins them.

### The screen

- Empty state: the prompt on the last line and a footer with `?` and
  `q`. No header, no hints, no empty panels. Today the footer leaves
  with the last row; it stays, with those two keys only, because a
  person who has never run eg must be able to find help and the exit.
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
- `C` opens the new-workspace prompt (name, folder or URL, repos). `D`
  on a workspace row is `workspace.close` and asks.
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
  returns `[]NamedHost`; `LocalHost()`.
- Load reads `[hosts]`; falls back to `[environments]` (mapping `host`
  to `ssh`) and then to `[remote] host`, each with one warning line.
- `$EG_HOST` as decided above; `$EG_ENV` read with a warning for a
  release.
- Action `host.toggle`; `env.toggle` in a `[keys]` table maps to it.

Tests: a config with `[hosts]`, one with `[environments]`, one with
`[remote]`; `EG_HOST` as a name, as `user@h`, and as nonsense. Done when
`go test ./...` passes and `eg --help` says host.

Merges first; every other slice branches from it.

### B. Workspaces as folders with sessions (supervisor)

Files: `internal/supervisor/discover.go`, `ops.go` (`CreateWorkspace`,
new `CloseWorkspace`), `server.go` (the two methods), `threads.go`
(component defaults, thread directory), `internal/proto/proto.go`
(`CreateWorkspaceParams{Name, Dir, Repos}`, `CloseWorkspaceParams`),
`internal/model/model.go` (kinds), `internal/store` only if a column is
needed, `internal/config` for `[paths] workspaces_root`, and their tests.

- Discovery per "Workspace on a host": every session, folder from
  `#{session_path}`, kind `host`, `main` id kept for `main_session`.
- `CreateWorkspace` and `CloseWorkspace` as decided. Creation runs
  `git clone` per URL in the folder, then `tmux new-session -d -s NAME
  -c DIR`.
- Threads: default components from the folder's child repositories;
  directory `<folder>/threads/<name>/<component>`; `main` keeps
  `[paths] threads`.
- `workspace.changed` events carry the folder as `Location`.

Tests: the private tmux server. A session made by hand is discovered
with its folder; `workspace.create` with two repos (local bare repos as
URLs) yields a folder, two clones, a session with one shell window, and
a workspace event; `thread.new` in it with no `-p` makes two worktrees
under `threads/`; `workspace.close` kills the session and leaves the
folder. Done when those pass and `eg ls` lists a hand-made session as a
workspace with its folder.

### C. CLI

Files: `cmd/eg/main.go` and its test, `AGENTS.md`'s `eg` paragraph.

- `eg workspace new NAME [--dir DIR] [URL|PATH...]`, `eg workspace ls`,
  `eg workspace close NAME`. `eg new` becomes an alias of `workspace
  new`.
- `eg thread new` no longer requires `-p` except on `main`.
- `eg ls` groups by host, then workspace, printing a heading only for a
  level with more than one member.

Done when the commands work against B's supervisor and the Python tests
in F still pass.

### D. The screen

Files: `internal/tui/tui.go`, `view.go`, `actions.go`, `tui_test.go`,
`docs/eg.md` ("The prompt, threads, and the conversation" and the key
table).

- Empty state as decided: prompt and a footer of `?` and `q`.
- The prompt grammar as decided; `guessProject` and the
  `promptThreadProject` step stay only for `main`.
- Grouping with headings only above a level of two or more.
- `C` is the new-workspace prompt; `D` on a workspace row closes it
  after a confirmation.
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
  to `[hosts]` and `host` to `ssh`; `EG_ENV` to `EG_HOST`; existing
  threads under `~/threads` keep working.

Runs last, after the others merge.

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
