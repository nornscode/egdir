# Direction: the terminal-first HumanLayer

Egdir aims to be what [HumanLayer](https://humanlayer.dev) is, for people
who work in a terminal. A team runs coding agents on its own machines, in
isolated multi-repo workspaces, with sessions it can read, steer, and
review, and with work that keeps running after the laptop closes.
Everything is tmux, conventions, and one CLI. No part of it needs a mouse.

This page says what "best" means. The implementation status and sequence
are in [workspaces.md](workspaces.md). The runtime commands are in
[remote-prototype.md](remote-prototype.md).

## The two references

HumanLayer (October 2026) organizes work as tasks, sessions, artifacts, and
worktrees, synced between a daemon on each host and a desktop, web, and
mobile UI. Its workflow has checkpoints, named Questions, Research, Design,
Structure, Plan, and Implement, with inline design review by humans and
agents before implementation. Its interface is keyboard-driven, with a
command palette. Its motto is "Do not outsource the thinking."

herdr is a tmux-like multiplexer where every pane knows whether its agent
is working, blocked, done, or idle. A sidebar shows the states, hooks
detect them, and a socket API lets agents drive it.

Egdir takes HumanLayer's object model and workflow and herdr's agent
awareness, and keeps real tmux underneath. There is no terminal renderer,
no sidebar process, and no second protocol. If you can drive tmux you can
drive egdir, and so can an agent.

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
4. **Workspaces.** A recipe describes a stack of several repositories with
   a private database, ports, env, and a window each. A workspace is one
   container of that stack on a Linux box, with a stable id, stop and
   start, logs, export of only the agent's changes, and a destroy that
   asks you to type the name.
5. **CLI.** `egdir` on the box and `bin/egdir-remote` from a laptop have
   the same verbs. Fulla drives the box with `egdir_exec`. Nothing is
   reachable only through a UI.
6. **Color schemes.** The picker and palette use the terminal's own colors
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

## Gaps to close, in order

1. Install egdir on the workspace box, so `fulla-host` runs there.
2. Done. Window state from hooks shows in `egdir status`, in `windows`,
   and on the picker rows, and `claude NAME` installs the same hook
   inside a workspace. Still to do: forward events from inside a
   workspace to Fulla.
3. Artifacts as a convention. Research, plan, and review notes live at a
   known path in the workspace, named in the agent's instructions,
   versioned, and exported with the code.
4. Workflow checkpoints. Research, plan, and implement become skills in
   the box's Claude config, with a stop at each phase that reaches Fulla
   or you.
5. The palette covers session `main` as well as workspaces, on the box.
6. Component secrets, so Fulla runs beside Norns in one workspace.
7. Stable HTTPS ingress, OAuth callbacks, and webhooks (see workspaces.md).
