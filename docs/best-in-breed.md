# Best in breed at every level: the direction

Status: split out of docs/projects.md on 2026-12-07, owned by the
best-in-breed thread. Spikes 1–4 ran that day and their findings are
below. The plan was agreed the same day: slices A–D, with the
multiplexer half (spike 5, E–G) parked. A is this page and the words;
B is built (2026-12-09, "As built" under it); C and D are not. docs/projects.md (Claude Code Projects,
local) builds on this.

## The idea

eg is the thin layer that joins the best part at each level without
becoming any of them:

- **The conversation** is the vendor's own TUI (Claude Code, Codex, and
  the rest) in a real terminal. The vendor pays for it and it improves
  without eg.
- **The terminals** are drawn by the multiplexer, tmux today. Swapping
  it (Rex or another behind one seam) is parked until someone will run
  a second one.
- **eg owns the agent model**: one vendor-neutral picture of every agent
  (working, waiting for a person, idle, done, failed; its subagents; its
  errors) built from what the agents already report, plus threads,
  workspaces, services, and review, which no terminal has.
- **eg publishes what it knows** outward: through `eg` to Fulla today,
  and as OSC 7501 program status once a terminal reads it (parked).

It is measured by two things: eg's picture of every agent is exactly
right, for every vendor; and swapping a part (a vendor, a multiplexer)
touches nothing else. For this plan "every vendor" is Claude Code and
Codex; rude keeps working as it does, and pi and amp wait until someone
runs them.

## Decided

- The vendor's TUI is the conversation. In a terminal it is the best
  conversation UI there is, and the vendor pays for it; a re-render
  would trail it forever (slash commands, plan mode, rewind, skills,
  plugins). eg draws lists, state, diffs, and the desk, never an agent.
- Agents are seen, not driven. State comes from hooks and transcripts.
  Briefs go in as launch arguments (`eg thread new -m`), never typed.
  eg sends an agent keys only when a person or Fulla asks it to
  (`eg send`, `eg interrupt`), and never on its own, to learn a state
  or to move an agent along.
- eg never reads the screen for state. A state a vendor reports by
  neither hook nor file is one eg does not know, and it shows less
  (the agent stays working, or only running) instead of guessing from
  pane text.
- The model's intake is eg's own small event, under "The event" below.
  A vendor's side of it is a script the vendor's own hook mechanism
  calls; a process eg runs to talk to a vendor is an adapter and stays
  out.
- Subagents come in two kinds. A **native subagent** (Claude Code's
  `Agent`/`Task`, Codex's `spawnAgent`) runs inside its agent's
  process: eg shows it as a read-only child of that agent, and an agent
  with a child still running is working, so a thread is never idle or
  done while background subagents run. A **delegated thread** is one an
  agent asked eg for; here it is only the word that tells it from a
  native subagent, and its record and commands belong to
  docs/projects.md.
- eg stores no conversations. Transcripts are the vendors' own files.
- egdir never handles a login. It runs whatever `claude` and `codex`
  are logged in on a host; `eg doctor` reports them.
- Fulla reaches all of it through `eg` (`ls`, `attention`, `log`,
  `send`) as today.
- Never build on herdr or herdr-core.

## Set aside, and why

The 2026-11-26 draft's native runtime is shelved, not lost:

- **Adapters per vendor** (Codex over `codex app-server`, Claude over
  the Agent SDK) and **eg's own conversation view and composer**. The
  vendor TUI is better in a terminal; adapters are a maintenance bill
  (T3 Code's Claude adapter alone is about 13k lines); the Agent SDK on
  a claude.ai login is an open policy question. If a headless need
  appears, `claude -p --output-format stream-json` and `codex
  app-server` are the tools, for that agent only.
- **eg drawing terminals itself** (libghostty through cgo, or tmux
  control mode) and **its own PTY holder**. It would compete with the
  people who build terminals, on their ground. A seam to swap the
  multiplexer (Parked, below) is the answer if tmux is ever not enough.
- **herdr-core** as the substrate. Technically a fit; strategically it
  makes eg a front end for its nearest competitor.
- **T3 Code's server** as an agent engine. Its client protocol is an
  internal Effect RPC with no stability promise, and its model
  (projects, worktrees, settling, peer hosts) duplicates eg's.

## Facts, checked 2026-12-07

- **Subagents on disk.** Claude Code writes a subagent's transcript to
  `<session>/subagents/agent-<id>.jsonl` beside the session's file
  (older versions inline, marked `isSidechain`); `eg log` already folds
  them under the call that started them (`internal/transcript`).
- **Hooks today.** eg installs `SessionStart`, `UserPromptSubmit`,
  `PermissionRequest`, `Notification`, `Stop`, `SessionEnd`,
  `PostToolUse` (`internal/hook/hook.go`), and reads no `agent_id`, so a
  subagent's events are not told apart and background subagents are
  invisible once the parent's turn ends. The supervisor already tails
  each agent's transcript for `eg log` and the TUI
  (`internal/supervisor/transcript.go`).
- **Codex in eg.** When this was written, nothing: the profile was a
  command, a resume, and Escape. Since PRs #35 and #39 (merged
  2026-12-07) a Codex agent reports working, waiting, idle, and done
  through `egdir-notify`, the same hook as Claude: `eg hooks` adds it to
  Codex's `hooks.json` for `SessionStart`, `UserPromptSubmit`,
  `PermissionRequest`, `Stop`, `SessionEnd`, and `PostToolUse`, records
  the entries as trusted in `config.toml`, and the profile runs
  `codex --no-daemon`, because Codex otherwise runs its hooks in a
  shared server with the wrong pane's environment. Still missing:
  failed and interrupted, subagents, and Codex's session file in
  `eg log`. rude reports through an extension that hands `egdir-notify`
  Claude-shaped events.
- **Lineage is in reach.** A thread's agents run with `EGDIR_THREAD` in
  their environment (`internal/supervisor/threads.go`), so a thread an
  agent opens can record the thread it came from.
- **T3 Code** (705d96b) makes each subagent a child thread
  (`relationshipToParent: "subagent"`), routed by `parent_tool_use_id`,
  with a `SubagentStart` hook and handling for background subagents that
  finish after the parent's turn; children it spawned itself can be
  messaged, the provider's cannot.
- **herdr** ignores subagents: its Claude hook exits when `agent_id` is
  set, and a screen rule keeps a pane working while Claude shows
  "Waiting for N background agents to finish".
- **Rex** (superlogical.com/rex): a multiplexer on libghostty with its
  own server, ssh and Tailscale remotes, macOS and iPhone clients, a
  CLI, Lua, an event stream, and a "Program Status" escape-sequence
  protocol. "Rex is free, forever", with "no account or license checks";
  no source licence was found, so whether it is open source is unknown.
  Its pages say nothing about worktrees, review, projects, or subagents.
- **tmux in eg.** `internal/tmux` has two halves: lifecycle (sessions,
  windows, send, capture) that any multiplexer has, and the desk
  (panels, drawers, join/break, tints) that is tmux's alone. Fifteen
  non-test files outside it call it directly: two in `cmd/eg`, four in
  `internal/tui`, nine in `internal/supervisor`.

### Spike 1, subagent hooks (2026-12-07, Claude Code 2.1.337)

One interactive session in a scratch directory with logging hooks
(`--setting-sources project`), two background subagents, one running
`sleep 60`.

- `SubagentStart` carries `session_id`, `prompt_id`, `agent_id`, and
  `agent_type`, and fires right after the parent's `PostToolUse` for
  the `Agent` call. It has no `tool_use_id`; the parent's
  `PreToolUse`/`PostToolUse` for `Agent` carry the `tool_use_id`, and the
  transcript joins the two.
- `SubagentStop` adds `agent_transcript_path`, `last_assistant_message`,
  `stop_hook_active`, and `background_tasks`. It may fire twice for one
  subagent (`stop_hook_active` false, then true).
- `PreToolUse` and `PostToolUse` for a subagent's own tools carry its
  `agent_id` and `agent_type`; the parent's have neither. No
  `Notification` or `PermissionRequest` fired, so whether they carry it
  is unconfirmed.
- **`Stop` fires while a background subagent still runs**, and carries
  `background_tasks`: each running child with `id` (the `agent_id`),
  `type` (`subagent` or `shell`, so background shells too), `status`,
  `description`, and `agent_type` or `command`. The screen says
  "Waiting for N background agents to finish".
- When the child finishes: `SubagentStop`, then a `UserPromptSubmit`
  whose prompt starts `<agent-message from="AGENT_ID">` (the hand-back
  wakes the parent for a new turn), then `Stop` with `background_tasks:
  []`.
- Claude Code's prompt-suggestion helper fires `SubagentStop` with
  `agent_type: ""` and no `SubagentStart`, and writes no transcript;
  ignore it.
- `subagents/agent-<id>.jsonl` and `agent-<id>.meta.json` exist from the
  start and grow while the child runs.

### Spike 2, API errors (2026-12-07, Claude Code 2.1.337)

The same setup with `ANTHROPIC_BASE_URL` at a local stub answering every
request 529 `overloaded_error`.

- Claude retries ten times with backoff, about three minutes in all;
  the screen shows "529 Overloaded · retrying in 14s · attempt 6/10".
  Each attempt adds an `api-request` line to the transcript, with no
  status. No hook fires during the retries.
- When retries run out, the transcript gets an assistant entry with
  `model: "<synthetic>"`, `isApiErrorMessage: true`, `apiErrorStatus:
  529`, `apiErrorType: "overloaded_error"`, `error: "server_error"`, and
  the message as text. At the same moment a **`StopFailure` hook** fires
  with `error: "server_error"` and `last_assistant_message`. `Stop` does
  not fire.
- So a turn that dies on an API error is visible the moment it dies,
  by hook. A 500, a non-retryable error (400, 401), and a crash were
  not tried.

### Spike 3, program status (2026-12-07, research)

- Rex's "Program Status Protocol (OSC 7501)", revision 0.4, 2026-10-10
  (superlogical.com/rex/docs/build/program-status.md), and herdr-core's
  OSC 7501 are one spec: same number, keys, values, limits, and
  detection reply. herdr-core implements it in full and names it
  without citing Rex; herdr's TUI reads a subset (drops reports with an
  `id`, maps `idle`, `done`, and `error` all to idle, keeps only `state`
  and `app`).
- Form: `ESC ] 7501 ; key=value:key=value ESC \` (or BEL). Keys: `state`
  (required: `idle`, `working`, `done`, `blocked`, `error`, `clear`),
  `id` (a `/` path naming a child record; none is the root), `kind`
  (`permission`, `question`, `auth`, with `blocked` only), `progress`
  (0–100), `app`, and `title` and `msg` in base64. Each report replaces
  its record; `state=clear` removes a record and its children.
  `working` and `blocked` drop when the process exits or an OSC 133
  prompt starts; `done` and `error` stay. 4096 bytes a sequence, 256
  records a terminal. `OSC 7501 ; ? ST` asks the terminal what it
  supports.
- It defers to OSC 9;4 progress (a terminal may map it to the root
  record) and cites OSC 9, 99, and 777 notifications and OSC 133.

### Spike 4, Codex observability (2026-12-07, codex-cli 0.174.0)

Codex's real TUI in a private tmux server, with a scratch `CODEX_HOME`
and a local stub for the model, so no login was used and nothing under
`~/.codex` was read for the run or written. The stub scripts the model's
side (a message, a tool call, a spawn, an error status); the hooks,
`notify` calls, and session files are Codex's own.

**Codex passes the bar.** Working, waiting, and idle all come from its
hooks, and its hooks are Claude's: the same `hooks.json` shape, the same
event names, the same payload fields.

- Hooks that fired: `SessionStart`, `UserPromptSubmit`, `PreToolUse`,
  `PostToolUse`, `PermissionRequest`, `Stop`, `SubagentStart`,
  `SubagentStop`, `SessionEnd`. Each carries `session_id`,
  `transcript_path`, `cwd`, `hook_event_name`, and from the prompt on a
  `turn_id`; `Stop` adds `last_assistant_message`. A shell call reports
  `tool_name: "Bash"`.
- **Waiting**: `PermissionRequest` fires when the approval prompt shows,
  with the tool and command. Nothing marks the answer; the next event is
  `PostToolUse`. The session file says nothing while it waits.
- **No hook for a turn that dies or is interrupted.** A 529 and a 401
  each ended the turn with an error on screen and no `Stop`, no
  `StopFailure`, and no `notify`. Escape likewise. The session file has
  both at that moment: `task_complete` with an `error` (`message`, and
  the HTTP status under `codex_error_info`), and `turn_aborted` with
  `reason: "interrupted"`. Every turn is bracketed there by
  `task_started` and `task_complete` or `turn_aborted`.
- **Subagents show.** `SubagentStart` carries `agent_id` and
  `agent_type`, and every later event of the child (`UserPromptSubmit`,
  `PreToolUse`, `PermissionRequest`) carries both, with the parent's
  `session_id`. `SubagentStop` adds `agent_transcript_path` and
  `last_assistant_message`. The child has its own session file beside
  the parent's, named with its `agent_id`, whose first line names
  `parent_thread_id`.
- A child's approval prompt shows in the parent's TUI ("Thread: Agent
  …"), and its `PermissionRequest` carries the `agent_id`. So B's open
  question is answered for Codex: the field is there.
- **`Stop` fires while a child still runs, and says nothing about it**:
  there is no `background_tasks`. Running children are `SubagentStart`
  less `SubagentStop`. A child that dies on an API error, or whose
  approval is declined, fires no `SubagentStop`; its own session file
  ends in `task_complete` with an `error`, or `turn_aborted`.
- A finished child does not wake its parent. A `<subagent_notification>`
  user item is appended to the parent's session file and no turn starts.
- `notify` runs one program with one JSON argument, only
  `agent-turn-complete`, for the parent, for each child, and for
  Codex's own title-writing helper. It adds nothing to the hooks.
- **Hook trust.** Codex runs a hook only if `config.toml` holds its
  `trusted_hash` (`[hooks.state."<file>:<event>:<n>:<m>"]`), which the
  TUI writes when a person reviews it, or with
  `--dangerously-bypass-hook-trust` on the command line.
- Not tried: `request_user_input` (the question tool; Plan mode only,
  and outside it the call returns at once), retries at Codex's default
  counts, a crash, and hooks given by `-c` or a project `.codex/`.

## The event

What the supervisor, `eg ls`, `eg attention`, and Fulla see of an agent,
whatever its vendor:

- **terminal**: the agent's window, which names its thread and workspace.
- **session**: the vendor's id for the conversation, and the path of its
  session file.
- **state**: working, waiting, idle, done, or failed.
- **reason**: what it waits on (a permission, a question, with the
  tool), or why it failed (the vendor's error and message).
- **child**, optional: a subagent's id and type. An event with a child
  is about that child and moves its parent only to waiting.

Two sources feed it, and no third:

- **Hooks**, through `egdir-notify`, one program for every vendor, since
  Codex sends Claude Code's events in Claude Code's shape. A prompt is
  working, a permission request or a question is waiting, a stop is
  idle, a session end is done, a tool call is a heartbeat.
- **The session file**, through a small reader per vendor, for what a
  vendor's hooks do not say: failed (Claude's `isApiErrorMessage`,
  Codex's `task_complete` with an `error`), an interrupted turn, which
  is idle (Codex's `turn_aborted`), and a child that ended without a
  hook. A reader knows those records and nothing else.

The screen is never a source. What neither says, eg does not know.

Running children are counted from `Stop`'s `background_tasks` where a
vendor sends it (Claude), and otherwise from starts less stops,
corrected from each child's session file (Codex). When the last child
ends and the vendor does not wake the parent (Codex), the agent goes
idle and raises attention as a finished turn.

## Spikes

1–3 ran 2026-12-07; findings are above. Spike 1 decided B's subagent
half, spike 2 its error half, spike 3 slice F (parked).

Spike 4 ran 2026-12-07 against the bar agreed that day (working,
waiting, and idle from Codex's own hooks or files; no screen reading)
and passed; findings are above, and they set C.

## Slices

Each is a branch and a PR. Names are working names; files are where the
work lands, not a promise of the final layout.

### A. Words

GLOSSARY.md: Subagent becomes a term; Agent stays a terminal whose
process is a coding agent. landscape.md's "Herdr or anything else as a
possible display swap later" loses herdr as a substrate and adds Rex,
dated; direction.md names herdr only as a source of ideas and stays.
This doc lands with it, with spike 4's payloads as fixtures, and the
copy on `claude-projects-inspo` goes. Multiplexer as a term and
positioning.md wait with E. Small.

### B. Claude state

One PR, since both halves live in `internal/hook` and the supervisor's
state. It builds onto the event above.

Subagents: the hook passes `agent_id`, `agent_type`, and
`background_tasks` through, and listens to `SubagentStart` and
`SubagentStop`. An event with an `agent_id` belongs to that child and
never moves its parent to idle, done, or failed; its `PostToolUse` still
counts as the parent's heartbeat. The exception is a child that asks the
person something (`PermissionRequest`, or a `Notification` that waits):
the question shows in the parent's TUI, so the parent is waiting. Spike
1 did not see whether those carry `agent_id`; the first test for this
slice provokes one. A `Stop` whose `background_tasks` holds a running
subagent leaves the agent working, shown as `working · 2 sub`, and
raises no attention; the child's hand-back arrives as a
`UserPromptSubmit` and the last `Stop` has an empty list. Background
shells are counted apart and never hold the agent working: a subagent
hands back, a dev server may never end. The stuck clock pauses while
the last `Stop` listed a running subagent, since a child inside a long
tool call sends nothing. Children are a
count, not rows; `eg log AGENT -a` already prints their lines. Ignore
`agent_type: ""`.

Errors: the hook listens to `StopFailure`, and the agent is failed the
moment the turn dies, with the `error` value and the message as its
reason. A `StopFailure` from a child (with an `agent_id`) fails only the
child; the parent carries on, and it raises no attention, only the
count (`working · 2 sub, 1 failed`). The existing transcript tailer marks failed on an entry with
`isApiErrorMessage`, for agents whose settings lack the hook. The stuck
rule stays for a crash or a hang.

None of these fields carries a stability promise. A missing field falls
back to today's behaviour, never to an error; the spike payloads, with
paths removed, are the test fixtures; `eg doctor` prints the Claude Code
version and the one the hooks were checked against (2.1.337).
`box/claude/settings.json` and `hook.Events` gain the three events.
The person's own settings and the box take them when the person runs
the hook install and `egdir apply`; the PR says so and does neither.
`egdir status` shows the same state words from the same state file,
without the count.
AGENTS.md's "An API error ends a turn without a Stop hook" paragraph
changes with it.

As built (2026-12-09, checked against Claude Code 2.1.340; payloads in
`internal/hook/testdata/spike1`):

- **The open question is answered.** A subagent's `PermissionRequest`
  carries `agent_id` and `agent_type`. The `Notification`
  (`permission_prompt`) for the same prompt carries neither, which does
  no harm: it says waiting too.
- The hook is the one place the arithmetic is done. It keeps the count in
  the window's state file and sends it with every event, so the socket,
  the file poll, and a container all say the same; the supervisor stores
  it with the agent. A child's event leaves the agent's own last word and
  its time alone, and since the file holds one event, it names the
  agent's own last one (`own_event`, `own_at`) for a reader that missed
  it.
- Seen on 2.1.340 and not in spike 1: the hand-back `UserPromptSubmit`
  may come before the child's `SubagentStop`, its prompt starts
  `<agent-message` or `<task-notification>`, and a `SubagentStop`'s own
  `background_tasks` still lists that child as running. So the count
  comes from `Stop`'s list and from the events themselves, never from a
  `SubagentStop`'s list or a prompt's text. A background shell that ends
  wakes the agent the same way.
- A 400 fires `StopFailure` at once, with `error: "unknown"` and no
  retries. The reason reads "unknown: API Error: 400 …".
- A failed child stays in the count until the `Stop` that ends the turn.
- An agent stays `waiting` after a child's ask is answered until the
  hand-back, as it does after its own: nothing marks the answer.
- `idle_prompt` while a child runs does not make the agent idle.
- There is no `eg doctor`: `eg hooks` and `egdir doctor` print the two
  versions.
- Not seen: a child's own `StopFailure` (written from the parent's
  shape), a child killed from the TUI (if no hand-back follows, the agent
  says working with no child and the stuck rule fails it after
  `stuck_after`), a `Notification` that carries `agent_id`, and
  `background_tasks` statuses other than `running`.
- Outside the slice, done because the state shows there: the count in
  `eg ls`, `eg show`, and the TUI's rows (`cmd/eg`, `internal/tui`), one
  column in the store, and `box/egdir`'s doctor line. Not done: Fulla is
  not sent `StopFailure` (`/egdir/hook` gets `Notification` and `Stop`
  as before, less the `Stop`s that leave an agent working), and
  docs/desk.md still describes stuck as the API-error rule.

### C. Codex state

The four hook states are on main (PRs #35, #39). What is left, from
spike 4: failed and interrupted, which Codex says only in its session
file (`task_complete` with an `error`; `turn_aborted`, which is idle);
its subagents (`SubagentStart` and `SubagentStop` added to
`CodexEvents`, `agent_id` read as in B, the count kept from starts less
stops and corrected from each child's session file, since `Stop` lists
no children and a dead child fires no `SubagentStop`); and attention
when a Codex agent's last child ends, since Codex does not wake the
parent. The first test repeats spike 4's approval, subagent, and error
cases with a real model, and tries the question tool in Plan mode and
default retries. The spike's payloads are its fixtures
(`internal/hook/testdata/spike4`). No adapter
and no keystrokes.

### D. The subagent tree

`eg ls` and the TUI show an agent's children as read-only rows under it
(type, state, last line), collapsed to B's count by default. `eg log
AGENT/SUB` prints one child's conversation, and `eg log -f` follows one.
Enter on a child row pulls its parent's real pane; eg opens no pane of
its own for a child. Built once for both vendors, after C.

## Parked: the multiplexer half

Not in this plan. It waits until someone will run a second multiplexer,
and Rex until its licence is known. A seam drawn from one backend and a
status report no terminal reads are both things no use has caused.

**Spike 5, Rex as a backend**, before E's interface is fixed: drive Rex
through its CLI, Lua, and events, and run eg inside a Rex session from
its iPhone client. So `mux` is designed from two real backends, not one.

The seam as it stands: eg talks to the multiplexer through
`internal/mux`: groups (a workspace's session), terminals (start with a
name, directory, environment, and command; list; rename; kill; send
text and keys; read the screen), and a way to hand a terminal to a
person. The desk (panels, drawers, joining and breaking panes, tints) is
a capability a backend may offer; without it, entering a terminal
attaches to it. tmux is the first backend and the default.

### E. The multiplexer seam

`internal/mux`: the interface above, with a tmux backend that is
today's `internal/tmux` moved behind it, shaped by spike 5; the desk
becomes the backend's optional capability. The supervisor, `cmd/eg`, and
`internal/tui` call `mux`, never `tmux` (fifteen files today). A fake
backend for tests. No behaviour changes; the private-tmux-server tests
pass unchanged.

### F. Program status out

eg's own pane reports through OSC 7501: the root record is the worst
state of what it shows (`blocked` with `kind=permission` or `question`
when an agent waits, `error` when one failed, `working`, `idle`), with
`app=eg` and the reason in `msg`; one child record per thread that needs
a person (`id=WORKSPACE/THREAD`), for terminals that read children. Under
tmux the backend wraps them for passthrough and `box/tmux.conf` sets
`allow-passthrough on`. Small.

### G. A Rex backend

After E and spike 5, and once Rex's licence is known.

## Merge order

A, then B, then C, then D. B and C both touch `internal/hook` and the
supervisor's state, so C branches after B merges. A runs in the
best-in-breed thread; B, C, and D each open as their own thread with
their section here as the brief.

## Rules for every slice

- Branch from main after A merges, in its own worktree. Commit titles
  in the existing style (`eg: …`, `eg mux: …`) with the Co-Authored-By
  trailer and nothing else in the footer.
- Stay inside the slice's files. A change needed elsewhere goes in the
  PR description.
- Never steer an agent by keystrokes; the only keystroke is a relayed
  answer to a question on screen. Never start a login, store a token, or
  print a credential.
- Nothing on screen that a person or agent did not cause.
- Nothing new calls `internal/tmux` directly from outside it and the
  files that already do.
- `go vet ./... && go test ./...` clean. Integration tests use the
  private tmux server, never the person's sessions.
- Docs in the repo's voice, with each slice for what it changes.
