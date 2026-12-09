# egdir, for agents

egdir is one Linux box that hosts coding agents, and `eg`, the harness that sees it and the other hosts from a laptop. It is tmux plus conventions. If you can drive tmux you can drive egdir; this page is the conventions and the one CLI that covers what tmux does not say.

## Layout

- A workspace is a folder with a tmux session of its name, holding its repositories side by side and a `threads/` directory. `main` is the one at `~/projects`, one window per repository, named after its directory, kept as it is for now. Pane 0 of each window runs Claude Code (or whatever agent owns that repository). Any other session on the box is another workspace; its windows are addressed as `SESSION:WINDOW`.
- `~/projects/<name>` is a repository checkout. `~/.egdir` is a checkout of nornscode/egdir, the box's own configuration. `~/.config/egdir/env` holds secrets; read it only when you need a value, never print it.
- Claude Code transcripts live in `~/.claude/projects/`. A session is resumable by uuid from any window in that repository.
- A thread is a branch with a worktree per repository under the workspace's `threads/<name>` (`~/threads/<name>` for `main`); a window is in the thread whose directory holds its cwd, and `egdir threads` lists them.

## The CLI

```
egdir status                       windows: name, state, thread, dir, idle time, bell, last hook event
                                   state: working, waiting (asked something), idle, done, failed (the turn died);
                                   shell when no agent runs
                                   thread: the one whose directory holds the window's cwd, or -
                                   a window outside main shows as SESSION:WINDOW, a managed one as WORKSPACE:WINDOW
                                   a running service of a workspace (a component of its egdir.json with run,
                                   listening under one of its panes) follows the windows as WORKSPACE/COMPONENT:
                                   state running or ready, its checkout, and the port in the last column
egdir threads                      threads: name, workspace, branch, open, settled, or archived, dir;
                                   the supervisor's records plus each workspace folder's threads/,
                                   ~/work folders included whether or not their session is open
egdir tail <window> [lines]        what a window shows now
egdir send <window> <text...>      type into a window and press Enter
                                   <window> may be WORKSPACE:WINDOW (a managed workspace) or SESSION:WINDOW
egdir new <name> [git-url] [-- claude args]
                                   clone or init ~/projects/<name>, open its window running claude
egdir resume <name> [uuid]         open <name>'s window running claude --continue, or --resume <uuid>
egdir sessions <name>              Claude session uuids for a repository, newest first
egdir workspace capture --from PATH --to PATH [--include FILE]
                                   copy dirty source into a new local Git checkout
egdir workspace export --from PATH --to PATH [--include FILE] [--thread NAME]
                                   export a captured checkout and changes since capture;
                                   --thread adds the thread's branch and its patch against main
egdir workspace <command> ...      the managed-workspace runtime: list, create, start, stop,
                                   claude, windows, tail, send, logs, destroy (workspace --help)
egdir apply                        pull ~/.egdir and re-run its installer (idempotent, never kills tmux)
egdir doctor                       check tmux, claude, gh, docker, fulla-host, hooks
egdir llms                         this page
```

Everything the CLI does is plain tmux underneath; `tmux list-windows -t main`, `capture-pane`, and `send-keys` work the same. Use the CLI when it exists for the job, so the conventions hold.

## eg

`eg` is the Go harness over the same tmux: `eg ls` lists the host's
workspaces, threads, and windows with their reported state, grouped with a
heading only where a level has more than one member, `eg attention` the ones
that need a person, `eg focus AGENT` hands the client to a pane, `eg launch
THREAD [-p PROFILE]` adds an agent to a thread (outside one only on the
box's `main`, with `-w main`), `eg resume`, `eg interrupt`, `eg send`, `eg peek`, `eg event`, `eg host off|on NAME`
(stop or start dialing a box that is turned off), `eg log AGENT`
(its conversation, from the transcript, a subagent's lines folded under its
call; `-a` prints them). `eg workspace new NAME [--dir DIR]
[URL|PATH...]` makes a workspace: a folder with each URL cloned and each path
linked in, and a tmux session of its name holding only a hidden hold window (`eg new` is the
same); `eg workspace adopt NAME REPO...` makes one from checkouts already
on the host (a bare REPO is one under `~/projects`) and leaves `main`'s
windows alone, so new work on that stack is a thread in the new workspace.
`eg workspace ls|start|stop|rm` list, reopen, kill, and forget them, and
never delete the folder. `eg thread new NAME [-w WORKSPACE] [-r REPO]...`
opens a thread (worktrees on one branch and its shell, `NAME/shell`, with
no agent) over every repository in the folder unless `-r` names some; on
`main` it is required. With `-m TEXT` it opens the agent with that brief
instead; a thread may hold several agents, and its state is the worst of
theirs. A window in a thread is named for what it is, `THREAD/PROFILE`:
`desk-K/claude`, `desk-K/claude-2`, `desk-K/codex`, `desk-K/shell`; tmux,
`eg ls`, and `egdir status` say that name, `egdir tail` and `send` take it,
and an eg ref is `THREAD/claude` or `WORKSPACE/THREAD/claude`. Threads
opened before keep `THREAD`, `THREAD-2`, `THREAD-sh` until reopened.
`eg thread new NAME -m TEXT --later` plans a thread, a name and a prompt
with no worktrees or agent yet, and `eg thread start THREAD` opens it.
`eg thread shell THREAD` opens the thread's shell, `THREAD/shell`, in its
first worktree with the ports and database URLs of the services it owns,
or names the one open. `eg thread resume THREAD` starts a stopped workspace and resumes the thread's
agents; `ls|show|log` as before. `eg thread settle THREAD` says its work
is done: its windows close and its services stop, and its worktrees,
branch, and clones stay to review and push; a resume or an agent run in
it again wakes it. `eg thread archive THREAD` puts it away, settled or
not: its worktrees and clones go too, the branch stays, and the lists
leave it out. A thread whose agent stopped with a
diff that moved since it was last reviewed is in review: `eg attention`
lists it apart, `eg thread diff THREAD` prints the diff, and `eg thread
comment THREAD [FILE:LINE] TEXT` and `eg thread hold THREAD [NOTE]` answer
it. `eg` alone is the TUI; `prefix g`
returns from an agent to it, with no supervisor needed. The TUI is the
list and the footer; there is no prompt line and no conversation panel.
`t` opens the new-thread launcher with a prompt first, then workspace and
one combined profile/model picker (on `main`, repositories before the model).
The name comes from the prompt's first three meaningful words, with a numeric
suffix if needed; choosing the model creates the thread and starts its agent.
Inside
tmux its window is a desk: Enter on an agent or shell pulls its real pane
beside `eg` with the keys (a box's, from a laptop, as a pane running the
ssh attach), `n` pulls the next agent that needs a person, `x` settles the
selected thread after a y (on a settled one, archives it), `s` opens the thread's shell (a second one is `shell.new` in the palette), and `eg desk pull|release AGENT`
and `eg desk clear` do the same from a shell; `r` pulls the next thread in
review with its diff in a pane beside it, and `eg desk diff THREAD` opens
one. A pulled pane keeps its id and
its hooks and shows under its workspace in `eg ls` and `egdir status`; its
own window comes back on release, so address it by name, never by window
index, while it is away. It starts its supervisor on demand; `egdir
status`, the hooks, and plain tmux keep working without it. See `docs/eg.md`
and `docs/desk.md`, and `GLOSSARY.md` for the words (host, workspace,
thread, repository).

A workspace's stack is `egdir.json` at its folder's root (the recipe, in the
schema of `runtime/recipes/`; `eg workspace new` writes a skeleton), and a
component with `run` is a service. `eg workspace up|down NAME` runs and
stops the services and the workspace's Postgres, each on a port from one
counter per host; `eg workspace snapshot NAME` refreshes the
`<db>_template` threads clone from; `eg thread serve THREAD` gives a thread
its own copy in its worktree, in a window `<thread>-<component>`, on its own
port and a `<db>_<thread>` clone, which `eg thread settle` stops and `eg thread archive` drops;
`eg thread pr THREAD` pushes the branch and opens a draft PR per repository
it changed; `eg tunnel WORKSPACE/COMPONENT` carries a service's port to a
laptop. A service window is a log, not an agent: do not type into it. The
details are under Services in `docs/eg.md`.

## Workspace runtime

`bin/egdir-remote --host user@host` (or `EGDIR_HOST`) controls the separately
installed workspace runtime: `install`, `recipes`, `create`, `list`,
`inspect`, `attach`, `start`, `stop`, `destroy`, `port`, `tunnel`, `logs`,
`export`, `upload`, `claude`, `windows`, `tail`, and `send`; `bin/egdir-ui`
is a tmux-popup picker over them. See `docs/remote-prototype.md`. A
workspace holds several components (repositories) described by a recipe in
`runtime/recipes/`; each has a tmux window named after it in session
`work`. `egdir status` lists those windows as `workspace:window`, and
`egdir tail` and `egdir send` accept that form, so an agent inside a
workspace is driven exactly like one in `main`.
Records are in `~/.local/state/egdir/workspaces`, the installation under
`~/.local/share/egdir-prototype`, and Docker resources carry the
`dev.egdir.workspace` label; `destroy` removes only those. Do not change
existing project containers. Never print `*.secret` files or imported agent
credentials.

Local tests: `python3 -m unittest discover -s tests -v`. The separate
`tests/host_smoke.py` is a mutating host integration test; read its scope
before running it.

## Talking to another agent on the box

Look at the state first. `waiting` means the agent asked something, and `egdir tail` shows the question. `working` means a turn is running, and a send queues behind it. `idle` means it is ready for a prompt. `failed` means the turn died: an API error ends a Claude Code turn with a `StopFailure` hook instead of a Stop, and the window says `failed` at once, with the error as its reason, until the agent's next event. A crash or a hang says nothing, so the window keeps saying `working`; after `[supervisor] stuck_after` (20 minutes) with no hook event or tool call (`PostToolUse` is reported as a heartbeat, which moves only that clock) `eg` marks it `failed`, "no event for 20m", and it raises attention like any failure until the agent's next event. `egdir tail` shows whether it died or is only slow. A Claude Code agent whose turn ended while a subagent it started still runs stays `working`, and `eg ls` says how many (`working · 2 sub`); it is not stuck however long the subagent takes, and a send still queues. A subagent that asks for permission makes its agent `waiting`. Background shells hold nothing: an agent with only a dev server left running is `idle`. Read before you write: `egdir tail <window>` first, then `egdir send`. A Claude Code session accepts one line at a time; multi-line input goes in as separate sends or a file. Answering a permission or question prompt is a send with the answer text, or just `y`. If the window shows a shell prompt instead of Claude, the session ended; `egdir resume <name>`.

## Changing egdir itself

The box configures itself through its own repo. Edit under `~/.egdir`, run `egdir apply`, confirm with `egdir doctor`, then commit and open a PR on nornscode/egdir with `gh pr create`. Rules:

- `egdir apply` must stay idempotent and must never restart the tmux server; everyone's sessions live in it.
- Secrets stay in `~/.config/egdir/env`, never in the repo.
- The things that apply live changes are `box/install.sh`, `box/egdir`, `box/tmux.conf`, `box/claude/`.
- Keep this page true. It is `egdir llms`, `man egdir`, and the global instructions every Claude and Codex session on the box reads (`~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`). The hook adds a few lines on each Claude session's start under eg saying which window, workspace, and thread it is in.

## From outside the box

Fulla reaches egdir through `fulla-host`, a Norns worker on the box. Her tools are `egdir_tmux_list`, `egdir_tmux_read`, `egdir_tmux_send`, `egdir_tmux_new`, `egdir_tmux_rename`, and with the shell on, `egdir_exec` and the file tools. `egdir_exec egdir status` is the quickest picture. Hook events (a session stopped, Claude asked something) arrive at Fulla as `POST /egdir/hook` with the window name, session id, and message; for agents inside workspace containers the `eg` supervisor forwards the `waiting` ones, named `workspace:window`.

People attach with mosh and `tmux new -A -s main`. Ports on the box reach a laptop through `ssh -L`; nothing on the box is public except ssh.
