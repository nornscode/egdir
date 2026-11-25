# Direction: the terminal-first HumanLayer

Egdir aims to be what [HumanLayer](https://humanlayer.dev) and
[T3 Code](https://github.com/pingdotgg/t3code) are, for people who work in
a terminal. A team runs coding agents on its own machines, in isolated
multi-repo workspaces, with work organized as threads it can read, steer,
and review, and that keeps running after the laptop closes. Everything is
tmux, conventions, and one CLI. No part of it needs a mouse, and none of
it is an app.

T3 Code's tagline is "Your agents deserve better than a terminal." Egdir
is the other answer to the same problem. The terminal is where the agent
already lives, beside git, the shell, the database client, and every
other tool it and you use. The thing to fix is not the terminal. It is
the lack of structure around it: a unit of work, state you can trust
without reading the screen, and a box that is reachable and fast from
anywhere. T3 Code is a good app, and several of its ideas are lifted here
on purpose. The difference is only that some of us would rather stay in
the terminal than open an app.

This page says what "best" means. The plans are [threads.md](threads.md)
(phase 1, done), [hosts-and-workspaces.md](hosts-and-workspaces.md)
(phase 2, done), and [services.md](services.md) (phase 3, done). The
desk, eg's window with agents' real panes beside it and the review
queue, is planned in [desk.md](desk.md) and in progress.
The managed-workspace runtime is in [workspaces.md](workspaces.md) and
[remote-prototype.md](remote-prototype.md).

## The three references

HumanLayer (October 2026) organizes work as tasks, sessions, artifacts, and
worktrees, synced between a daemon on each host and a desktop, web, and
mobile UI. Its workflow has checkpoints, named Questions, Research, Design,
Structure, Plan, and Implement, with inline design review by humans and
agents before implementation. Its interface is keyboard-driven, with a
command palette. Its motto is "Do not outsource the thinking."

herdr is a tmux-like multiplexer where every pane knows whether its agent
is working, blocked, done, or idle. A sidebar shows the states, hooks
detect them, and a socket API lets agents drive it.

T3 Code (October 2026, MIT, by Theo Browne and Julius Marminge) is a local
control plane for coding agents. A Node server runs Claude Code, Codex,
Cursor, and others as subprocesses, translates each one's native protocol
into one set of events, and stores them as threads and turns in SQLite.
Web, desktop, and mobile clients render from that event stream and
reconnect by replaying what they missed, over a LAN, Tailscale, or its own
tunnel. Each turn ends in a hidden git ref so the app can diff and
restore. It is fast, and its unit of work, the thread, is the right one.

Egdir takes HumanLayer's object model and workflow, T3 Code's threads and
its separation of state from screen, and herdr's agent awareness, and
keeps real tmux underneath. There is no terminal renderer, no sidebar
process, and no second protocol. If you can drive tmux you can drive
egdir, and so can an agent.

## Principle: start empty, grow by use

`eg` opens as an empty screen: one prompt, and a footer that says `?` and
`q`. Nothing is listed because nothing exists yet. Type a folder or a git
URL and a workspace appears, with its tmux session open in that folder.
Type what you want done and a thread appears under it with its agent
working. Start another and there are two. A thread that runs a server
gains a line for it. One that asks a question moves to the top. Close a
thread and its lines leave with it. Close the workspace and the screen
is a prompt again.

Every element on the screen is there because a person or an agent caused
it. Nothing is there in case it is useful. There are no empty panels, no
placeholder columns, no dashboard waiting for data, and no element that
exists on first launch except the prompt. The screen is a record of what
is happening, and when nothing is happening it is a prompt.

What follows from this:

- **The prompt is the only permanent element.** What you type decides
  what happens, so there is no mode to pick. A path or a git URL makes a
  workspace. A sentence with a workspace selected starts a thread in it.
  A sentence with a thread selected goes to that thread's agent. A line
  starting with `:` runs a command, the same commands the palette and the
  CLI know. The footer names `?` and `q`, and at most three keys that
  apply to the selected row;
  every other key is behind `?`.
- **A feature earns its place by being caused by use.** The machine
  stats, the graphs, and the per-container CPU were removed on
  2026-10-30 by this rule. Nothing a person did put them on the screen.
  The test for anything new is the same: what action or event makes this
  line appear, and what makes it leave?
- **Detail lives one key away, not on the screen.** A thread's row is a
  name, a state, and what it is waiting on. Enter goes to the real pane.
  `prefix g` comes back. The board does not summarize what the pane
  already shows.
- **Growth is bounded by the work.** The screen is as complex as the set
  of open threads and nothing more. Twenty threads is twenty rows. Chrome
  does not scale with features; rows scale with work.
- **Reopening shows what exists.** Closing the TUI and opening it again
  shows the same threads, from state on disk, because the agents never
  stopped. The empty screen is not a reset. It is the true state of a box
  with nothing running.

The minimal TUI is not sparse for its own sake. It is the smallest screen
that is honest about what is running, and it gets larger only as the
work does.

## eg is an editor for agents

Emacs edits text in buffers. eg edits work in buffers: a thread's
conversation, a window's screen, the overview of a host. The screen is
windows over those buffers, split and swapped like any editor. The
prompt at the bottom is the minibuffer, and it is the only thing that is
always there.

One grammar everywhere. `j`/`k` move, Tab folds, Enter opens, `:` runs
any command by name, a prefix pauses and shows what comes next. The same
keys mean the same thing in every buffer, so learning one buffer is
learning eg.

Nothing is drawn that use did not cause. eg opens as an empty buffer and
a prompt. Type a folder and a workspace appears. Type a sentence and a
thread starts. Split the window and a second conversation sits beside
the first. Close them and the screen is a prompt again. Chrome scales
with what you opened, never with what eg can do.

The real thing is one key away. Buffers show state. The agent, the
shell, the scrollback live in tmux, and `f` hands you the pane itself.
eg never redraws what tmux already has.

In one line: Emacs, where the buffers are agents and the text is the
work. The desk ([desk.md](desk.md)) is where the two meet: eg's window
is a tmux window, and the real panes it pulls in sit beside eg's buffers
in the same frame.

## Pillars

1. **Keyboard.** `eg` is the overview: j/k, Enter into an agent's real
   pane, `prefix g` back, `n` to the next agent that needs you. Every
   operation has a key, a palette entry, and a CLI form. Normal keys pass
   through to the real session. See eg.md.
2. **Command palette.** Press `prefix C-p`, type a few letters of any
   action on any workspace or window, and press Enter to run it. The
   actions are attach, tunnel, read, message, logs, start, stop, create,
   and destroy. Today it is `bin/egdir-ui --palette`. On an installed box
   it will cover session `main` too.
3. **Agent control.** An agent is a tmux window. `egdir tail` reads it and
   `egdir send` types into it. The agent's own hooks record its state,
   working, waiting, idle, or done, and `egdir status` shows every window
   on the box and inside every workspace with that state, its idle time,
   and its last event.
4. **Workspaces.** A workspace is a folder on a host that holds a stack:
   its repositories side by side, and what they need to run, the
   servers, databases, queues, tunnels, and shells. It has a tmux session
   of the same name. On a plain host it is a folder you point eg at or
   ask it to clone into. On a Linux box with Docker it is a container
   built from a recipe, with a stable id, stop and start, logs, export of
   only the agent's changes, and a destroy that asks you to type the
   name. Both have the same shape inside, so a thread does not care
   which it is in.
5. **Threads.** A thread is one piece of work inside a workspace: a
   worktree per repository it touches, an agent session, a window group,
   and whatever services it borrows or owns. It opens in seconds and it
   is the unit the board shows, the attention queue counts, and a person
   thinks in. See "Host, workspace, thread" below.
6. **CLI.** `egdir` on the box and `bin/egdir-remote` from a laptop have
   the same verbs. Fulla drives the box with `egdir_exec`. Nothing is
   reachable only through a UI.
7. **Color schemes.** The picker and palette use the terminal's own colors
   and a small set of semantic pairs for ready, stopped, failed, and
   attention. Themes belong in tmux.conf. Egdir ships one and respects
   yours.

## What HumanLayer's code says

Their core went Apache-2.0 on 2026-10-23 at `github.com/humanlayer/humanlayer`.
The parts that matter here are `apps/riptide-claude-code-plugin`, which
mirrors a Claude Code session, and `apps/riptide-rpi-claude-plugin`, the
workflow skills. Read on 2026-10-29. The points egdir takes from it:

- **Session state is four words and one flag.** The words are `running`,
  `ready_for_input`, `interrupted`, and `failed`. The flag is "needs
  approval", set while a permission ask is open. The plugin reads nothing
  from the screen. A turn start means running. A turn end means one of
  the other three, by its reason, which is answer, aborted, or error. The
  plugin reports a resting state only after the turn's open tool calls
  have returned or a short timeout passes, because a tool result landing
  after the turn end would read as running again. A long quiet turn
  re-sends running every few minutes so it never looks stuck. If the
  process that was running dies, the plugin reports the session
  interrupted.
- **Detection comes from inside the agent.** It uses Claude Code hooks.
  The classic ones are SessionStart, UserPromptSubmit, PermissionRequest,
  and PostCompact. From Claude Code 2.1.287 a plugin "mod" also sees turns
  and tool calls and can submit prompts, abort a turn, and answer
  permission asks. The plugin mirrors content by reading the transcript
  JSONL from saved byte offsets, subagent files included.
- **Steering is the user's own prompt.** A message from the web runs as if
  typed. A stop aborts the turn. Either side can answer an approval and
  the first answer wins. For egdir that is `egdir send` plus a state
  file.
- **Artifacts are a folder convention.** `.humanlayer/tasks/<slug>` in the
  worktree links to the task's files. The system prompt names the folder,
  and files written there sync. The task diff is the working tree against
  HEAD at the first prompt, with `.env` and the task folder excluded.
- **The workflow is skills.** They are `create-research`, `create-plan`,
  `implement-plan`, `iterate-*` for each artifact, `review-artifact-
  comments`, and `setup-worktree`. A checkpoint is where one skill ends.

This fixed the design of egdir's window state. The hook keeps writing
`$STATE/events/<window>.json` and adds a `state` field. UserPromptSubmit
sets working, Stop sets idle, Notification and PermissionRequest set
waiting, and SessionEnd sets done. `egdir status` shows `shell` for a
window whose pane no longer runs an agent. The same hook runs inside a
workspace container and the runtime reads its files, so `workspace:window`
rows carry the same state. The box's Claude Code is 2.1.185 and mods need
2.1.287, so egdir uses hooks alone until the box updates. One gap follows
from that. A turn that ends in an API error, such as an expired login,
fires no Stop hook, so the window stays `working` until the next prompt.
The idle column shows how long it has been quiet.

## What T3 Code says

Read on 2026-10-30 from its repository and `AGENTS.md`. The points egdir
takes from it, with credit:

- **The thread is the unit.** A thread is a durable conversation plus its
  worktree, project, and change history. A turn is one user-to-agent
  cycle, including the follow-up work such as the checkpoint. Everything
  in the interface hangs off a thread, not off a process or a window. The
  thread, not the agent, is what you come back to.
- **State is data, not a screen.** The server never shows the agent's own
  TUI. It drives the CLI through its structured mode and keeps an event
  log, so a client on any device renders the same thread, resumes after a
  bad link by replaying events, and knows "asked a question" as a typed
  event rather than a guess from the last line of a pane. This is the
  idea that matters most here. Egdir's early attempts mirrored panes over
  the network with `capture-pane`, and that is the part that has not
  worked. Thread state and content come from hooks and the transcript
  JSONL, which sync as files. The real pane stays one key away.
- **Fast is a feature.** Opening a thread is a git worktree, so it takes
  seconds. That sets the bar: a thread in egdir opens in the time a
  worktree takes, and the board redraws in a frame.
- **Worktrees share ports, databases, and container names** unless you
  separate them. T3 Code names this and leaves it to the user. Egdir can
  do better because the workspace already owns the stack; see below.
- **"Complexity belongs at the adapter boundary. Orchestration stays
  pure, UI stays dumb."** Egdir agrees with the sentence and draws the
  boundary elsewhere. T3 Code runs the agent headless and reimplements
  its permission prompts, slash commands, and resume. Egdir runs the real
  agent in a real tmux pane, so a new Claude Code feature works the day it
  ships and the adapter is a hook script. Its state comes from the agent's
  own hooks and transcript, the same source T3 Code's adapter parses.

What egdir does not take: the app. Web, Electron, and React Native
clients, an RPC layer, and a renderer for each provider's events are the
price of leaving the terminal. Egdir's clients are a tmux client, a
shell, and Fulla's tools, which all speak the same verbs.

## Host, workspace, thread

Three nouns, each one word, each a different speed.

A **host** is a machine: this laptop, the box, a cloud box. It has a tmux
server and an eg supervisor, and it is reached over ssh or not at all.
Hosts are named in `eg.toml` as `[hosts.NAME]`. The word was
"environment" until 2026-10-31. Environment already meant four other
things in this repository, the secrets file, the `env` map a profile
passes to its agent, `$EG_ENV`, and dev against prod, and the one field
that defined an environment was its host. tmux, ssh, and Docker all use
"host" for the machine as opposed to what runs on it, and that is the
distinction that matters here, because a managed workspace is a container
and not a host.

A **workspace** is heavy and warm. It is a folder on a host holding a
stack, the repositories side by side, with a tmux session of the same
name and whatever the stack needs to run: the servers, the private
database, the port range, the env. On a plain host it is a folder you
name or clone into; on a Linux box it is a container built from a
recipe. It takes minutes to create, is created rarely, and stays running.
The expensive things live here so that threads can be cheap.

A **thread** is light and is the unit of work. It lives inside a
workspace and holds:

- a worktree for each repository it touches, on its own branch, created
  from the workspace's checkout; every agent works in a thread, and the
  workspace's own checkouts are for shells and for merging;
- one agent session, launched from a profile with the thread id in its
  environment and state file, resumable by its Claude session uuid;
- a tmux window group named after the thread: the agent, a shell, and a
  window per service the thread runs itself;
- services it borrows from the workspace by default, the running app and
  the shared database, and services it owns when it opts in: its own app
  instance on a port the workspace allocates, and a database cloned from
  the workspace's with a Postgres template, which takes seconds;
- a state that rolls up from its parts: the agent's hook state, each
  owned service's observed health, and the shell as just a shell;
- a record in `eg`'s SQLite, a branch in git, and a state file on disk,
  so `ls`, `grep`, `git`, and a Claude session all understand it without
  egdir running.

A thread opens in the time a worktree takes. A thread's work leaves as a
branch, a patch from `workspace export`, or a pull request. Closing a
thread removes its worktrees and windows and keeps its branch and its
transcript.

The board groups by host, then workspace, then thread, then the thread's
windows, and a level with one member does not draw its heading. The
attention queue lists threads that need a person, which is the question
the board exists to answer. Entering a thread lands in its agent pane;
`prefix g` comes back.

### Why the workspace is above the thread

A thread often touches several repositories, which raised the question
of whether the thread should be the outer object and the workspace a
detail of it. It should not. The workspace is the place and the thread
is work done in the place. The place holds the slow and expensive
things: clones, containers, databases, queues, tunnels. The work has to
open in the time a worktree takes, and it can only be that cheap if it
inherits an environment instead of defining one. A thread that spans
several repositories is the ordinary case and it is already covered: the
workspace is multi-repo, so a thread in it gets a worktree per component
on one branch. T3 Code puts the project over the thread and HumanLayer
puts the repository over the session for the same reason.

The thing that made threads look like the outer object was the host
side, where the only workspace was "everything under `~/projects`" and a
thread had to be told which repositories it covered. The fix is to make
the host workspace the stack it should have been: a folder with the
repositories in it and a session named after it. Then the thread covers
the folder and needs no list.

When one change really spans two stacks, open a thread with the same
name in each workspace. Two threads, one name, each with its own branch
and agent. Nothing joins them except the name, and nothing will until
some piece of work needs more than that.

The first slice (done, 2026-10-31) was `eg thread new WORKSPACE NAME`:
the worktrees, the window group, the agent launched with the thread id,
the row in SQLite, and the board grouping rows under it. No event
sourcing and no new protocol. Hosts, folder workspaces, and the blank
screen are the second; owned services and cloned databases the third.

## Gaps to close, in order

0. Done, 2026-10-31: threads open, close, and reconcile; the board groups
   by thread; the panel is the conversation from the transcript; the
   pane mirror is gone. See threads.md. Also done the same day, per
   [hosts-and-workspaces.md](hosts-and-workspaces.md): hosts, workspaces
   as folders with a session, the blank screen with `?` and `q`, and a
   prompt that makes a workspace from a path or URL. Phase 3 is done,
   2026-11-10, per [services.md](services.md): a workspace's `egdir.json`
   names its services, `workspace up` runs them with their Postgres on
   ports from one counter, `thread serve` gives a thread its own copy on a
   cloned database, `t` and `eg tunnel` carry a port to a laptop, `thread
   pr` opens the drafts, and `workspace adopt` moves a stack out of the
   box's `main`, and the conversation folds subagent lines under the
   call that started them.
1. Install egdir on the workspace box, so `fulla-host` runs there.
2. Done. Window state from hooks shows in `egdir status`, in `windows`,
   and on the picker rows, and `claude NAME` installs the same hook
   inside a workspace; the supervisor forwards the waiting events from
   inside a workspace to Fulla.
3. Artifacts as a convention. Research, plan, and review notes live at a
   known path in the workspace, named in the agent's instructions,
   versioned, and exported with the code.
4. Workflow checkpoints. Research, plan, and implement become skills in
   the box's Claude config, with a stop at each phase that reaches Fulla
   or you.
5. The palette covers session `main` as well as workspaces, on the box.
6. Component secrets, so Fulla runs beside Norns in one workspace.
7. Stable HTTPS ingress, OAuth callbacks, and webhooks (see workspaces.md).
8. The atlas ([atlas.md](atlas.md), [ADR 0003](adr/0003-the-model-is-the-core.md)): the model of work surfaces is the core, declared in a git repository and observed per host; everything else is a window into it. Planned 2026-11-11.
9. Moving a thread between hosts, and an agent that decides when. A
   thread is its branch, its conversation, its memory, and its owned
   services; `eg thread move THREAD HOST` carries the first three to
   another host at a turn boundary and starts the services again there.
   Mobile is a client, not a host: reaching a thread from a phone means
   it runs on a host that stays awake. The mover is a supervisor method;
   the manager that calls it when a laptop sleeps or a person moves is
   an agent with the `eg` CLI, likely Fulla. Phase 4, after services.
