# eg: the agent harness

`eg` is one Go binary with three faces: a supervisor that watches tmux, a
CLI, and a keyboard TUI. It manages coding agents as external programs
running in tmux windows. It does not run their model loops, and it does not
own their processes: close the TUI, kill the supervisor, lose your SSH
session, and every agent keeps running where tmux put it.

## What it does

- Lists every agent on the box: each window of tmux session `main` and each
  window inside every managed workspace container.
- Shows each agent's state from its own hooks (working, waiting, idle, done)
  and its process health from tmux (live, exited, gone), kept separate.
- Keeps an attention queue: agents that asked something, failed, or finished
  a turn since you last looked.
- Hands your tmux client to an agent's real pane and brings it back with one
  key, per client.
- Launches and resumes agents from TOML profiles, interrupts them, types into
  them.
- Remembers identities, observations, and events in SQLite, and reconciles
  them against tmux on every start.

## Build, install, run

```
go build -o ~/.local/bin/eg ./cmd/eg     # Go 1.27; pure Go, cross-compiles
eg                                       # the TUI; starts the supervisor if needed
eg ls                                    # the same picture, as text
eg help                                  # every command
```

On a box, `egdir apply` builds it when Go is installed and runs the
supervisor as the `eg-daemon` systemd user service, restarted on every apply
(it is disposable; agents live in tmux). Elsewhere the supervisor starts on
demand from any `eg` command, does only the cheap work (tmux and hook
files) while nobody is connected, and exits by itself after `idle_exit`
(15 minutes) without a client; `eg stop` ends it now, and `eg daemon` runs
one in the foreground. Two starts race to one lock file; the loser exits. The socket is
owner-only under `~/.local/state/egdir/`.

Configuration lives in `~/.config/egdir/eg.toml` (`$EG_CONFIG` overrides).
`examples/eg.toml` lists every key with its default. Errors name the key and
the fix.

## From a laptop

The Mac is the daily driver and the box is the workhorse, so `eg` runs on
both. On the laptop set the box once:

```
go build -o ~/.local/bin/eg ./cmd/eg
mkdir -p ~/.config/egdir && printf '[remote]\nhost = "amackera@10.0.0.143"\n' > ~/.config/egdir/eg.toml
eg
```

`$EG_HOST` overrides the file. In this mode nothing runs locally but the
UI: the supervisor runs on the box (started on demand over ssh), its socket
is forwarded to `~/.local/state/egdir/remote/<host>/eg.sock` through a
shared ssh connection, every command drives it, and entering an agent runs
`ssh -t BOX tmux attach …` in your terminal. The header says `via ssh`.

Coming back: the box's own `prefix g` or `prefix d` works when your terminal
is not inside a laptop tmux. Inside a laptop tmux, the laptop's prefix wins,
so bind it there:

```
bind-key g run-shell "~/.local/bin/eg back"   # ~/.tmux.conf on the laptop
```

On the laptop `eg back` releases the viewer session it last handed out,
which ends the ssh and returns you to the TUI.

The shared ssh master is opened with a pty (so both ends send without
delay) and kept open; keepalives drop it within a minute of the box going
away, and `eg` checks it before use and replaces a stale one on its own. If
one ever wedges, `ssh -O exit -o ControlPath=~/.ssh/egdir-%r@%h:%p HOST`
clears it by hand. When the box moves to the
cloud, only `[remote] host` changes. Workspace ports still come back with
`bin/egdir-remote tunnel NAME`.

## Environments

The list is grouped by environment: this machine, a box, a cloud box, each
with its own supervisor and its own row at the top of its group, folded or
unfolded with Tab or `z`; a digit shows that environment alone and the
same digit again shows all. On a machine, every tmux session is listed: the
configured `main_session` is where projects live and launches go, and each
other session is a workspace of its own, read and typed into the same way.
Selecting the environment's row shows the machine: load,
memory, disk, processes, uptime, containers. Configure them as
`[environments.NAME]` tables (`examples/eg.toml`); without that table,
`[remote] host` is one environment called `box`, and nothing at all is
this machine, `local`. `n` jumps to the next window that needs you.

## The workspace board

Select a workspace's row and the right side becomes its board: a panel
for its agents, one for its shells (editors and other tools sit there
too), and one for its servers, each a row of tabs over the window shown,
with the machine's stats down the right side. Windows that need you come
first in their row. `l` and `h` (or the arrow keys) change the tab in the
focused panel, `J` and `K` move the focus between panels, and a click on a
tab shows that window. `i`, or a click on the window itself, starts
typing into it right there: the panel heading turns into a yellow
`TYPING INTO` banner, the list dims, and the board keeps updating around
it; `ctrl+]` returns. The board captures every window a few times a second
(one capture per workspace per tick, inside the container for a container
workspace) and faster while you type.

## A tmux of its own

tmux's namespace is the server socket. With `socket_name = "eg"` under
`[tmux]`, everything eg opens lives on `tmux -L eg`: plain `tmux ls` does
not show it, `tmux -L eg attach` does, and sessions on the default server
are left alone and unseen. `eg` from a plain terminal goes there itself: it
starts the main session if needed, opens itself in a window named `eg`, and
attaches, so full screen and `eg back` stay on one server. From inside
another tmux server it says so and stops, since nesting servers helps
nobody; `EG_TMUX=no` runs it there anyway. That server is eg's to style:
the status line is off, since eg draws its own header and footer, the mouse
is on, and prefix plus the return key runs `eg back`; a handoff session is
the one place a status line appears, naming the window and the way back.
`style = false` under `[tmux]` leaves the server as your tmux.conf made it.
On the box the default server is eg's, so nothing is set there.

## Managing windows

A workspace's windows are tmux windows, and eg opens, renames, moves and
closes them: `s` opens a shell in the workspace under the cursor, `c` asks
for a name and a profile (claude, codex, or shell) and opens that, `e`
renames, `[` and `]` swap the window with its neighbour, and `D` closes it
after a `y`. The list follows tmux's window order, so a moved window's row
moves with it. The CLI has the same verbs: `eg launch`, `eg rename`, `eg
move` and `eg kill`.

## What else it shows

The header carries the box's cpu (with a sparkline of the last samples),
load, memory, disk for the projects filesystem, process count, and uptime,
refreshed every poll. An environment's row, and the board's stats column,
chart cpu and memory over the last minutes, network in and out, the disk
gauge, disk reads and writes on Linux, and a CPU sparkline per container.
On the box these come from `/proc`; on a Mac from `sysctl`, `vm_stat`,
`top`, and `netstat`. A workspace
row carries its container's CPU and memory from `docker stats`, refreshed
on the slow tick. An agent's block shows its process tree (pid, CPU, RSS,
process count, time up) and, for agents in `main`, its git branch and how
many tracked files it has changed. `eg ls` prints the box line too. A
window counts as running an agent when a profile's command is found among
the processes on its pane's tty, which is how Claude Code's native install,
whose binary is named after its version, is recognised.

## The keyboard

Navigate mode is the overview. The footer shows the common keys; `?` shows
all of them; `:` or `ctrl+p` opens the palette, where every action is listed
by name with its keys, and an action that does not apply says why.

| key            | action                                                   |
|----------------|----------------------------------------------------------|
| `j` `k`        | move (headers are skipped); `g g` `G` top and bottom      |
| `enter`, `i`, or click | interact: type into the agent in the right pane; `ctrl+]` leaves |
| `f`            | full screen: hand this whole terminal to the agent's pane  |
| `'`            | focus the agent you focused last                          |
| `n`            | jump to the next agent that needs you                     |
| `enter`        | on a window: type into it; on a heading: fold everything except the path to it, or unfold everything |
| `tab`, `z`     | fold or unfold this level: the environment or workspace under the cursor (on a window, its workspace) |
| `i`            | type into the window under the cursor, or the one shown in the board's focused panel |
| `h` `l` `J` `K` | on a board: previous or next tab, previous or next panel |
| `s`            | new shell in this workspace (shell, shell2, …)            |
| `c`            | new window in this workspace: `name [claude\|codex\|shell] [dir]` |
| `e`            | rename the window                                          |
| `[` `]`        | move the window up or down in its session                 |
| `D`            | close the window, after a y; a gone window's record is forgotten |
| `A`            | show only agents that need you                            |
| `/`            | filter by workspace, agent, state, directory              |
| `m`            | type a line into the agent                                |
| `x`            | interrupt: send the profile's interrupt key to that pane  |
| `a`            | acknowledge: clear its attention until it reports again   |
| `c` `R` `C`    | launch, resume, new project                               |
| `p` `r`        | toggle the preview pane, refresh from tmux now            |
| `q`            | quit; agents keep running                                 |

Interact mode, `Enter`, `i`, or a click on the right pane, keeps the list and turns
the right pane into the agent's screen: tmux renders the pane (colors and
all, `capture-pane -e`), the TUI shows it at about ten frames a second with
the agent's cursor where tmux says it is, and every key you press is
forwarded to that pane in order (`send-keys`). `ctrl+]` returns to the
list; no agent uses that key. The list keeps one width in every mode, and
the pane is sized to the panel whenever no tmux client is attached to its
session (a container, or a box session nobody is in), so the agent lays
itself out once for the space you see. A session someone is attached to
owns its windows' size, so those keep it and you see the bottom rows,
where the prompt is; the palette's "fit" action resizes anyway. Frames are
pushed only once two consecutive samples agree, so a program's mid-repaint
states never show. There is no
terminal emulator in the middle: tmux is the terminal, the TUI is a window
onto it.

Attach mode, `f`, hands your whole terminal to the agent's real pane
for when you want scrollback, copy mode, or the full width. `prefix g`
comes back to the overview. That binding
lives in the egdir block of `tmux.conf` and runs `eg back '#{client_tty}'`;
when eg is not running it falls back to tmux's last window.

## How the handoff works

tmux has one current window per session, so two clients attached to one
session always look at the same window. eg therefore never moves a shared
session. On focus from inside tmux it creates a private session for your
client, grouped with `main` (same windows, its own current window), selects
the agent's window there, and switches only your client into it. `eg back`
looks your client up by tty, selects your overview window in your private
session, and switches you to it. Two people in the same agent each return
to their own overview; `main` itself never changes. When the TUI exits it
puts your client back in its original session and removes the private one.

A managed workspace runs its own tmux inside a container, with the same
one-current-window-per-session rule. For those, your private host session
gets one window running `docker exec -it CONTAINER sh -c '...'`, which
creates a private session inside the container grouped with `work`, selects
the agent's window there, and attaches to it. Two people in one workspace
therefore do not share a window inside the container either. The host tmux
consumes its own prefix first, so `prefix g` still returns you and removes
both the host wrapper and the inner session; the container's own prefix
needs `prefix prefix`. From an ordinary terminal (no `$TMUX`) eg runs that
`docker exec` in your terminal directly, where `prefix g` (bound inside) or
`prefix d` detaches.

From an ordinary terminal with a local agent, eg creates the grouped
session, execs `tmux attach` to it in your terminal, and `prefix g` (or
`prefix d`) brings you back; the session is removed when you return.

## State and attention

Activity comes from the agent. `egdir-notify`, the Claude Code hook, writes
`events/<window>.json` and now also pushes the same event to the supervisor's
socket, with a half-second limit and silence on failure, so the hook never
slows Claude. The supervisor reads the files too, inside containers as well,
and drops duplicates by (workspace, window, time, event). A late event is
kept as history but never moves an agent backwards.

A hook inside a container has no route to Fulla, so the supervisor forwards
those workspaces' `waiting` reports to `EGDIR_NOTIFY_URL` itself, with the
hook's own body shape and the window named `workspace:window`, once per
event. The URL and secret come from `~/.config/egdir/env`. Main's windows
are not forwarded twice; their hook already does it.

Process health comes from tmux: `live` when pane 0 runs something other than
a shell, `shell` when it sits at a shell prompt (a plain terminal window, or
an agent that exited back to one, which the hook history tells apart),
`exited` when the pane's command ended and the pane was kept, `gone` when
the window is not there. A shell window is usable like an agent: `i` or a
click types into it. A missing window means the session disappeared, not
that work succeeded; eg shows `gone` and `unknown`.

`eg launch` starts the profile with `exec` and `remain-on-exit`, so tmux
reports the agent's own command and a crash leaves its last screen in a dead
pane. `eg resume` restarts it in that pane. (A command started behind a
wrapper shell, as `egdir new` does today, shows up as `bash`.)

An agent's state is only as good as its last report. Agents without fresh
hook evidence show `unknown` (no hook has ever reported for that window) or
`working?` (a report that is older than `stale_after`). `waiting` means the
agent reported it is waiting for input of some kind: a question, a
permission ask, or a dialog such as the first-run theme picker. eg presents
it as needing attention and leaves what kind to the agent's own screen.
Each observation records its source and time. The TUI and `eg ls` mark
`working?` when a working report is older than `stale_after` (an API error
ends a turn without a Stop hook) and `state~` when the state is inferred from
tmux rather than reported. Attention means `waiting` (a question or
permission is open), `failed` (the process left mid-turn), `completed` (a
Stop since you last acknowledged), or `exited`. Focusing or `a` acknowledges
it; a new report raises it again.

## Interrupting

`eg interrupt` sends the profile's interrupt key to the agent's pane and
nothing else: no signal to the shell, the window, or the container. For
Claude Code the key is Escape, checked on the box on 2026-10-30: during a
turn it stops the turn ("Interrupted · What should Claude do instead?"); at
a permission prompt it cancels that tool call and the prompt is gone (a
later "1" is a new message, not an answer); at an idle prompt it does
nothing; at the first-run theme picker it does nothing. Claude Code fires no
Stop hook after a cancelled permission prompt, so eg records its own
observation, `interrupted` with source `eg`, acknowledges the attention, and
lets the agent's next hook report replace it. Profiles for agents that stop
on Ctrl-C set `interrupt = ["C-c"]`.

`eg kill AGENT` closes an agent's window, `eg rename AGENT NAME` renames
it, and `eg move AGENT DELTA` moves it along its session. `eg forget AGENT`
drops the record of an agent whose window is gone; live agents cannot be
forgotten. `eg reset AGENT` discards an agent's recorded
state when an operator knows it is wrong; it shows `unknown` (source `eg`)
until the agent's next report.

## Stale clients

A tty path is reused by the next terminal. When a client vanishes without
the TUI's `client.leave` (a dropped SSH session, a killed terminal) the
supervisor removes its record once no tmux client holds that tty, and kills
private `eg-*` sessions that have had no client for 90 seconds, on the host
and inside containers. A new client that gets the same tty starts from
where it actually is; nothing from the old record is applied to it.

## Protocol

Version 1, newline-delimited JSON over the Unix socket. A request is
`{"v":1,"id":"7","method":"agent.focus","params":{...}}`; the response has
the same id and either `result` or `error: {code, message}`. Codes are
`bad_request`, `not_found`, `unavailable`, `tmux`, `internal`.
`events.subscribe {since}` turns the connection into a stream of
`{"v":1,"event":{"seq":n,"type":"agent.changed",...}}` lines; sequence
numbers step by one, and a `resync` event (or a `since` older than the
server's ring) means "call `state` again". A slow client gets a `resync`
marker, never a stalled supervisor. Methods: `state`, `agent.get`,
`agent.history`, `agent.launch`, `agent.focus`, `focus.release`,
`client.back`, `client.leave`, `agent.interrupt`, `agent.send`,
`agent.peek`, `agent.ack`, `workspace.create`, `event.report`, `reconcile`,
`ping`. Agents are addressed by id, `workspace/name`, or a unique name.

## Tests

```
go test ./...                                   # unit + tmux integration (private -L servers)
python3 -m unittest discover -s tests           # the existing egdir tests, hook included
```

The integration tests start private tmux servers named `eg-test-*`, launch
real processes, interrupt them, restart the supervisor over the same
database, and attach two real clients through `tests/ptyclient.py` to prove
each returns to its own overview. They never touch session `main` on the
default server.

## Limits

- The supervisor puts the hook into every ready workspace container once
  per run, so a Claude started there by any means reports state after its
  next restart.
- Launching inside a managed workspace was exercised with a synthetic
  hook-reporting agent (arguments, working directory, hook reporting, exit,
  resume, supervisor restart). Claude itself is not logged in inside the
  containers yet, so `egdir workspace claude NAME` remains the path for a
  real Claude there.
- Screen matching as a state fallback is not implemented; an agent with no
  hooks shows `unknown` with its process health.
- Reports arriving in the same second with the same event name collapse into
  one.
- Inside a container only the file path reaches the supervisor, and a file
  holds the window's latest event, so events closer together than the
  container poll (6s) are not all recorded; the latest state is.
- The hook records which tmux server it ran on; the supervisor ignores
  events from any server but its own.
