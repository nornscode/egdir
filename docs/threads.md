# Threads and the conversation view: the plan

Status: phase 1 done, 2026-10-31. All seven slices are on main: threads
open, close, and reconcile; `eg ls` and the TUI group by thread; the
panel is the conversation from the transcript; a shell shows a peek; the
pane mirror is gone. Phase 2 is at the end of this page. Closing has since
split in two, settle and archive (2026-11-18); see [eg.md](eg.md). The reasoning is in
[direction.md](direction.md): "Threads", "What T3 Code says", and
"Principle: start empty, grow by use". This page is the implementation
plan and the brief for whoever takes a slice, person or agent.

Two changes, planned together because they share the contract:

1. **Threads** become the unit of work and the unit the board shows.
2. **The conversation view replaces the pane mirror.** An agent's row
   and panel render from its transcript, the JSONL Claude Code writes,
   not from `capture-pane`. The mirror showed the bottom rows of a
   69-row pane in a 22-row tile, cut 227 columns to 195, could not
   scroll, and once streamed eg's own window into itself. A terminal
   is the agent's habitat, not its wire format. The real pane stays one
   key away through the tmux handoff, which already works and has
   scrollback, copy mode, and the full width.

## Decided

### A thread

- **Identity.** id (`th_…`), name, workspace, branch, directory,
  components, `created_at`, `closed_at`. The name is a tmux window name:
  no spaces, `:`, `.`, or `/`, and not an existing branch the thread did
  not create.
- **Directory.** `<threads root>/<name>/<component>`: one git worktree per
  component on branch `<name>`. The root is `[paths] threads` in
  `eg.toml`, default `~/threads`, on the main workspace; in a managed
  container, a `threads` directory beside the component checkouts. If
  the branch exists the worktree checks it out, which is how a thread is
  reopened.
- **Membership is the directory.** A window belongs to the thread whose
  directory contains its pane's cwd. eg records `thread_id` on agents it
  launches; discovery assigns it to windows a person opened by hand in
  the directory. `ls`, `git`, and a Claude session understand a thread
  with eg not running.
- **Windows** stay in the workspace's tmux session: `<name>` for the
  agent, `<name>-sh` for a shell, `<name>-app` for a service the thread
  runs itself. Discovery, handoff, and hooks work unchanged.
- **Components.** Managed: every component of the recipe unless `-c`
  lists some. Main: `-p` names projects under `~/projects`; with none,
  the project of the selected window or of the cwd.
- **State** rolls up from the thread's agents: waiting, else failed,
  else working, else idle; done once closed. Attention rolls up the same
  way, so the attention queue lists threads.
- **Services** are borrowed from the workspace in phase 1. Owned
  services and cloned databases are phase 2.
- **Records.** A `threads` table in eg's SQLite, `$STATE/threads/<name>.json`
  on every change, the branch, the directory. On start the supervisor
  reconciles the table against the directories: a directory with no row
  becomes a thread; a row with no directory is closed.
- **Closing** kills the thread's windows, removes the worktrees, keeps
  the branch and the transcript, sets `closed_at`.

### The conversation

- **Source.** Claude Code writes `~/.claude/projects/<cwd with / as ->/<session>.jsonl`,
  one JSON object per line. The agent's session id arrives in every hook
  report (`ReportParams.SessionID`) and is already stored as
  `Agent.ExternalSession`; its cwd is the pane's path. Inside a managed
  container the file is read through `docker exec`, from a saved byte
  offset like the host file.
- **Shape.** Lines with `type` `user` or `assistant` carry a `message`
  whose `content` is a list of blocks: `text`, `thinking`, `tool_use`
  (`name`, `input`), `tool_result`. Other line types (`attachment`,
  `mode`, `last-prompt`, …) are skipped. `isSidechain` marks subagent
  traffic. Lines may be partial at the tail; a reader stops at the last
  complete line and keeps its offset.
- **Entry.** The supervisor normalizes to `proto.Entry{At, Role, Text,
  Tool, Arg, ID}` with roles `user`, `assistant`, `tool`, `result`, and
  `ask` for an open question or permission request. A tool call is one
  line: its name and a short argument (the command, the file). Thinking
  is dropped.
- **Delivery.** `transcript.read {agent, limit}` returns the last
  entries; subscribers get `transcript` pushes with new entries as the
  file grows. Nothing is sampled; the file is tailed when it changes
  (poll every second on the host, with the container cadence inside a
  container).
- **Typing is a local line, never blind.** The TUI's prompt is its own
  input: you see what you type, and Enter sends the line to the pane
  through `agent.send`, exactly as `eg send` does. The line then
  appears in the conversation when Claude writes it to the transcript.
  A line starting with `/` is sent as typed; slash commands work
  without their menu, which was only autocomplete.
- **What the transcript does not hold.** Claude's input box, its menus,
  the permission dialog, and `AskUserQuestion`'s options are drawn on
  screen only. Hooks cover the one that matters: `PermissionRequest`
  carries `tool_name` and `tool_input`, and `Notification` carries the
  message of any other ask. So:
  - A permission ask renders as a card from the hook payload: the tool,
    its argument (the command, the file), and the answers. The digit
    keys and `y`/`n` send the answer to the pane, as today.
  - Any other ask (a question with options, an elicitation dialog, a
    menu) renders as a line with the hook's message and the words
    "enter to answer in the pane". Enter attaches to the real pane,
    `prefix g` comes back, and the card clears on the next hook.
  - The pane is never guessed at. If eg cannot describe what Claude is
    showing, it says so and offers the pane, one key away.
- **Shells** have no transcript. A shell row is its name, cwd, and
  current command. Selecting one shows the last lines of its pane in
  the panel, from `agent.peek` (one `capture-pane`), refreshed on each
  poll tick while it is selected: a glance, not a mirror, with no
  cursor, no resizing, and no key stream. Typing goes to the prompt
  line as for an agent and is sent with `agent.send`. Enter attaches
  for anything more.
- **The pane mirror goes.** `StreamScreen`, `CapturePanes`, `watch.go`'s
  screen stream, the board tiles, interact mode's pane, `ScreenResult`,
  `WatchParams`, the resize-to-panel logic. The `KeySink` stays; it is
  how `agent.send` types fast. Attach (`f`, and Enter on a shell) is the
  only live terminal.

### The TUI

- Opens as the prompt and nothing else. The first thread adds the list.
- Rows: env, workspace, thread (name, rolled-up state, what it is
  waiting on, age), the thread's windows beneath. Windows outside any
  thread sit under the workspace as now.
- Selecting an agent shows its conversation on the right, scrolled to
  the end, scrollable with the usual keys. The prompt at the bottom
  types into it. Selecting a thread shows its agent's conversation.
- `n` cycles threads needing attention, then agents outside threads.
  Enter on a shell attaches. `f` attaches to anything with a pane.
- Text at the prompt with nothing selected starts a thread named from
  the first three words; with a thread or agent selected it goes to
  that agent. `:` opens the palette.

## Phase 1, in seven slices

A goes first, alone. B through F run in parallel on their own branches
and worktrees against A's types. G runs after D and E merge. Each slice
lists its files, what it must not touch, its tests, and when it is
done.

### A. Contract: model, store, proto, config, dispatch stubs

Files: `internal/model/model.go`, `internal/store/store.go`,
`internal/proto/proto.go`, `internal/config/config.go` and
`examples/eg.toml` (`[paths] threads`), `internal/supervisor/server.go`
(dispatch cases only), new `internal/supervisor/threads.go` and
`internal/supervisor/transcript.go` holding stub methods.

- `model.Thread`, `model.Agent.ThreadID`, `model.Rollup(agents, now,
  staleAfter) (Activity, Attention)` with a table test.
- `store`: `threads` table, `agents.thread_id` added the way `server_id`
  was, `PutThread`, `Threads`, `DeleteThread`.
- `proto`: `ThreadView{model.Thread; Workspace, Activity, Attention,
  Agents int, Waiting string}`; `State.Threads`; `AgentView.ThreadID`;
  `Ask{Kind (permission|question|other), Tool, Input, Message string}`
  on `AgentView` and `ThreadView`, set while the last observation is a
  waiting one; `ReportParams.Tool` and `ReportParams.ToolInput`;
  events `thread.changed`, `thread.removed` (`Event.Thread`), and
  `transcript` (`Event.Entries []Entry`, `Event.Agent`); `Entry`;
  params `ThreadNewParams{Workspace, Name, Projects, Components,
  Profile, Message}`, `ThreadCloseParams{Thread}`, `ThreadRef`,
  `TranscriptParams{AgentRef; Limit}`, `TranscriptResult{Entries,
  Complete bool}`; `ReportParams.Thread`.
- `server.go`: `thread.new`, `thread.close`, `thread.list`,
  `transcript.read` dispatched to `Service` methods whose stub bodies
  return `ErrUnavailable "not implemented"`.

Tests: the three packages' unit tests; existing supervisor tests still
pass. Done when merged to main.

### B. Supervisor: thread lifecycle and discovery

Files: `internal/supervisor/threads.go` (replace the stubs),
`discover.go`, `service.go` (`State`, `view`), `ops.go` (`Launch` sets
`EGDIR_THREAD` and `ThreadID`), `box/egdir-notify` and
`internal/hook/egdir-notify` (carry `EGDIR_THREAD`, and on
`PermissionRequest` the hook's `tool_name` and `tool_input`, into the
report; the state file keeps them too).
Not `cmd/eg`, not `internal/tui`, not `transcript.go`.

- `ThreadNew`: validate; resolve the workspace; `git worktree add
  <dir> -B <name>` per component (or `<name>` when the branch exists),
  locally or through `docker exec` for a managed workspace (`Launch`
  has the `runner.Run` docker pattern to copy); write the row and the
  state file; `Launch` the agent window `<name>` in the first
  component's worktree with `Extra: [Message]` when given; publish.
- `ThreadClose`: kill the thread's windows, `git worktree remove
  --force` each, keep the branch, set `closed_at`, publish, delete the
  state file.
- Discovery: after panes are matched, set `ThreadID` on agents whose
  `Dir` is inside an open thread's `Dir`, clear it otherwise. On start,
  reconcile the table against the threads root.
- `State()` returns `Threads` with the rollup; `view(a)` fills
  `ThreadID` and `Ask` from the agent's last waiting observation (the
  `Report` keeps tool and input beside the message); `Waiting` is the
  waiting agent's `Observation.Message`. A non-waiting report clears
  `Ask`.

Tests: integration tests on the private tmux server with a real git
repo in `t.TempDir()`: new thread makes worktree and window; a
hand-opened window in the directory joins; close removes worktrees and
keeps the branch; restart reconciles a directory with no row. Done when
`eg thread new` works from C's CLI on main and on a managed workspace
on the box.

### C. CLI

Files: `cmd/eg/main.go` and its `usage` only.

- `eg thread new NAME [-w WORKSPACE] [-p PROJECT…] [-c COMPONENT…]
  [-m MESSAGE] [--profile P]`, `eg thread ls`, `eg thread close NAME`,
  `eg thread show NAME`, `eg thread log NAME [N]` and `eg log AGENT [N]`
  printing entries one per line (`10:36 assistant  Hello. I'm here…`,
  `10:37 tool  Bash go test ./...`).
- `eg ls` groups by workspace, thread, window; `eg attention` lists
  threads first. Thread refs resolve like agent refs: id, name,
  `workspace/name`.

Tests: unit tests on a fake `proto.State` and fake entries. Done when
the commands round-trip against B and E.

### D. TUI: start empty, threads, the conversation view

Files: `internal/tui/*` only. Removing the mirror's server side is G;
D stops using it.

- Empty state is the prompt alone: no header, footer, or env row until
  the first row needs them.
- Rows grouped as decided. Thread row shows name, state, waiting-on,
  age. Closed threads hidden.
- The right panel is the conversation: `transcript.read` on select,
  `transcript` pushes appended, scrolled to the end, `j`/`k`/`ctrl+d`/
  `ctrl+u`/`G` scroll it when it has focus, with user lines, assistant
  text wrapped to the panel, tool calls dimmed on one line, an open
  `ask` highlighted in the attention colour. The prompt at the bottom
  is a local input line; Enter sends it with `agent.send`.
- An open `Ask` renders above the prompt: a permission card with the
  tool, its argument, and the answers, answered with the digits or
  `y`/`n` (sent to the pane); any other ask as one line with its
  message and "enter to answer in the pane", where Enter attaches.
- Prompt semantics as decided: thread.new with a derived name, or
  agent.send, or `:` for the palette.
- A selected shell shows `agent.peek` output (its last lines, as many
  as the panel holds) refreshed each tick while selected; the prompt
  line sends to it with `agent.send`.
- `n`, Enter, `f` as decided. `x` on a thread closes it after a confirm
  naming it.
- Delete the board (`viewBoard`, `boardPanels`, tiles, tabs), interact
  mode's pane rendering, `watch()`, `applyFrame`, `rewatch`, the
  preview toggle, and the list-width drag of the divider if it only
  served the mirror.

Tests: `tui_test.go` pattern on a fake `proto.State`: empty state
renders only the prompt; one thread renders the group; prompt text
yields `thread.new`; a selected agent yields `agent.send`; conversation
scroll bounds; `n` order; a permission `Ask` renders the tool and `1`
sends it; a question `Ask` makes Enter attach. Done when a fresh `eg` is a prompt, a sentence
opens a thread, its reply appears in the panel as Claude writes it, and
the panel scrolls.

### E. Transcript: package and supervisor tailer

Files: new `internal/transcript/` and `internal/supervisor/transcript.go`
(replace the stubs). One line in `service.go`'s loop to call the tailer
each tick; nothing else outside the two files.

- `transcript.Locate(home, cwd, sessionID) (path string, ok bool)`.
- `transcript.Tail(r io.ReaderAt or path, offset) (entries []proto.Entry,
  next int64, err)`: parses complete lines only, skips non-message
  types and sidechains, maps blocks to entries, marks a turn that ends
  on a permission or question as `ask`.
- The tailer: per live agent with a session id, keep `{path, offset}`;
  on each tick, stat the file (or `docker exec stat` for a container
  at the container cadence); on growth, read from the offset, publish a
  `transcript` event with the new entries, and keep the last 200
  entries per agent in memory for `transcript.read`. Forget on gone.
- `Transcript(ctx, p)` serves `transcript.read` from memory, reading
  the tail of the file on a cold start.

Tests: fixtures of real transcript shapes (copy a few hundred lines of
a real one from `~/.claude/projects`, scrubbed), a truncated last line,
a session that ended on a permission prompt, and a supervisor test that
appends to a fixture file and sees the push. Done when `eg log egdir`
prints this conversation and the push arrives within a second of a
line being written.

### F. Hook and runtime: thread awareness outside eg

Files: `box/egdir`, `box/runtime.py`, `box/workspace.py`, `tests/*.py`,
`AGENTS.md`'s CLI block. Not the Go code.

- `egdir status` shows a thread column, from `$STATE/threads/*.json`
  and each window's cwd, host and container alike.
- `egdir workspace export` accepts `--thread NAME` and exports that
  thread's branch as the patch.
- The Fulla forward (`POST /egdir/hook`) carries the thread name when
  the window is in one.

Tests: `python3 -m unittest discover -s tests -v`. Done when `egdir
status` on the box lists threads B created.

### G. Remove the mirror

Files: `internal/supervisor/watch.go`, `ops.go` (`Screen`, `Keys` if
only the mirror used it; keep `Send`), `server.go` (the watch
methods), `internal/tmux/tmux.go` (`StreamScreen`, `CaptureScreen`,
`CapturePanes`, `ResizeWindow`, `UnsizeWindow`, `Screen`; keep
`KeySink`), `internal/proto` (`ScreenResult`, `WatchParams`,
`KeysParams`, `ScreenParams`), their tests, `docs/eg.md`.

`Peek` stays: it is `eg peek` and the shell glance. Runs after D and E
merge, so nothing goes dark. Done when
`go test ./...` passes, `grep -r capture-pane` finds only `Peek`, and
`docs/eg.md` describes the conversation view and attach, not the
mirror.

## Merge order

A. Then B, C, D, E, F in any order; they share no files except the one
line D and E each need in `service.go`, which A can leave as a labelled
hook point. G last. Docs with each slice for what it changes, and a
final pass on `docs/eg.md`, `AGENTS.md`, and `direction.md`'s gap 0.

## Rules for every slice

- Branch `threads/<slice>` from main after A merges, in its own
  worktree. Commit as you go with titles in the existing style (`eg:
  …`, `eg threads: …`) and the Co-Authored-By trailer, nothing else in
  the footer.
- Stay inside the slice's files. A change needed elsewhere goes in the
  PR description, not the diff.
- Nothing on screen that a person or agent did not cause. If a feature
  does not help someone see or drive an agent, leave it out.
- Comments and docs in the repo's voice: plain sentences, what and why.
- `go vet ./... && go test ./...` clean. Integration tests use the
  private tmux server and never the user's sessions. Never print
  `*.secret` files or credentials.
- The agent's own session uses tmux `-L eg` on this Mac; do not attach
  to or modify session `main` on it.

## Phase 2, after the slices land

Planned in [hosts-and-workspaces.md](hosts-and-workspaces.md): hosts
(the rename from environment), workspaces as folders with a session, and
the blank screen. The items below are phase 3 and follow it; all of them
but Codex transcripts are built ([services.md](services.md)).


- Owned services: `eg thread serve NAME COMPONENT` runs the recipe's
  `run` command in `<name>-app` on a port the workspace allocates, with
  `DATABASE_URL` pointing at a database cloned by Postgres template.
  `runtime.py` learns the allocation and the clone.
- Tunnels per thread, shown on the row.
- Subagent transcripts (`isSidechain`) folded under their tool call.
- Codex transcripts, when a Codex profile is in use.
- Export per thread as a pull request from `eg thread export`.
