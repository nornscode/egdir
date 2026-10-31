# Managed workspaces

Status: implementation in progress, 2026-10-29. Local `workspace capture`
and `workspace export` are implemented (see README). The [remote
runtime](remote-prototype.md) implements create, inspect, attach, start,
stop, destroy, logs, export, inbox, and SSH tunnels for recipe-described
multi-component workspaces on a Linux host with Docker, and an installed
box drives windows inside a workspace with `egdir tail`, `egdir send`, and
`egdir status`, which shows each agent window's state from its hooks. Service secrets, hook events from inside a workspace,
browser isolation, stable ingress, and Norns binding remain planned.

## Direction

The product target is in [direction.md](direction.md).

Make the existing tmux workflow reach isolated development environments
on other machines. The complete daily interface lives in the terminal:
create a workspace, inspect it, attach to its real agent or shell session,
reach its services, and retrieve its changes. A graphical companion is
optional. Parallel agents follow from independent workspaces; they do not
dictate the interface.

Start in the existing Egdir repository. Keep tmux as the terminal backend.
Do not build a terminal renderer or require a Norns agent loop to run
ordinary Claude, Codex, shells, or editors.

## Model

- A recipe identifies a stack: several components (repositories), each
  with a checkout, directory, setup, run command, port, and environment,
  plus the databases they share. A product is usually a few repositories,
  so a workspace holds several components by design; one container, one
  tmux session, one private database server, a database and window each.
- A workspace is an independent source snapshot and execution environment
  with a stable ID, host, persistent storage, sessions, and named services.
  On a plain host it is a folder holding the repositories side by side,
  with a tmux session of its name; in a container it is the same shape
  under `/workspace`. Threads live inside it (see threads.md and
  hosts-and-workspaces.md).
- A session is an actual terminal process inside a workspace. Panes and
  windows arrange views; they do not own workspace identity.
- A service has a name, internal endpoint, observed readiness, and access
  routes. An agent's narrative status is separate from observed health.

Workspace identity survives container replacement. A later Norns gard
binding is a reference, not the workspace's primary identity.

## First milestone

From a dirty local checkout, create a workspace on an existing Egdir Linux
host, launch an agent, attach to it, access its app, detach, and return to
review and export changes. Run two copies without internal port changes
or shared writable databases.

Use SSH for host access and Docker for the first runtime. Each workspace
owns its checkout, network, database volumes, and eventually browser
profile. tmux runs inside its execution environment. Detaching the client
leaves the runtime and terminal sessions alive. Restarting the runtime
preserves files but does not promise to preserve live processes.

The CLI today is `bin/egdir-remote` (see the remote runtime page):

```text
egdir-remote create NAME [--recipe R | --recipe-file F] [--from COMP=PATH ...]
egdir-remote list [--json] | inspect NAME | logs NAME [COMP|db]
egdir-remote attach NAME | start NAME | stop NAME | destroy NAME [--yes]
egdir-remote tunnel NAME [--component COMP] [--local-port P]
egdir-remote export NAME [--component COMP] --to PATH | upload NAME FILE...
egdir-remote claude NAME [--import-auth] | windows NAME | tail NAME WINDOW | send NAME WINDOW TEXT...
```

On an installed box the same runtime is `egdir workspace ...`, and `egdir
tail`, `egdir send`, and `egdir status` accept `workspace:window` targets.

## Agents inside workspaces

The box's tmux conventions apply inside a workspace unchanged: an agent is
a process in a window, driven by reading the window and typing into it.
The runtime adds no second control protocol. Where this stands:

1. Done. `claude NAME` copies the box's Claude Code binary into the
   workspace and opens a `claude` window in `/workspace`; `windows`,
   `tail`, and `send` read and drive any window; `egdir status` on the box
   lists `workspace:window` rows beside the ones in `main`, so
   `egdir_exec egdir status` shows Fulla everything at once.
2. Next: install egdir proper on the workspace host (`box/install.sh` from
   a `~/.egdir` checkout) so `egdir` and `fulla-host` are there. Fulla then
   creates a workspace, starts an agent, and talks to it with the
   `egdir_exec` tool and the commands above; no new Fulla tools are needed
   for the first version. The runtime's install path becomes
   `~/.egdir/box/runtime.py` and `bin/egdir-remote` stays the laptop view.
3. Done: window state. `egdir-notify` records working, waiting, idle, or
   done from Claude Code's hooks; `egdir status`, `windows`, and the
   picker show it, and `claude NAME` installs the same hook inside the
   workspace (its image needs python3). Next: forward those events from
   inside a workspace to Fulla as `workspace:window`.
4. Later: per-component secrets injected from `~/.config/egdir/env` into
   the component env files, so Fulla herself (a Norns agent) can run as a
   component beside Norns; a Sleipnir worker inside a workspace; the
   picker's `c` key using `send` to deliver a task without attaching.

Preserve existing commands and the `main` tmux session. Bare `egdir` keeps
its attachment behavior. The laptop shell function currently sends all
arguments to tmux; it needs explicit routing for management subcommands.

## Implementation sequence

1. Source capture and export. Record the base commit, tracked changes,
   and explicitly selected untracked files without committing, stashing,
   or modifying the source checkout. Record the captured starting state
   separately so the user's existing changes can be distinguished from
   agent changes. Do not transfer ignored files by default. Detect source
   changes during capture and fail rather than claim a coherent snapshot.
   Reject unsupported submodules/LFS explicitly until implemented.
2. Versioned workspace records and remote transfer. The host owns state;
   clients cache it. Record partial creation and failures. Repeated
   requests must not duplicate resources. Use structured arguments across
   SSH rather than interpolate names and paths into shell commands.
3. Persistent runtime storage, private networks, and tmux attachment.
   Supply agent authentication explicitly. Do not mount the host home,
   host administration credentials, or Docker socket into workspaces.
   Stop preserves data; destruction explicitly identifies data being lost.
4. Named services and private forwarding. Distinguish a running process
   from a ready service. Provide actionable connection failures. Public
   HTTPS and OAuth are subsequent work, not promises of this milestone.
5. A keyboard picker over the working CLI. Normal terminal input,
   especially Escape, passes through unless explicit navigation mode is
   active. Every operation remains scriptable.

## Existing projects

Egdir owns workspace lifecycle and the terminal-facing interface. Volund
already provisions containers; evaluate it before duplicating that work.
Its documented redeploy replaces `/workspace` and destroys the previous
gard, so it cannot implement persistent workspace restart unchanged.
Keep runtime operations behind an adapter while deciding what to reuse.

Norns coordinates durable runs and gard-bound workers. Infrastructure and
network traffic remain outside the orchestrator. Later, Fulla can inspect
workspaces, deliver questions, and send files; Sleipnir can run a worker
inside a workspace. Ordinary terminal agents remain usable independently.

No new repository is needed initially. A gateway may become independently
deployable without requiring an immediate repository split.

## Stable ingress and integrations

After private service access works, add stable HTTPS workspace addresses
and outbound tunnels. Use existing transport/proxy infrastructure. Route
addresses to the current execution location; moving a workspace can break
existing connections even when its address stays stable. Support
WebSockets and correct external host/scheme handling.

Private previews, public callbacks, and webhook routes have distinct
access policies. Databases remain private. First prove OAuth with a real
app and a stable provider-registered callback. Named integration slots
can be assigned to workspaces where registrations are scarce; account
for outstanding login transactions during reassignment. A shared callback
broker requires explicit application integration, not generic redirects.

Forward webhooks directly first, preserving the app's response semantics.
Buffered acknowledgment is an explicit provider-specific mode requiring
verification, durable persistence, retries, and deduplication. It cannot
replace synchronous challenges. Recorded deliveries need bounded retention
and credential redaction. Replay is an explicit test action; expired
signatures are not automatically valid. App webhooks reach the app;
events that initiate agent work can reach Norns hooks.

## Later capabilities

An inbox and artifact export make file transfer explicit. There is no
implicit bidirectional checkout sync. Browser automation gets a separate
profile/process per workspace with a way for the user to inspect it.

Phone access initially means inspecting, replying, uploading, and opening
previews while execution remains remote. Moving execution between hosts
is a separate checkpoint-and-resume feature. It needs exclusive execution
ownership, stale-host fencing, appropriate database snapshots, and explicit
agent/platform resume limitations. Arbitrary live process migration is
outside initial scope.

## Acceptance

1. Capture a dirty Norns checkout without changing its files or index.
2. Create two workspaces from it on Egdir.
3. Run an agent, app, and database in each using normal internal ports.
4. Attach, detach, and reconnect to the actual sessions without launching
   replacement agents. Closing the laptop client leaves work running.
5. Open each app and verify routing reaches the intended workspace.
6. Export changes to a new destination and distinguish starting changes
   from subsequent agent edits; the original checkout stays untouched.
7. Stop/start one workspace and verify checkout and database persistence.
8. Destroy it explicitly; the other workspace and existing `main` session
   remain intact.

Source-transfer tests must cover binary edits, deletions, staged and
unstaged changes, selected untracked files, and filenames with spaces.
Real-host acceptance requires Docker and configured agent credentials;
local fixture tests cannot substitute for it.
