# eg: the agent harness

`eg` is one Go binary with three faces: a supervisor that watches tmux, a
CLI, and a keyboard TUI. It manages coding agents as external programs
running in tmux windows. It does not run their model loops, and it does not
own their processes: close the TUI, kill the supervisor, lose your SSH
session, and every agent keeps running where tmux put it.

## What it does

- Lists every workspace on every host, the threads in each, and the
  windows under them: tmux sessions on a host, and the sessions inside
  managed workspace containers.
- Shows each agent's state from its own hooks (working, waiting, idle, done)
  and its process health from tmux (live, exited, gone), kept separate.
- Keeps two queues: agents that asked something, failed, or finished a
  turn since you last looked; and threads in review, whose agent stopped
  with a diff that moved since you last reviewed it.
- Hands your tmux client to an agent's real pane and brings it back with one
  key, per client.
- Is a desk inside tmux: the agents you are working with sit beside it as
  real panes, pulled in and released with a key, laid out by tmux
  ([desk.md](desk.md)).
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
(15 minutes) without a client; `eg stop` ends this machine's now (a box's
is a systemd service, which refuses it), and `eg daemon` runs
one in the foreground. Two starts race to one lock file; the loser exits. The socket is
owner-only under `~/.local/state/egdir/`.

Configuration lives in `~/.config/egdir/eg.toml` (`$EG_CONFIG` overrides).
`examples/eg.toml` lists every key with its default. Errors name the key and
the fix. A profile may name its models, `models = ["claude-opus-5-5",
"claude-fable-5-2", "claude-sonnet-5-5", "claude-haiku-5-5"]`, the first its default: the launcher offers them after
the profile, and the agent starts with `--model`. A profile without models,
as every config before them, asks for none and passes none; the shipped
`claude` profile names these two.

## From a laptop

The Mac is the daily driver and the box is the workhorse, so `eg` runs on
both. On the laptop set the box once:

```
go build -o ~/.local/bin/eg ./cmd/eg
mkdir -p ~/.config/egdir && printf '[hosts.box]\nssh = "amackera@10.0.0.143"\nsession = "main"\n' > ~/.config/egdir/eg.toml
eg
```

The box's supervisor starts on demand over ssh, its socket is forwarded to
`~/.local/state/egdir/remote/<host>/eg.sock` through a shared ssh
connection, and entering one of its agents runs `ssh -t BOX tmux attach …`
in your terminal. Its heading says `via ssh`. CLI commands talk to this
machine unless `$EG_HOST=box` (or `[defaults] host = "box"`) says
otherwise; `$EG_HOST` may also be a `user@host` that is not in the file.

Coming back: the box's own `prefix g` or `prefix d` works when your terminal
is not inside a laptop tmux. Inside a laptop tmux, the laptop's prefix wins,
so bind it there:

```
bind-key g run-shell "~/.local/bin/eg back"   # ~/.tmux.conf on the laptop
```

`eg back` needs no supervisor for this. The ssh is the TUI's own child,
recorded by pid under the tmux client it runs for
(`~/.local/state/egdir/attach/`), so `eg back` ends it with a signal and
the terminal is the TUI's again; the TUI then releases the box's viewer
session. On a desk, `eg back` selects eg's pane with plain tmux. Only
when neither applies does it ask the supervisor.

The shared ssh master is opened with a pty (so both ends send without
delay) and kept open; keepalives drop it within a minute of the box going
away, and `eg` checks it before use and replaces a stale one on its own. If
one ever wedges, `ssh -O exit -o ControlPath=~/.ssh/egdir-%r@%h:%p HOST`
clears it by hand. A service's port comes here with `t` or `eg tunnel`
([Services](#services)); a managed workspace's with `bin/egdir-remote
tunnel NAME`.

## Hosts

A host is a machine: this one, or a box. Each has its own
supervisor and its own row at the top of its group, folded or unfolded
with Tab or `z`; a digit shows that host alone and the same digit again
shows all. On a host, every tmux session is a workspace: a folder of
repositories side by side with a `threads/` directory next to them, and a
session of the folder's name. New ones go under `[paths] work`
(`~/work`). The box's configured `session` keeps the id `main` at
`~/projects`, one window per repository, as it always was; a laptop
leaves `session` out.
Configure hosts as `[hosts.NAME]` tables (`examples/eg.toml`): `ssh` is
how a box is reached and is left out for this machine. Without the table
there is one host, this machine, `local`. `n` jumps to the next window
that needs you. A box that is turned off is `eg host off NAME` (or
`host.power` in the palette): eg stops dialing it and neither lists it
nor warns that it is unreachable, until `eg host on NAME`; `eg host`
lists which are off. The choice is kept beside the socket, not in
`eg.toml`.

Upgrading from before 2026-10-31: `[environments.NAME]` is now
`[hosts.NAME]` and its `host =` is `ssh =`; `[remote] host` is
`[hosts.box] ssh =`; `$EG_ENV` is `$EG_HOST`; `[keys] env.toggle` is
`host.toggle`. The old spellings still load, each with one line on
stderr saying what to rename. The CLI now defaults to this machine where
it used to default to the box. `eg new` makes a workspace, not a
repository window under `main`; `eg thread new -p` is `-r`. For a blank
start on a laptop, drop `session` from its `[hosts.local]` and kill the
old `main` session on `tmux -L eg`; the threads under `~/threads` keep
working, and new ones go under their workspace's folder.

## The list and threads

`eg` opens as one line: a footer that says `?` and `q`. Nothing is listed
because nothing exists yet, and the keys are on the list from the start;
there is no prompt line. Everything that makes something opens the
launcher ([Making things, in order](#making-things-in-order)) and starts
only once its last step is answered: `workspace.new` in the palette (`:`
or `ctrl+p`) makes a workspace, `t` a thread in the workspace it asks for
(the selected card's first), and `thread.launch`, or Enter on a thread
with a shell and no agent, an agent in it. Text for an agent is typed in
its own pane: Enter puts the keys there.

The list is threads as cards, in four groups: needs you, working, idle,
and settled, which is folded behind its count until Enter opens it. A
thread is settled only when you settle it (`x`, or `eg thread settle`):
its windows close and its services stop, and its worktrees stay to read,
review, and push; `thread.resume`, or an agent run in it, wakes it. An
idle thread is one you still owe a prompt or a settle. A window
outside any thread is a row of its own only while it needs you or works.
A card's windows and its own services are in the panel at the right of
the desk; `l` moves the cursor into it and `h` back. A workspace has no
row: `t` asks for one, and the palette starts, stops (`workspace.stop`,
after a `y`), and forgets (`workspace.rm`) the selected card's. Enter on a
thread of a stopped workspace starts the workspace and resumes that
thread's agents in one step (`thread.resume`). Nothing eg does deletes a
folder. Archived threads are not shown.

The column is read a hundred times a day, so it carries only what changes
what you do next:

- The header is what needs you, "1 needs you · 1 to review", and is not
  there when nothing does: no agent or window counts, no clock. A filter
  adds itself to it while it is on.
- A card is the thread's workspace, its state and age, its name, its
  branch with the lines it moved against main, and a mark per window. A
  waiting thread says what it waits on.
- Gone windows are not listed at all; `eg ls -a` lists them and `eg
  forget` drops them.

eg's pane holds the list and the footer, and nothing else. There is no
second way to look at an agent: Enter on one pulls its real pane beside
eg on the desk and puts the keys in it ([The desk](#the-desk)). A
conversation is read in a shell with `eg log AGENT` or `eg thread log
THREAD`, one line per entry, a subagent's lines folded under the call
that started it as one line with its name and a count (`▸ Explore · 14
entries`); `-a` prints them there instead.

An error takes no room on screen: the footer shows a red `! 2 errors`
until `!` or `m` (`view.messages`) opens the list of the last twenty
errors and flashes, newest first, with their times. An action that does
not apply says why the same way. A success is a toast over the foot of
the list, an accent bar beside its text wrapped to the pane, gone after
six seconds.

While the selected agent has an ask open, a card sits above the footer. A
permission ask shows the tool, its argument, and the answers: `1` allow,
`2` allow always, `3` deny, or `y` and `n`, each sent to the pane with
`agent.send`. Any other ask (a question with options, a dialog) is one line
with its message and "enter to answer in the pane"; Enter pulls the pane
onto the desk with the keys, and the card clears with the agent's next
report.

## Services

A workspace's folder may carry `egdir.json`, its recipe, in the schema of
`runtime/recipes/*.json`: `components` with `source`, `setup`, `run`,
`port`, `ready`, and `env`, and the `databases` they share. `eg workspace
new` writes a skeleton naming each repository with no `run`; a component
with a `run` is a service. A workspace without the file works as before; a
bad one is a single error naming the key. The file is the workspace's and
belongs to no repository. [services.md](services.md) is the plan and the
reasons.

- `eg workspace up NAME [COMPONENT...]` runs each service (or the ones
  named) in a window of the workspace's session named after it, after its
  `setup`, and waits for `ready` (`--wait`). `PORT` comes from one counter
  per host starting at `[ports] base` (4000); the recipe's `port` is taken
  when free. `env` fills `${NAME}` from `~/.config/egdir/env` on that host
  (the managed runtime reads the box's copy for a container) and
  `${DB_URL_<db>}`, `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD` from
  the workspace's Postgres; the values reach the process and nothing
  else. The Postgres is a container `egdir-ws-NAME-db` with the runtime's
  image and label on a named volume, or, with `[defaults] postgres` set,
  that server with the databases named `NAME_<db>`. After setup each
  database gets a `<db>_template`, the state threads clone from.
- `eg workspace down NAME [COMPONENT...]` stops them; with none named it
  stops the Postgres too, unless a thread's copy still runs on it. `eg
  workspace stop` stops services and Postgres with the session; `start`
  brings back the session only. `rm` removes the container and keeps the
  volume, and prints the `docker volume rm` that would drop it.
- `eg workspace snapshot NAME` refreshes each `<db>_template` from the live
  database: the workspace's own services stop (keeping their ports),
  connections left are ended, the copy is made beside the old template and
  renamed over it, and the services come back without setup. Threads'
  copies keep running on their clones.
- `eg thread serve THREAD [COMPONENT...]` gives a thread its own copy: the
  component's `run`, not its `setup`, in the thread's worktree, in a window
  `THREAD-COMPONENT`, on its own port, with each database its env names
  cloned as `<db>_<thread>` from the template (63 characters at most). With
  none named it serves every service the thread has a worktree for. A
  clone that exists is kept, so serving again keeps the thread's data.
  Otherwise a thread borrows the workspace's services. `eg thread settle`
  stops its copies and keeps the clones; `eg thread archive`, or the
  thread's directory vanishing, stops them and drops exactly the clones it
  made.
- `eg thread pr THREAD` pushes the branch in each repository the thread
  changed and opens one draft pull request there with `gh`, titled after
  the thread, the agent's last message as the body, against the default
  branch. Run again, it pushes and keeps the URL. The URLs are on the
  thread, `↗` on its row. `egdir workspace export --thread` stays the
  patch form.
- `eg tunnel WORKSPACE/COMPONENT` (or `WORKSPACE/PORT`, or `THREAD` for
  every copy the thread owns) runs `ssh -L` from the configured host to a
  port here, the same one when free, until ctrl-c.
- `eg workspace adopt NAME REPO...` makes a workspace from checkouts that
  exist on the host and clones nothing: a bare REPO is one under its
  `[paths] projects` (the box's `~/projects`), a path is one on the host.
  `main`'s windows stay where they are; new work on the stack is a thread
  in the new workspace.

A running service is a row under its workspace, or under its thread when
the thread owns it: `⇄ name :port` and `●` ready, `○` not yet, `✗` answered
once and stopped, which makes the thread `failed`. Enter attaches to its
window, which is its log. `t` tunnels it from a laptop and shows `⇢:local`
on the row; `t` again, or quitting eg, closes it. `workspace.up`,
`workspace.down`, `workspace.snapshot`, `thread.serve`, and `thread.pr` are
in the palette with no key.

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
closes them: `shell.new`, in the palette, opens a shell named `shell`, asking nothing, in
the selected thread's worktree or else the selected workspace's folder
(`shell2` when the name is taken; in a thread, `<thread>/shell-2`
beside the thread's own), `e` renames, `[` and `]` swap the
window with its neighbour, and `D` closes it after a `y`. `s` on a
thread is its own shell, one window `<thread>/shell` in its first worktree,
the same one `t` opens: opened when it is missing, pulled onto the desk
with the keys every time, so the tests you run before shipping run beside
the agent. When the thread owns services (`eg thread serve`) the shell
starts with what they were given: `PORT_<COMPONENT>` for each, `PORT`
when there is one, the `DB_*` settings, `DB_URL_<db>` for each clone, and
the components' own env. A shell opened before the services keeps the
environment it had. Agents come only from threads: `thread.launch` on one, or
Enter on one with no agent (Making things, in order, below); `eg launch NAME -w main` is
the one way to open an agent outside a thread, on the box's `main`. The
list keeps the order windows were made in, so `[` and `]` move a window
in its tmux session and not its row. The CLI has the same verbs: `eg launch`, `eg rename`, `eg
move` and `eg kill`.

## What else it shows

A window counts as running an agent when a profile's command is found among
the processes on its pane's tty, which is how Claude Code's native install,
whose binary is named after its version, is recognised. A window whose
profile has no command (a shell, an editor) is a shell to eg: its row has
no state, and Enter pulls its pane like an agent's.

## The keyboard

Navigate mode is the overview. The footer names `?` and `q`, and up to
three keys that matter for the selected row, chosen as help chooses:
the action applies now and that key reaches it here, on one line at 48
columns; a fresh flash takes their room, and while the footer asks
something they are not named. `?` shows the keys that apply, in a
tmux popup centred over eg's window as wide as the terminal allows (eg's
own pager: `j` `k` and space scroll, `q` or `esc` close; drawn in eg's
pane under `EG_TMUX=no` or where the popup cannot open). `:` or `ctrl+p`
opens the palette in the same popup, with the same fallback: the filter
line on top, the matches below, up and down to move, Enter runs, `esc`
closes. Blank it lists what applies, as help does; typing finds every
action by name or id, and one that does not apply says why. A key that
waits for a second one (`g`, for `g g`) shows in the footer what may
follow it and what each does.

The keys are few: Enter goes into a pane (Esc there interrupts an
agent), the desk follows the cursor, and everything else is in the
palette by its id, where `[keys]` in eg.toml can bind it.

| key            | action                                                   |
|----------------|----------------------------------------------------------|
| `j` `k`        | move (headers are skipped); `g g` `G` top and bottom; `ctrl+d` `ctrl+u` a page |
| `enter`        | on an agent, a shell, or a thread with an agent, put the keys in its real pane on the desk, pulled first if the cursor's rest has not brought it yet (attach where it cannot be pulled: outside tmux, or inside this machine's container); on a thread with no window, resume it; on a planned thread, start it; on a service row, attach to its window, which is its log; on a stopped workspace, start it; on any other heading, fold or unfold |
| `n`            | next thread that needs you, then next window outside a thread; inside tmux its pane comes onto the desk; threads in review are `r`'s |
| `r`            | next thread in review: inside tmux its agent comes onto the desk and its diff opens beside it |
| `d`            | the thread's diff in a pane on the desk, since you last reviewed it; `thread.comment` and `thread.hold` are in the palette |
| `x`            | settle the thread, after a y that names it: its windows close and its services stop, its worktrees stay; on a settled thread, archive it: its worktrees go, its branch stays |
| `1` `2` `3`, `y` `n` | answer an open permission ask (shown above the footer); `y` and `n` only while one is open |
| `tab`, `z`     | fold or unfold this level: the host, workspace, or thread under the cursor (on a window, what holds it) |
| `t`            | a new thread, in the launcher: prompt first, then workspace (the selected thread's first; one alone is not asked), then model; the name comes from the prompt: worktrees and the agent |
| `s`            | the thread's shell, `<thread>/shell` in its first worktree, onto the desk with the keys in it; opened first when it has none, with the ports and database URLs of the services the thread owns (`thread.shell`, `eg thread shell THREAD`); into the drawer's live shell when that shows it |
| `/`            | filter by workspace, thread, agent, state, directory      |
| `\|` `_`       | open or fold the panel (folded at first); fold or open the drawer, the thread's live shell under the stage |
| `l` `h`        | into the panel and back                                   |
| `:` `ctrl+p`, `?` | the palette; help                                     |
| `q`            | quit; agents keep running. From a terminal eg opened its tmux in, quitting also leaves that tmux, so you are back where you started; a client attached by hand stays |

In the palette only: `agent.focus` (attach: hand this whole terminal to
the agent's pane; on the desk, zoom it), `agent.last`, `agent.interrupt`,
`agent.ack`, `desk.pull` and `desk.release` (pin a pane on the desk so it
stays through selection changes and Enter, and give it back),
`agent.resume`, `thread.launch` (a new agent in the thread, in the
launcher), `workspace.new` (in the launcher: its name, then its
repositories), `window.close`, `window.rename`, `window.move_up` and
`window.move_down`, `view.column` (fold eg's pane to a column),
`service.tunnel` (on a service or listener row on a box, tunnel its port
here, and again closes it), `open.dir`, `view.refresh`, and every
`workspace.*`, `thread.resume`, `thread.serve`, `thread.pr`, and
`view.attention`.

There is no pane mirror, no conversation panel, and the supervisor has
no screen stream: an agent is its own pane, on the desk or attached. The
input box, its menus, and `AskUserQuestion`'s options are answered there. Settling or archiving a thread from the TUI asks first, naming the
thread, and runs `thread.settle` or `thread.archive`. A yes-or-no question
(settle, archive, close, stop, forget) opens in
a small popup over the desk, `y` or `n`, and on the footer line where no
popup can open.

Attach mode, `f`, hands your whole terminal to the agent's real pane
for when you want scrollback, copy mode, or the full width. `prefix g`
comes back to eg. That binding
lives in the egdir block of `tmux.conf` and runs `eg back '#{client_tty}'`;
when eg is not running it falls back to tmux's last window.

## The desk

Inside tmux, eg's window is a desk ([desk.md](desk.md) has the plan and
the reasoning). The pane of what the cursor is on comes into the window
beside eg with `join-pane`, and `break-pane` gives it back.
The pane keeps its id, so its hooks keep reporting, and two pane options
(`@eg_home`, `@eg_name`) remember the session and window name it returns
to. eg's window always holds two panes: eg at `[tmux] desk_width` (48
columns) on the left, and the stage on the right, so nothing moves when
a pane comes or goes. With nothing on the desk the stage is a blank
placeholder, `eg stage`, which draws nothing, takes no keys, and is
marked `@eg_stage` so the list never shows it. A pull swaps the pane into
the stage's place and size and the placeholder goes; a pinned pane and
a following one stack in the stage's column and are spread evenly; the
last pane to leave, by release, kill, `desk.clear`, or its pager or ssh
ending, leaves the placeholder where it was. eg's width is the same
before the first pull and after the last release. From a plain terminal
eg's window opens with the stage already beside it; inside a window of
its own eg makes the stage on its first draw; a window it shares with
panes it did not make stays as it is, and pulls there split beside eg as
before. Quitting eg takes the placeholder with it, a placeholder whose eg
died goes at the supervisor's next poll, and one closed by hand comes
back then. After that the layout is yours: prefix and arrows, the mouse,
zoom, any tmux layout. eg never reapplies one. `w` folds eg's own pane
to a column as wide as the list's names (24 columns at least,
`desk_width` at most) and back to the width it had, with `resize-pane`,
and the stage takes what eg gives up; the choice is kept in `tui.json`
beside the socket.

Each pulled pane shows its name and state along its top border
(`norns  waiting !`), written by the supervisor as the agent reports.
`enter` on a shell or a question puts the keys in the pane; `prefix g`
brings them back to eg's pane, unzooming first if `f` zoomed.

The desk follows the selection. When the cursor rests on an agent or a
shell for 100 ms, its pane takes the place and size of the unpinned pane
beside eg and the keys stay in eg: the one that was following becomes
the stage for a moment, in place, and the new one swaps into it, so only
the pane's content changes and the stage's column and any pins keep
their shape. A thread's row follows to its agent. A rest on a row with
nothing to show, a workspace, a host, or a folded thread, sends the
following pane back and brings the placeholder, so moving away from a
thread empties the stage; a pinned pane stays and fills the column. A
fold line, `▸ 2 shells` or `▸ 6 listening`, is passed over: the desk
keeps what it has, and Enter unfolds it. Only
a key or a click starts this, so holding `j` moves nothing, and neither
does a list that rearranges under a resting cursor. A pane that follows
acknowledges nothing, so passing a waiting agent leaves it for `n`. A
released window goes back to its place in its session, so the rows stay
where they are. `enter`
then only moves the keys to the pane already there. `p` pins: a pinned
pane stays through selection changes and `enter`, until `P` or
`desk.clear`. A diff pane is not following and stays until its pager
quits. The bar at a row's left says which: `▌` pinned, `▏` following,
`┆` still coming.

A session is never left empty: pulling the only pane of a session's only
window first opens a window named `eg-hold` there, which eg ignores and
closes once the agent is back. Agents inside this machine's containers
cannot be pulled; `f` attaches to them as before.

A box's agent or shell pulls too, from a laptop running eg inside tmux:
the box hands out a viewer session as it does for `f`, and this
machine's supervisor opens a pane on the desk running the same `ssh -t
BOX tmux attach …`, marked `@eg_remote` with the host, the agent's id,
and the viewer. So entering something on the box no longer takes the
whole screen. It follows the cursor the same way, marked as coming for
the second the attach takes; a cursor that moves on calls it off, or
closes the pane if it was already opening. `P` closes the pane and the box drops its viewer; an ssh
that ends by itself closes its pane, and eg releases the viewer at its
next look (`desk.list`). Its border names it and its host. `prefix g`
inside it is the laptop's tmux, so it returns to eg's pane as on any
desk. Quitting eg releases every pane on its
desk, and the supervisor releases the panes of a desk whose eg died. The
CLI has the same verbs: `eg desk pull AGENT`, `eg desk release AGENT`,
`eg desk clear`, run from any pane of the desk's window.

A thread is in review when its agent has stopped, its diff against main
is not empty, and the diff moved since you last reviewed it, or when you
held it there. The supervisor reads each repository's tree after a Stop,
uncommitted and untracked files included, through a throwaway index, so
the worktree's own index is never touched. Its row says `review` (or
`held:` and the note), and the header counts it apart from what needs
you. `r` moves to the next one, pulls its agent, and opens its diff; `d`
opens the diff of the selected thread. The diff pane is a real pane on
the desk running `[defaults] pager` (delta when installed, else `less
-R`), every repository's paths under its name, from the review mark when
there is one; quitting the pager closes it, and leaving the desk closes
it too. A line typed to a thread in review is a comment: `demo/store.go:42
keep the old name` reaches the agent as `Review comment on
demo/store.go:42: keep the old name`, and the diff you saw becomes the
review mark. `:hold NOTE` keeps the thread in review with the note and
marks the diff seen; `:comment TEXT` comments from any row of the thread.
`eg thread diff THREAD [--full]`, `eg thread comment THREAD [FILE:LINE]
TEXT`, `eg thread hold THREAD [NOTE]`, and `eg desk diff THREAD` are the
same from a shell, and `eg attention` lists the review queue under the
other.

A planned thread is a name and a prompt and nothing else yet: no
worktrees, no branch, no agent. `eg thread new NAME -m TEXT --later`
plans one from a shell. Its card says planned, and
Enter on it (`thread.start`, or `eg thread start THREAD`) opens it as
`thread new` would, with the repositories and profile it recorded. So
five can be written in the morning and started at the pace you can
review them. Archiving a planned thread drops it.

### Making things, in order

Every act of making opens the launcher, a popup centred over eg's window
as the palette is (in eg's pane, one question at a time, where no popup
can open). It asks its steps one after another, the answers so far along
its top: Enter answers a step and goes on, `esc` goes back one keeping
what was answered, and `esc` on the first closes it with nothing made. A
list narrows as you type and offers the default first; a list with one
choice answers itself and is not shown. Nothing typed as a name is ever
sent to an agent: only the step called first message is.

`workspace.new` makes a workspace in two steps: its name, then its repositories, git
URLs to clone and paths of checkouts to link in, space separated (Enter
alone leaves it empty); its folder is `<[paths] work>/<name>`, and `eg
workspace new --dir` picks another. `t` starts with a required prompt. Enter advances to the workspace
(the selected card's first; one alone is not asked), then a single model
picker showing each configured agent profile and its models, default first.
On `main` it also asks which repositories before the model. Choosing the
model creates the thread and starts its agent with the prompt in the first
worktree. Its branch and thread name come from the first three meaningful
words of the prompt, skipping common filler words and adding a numeric
suffix when the name is already in use. Naming runs locally without a
separate model call. An empty prompt makes no thread. `eg thread new NAME` alone opens one
shell window, `<thread>/shell`, and no agent; with `-m TEXT` (or
`--profile`) it opens the agent with that brief instead.
`thread.launch` on a thread launches an agent in its first worktree in
three steps: its profile, from those configured that run an agent (the
default first; with one it is not asked); its model, from the profile's
`models` with its default first, passed to the agent as `--model` (a
profile without models asks none and passes none); and an optional first
message, which, left empty, starts the agent with no prompt. Enter on a
thread with a shell and no agent opens the same steps. `eg launch THREAD [-p PROFILE] [-m MODEL] [-- TEXT]` is the
same, `-m` reaching the agent as `--model` before the text (without it
none is passed, and the agent's own default holds). A
window in a thread is named for what it is, `<thread>/<profile>`:
`desk-K/claude`, a second `desk-K/claude-2`, a Codex beside them
`desk-K/codex`, the shell `desk-K/shell`. The part before the slash keeps
the name unique in the session; under its thread the row reads the part
after it, `claude`, `claude 2`, `shell`. tmux's window list, `eg ls`,
`eg thread show`, and `egdir status` all say the full name, and a ref is
the same shape: `desk-K/claude`, or `WORKSPACE/desk-K/claude`. A thread's
name alone still reaches its agent while it has just one. The hook file
is named for the window with `/` written `%2F` (and `%` as `%25`), so
`desk-K%2Fclaude.json` and `.beat`. A thread opened before this keeps its
windows' old names, `<thread>`, `<thread>-2`, `<thread>-sh`, until it is
reopened, and they still resolve; the box's `main` keeps naming a window
after its repository.
A thread with several agents lists each under it, its state is the worst
of them, `thread.resume` brings back every agent that had a session (or,
with none, its shell), and close ends them all. Off `main`,
`agent.launch` refuses an agent outside a thread and says how to open
one; a shell opens anywhere.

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
kept as history but never moves an agent backwards. `PostToolUse` is a
heartbeat, not an event: the hook writes the time to `events/<window>.beat`,
the supervisor reads it on the same poll, and it counts as a hook event for
the stuck rule below and nowhere else. It leaves no event row, state,
attention, line in `eg log`, or notification to Fulla.

Subagents (Claude Code's `Agent` tool) are counted, not listed. The hook
listens to `SubagentStart` and `SubagentStop`, and an event that carries an
`agent_id` belongs to that child: it is history and a count, and never
moves its agent, with one exception. A child that asks for permission
shows its prompt in the agent's own TUI, so its `PermissionRequest` makes
the agent `waiting`, with the tool the child wants. A child's tool call is
its agent's heartbeat. A `Stop` whose `background_tasks` lists a running
subagent leaves the agent `working` and raises no attention, since the turn
is not over: the child hands back as a new prompt, and the `Stop` after
that has an empty list. `eg ls` and the TUI say `working · 2 sub`; `egdir
status` says `working`. Background shells are in the same list, counted
apart (`eg show`), and never hold the agent: a subagent hands back, a dev
server may never end. The hook keeps the count in the window's state file
(`subagents`, `subagents_failed`, `shells`) from `Stop`'s list, which is
the truth about what still runs, and from the starts and stops between.
Claude Code's own prompt-suggestion helper, a `SubagentStop` with
`agent_type` `""`, is ignored. None of these fields is promised by Claude
Code: a payload without them is read as before, and `eg hooks` and `egdir
doctor` print the version the payloads were checked against (2.1.340) and
the one installed.

A turn that dies on an API error fires `StopFailure` and no `Stop`. The
agent is `failed` at that moment, with the error value and the message as
its reason ("server_error: API Error: 529 Overloaded…"), and raises
attention. A child's `StopFailure` fails only the child: the agent carries
on, nothing is raised, and the count says it until the turn is over
(`working · 2 sub, 1 failed`). For an agent whose settings lack the hook,
the supervisor's transcript tailer does the same from the session file: an
`isApiErrorMessage` entry that is the last thing a working agent wrote
fails it, with source `transcript`. Subagent and failure reporting are
Claude Code's for now; Codex keeps the four states it had.

rude reports through the same hook. `eg hooks`, on a machine with
`~/.rude`, installs `~/.rude/egdir.ts`, an extension that hands
`egdir-notify` a Claude-shaped event when a session starts, a prompt goes
in, a turn ends, a tool runs (the heartbeat), and rude exits; it writes an
`init.ts` that loads it where there is none or only the empty one, and
otherwise names the line to add. rude never asks before a tool runs, so it
is never `waiting`. Its profile is not shipped; `examples/eg.toml` has it.

Codex reports through the same hook too: it sends Claude Code's events in
Claude Code's shape, without Notification, so a Codex window is `waiting`
only at a PermissionRequest. The profile runs `codex --no-daemon`: Codex
otherwise runs its turns and hooks in a shared background server that has
the environment of whichever pane started it, so the hook could not name
its window. `eg hooks`, on a machine with `~/.codex` (or
`$CODEX_HOME`), adds `egdir-notify` to its `hooks.json` and records each
entry as trusted in `config.toml` (`[hooks.state."<file>:<event>:<i>:<j>"]
trusted_hash`, Codex's hash of the entry), so Codex runs it without the
startup review that would hold an agent launched with a brief. Only eg's
entries are trusted; a state the user set is kept, and if Codex changes
its hash it asks once, as it would have. Launching Codex in a thread also
appends `[projects."<worktree>"] trust_level = "trusted"` to `config.toml`
unless the folder has a table already, for the same reason Claude Code's
trust is written. `egdir apply` runs `eg hooks` where Codex or rude is used.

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
Each observation records its source and time. `eg ls` marks
`working?` when a working report is older than `stale_after`, and
`state~` when the state is inferred from tmux rather than reported. A
crash or a hang ends a turn with no hook at all, so the agent's last word
stays "working": a live agent working with no hook event for
`[supervisor] stuck_after` (20 minutes; `0s` turns it off) becomes
`failed`, with "no event for 20m" as its message and a `stuck` event in its
history, and its next event, whatever it is, replaces that. The clock, and
the `working?` mark, pause while the agent's last `Stop` listed a running
subagent, since a child inside a long tool call sends nothing; they start
again when that count changes. Attention
means `waiting` (a question or permission is open), `failed` (the process
left mid-turn, the turn died on an API error, or the agent is stuck),
`completed` (a Stop that ended the turn since you last
acknowledged), or `exited`. Focusing or `a` acknowledges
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
marker, never a stalled supervisor. Event types are `agent.changed`,
`agent.removed`, `workspace.changed` (the workspace with its folder as
`location` and `running`), `workspace.removed`, `thread.changed`,
`thread.removed`, `transcript` (new entries of one agent's conversation, for a client that read it),
`extras`, and `resync`. Methods: `state`, `agent.get`, `agent.history`,
`agent.launch`, `agent.focus` (an agent, or `{workspace, window}` for a service's window), `desk.pull`, `desk.release`,
`desk.clear`, `desk.list` (the box agents on the caller's desk), `focus.release`, `client.back`,
`client.leave`, `agent.interrupt`, `agent.send`, `agent.peek`, `agent.ack`,
`agent.reset`, `agent.forget`, `window.kill`, `window.rename`,
`window.move`, `workspace.new {name, dir, repos}`, `workspace.start`,
`workspace.stop`, `workspace.rm` (each `{workspace}`; `rm` answers with
the kept `volume`), `workspace.up`,
`workspace.down`, `workspace.snapshot`, `thread.new`, `thread.settle`, `thread.archive` (`thread.close`, its
old name, still answers),
`thread.resume`, `thread.start`, `thread.serve {thread, components, wait}`, `thread.pr`,
`thread.list`, `thread.diff`, `thread.comment`, `thread.hold`,
`desk.diff`, `transcript.read`,
`event.report`, `reconcile`, `ping`, `daemon.stop`. `workspace.create` is
gone and answers `bad_request` naming `workspace.new`.
Agents are addressed by id, `workspace/name`, or a unique name. Nothing
streams a rendered pane; `agent.peek` is a one-shot capture, and a live
view is an attach.

## Tests

```
go test ./...                                   # unit + tmux integration (private -L servers)
python3 -m unittest discover -s tests           # the existing egdir tests, hook included
```

The integration tests start private tmux servers named `eg-test-*`, launch
real processes, interrupt them, restart the supervisor over the same
database, and attach two real clients through `tests/ptyclient.py` to prove
each returns to its own overview. Each server's name carries the test
process's pid, so two runs on one host leave each other alone, and a test
waits for a pane's command to land rather than sleeping. With Docker and
`postgres:16-alpine` present, the services tests run throwaway Postgres
containers labelled `dev.egdir.workspace` and remove them. They never
touch session `main` on the default server.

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
