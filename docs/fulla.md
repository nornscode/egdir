# Fulla and egdir

Fulla is the only thing outside the box that knows about it. One piece exists, one is a PR.

## fulla-host (exists)

`box/install.sh` clones nornscode/fulla to `~/.fulla` and runs `fulla-host install --host egdir --tmux-sessions main --shell`. That is Fulla's existing host worker: a tools-only Norns worker that announces the machine to her and serves `egdir_tmux_list`, `egdir_tmux_read`, `egdir_tmux_send`, `egdir_tmux_new`, `egdir_tmux_rename`, `egdir_exec`, and the file tools, under a systemd user service that pulls `main` hourly. Nothing inbound reaches the box and no key leaves the laptop except through `~/.config/egdir/env`.

`egdir_exec egdir status` is her quickest picture. `egdir_exec egdir llms` tells her everything on this page and more.

## Webhook (PR to fulla)

`POST /egdir/hook`, bearer `EGDIR_NOTIFY_SECRET` (a Fly secret on `fulla`), from `box/egdir-notify` on Claude Code `Notification` and `Stop`:

```json
{"host":"egdir","window":"norns","at":"2026-10-27T18:02:11Z","event":"Notification","session_id":"…","cwd":"/home/anson/projects/norns","message":"Claude needs your permission to…","title":null,"notification_type":"permission_prompt","state":"waiting"}
```

`state` is the window's state after the event: `working`, `waiting`, `idle`, or `done`; the hook also records it locally for `egdir status`, on more events than it forwards. Forward to Telegram as one line (window, event, message). `server.py` routes by path; this is one more branch beside `/telegram`. A `Notification` that is a question is the moment to park on `ask_human` and answer it with `egdir_tmux_send` when the owner replies; try Claude Code remote control first.

## Tool guides (PR to fulla)

Exec plus a tool's own agent guide is the universal adapter; Fulla should not get one integration per tool. She keeps a small registry per machine of the tools present and where each one documents itself for agents, and reads the guide before driving a tool she has not used in that session:

| tool | guide |
|---|---|
| egdir | `egdir llms` |
| volund | `volund llms` |
| herdr | `https://herdr.dev/agent-guide.md` |
| gh | `gh help`, `gh <cmd> --help` |
| claude | `claude --help`; headless turns with `claude -p --resume <uuid>` |

The host announce (`hosts.py`) can carry the list, so a machine says what it has when it joins. A new tool is managed the day it is installed, as long as it documents itself. That is the standard egdir holds itself to, and the reason `AGENTS.md` exists.

## What this gives

A Fulla trigger can open a window at 3am (`egdir_exec egdir new ...`) and hand Claude a task. A Claude question while you are away becomes a Telegram message. Her morning brief can read `egdir status` and say what every window did overnight.
