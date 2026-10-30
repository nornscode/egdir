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

## Gaps to close, in order

1. Install egdir on the workspace box so `fulla-host` is in the loop.
2. Hook events from inside workspaces; window state in `egdir status`
   and in the picker rows.
3. Artifacts as a convention: research, plan, and review notes at a known
   path in the workspace, versioned, exported with the code.
4. Workflow checkpoints: research, plan, implement as skills in the box's
   Claude config, with a stop at each phase that reaches Fulla or you.
5. Palette over session `main` as well as workspaces, on the box.
6. Component secrets, so Fulla runs beside Norns in one workspace.
7. Stable HTTPS ingress, OAuth callbacks, webhooks (see workspaces.md).
