# Services, databases, tunnels, and the box's main: the plan

Status: done, 2026-11-10: A to F are built, transcript folding
included. How to use it is under Services in [eg.md](eg.md). Phase 3,
after [threads.md](threads.md) and
[hosts-and-workspaces.md](hosts-and-workspaces.md). Every decision below
was settled in a design review the same day. Terms are in
[GLOSSARY.md](../GLOSSARY.md).

What phase 3 is for: a thread today borrows everything from its
workspace. Two threads on one stack share one app server, one database,
and one set of ports, so the second thread's migration breaks the first
thread's tests. T3 Code names this problem and leaves it to the user.
Egdir can do better because the workspace already owns the stack. This
phase makes a workspace say what its stack runs, lets a thread run its
own copy of the parts it changes, and gets the work out as pull
requests.

## Decided

### The recipe is the workspace's description, on both kinds

- A host workspace is described by `egdir.json` at the root
  of its folder, in the same schema as the runtime's recipes
  (`runtime/recipes/*.json`): `components` with `source`, `setup`, `run`,
  `port`, `ready`, `env`; `databases`; `image` and `dockerfile` are read
  only when the recipe builds a container. One schema, so the same file
  creates the stack as a folder on the Mac or as a container on the box
  (`egdir-remote create --recipe-file`).
- `eg workspace new` writes a skeleton `egdir.json` naming each
  repository it cloned or linked as a component with no `run`. A
  component with no `run` is a repository and nothing more; adding `run`
  and `port` is what makes it a service. The file is the workspace's and
  is not committed to any repository in it.
- A workspace with no `egdir.json` keeps working as it does now.
- A component's `env` may say `${NAME}`. On a host, `workspace up` fills
  those from `~/.config/egdir/env` on that host, the same file the
  runtime reads on the box, never from a repository. Values go into the
  service's process environment only: never into eg's store, its events,
  or a row.

### Workspace services

- A component with a `run` command is a **service** of the workspace.
  `eg workspace up [COMPONENT...]` runs each one in a window named after
  the component in the workspace's session, with `PORT` and the
  component's `env` set and `${DB_URL_<db>}` filled in. `eg workspace
  down` stops them. Rows appear under the workspace while a service
  runs, name and port and whether `ready` answers, and leave when it
  stops. Listeners nobody declared keep showing as they do today.
- Ports come from one counter per host, persisted in eg's
  store, starting at `[ports] base` (default 4000): every service a
  workspace or thread starts takes the next free port, and a recipe's
  `port` is the port inside a container only. On a host the recipe's
  `port` is a request honoured when free.

### Databases on a host

- A recipe's `databases` need a Postgres. On a host with
  Docker, the workspace runs its own Postgres container
  (`egdir-ws-<name>-db`, the same image and labels the managed runtime
  uses), started by `workspace up` and stopped by `workspace down`.
  Without Docker, `[defaults] postgres = "postgres://…"` names a server
  the workspace creates its databases on, prefixed with the workspace
  name. Either way components see `${DB_URL_<db>}`, `DB_HOST`, `DB_PORT`,
  `DB_USER`, `DB_PASSWORD`, exactly as inside a container.
- The container's data is a named volume. `workspace rm` removes the
  container and keeps the volume, as it keeps the folder, and names the
  `docker volume rm` that would drop it. Dev databases hold data people
  care about.
- `workspace stop` ends the session, and with it every service window,
  and stops the Postgres container. `workspace start` reopens the session
  only; services and the database come back with `workspace up`, which
  is its own act.
- Postgres will not clone a database that has connections, and the
  workspace's app holds one. So `workspace up` creates `<db>_template`
  right after the recipe's `setup` has run, with migrations and seed
  applied, and threads clone from that. `eg workspace snapshot` refreshes
  the template from the live database, stopping the services for the
  seconds the copy takes. As built: the workspace's own services stop (their
  rows keep the ports), the copy is made as `<db>_template_new` and renamed
  over the old template only once it succeeded, connections left on the
  live database are ended first, and the services come back on the same
  ports without setup. Threads' copies use their clones and keep running. A thread starts from a known state, and
  refreshing that state is deliberate.

### Thread-owned services

- A thread borrows the workspace's services until told
  otherwise. `eg thread serve THREAD [COMPONENT...]` gives the thread its
  own copy of a service: a port from the counter, each database the
  component's env names cloned by `CREATE DATABASE <db>_<thread> TEMPLATE
  <db>_template` (seconds, on the workspace's Postgres), and the
  component's `run` started in the thread's worktree in a window
  `<thread>-<component>` with `PORT` and the URLs pointing at the clones.
  `serve` runs `run` and not `setup`: migrations for the thread's own
  schema changes are the agent's job, and `setup` with its dependency
  fetch would make `serve` take minutes. The row appears under
  the thread. `eg thread settle` stops owned services and keeps the
  cloned databases; `eg thread archive` drops them. Nothing is owned that nobody asked for.
- As built (slice C): with no components named, `serve` starts every
  service whose repository the thread has a worktree of. A clone that
  exists is kept, so serving again after a stop keeps the thread's data;
  the clones a thread made are listed beside the env files
  (`<thread id>.clones`), and archive drops exactly those, starting a
  stopped Postgres container for the drop and stopping it again.
  `<db>_<thread>` must fit Postgres's 63 characters, or `serve` says so.
  `workspace down` with nothing named keeps the Postgres while a thread's
  copy still runs on it.
- State: a thread's rollup includes its owned services: a service whose
  `ready` stopped answering is `failed` for the thread.
  "Stopped answering" means answered once and not now: a copy still
  starting is not failed. The row says it with `✗`, and the thread view
  names it in `failed_services`.

### Tunnels

- On a laptop, `t` on a service row (or `eg tunnel
  WORKSPACE/COMPONENT`, `eg tunnel THREAD`) opens `ssh -L` to the
  service's port on its host and shows the local port on the row. The
  tunnel lives while eg does, or until `t` again. Managed workspaces keep
  `egdir-remote tunnel`. The existing tunnel discovery keeps showing
  tunnels opened by hand.

### Export as a pull request

- `eg thread pr THREAD` pushes the thread's branch in each
  repository it changed and opens one draft pull request per repository
  with `gh`, titled after the thread, with the agent's last message as
  the body for the person to edit, against the repository's default
  branch. The PR URLs are stored on the thread and shown on its row
  (`↗`). `egdir workspace export --thread` stays
  for the patch form.

### Moving the box's main

- `eg workspace adopt NAME REPO...` makes `~/work/NAME` with each
  `~/projects/REPO` symlinked in and opens its session, the same as
  `workspace new` with paths. The person decides which checkouts form a
  stack; eg does not guess. `main` stays as long as it has windows, and
  the box's hooks, `egdir`, and Fulla keep addressing it.
- `adopt` leaves `main`'s windows alone. Agents already running there
  stay until they end; new work on the stack starts as threads in the
  new workspace. Moving a running agent into a session where every agent
  is in a thread would recreate the exception phase 2 removed.
- When `main` is empty of agents, its row is just a stopped workspace
  like any other, and `session` can leave the box's `[hosts]` entry.

### Service rows

- A running service is a row under its workspace or thread: name, port,
  and a ready mark. Enter on it attaches to its window, which is its
  log. `t` tunnels it. `workspace.up`, `workspace.down`, and
  `workspace.snapshot` are palette and CLI actions with no key.

### Transcripts

- Subagent lines (`isSidechain`) are folded under the tool call that
  started them: one line with the subagent's name and a count, Enter
  on it unfolds. Claude Code writes a subagent to its own file,
  `<session>/subagents/agent-<id>.jsonl`, read when the call's result
  names the agent; older versions wrote the lines inline, and both are
  read. Codex transcripts wait until a Codex profile is in use.

## Slices

Each slice is a thread on this Mac named `svc-<slice>` on a branch of the
same name, opened with `eg thread new`, its brief pointing here. Files
listed are the ones the slice may change.

### A. The recipe on a host

Files: `internal/config` (`[ports] base`, `[defaults] postgres`),
`internal/model` (`Component`, `Service` records on a workspace),
`internal/supervisor/recipe.go` (new: read and validate `egdir.json`
with the runtime's rules, which `box/runtime.py validate_recipe`
spells out; write the skeleton on `workspace.new`), `internal/proto`
(`Workspace.Components`), `box/runtime.py` only to share the schema
constants if needed, tests.

Done when `eg workspace new` leaves a valid skeleton, a hand-written
`egdir.json` is read into the workspace's view, and a bad one is one
error naming the key.

### B. Workspace services and databases

Files: `internal/supervisor/services_run.go` (new: up and down, the
port counter, the env file per component, the Postgres container or
server, readiness), `ops.go`/`server.go` for `workspace.up` and
`workspace.down`, `internal/store` (the counter, service rows),
`internal/proto` (`ServiceView` on workspace and thread), tests on a
private tmux and, where Docker exists, a throwaway container with the
runtime's label.

Done when `eg workspace up` on a two-component recipe opens two windows
on two ports with their databases created, the rows show ready, and
`down` removes all of it.

### C. Thread-owned services

Files: `internal/supervisor/threads.go` (`ThreadServe`, close drops
clones), `services_run.go` (clone by template), `internal/proto`
(`ThreadServeParams`), `cmd/eg` (`thread serve`), `internal/tui`
(service rows under a thread, state rollup), tests.

Done when two threads on one stack each `serve` the app, get different
ports and databases, and closing one leaves the other running.

### D. Tunnels and PRs

Files: `internal/tui` (`t` on a service row), `cmd/eg` (`tunnel`,
`thread pr`), `internal/supervisor` (`thread.pr`: push and `gh pr
create` per repository, URLs on the thread), `internal/remote` for
the `ssh -L` child, tests with a fake `gh` and `ssh` on PATH.

Done when `t` on the box's service row gives a local port that answers,
and `eg thread pr` on a two-repository thread opens two draft PRs.

### E. Adopt, and the box

Files: `cmd/eg` (`workspace adopt`), `box/egdir` and `box/runtime.py`
(status and threads know `~/work` workspaces' services), `AGENTS.md`,
tests.

Done when a stack adopted from `~/projects` on the box shows under its
own workspace with its services, and `egdir status` lists it.

### F. Transcript folding and docs

Files: `internal/transcript`, `internal/tui` (the folded subagent
line), `docs/eg.md`, `docs/direction.md` gaps, this page's status.

As built: the docs, the supervisor tests' races, `workspace rm` naming
the kept volume, and a thread closed by reconcile cleaning up its
services as `thread close` does. Transcript folding landed separately
(PR 4): a fold keeps a subagent's last 50 entries, and a container's
subagent files are not read yet.

## Merge order

A first. B after A. C after B. D and E after A, in parallel with B and
C. F last.

## Rules

The rules of [threads.md](threads.md) and
[hosts-and-workspaces.md](hosts-and-workspaces.md) apply. Two more for
this phase: nothing a slice starts may listen on a port outside the
counter's range or touch a database it did not create, and every
container it makes carries the `dev.egdir.workspace` label so `destroy`
and the tests can find it.
