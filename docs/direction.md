# Direction: the terminal-first HumanLayer

Egdir aims to be what [HumanLayer](https://humanlayer.dev) is, for people
who live in a terminal: a place where a team runs coding agents on their
own machines, in isolated multi-repo workspaces, with sessions you can
read, steer, and review, and work that outlives your laptop. Everything is
tmux plus conventions plus one CLI. Nothing is mouse-first.

This page is the reference for what "best" means. The implementation
status and sequence are in [workspaces.md](workspaces.md); the runtime
commands are in [remote-prototype.md](remote-prototype.md).

## The two references

HumanLayer (October 2026) organizes work as tasks, sessions, artifacts, and
worktrees, synced between a daemon on each host and a desktop, web, and
mobile UI. Its workflow is checkpointed: Questions, Research, Design,
Structure, Plan, Implement, with inline design review by humans and agents
before implementation. Its interface is keyboard-driven, with a command
palette. "Do not outsource the thinking."

herdr is a tmux-like multiplexer where every pane knows whether its agent
is working, blocked, done, or idle, shown in a sidebar, with hooks for
detection and a socket API for agents to drive it.

Egdir takes HumanLayer's object model and workflow, and herdr's agent
awareness, and keeps real tmux underneath. No terminal renderer, no
sidebar process, no second protocol. If you can drive tmux you can drive
egdir, and so can an agent.

## Pillars

1. **Keyboard.** One prefix key opens the picker, one opens the command
   palette. Every operation has a key and a CLI form, and the palette
   lists them all. Normal keys pass through to the real session.
2. **Command palette.** `prefix C-p`: type a few letters of any action on
   any workspace or window, Enter runs it. Attach, tunnel, read, message,
   logs, start, stop, create, destroy. It is `bin/egdir-ui --palette`
   today; on an installed box it will cover session `main` too.
3. **Agent control.** An agent is a tmux window. `egdir tail` reads it,
   `egdir send` types into it, hook events say when it stopped or asked a
   question, and `egdir status` shows every window on the box and inside
   every workspace with idle time and last event. Next: a state per window
   (working, waiting, idle, done, gone) derived from hooks and the pane.
4. **Workspaces.** A recipe describes a stack of several repositories with
   a private database, ports, env, and a window each; a workspace is one
   container of it on a Linux box, with a stable id, stop/start, logs,
   export of only the agent's changes, and typed-name destroy.
5. **CLI.** `egdir` on the box and `bin/egdir-remote` from a laptop are
   the same verbs. Fulla drives the box with `egdir_exec`; nothing is
   reachable only through a UI.
6. **Color schemes.** The picker and palette use the terminal's own colors
   and a small set of semantic pairs (ready, stopped, failed, attention).
   Themes are a tmux.conf concern: egdir ships one and respects yours.

## What HumanLayer's code says

Their core went Apache-2.0 on 2026-10-23 (`github.com/humanlayer/humanlayer`).
The parts that matter here are `apps/riptide-claude-code-plugin`, which
mirrors a Claude Code session, and `apps/riptide-rpi-claude-plugin`, the
workflow skills. Read on 2026-10-29; the points egdir should take:

- **Session state is four words plus one flag:** `running`,
  `ready_for_input`, `interrupted`, `failed`, and "needs approval" while
  a permission ask is open. Nothing is guessed from the screen. A turn
  start means running; a turn end means one of the other three by its
  reason (answer, aborted, error). The resting state is *settled*: it is
  not reported until the turn's open tool calls have returned or a short
  timeout passes, because a tool result landing after the turn end would
  read as running again. A long quiet turn re-sends running every few
  minutes so it never looks stuck. If the process that was running dies,
  the session is reported interrupted.
- **Detection is from inside the agent,** through Claude Code hooks: the
  classic ones (SessionStart, UserPromptSubmit, PermissionRequest,
  PostCompact) and, from Claude Code 2.1.287, a plugin "mod" that sees
  turns and tool calls and can submit prompts, abort a turn, and answer
  permission asks. Content is mirrored by reading the transcript JSONL
  from saved byte offsets, subagent files included.
- **Steering is the user's own prompt.** A message from the web runs as if
  typed; a stop aborts the turn; an approval can be answered on either
  side and the first answer wins. That is `egdir send` with a state file.
- **Artifacts are a folder convention.** `.humanlayer/tasks/<slug>` in the
  worktree links to the task's files; the system prompt names it; files
  written there sync. The task diff is the working tree against HEAD at
  the first prompt, with `.env` and the task folder excluded.
- **The workflow is skills.** `create-research`, `create-plan`,
  `implement-plan`, `iterate-*` for each artifact, `review-artifact-
  comments`, `setup-worktree`. Checkpoints are where one skill ends.

For egdir this fixes the design of window state (gap 2 below): keep the
`$STATE/events/<window>.json` file the hook already writes, add a `state`
field set by UserPromptSubmit (working), Stop (idle), Notification and
PermissionRequest (waiting), SessionEnd (done), and let `egdir status`
mark a window whose pane no longer runs an agent as gone. The same hook
runs inside a workspace container and the runtime reads its files, so
`workspace:window` rows carry the same state. The box's Claude Code is
2.1.185; mods need 2.1.287, so hooks alone until the box updates.

## Gaps to close, in order

1. Install egdir on the workspace box so `fulla-host` is in the loop.
2. Done: window state (working, waiting, idle, done; shell when no
   agent runs) from hooks, in `egdir status`, `windows`, and the picker
   rows, with the same hook installed inside workspaces by `claude NAME`.
   Still to do: forward events from inside a workspace to Fulla.
3. Artifacts as a convention: research, plan, and review notes at a known
   path in the workspace, named in the agent's instructions, versioned,
   exported with the code.
4. Workflow checkpoints: research, plan, implement as skills in the box's
   Claude config, with a stop at each phase that reaches Fulla or you.
5. Palette over session `main` as well as workspaces, on the box.
6. Component secrets, so Fulla runs beside Norns in one workspace.
7. Stable HTTPS ingress, OAuth callbacks, webhooks (see workspaces.md).
