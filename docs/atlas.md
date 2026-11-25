# The atlas: the plan

Status: planned, 2026-11-11; nothing built. Decided in three design
rounds the same day; the decision is [ADR 0003](adr/0003-the-model-is-the-core.md)
and the words are in [GLOSSARY.md](../GLOSSARY.md) (Atlas, Placement,
Terminal, Session, Credential).

## Why

egdir's knowledge of the person's work surfaces was scattered over a
config file, a database per host, a recipe per folder, and the TUI's
memory, and nothing synced between hosts. The model is the product; the
TUI is one window into it. This phase gives the model one home for what
should exist, and one API for every client.

## Decided

### Declared and observed

- Declared, in the atlas: hosts, repositories, workspaces (their
  repositories, recipe, services, databases, and the hosts they are
  placed on), agent profiles (kind and models), credentials by name.
- Observed, per host: placements as they stand, threads, terminals,
  running services, tunnels, sessions. A thread's branch syncs through
  git; the thread itself is observed.
- Each host's supervisor serves its own observed state; nothing
  replicates it. Clients combine the hosts they reach.

### The atlas

- A git repository the person owns, separate from the egdir code
  repository, cloned at `~/.config/egdir/atlas` on every host.
- One directory per kind, one TOML file per entity:
  `hosts/box.toml`, `repos/norns.toml`, `workspaces/norns.toml`,
  `profiles/claude.toml`, `credentials/anthropic.toml`.
- An entity's id is its file name. References are by id
  (`repos = ["norns", "norns-sdk-python"]`). eg renames by moving the
  file and rewriting every reference in one commit.
- Written by hand or by eg's verbs. eg commits each change with a short
  message, pulls with rebase, and pushes in the background. A host pulls
  before it reconciles. On a rebase conflict eg stops writing the atlas,
  says so, and leaves it to git; observed state keeps working.
- `eg.toml` keeps only what is local: which host this machine is, paths,
  keys, the atlas remote. Hosts and profiles move to the atlas; the old
  spellings load with a warning, as earlier renames did.

### Placement and drift

- A workspace file names its hosts: `hosts = ["box", "mac"]`. Each host
  reconciles its own placements: makes the folder, clones the
  repositories, writes the recipe. Leaving a host out stops its
  placement and keeps the folder.
- eg creates what the atlas lists and a host lacks. It never deletes to
  match the atlas. What a host has and the atlas does not (a tmux
  session, a folder) is **unclaimed**: one dim line under the host in the
  TUI, opening to the list, each with a key to adopt it or leave it.

### Profiles, credentials, sessions

- A profile file says the agent's kind, command, models (the first the
  default), and the credentials it uses. The launcher reads the profiles
  of the host it launches on.
- A credential file says a name, its kind (an environment variable, a
  file, a login), the profiles that use it, and the hosts that should
  hold it. Each host keeps the value in its own env file, never in git.
  `eg doctor` and the TUI report a host missing one it should hold.
- A session keeps its id across hosts: moving a thread copies its
  transcript to the same place on the destination.

### The API

- The supervisor's socket protocol becomes resource-shaped: list, get,
  and watch per kind, plus verbs (`workspace.place`, `thread.new`,
  `thread.move`, `atlas.adopt`). Declared kinds come from the atlas
  clone, observed kinds from the host's records. A remote client reaches
  it over the forwarded socket as today. No HTTP server yet.

### Moving a thread

- `eg thread move THREAD HOST`, at a turn boundary: needs the workspace
  placed on HOST and offers to place it; pushes the branch, makes the
  worktrees there, copies the sessions and the repositories' memory,
  starts the agents with their sessions resumed, and closes the thread
  at the source.

### Not in this phase

- tmux stays the process host. Whether eg stops using tmux for layout is
  the control-mode spike, separate from this.

## Slices

Each slice is a thread on the box in the `egdir` workspace, named
`atlas-<slice>`, with this page as its brief.

### A. The atlas package

`internal/atlas` (new): the format for every kind, read, validate with
one error naming the file and key, write, rename with references, and
git (commit, pull with rebase, push, conflict detection). `eg atlas init
[REMOTE]` writes the first atlas from what the reachable hosts have
now; `eg atlas status`; `eg atlas path`. `internal/config`: the local
keys and the atlas remote; hosts and profiles read from the atlas with
the old spellings loading. Tests with a temp git remote.

### B. Placement and reconcile

`internal/supervisor`: read the atlas on start and on change, reconcile
this host's placements (folder, clones, recipe), report unclaimed
sessions and folders; `workspace.new`, `workspace.place`,
`workspace.rm`, and adopt write the atlas. Tests on the private tmux
server with a temp remote.

### C. The API by kind

`internal/proto` and `internal/supervisor/server.go`: list, get, watch
per kind for declared and observed kinds; the TUI and CLI move to it;
the old methods stay until no client uses them.

### D. Profiles and credentials

The launcher reads profiles from the launching host's atlas (today it
offers this machine's on a box); credentials declared and checked by
`eg doctor` and shown in the TUI when missing.

### E. The TUI and the words

The unclaimed line and adopt; placements shown under a workspace that is
placed on several hosts; Window renamed Terminal in code, docs, and
AGENTS.md.

### F. Moving a thread

`thread.move` as decided, with its CLI verb and a TUI action, sessions
and memory copied, tested between two private tmux servers standing in
for two hosts.

## Merge order

A first, then B. C, D, and E after B, in parallel. F last.

## Rules

The rules of [threads.md](threads.md) hold. Two more: the atlas is never
written with a secret value, and eg never deletes anything to make a
host match the atlas.
