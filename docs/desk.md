# The desk: the plan

Status: in progress again, 2026-11-11: A, B, C, G, H, D, E, F, I, J, K and
the heartbeat are on main; K, L and M are on main; N is open as thread `desk-N` on the box. Each
slice says below what was built where it differs from the plan.
The
reasoning is in [direction.md](direction.md) and in
[landscape.md](landscape.md): "Do not build or compete with a
multiplexer." This page is the implementation plan and the brief for
whoever takes a slice, person or agent. Terms are in
[GLOSSARY.md](../GLOSSARY.md).

## Why

Every tool in the field shows you the herd and sends you to an agent:
a popup, a picker, a list you scan and leave. `eg` has been one of
those. Its overview is a window you switch to, read, and switch away
from, so however many keys it grows it stays a dashboard.

What is wanted is a place you sit in for weeks, where agents are
visible the way files are visible in an editor, and the one that needs
you comes to you. tmux is already that place: it survives the laptop
closing, it splits and resizes, it holds a dozen terminals. What it
lacks is any idea of who is in the panes and which of them is asking.
That is the whole gap, and it is attention, not rendering.

So the overview stops being a window you switch to and becomes the pane
that stays. The agents you are working with sit beside it as real
terminals, laid out by tmux. Nothing is rendered twice and nothing is
owned twice: the agent's terminal is the agent's terminal, the hooks
say what state it is in, and `eg` keeps the list and moves the cursor.

The constraint this is built around is review, not agent throughput.
Linear's model names it: organise the work, hand it out at the pace you
can absorb the results, and let finished work wait without interrupting.
A blocked agent and a finished thread are two different queues. Today
`eg` folds them into one. The desk keeps them apart and makes the second
one the loud one.

## In editor terms

[direction.md](direction.md) says it in one line: Emacs, where the
buffers are agents and the text is the work. The desk is the frame. eg's
buffers (the overview, a conversation, a diff) are eg's own windows,
split and swapped inside its pane; the agents' real panes are tmux's
windows, pulled into the same frame beside them. Both obey the rule that
eg never redraws what tmux already has: a buffer shows state, and the
pane beside it is the thing itself. Slice F below is the editor's half,
splits over eg's buffers; slice A is the frame.

## Decided

### The desk

- **The desk is `eg`'s own tmux window.** `eg` already runs in a window
  named `eg` on its server. That window is the desk: `eg` is the pane on
  the left, kept to `[tmux] desk_width` columns (default 48), and the
  rest of the window holds the agents you have pulled in.
- **tmux does the layout.** Pulled panes stack in a column to the right
  of `eg` and are spread evenly. After that the window is yours: prefix
  and arrows, mouse drag, zoom, any layout. `eg` never reapplies one.
- **One desk per `eg`.** Two people each run their own `eg` in their own
  window, so each has a desk. A second client attached to the same
  window sees the same desk, as it would any tmux window.
- **The desk needs tmux.** Outside tmux (`EG_TMUX=no` on a plain
  terminal) the keys say so and the full handoff keeps working.

### Pull and release

- **Pull moves the real pane.** `desk.pull` runs `join-pane` on the
  agent's pane 0, into the desk, and the pane keeps its id. Hooks name a
  pane by `$TMUX_PANE`, so an agent on the desk keeps reporting; its
  `remain-on-exit`, a pane option since tmux 3.2, is set on the pane
  before it moves, so a crash still leaves its last screen.
- **The pane remembers home.** At pull, `eg` sets two pane options,
  `@eg_home` (the workspace session) and `@eg_name` (the window name).
  Release reads them back, and discovery reads them to keep the agent
  under its workspace. `eg`'s own pane carries `@eg_desk`.
- **Release gives the window back.** `desk.release` runs `break-pane`
  into the home session with the remembered name, at the end of the
  session's windows, and unsets the options. `egdir status`, Fulla, and
  plain tmux see the layout they always saw.
- **A session is never left empty.** Pulling the only pane of a
  session's only window would end the session and stop the workspace.
  Pull first opens a window named `eg-hold` there, marked `@eg_hold`,
  which discovery ignores; release closes it once the agent is back.
- **Container agents are not pulled.** A managed workspace's tmux is
  inside its container, and a pane cannot cross that line. Pulling one
  says so; `f` still attaches through the wrapper as it does today.
- **Leaving tidies up.** Quitting the TUI releases every pane on its
  desk. If `eg` dies without the chance, the next supervisor poll finds
  a desk window with no `@eg_desk` pane and releases its panes itself.

### Keys

- **`n` brings the next one to you.** It still moves the cursor to the
  next thread, then window, that needs a person. Inside tmux, with a
  host agent on this machine, it also pulls that agent onto the desk.
  The keys stay in `eg`, so `1`, `2`, `3` answer a permission ask from
  the card, and `n` again moves on.
- **`enter` puts the keys in the pane.** On a shell, or an agent whose
  question is answered in its pane, `enter` pulls it if it is not on the
  desk and selects its pane, so what you type goes to the agent. `prefix
  g` comes back to `eg`'s pane.
- **`p` pulls, `P` releases.** Pull the selected agent without moving
  the cursor; release it to its window. `desk.clear` in the palette
  releases them all.
- **`f` zooms.** On an agent that is on the desk, attach is `resize-pane
  -Z` on its pane: full width and scrollback, and `prefix g` unzooms and
  returns to `eg`. On any other agent it is the handoff it always was.

### Discovery

- **Match by pane first.** An agent's pane id is stable across join and
  break on one server; its window id is not. `reconcileWorkspace` matches
  by pane id, then window id, then name, each within one server lifetime.
- **A pane with `@eg_home` is an agent of that session**, named by
  `@eg_name`, whatever window it sits in. The list format carries both
  options and `@eg_hold`. Listing a session drops panes that belong to
  another session's agents, and adds this session's panes from any desk
  on the server.
- **`Agent.Desk` is the desk's window id** while the agent is on one,
  recomputed every poll and never stored.
- **Window operations respect the desk.** Kill, thread settle, and thread archive kill the
  pane, never the desk window. Rename sets `@eg_name` and the window
  takes the name on release. Move refuses until the agent is released.

### Borders carry state

- The desk window gets `pane-border-status top` and a format that shows
  `@eg_name` and `@eg_state`. The supervisor sets `@eg_state` on a desk
  pane whenever that agent's activity or attention changes. Every pane
  reads `norns  waiting` along its top edge with no drawing by `eg`.

### Two queues

- **Blocked** is a permission ask, a question, or a failure. Cheap to
  answer, expensive to leave, because the agent is stalled. This is what
  `n` cycles.
- **Review** is a thread whose agent stopped and whose diff against main
  is not empty and has moved since you last looked. Expensive to answer
  well, cheap to leave, because nothing is stalled. It never interrupts.
  `r` cycles it, pulling the thread's agent and opening its diff beside
  it.
- `eg attention` and the header count both, separately.

### Threads carry the work's state

- States: `planned`, `running`, `blocked`, `review`, `shipped`, `closed`.
  Running, blocked, and closed are what exist today under other names.
- A **planned** thread is a name and a prompt and no agent. `eg thread
  new --later` records it; `enter` starts it. You write five in the
  morning and start them at the pace you can review.
- **Review** is derived, not set: a Stop since the last review mark,
  and a non-empty diff. `eg` stores the tree hash you last reviewed per
  thread, so the next pass shows only what moved.
- **Shipped** is the branch merged, or its pull request merged. Close
  keeps the branch and transcript and removes the worktrees, as now.
- The sidebar is threads first. Agents, shells, services, and the diff
  nest under the thread they belong to.

### Diffs are a view

- A thread's diff is its branch against main across every component,
  plus the dirty tree. `d` puts it in a desk pane through `[defaults]
  pager` (default `git diff | less`, delta when installed). Nothing is
  rendered by `eg`.
- From the diff, three outcomes. **Comment** sends file, line, and your
  text to the thread's agent through the prompt line. **Ship** pushes and
  opens the pull request, or merges locally on a box with no remote.
  **Hold** leaves it in review with your note.

### Shell is a peer of the agent

- `s` on a thread opens or focuses its shell on the desk, in its
  worktree, with the thread's ports and database URLs in the environment
  once services land. The `<name>-sh` window exists already; this is a
  key and a pull.
- It is where you run the tests yourself before you ship.

### Process management

- The supervisor knows everything and owns nothing. Agents, shells, and
  services live in tmux; closing the TUI or losing ssh changes nothing.
- Under each thread: its agent, its shell, its services, with tmux
  lifecycle and reported activity kept apart as the model does today.
- **Stuck** is `working` with no hook event for `[supervisor]
  stuck_after` (default 20 minutes). An API error ends a turn with no
  Stop hook; `AGENTS.md` describes it, and the supervisor should catch
  it and raise attention as `failed`.
- **Heartbeat** (decided 2026-11-10, after stuck landed): a long turn
  sends nothing between its prompt and its stop, and today's slice
  threads worked 20 to 45 minutes on one turn, so stuck alone would mark
  healthy agents failed. The hook also reports `PostToolUse` as a
  heartbeat: it refreshes the agent's last-seen time and nothing else.
  No event row, no state change, no attention, no line in `eg log`.
  Stuck then means what it says: no tool call and no stop for
  `stuck_after`.

### What it is not

Not a multiplexer: no terminal emulation in Go, no pane mirror, no
screen stream. Not a runtime: it runs no model loop. No per-tool
adapters. The decisions in [landscape.md](landscape.md) stand.

### The desk is the only mode

Decided 2026-11-10, after a day on the desk. There is no second way to
look at an agent. Enter on an agent pulls its real pane beside eg; the
conversation panel that eg drew from the transcript leaves the TUI, and
eg's pane is only the list, the prompt, and the footer. `f` keeps zooming
and attaching. A box agent or shell pulls the same way, as a local pane
running the ssh attach `f` already uses, so entering something on the
box no longer takes the whole screen. The transcript renderer stays
behind `eg log` and `eg thread log`, folding included. `eg back` ends an
ssh attach and returns the keys without needing a supervisor: the ssh is
the TUI's own child.

### The list column

Less is more. The column is read a hundred times a day, so it carries
only what changes what you do next:

- The header is what needs you, "1 needs you · 1 to review", and
  nothing when nothing does. No agent and window counts, no clock.
- A host is one word, shown only when there are two hosts. No hostname,
  no count.
- The glyph carries working and idle; a word appears only for waiting,
  review, and failed. The age column stays, right-aligned.
- Listeners nobody declared fold into one dim line, "6 listening";
  Enter unfolds. Gone agents are not listed at all (`eg ls -a` and
  `eg forget` still know them). Two or more shells in one workspace
  fold into "2 shells"; one shell is a row.
- `shell.new` (palette only; `c` was too easy to hit) opens a shell in
  the selected workspace or thread, named `shell`, asking nothing. Agents come only from threads, by typing at the
  prompt. `agent.launch` leaves the TUI and the palette; `eg launch`
  stays in the CLI for the box's `main`.
- No blank line between the workspaces of one host; a host's group is
  one block. On the desk the list keeps two columns of air before the
  pane border.

### Making things, in order

Decided 2026-11-10. The three nouns are made in three steps, and each
step asks for exactly what it needs:

- `C` makes a workspace in two prompts: a name, then one or more
  repositories, git URLs or local paths, space separated. A bare path
  or URL typed at the main prompt is still the shortcut, naming the
  workspace after its last element.
- `t` on a workspace makes a thread from a name alone: the branch, the
  worktrees across the repositories, one shell window, no agent. A
  sentence typed on a workspace still does the whole thing at once,
  thread and agent with the sentence as its brief, because that is the
  common case.
- `A` on a thread launches an agent in it (`a` stays acknowledge),
  asking which profile only when more than one is configured, so the
  profile is a choice and not a name typed blind. `t` on a workspace is
  the thread; `t` on a service row stays the tunnel, as Enter already
  means one thing per row. A sentence typed on a thread with no agent
  launches one with that sentence; on a thread with an agent it talks
  to that agent. A thread may hold more than one agent; its state rolls
  up over all of them, as it does over its windows. The glossary's
  thread says "its agents".

### Commands, errors, and help

Decided 2026-11-10, after a day on the desk at 48 columns:

- `:` opens the palette in a tmux popup centred over the whole window,
  as `?` already does: the filter line on top, the matches below, Enter
  runs, Esc closes. The one-line prompt at the bottom stays for talking
  to an agent; a line that outgrows the pane's width opens in the same
  popup as an editor.
- An error is not a popup. It can land while you type, and a modal would
  take the keys. The footer's flash is for successes. An error is a red
  block above the prompt, wrapped to the pane, as many lines as it
  needs, held until the next key. `:messages` lists the last twenty
  with their times.
- `?` stays a popup. The footer's `? help  q quit` gains the two or three
  keys that matter for the selected row, chosen by the rule help uses,
  so the common ones are visible without opening anything.

### The desk follows the selection

Decided 2026-11-10. Moving the cursor is looking, so the pane beside eg
shows what the cursor is on without a keypress:

- When the cursor rests on an agent or a shell for a moment (about 200
  ms, so holding `j` does not churn tmux), its pane replaces the one on
  the desk, keys staying in eg. On a thread row it is the thread's
  agent. On a workspace, host, or folded row the desk keeps what it has.
- Enter then only moves the keys into the pane that is already there.
- When the row under the cursor goes away (its thread closed, its window
  gone), the row the cursor lands on counts as a rest, so closing a
  thread brings the next one's pane rather than leaving the stage
  blank. A list that only rearranges keeps the cursor's row and moves
  nothing.
- A thread opened from eg, or resumed with Enter, has its row before its
  agent. The cursor goes to the row, the card says `… opening` while the
  worktrees are made, and the desk waits for the agent: it follows when
  the agent is up (with the keys, for an Enter), unless the cursor has
  moved on.
- `p` pins: a pinned pane stays through selection changes and Enter, and
  only `P` or `desk.clear` releases it. The bar at the row's left shows
  pinned and following panes differently.
- A box agent follows the same way, through its ssh attach, which takes
  about a second; the row is shown as coming until the pane is up, and a
  cursor that has moved on by then cancels it.
- `w`'s column and `desk_width` are unchanged.

### The stage: nothing moves

Decided 2026-11-11. Chrome that appears and disappears is a jiggle, and
a jiggle in a terminal is worse than a line that is always there:

- eg's window always holds two panes: eg at `desk_width` on the left,
  and the **stage** on the right. The stage holds the pane the cursor
  follows, or, when nothing is there, a blank placeholder (`eg stage`:
  a process that draws nothing and ignores keys, its pane marked
  `@eg_stage` so discovery and the list skip it). The border row at
  the top is therefore always present, and eg's width never changes
  with the first pull or the last release.
- A pull joins the pane in the stage's place and the placeholder goes;
  the last release brings the placeholder back. Pins split the stage as
  they split the desk today.
- `w` still folds eg to a column; the stage takes what eg gives up.
- From a plain terminal, eg opens its window with the stage already
  beside it; inside an existing tmux window, eg makes the stage on its
  first draw when its pane is alone, and leaves a window it shares with
  panes it did not make as it is.

### An agent is named for what it is

Decided 2026-11-11. A thread's agent was named after the thread, so the
thread's name appeared twice and nothing said what kind of agent it was.
A window in a thread is named `<thread>/<profile>`: `desk-K/claude`,
a second `desk-K/claude-2`, a Codex beside it `desk-K/codex`, the
thread's shell `desk-K/shell`. The part before the slash is the thread
and keeps names unique in the session; the part after is what the row
shows under the thread: `● claude`, `● claude 2`, `$ shell`. Refs take
the same shape, `WORKSPACE/THREAD/claude`, and `eg ls`, `egdir status`,
and tmux's window list read as eg does. The box's `main` keeps naming a
window after its repository, as it always has.

### The stage follows, and empties

Decided 2026-11-11, after slice K landed. Two things it left:

- Following still moved the stage's column: the new pane joined under
  the old one and the old one left. A follow swaps the new pane into
  the following pane's place, as a pull swaps with the placeholder, so
  the stage's column never changes shape; pins keep theirs.
- When the cursor rests on a row with nothing to show, a host, a
  workspace, or a folded line, the following pane goes back and the
  placeholder returns. Moving away from a thread empties the stage;
  only a pinned pane stays. A pane you were looking at should not
  outlive your attention on it.

### Making things in the launcher

Decided 2026-11-11, after a session of making workspaces, threads, and
agents by hand:

- Every act of making opens the centre launcher, the popup `:` uses,
  never the one-line prompt at the bottom: `C` asks a name, then
  repositories; `t` asks for the prompt, then workspace and model, deriving
  the thread name from the prompt; `A` on a thread asks the
  agent's profile (claude, codex, pi, amp: the configured ones), then
  its model (the profile's models, its default first, so Opus, Fable, Sonnet,
  or Haiku is chosen before anything starts and passed as `--model`), then an
  optional first message. An empty first message starts the agent with
  no prompt. Nothing typed as a name is ever sent to an agent.
- The bottom prompt only talks to the selected agent. A sentence typed
  on a workspace or a thread with no agent opens the launcher with the
  sentence as the first message, rather than starting something.
- A workspace opens no shell. Its session's first window is a hold
  window (`@eg_hold`, as releases already use) that the list never
  shows. `shell.new` makes a shell when one is wanted.
- Shells under a thread are never folded; folding is for loose shells
  under a workspace. Enter on a fold line unfolds it, and the desk
  does not follow onto a fold line.
- Rows under a thread: agents first, then shells, each in the order they
  were made. Nothing reorders while the cursor moves: a pull, a release,
  or a follow changes no row's place. A test drives a cursor through a
  thread with two agents and three shells and checks the order after
  every step.

## Slices

### A. The desk

Branch `desk`. The window, pull, release, discovery by pane and
`@eg_home`, the hold window, borders with state, `n` and `enter` and
`p` and `P` and `f` as above, `prefix g` on the desk, release on quit
and on an orphaned desk, kill and rename and move on a desk agent,
`eg desk pull|release|clear`. Tests on the private tmux server: pull
and release keep the agent's record and its workspace running; a
pulled agent reports state through its pane; kill on the desk leaves
`eg`'s pane; an orphaned desk is released by the sweep.

Files: `internal/tmux/tmux.go` (pane listing fields, `JoinPane`,
`BreakPane`, pane options, `SelectPane`, `Zoom`), `internal/model`
(`Agent.Desk`), `internal/proto` (`ClientInfo.Pane`, `desk.*`),
`internal/supervisor/desk.go` (new), `discover.go`, `ops.go`,
`threads.go`, `handoff.go` (focus and back on a desk), `sweep.go`,
`internal/config` (`desk_width`, the three actions), `internal/tui`
(actions, keys, a desk mark on the row), `cmd/eg/main.go`, `docs/eg.md`,
`AGENTS.md`.

### B. Review queue and the diff pane

The review mark per thread, the derived `review` state, `r`, the diff
pane through the pager, comment and hold from the prompt. Ship is its
own slice once services and pull requests settle.

### C. Planned threads

`eg thread new --later`, the stored prompt, `planned` rows, `enter` to
start.

### D. The shell key

`s` on a thread pulls or opens `<name>-sh` beside the agent.

As built: `thread.shell` (and `eg thread shell THREAD`) opens
`<thread>-sh` in the first worktree once and finds it after; `s` pulls
it with the keys, or attaches where there is no desk. Its environment is
what `thread serve` gave the thread's own services, read back from their
env files: `PORT_<COMPONENT>` for each, `PORT` when there is one, the
`DB_*` settings, `DB_URL_<db>` per clone, and the components' env. A
shell opened before the services keeps the environment it started with.
`s` was `shell.new`'s second key; `c` keeps it. It is the window `t`
opens, through the same function. G's `c` on a thread still opens a
second shell named `shell`, beside `<thread>-sh`.

### E. Process rows and stuck detection

Services under their thread as services land; `stuck_after`.

As built: services were already under their thread, so this is stuck
detection. Each poll, a live agent whose last hook report is `working`
and older than `[supervisor] stuck_after` (20m, `0s` off) gets a
`failed` observation from eg, "no event for 21m", and a `stuck` event;
its next hook event replaces it, whatever its time.

### F. Windows over buffers

eg's own splits: a second conversation beside the first, the diff under
it, the overview folded to a column, all inside eg's pane and all with
the one grammar (`j`/`k`, Tab, Enter, `:`, a prefix that shows what
comes next). The prompt stays as the minibuffer. This is the editor's
half of the frame; the desk's real panes sit beside it.

As built, after G: the conversation is gone, so a second conversation
and the diff under it are real panes on the desk, which A and B give.
What was left is `w`, which folds eg's pane to a column as wide as its
names and back with `resize-pane`, remembered in `tui.json` and applied
again when the desk gets its first pane; and the footer naming what may
follow a pending prefix (`g …`). `:` was already the palette.

### G. The desk is the only mode, and the list column

The two sections above. Enter pulls; the panel code leaves `internal/tui`
(the transcript package and `eg log` stay); a box agent pulls as a pane
running the ssh attach, released the way a local pane is; `eg back`
works with no supervisor; `c` is `shell.new`; the header, host rows,
state words, folded listeners and shells, no gone rows. Two defects seen
the same day: the Mac's on-demand supervisor stopped once without a
line in its log, so every exit path logs why; and `eg back` from the
tmux key did nothing while it waited for a new supervisor.

Files: `internal/tui` (view, actions, keys, the panel's removal),
`internal/supervisor/handoff.go` and `desk.go` (remote pull, back
without a daemon), `internal/supervisor/server.go` (exit logging),
`cmd/eg/main.go`, `internal/config` (`shell.new` replaces
`agent.launch` in the TUI's actions and `DefaultKeys`), `docs/eg.md`
(the panel paragraphs go, the key table), `AGENTS.md` if a verb changes.
Tests on the private tmux server for pull of a local and a fake remote
pane, `c`, the folded rows, and the header.

### H. Making things, in order

The section above: the two-prompt `C`, `t` for an empty thread, `A` for
an agent in a thread with a profile picker, the prompt grammar on a
thread with no agent, several agents per thread in the rollup and the
rows. Files: `internal/tui` (prompts, actions, keys), `internal/proto`
and `internal/supervisor/threads.go` (`thread.new` without an agent,
`agent.launch` scoped to a thread), `cmd/eg` (`eg thread new` with no
`-m` opens empty; `eg launch` takes a thread), `GLOSSARY.md`,
`docs/eg.md`, `AGENTS.md`. After G, since it builds on the new `c` and
the list.

As built: `thread.new` with no brief and no profile opens `<thread>-sh`
and no agent; `agent.launch` takes a thread and names agents
`<thread>`, then `<thread>-2`. Off `main` it refuses an agent outside a
thread, though not a shell or a resume. Resume relaunches every agent
record of the thread, or with none its remembered session, or its
shell. `t` is shared by `thread.new` and `service.tunnel`
(`config.SharedKeys`): the key runs the action that is for the selected
row. `A` was `view.attention`, which keeps its place in the palette.

### I. Commands, errors, and help

The section above: the palette popup, the prompt editor popup for a long
line, the error block and `:messages`, the contextual footer. Files:
`internal/tui` (popup.go from PR 13, view, actions, the prompt),
`docs/eg.md` (the prompt and key sections). Tests: the error block wraps
and holds, `:messages` keeps twenty, the footer's keys follow the
selection; the popups themselves only where a test can run tmux.

As built: `eg popup DIR` is the program in the popup, the palette, its
profile picker, and the editor; request and result are files in a private
directory, so tests run that program with only tmux faked. Keys that reach
eg before the popup is up go to the popup as text. The block sits above
the footer, where the ask card does; an action that does not apply is an
error too, and `:messages` keeps flashes beside errors. A flash takes the
contextual keys' room, since three keys at 48 columns leave none. The
footer's prompts (a comment, a name) stay one line with no editor.

### J. The desk follows the selection

The section above. Files: `internal/tui` (afterMove, a settle tick, the
pin set, pull and release for local and remote panes, the row bar),
`internal/supervisor/desk.go` only if replacing needs a method that
releases every unpinned pane in one call, `docs/eg.md` (the desk
section and the key table). Tests: the settle tick, no pull while the
cursor keeps moving, a pinned pane surviving a selection change and
Enter, a box pane cancelled when the cursor moves on.

As built: three things the plan did not say. A pull only follows the
cursor as `Follow`, which acknowledges nothing, since `DeskPull` and
`Focus` ack and a rest on a waiting agent would have dropped it out of
`n`. The new pane comes before the old one leaves, because releasing the
only pane first makes eg the whole window for a moment and loses a
folded column; a following release spreads what stays, and only when two
or more panes do, as `select-layout -E` on a lone pane spreads it
against eg. Replacing is per pane from the TUI, because pins live there
and a box's viewer needs its own release, so no new supervisor method.
Diff panes are not following: `r` opens one and moving the cursor must
not close it. Release at the end of the session (the Pull and release
section) did not survive following: every rest rotated the session's
windows and moved rows under the cursor. A pull now records the panes of
the windows after it in `@eg_next`, a release goes back before the first
still there, and an agent away on a desk keeps its place in the list.

### K. The stage

The section above. Files: `internal/supervisor/desk.go` (the stage:
make, replace, restore; pulls and releases keep eg's width),
`internal/tmux` (pane options), `cmd/eg` (`eg stage`), `internal/tui`
(ask for the stage on the first draw; the row bar), `docs/eg.md`. Tests
on the private tmux server: the stage exists after open; eg's width is
the same before a pull, after it, and after the release; the
placeholder is back after the last release; a pinned pane and a follow
split the stage; the list never shows the placeholder.

As built: a pull is `swap-pane` with the placeholder, not a join, so the
pane takes the stage's place and size in one step and the placeholder,
now in the pane's old window, is killed. The last release opens the home
window holding a fresh placeholder and swaps the two, so nothing is
broken out and split again. A box's attach or a diff runs in the stage's
own pane (`respawn-pane`), followed by `eg stage --then`, which keeps the
pane as the stage when it is the last one beside eg and closes it if not,
so a pager quitting or an ssh ending moves nothing either; a kill or a
thread settle of the last pane respawns it as the stage. The window
carries `@eg_staged` while eg keeps a stage: the poll puts back a stage
closed by hand and takes away one whose eg died, and quitting unsets it
first. From a plain terminal the window opens as the stage and eg splits
off its left at `desk_width`, and the attach resizes eg in the same
command, because tmux shares a window's growth between its panes. A
window that never got a stage, shared or too narrow, behaves as before.
The TUI asks on its first state rather than its first frame, so a folded
eg asks at its column's width; the row bar needed nothing. Left: the
desk following the cursor still joins the new pane under the old one and
then releases the old one, so the stage's column halves and grows back
on every follow; swapping the new pane into the old one's place would
make a follow move nothing. A window that is resized later (attaching
from a terminal of another size) still shares the change between eg and
the stage, so eg's width drifts with the terminal there.

### L. Agent names

The section above. Files: `internal/supervisor/threads.go` (thread new
and launch name the window `<thread>/<profile>`, the shell
`<thread>/shell`), `ops.go` and `service.go` (refs and resolve),
`internal/hook` and `box/egdir-notify` only if a window name with a
slash needs care in the hook file's name (it does: the file is named
for the window), `box/egdir` (`status`, `threads`), `internal/tui`
(the row shows the part after the slash; the display rule from
`5e0de55` goes), `docs/eg.md`, `AGENTS.md`, `GLOSSARY.md` (Agent).
Existing threads keep their old names until reopened. Tests on the
private tmux server: names, refs, hook files, and the rows.

### M. The stage follows, and empties

The section above. Files: `internal/supervisor/desk.go` (a follow swaps
into the following pane's place; a release to the placeholder when the
cursor leaves), `internal/tui/follow.go` (the rest on a row with nothing
to show releases the following pane), `docs/eg.md`. Tests on the private
tmux server: the column's shape across three follows; the placeholder
back after a rest on a workspace row; a pin surviving both.

As built: `desk.pull` takes `replace`, the following pane the TUI picked
(the first unpinned one, a local agent's or a box's). The supervisor
turns it into the stage where it is, a local agent going home by the
release that brings the placeholder back and a box's attach respawned
as `eg stage`, and the pull then swaps into that stage or runs in it as
it does with an empty desk. So one path serves every pull, and the
column never holds three panes or one. A box's viewer is the TUI's to
drop once the pull is up, since only it holds the session. Any other
unpinned pane, one the CLI put there, still leaves after. A rest on a
row with nothing to show is the rest timer with no target: it releases
every unpinned pane as following, and the last one brings the
placeholder. A box pull called off after it took a pane's place leaves
that pane's viewer for the next `desk.list` to drop.

### N. Making things in the launcher

The section above. Files: `internal/tui` (launcher steps for `C`, `t`,
`A`; the prompt grammar; row order and folds), `internal/config`
(profiles name their models: `models = ["claude-opus-5-5",
"claude-fable-5-2", "claude-sonnet-5-5", "claude-haiku-5-5"]`, the first the default; `examples/eg.toml`),
`internal/supervisor` (launch takes a model; workspace.new opens a hold
window, no shell), `cmd/eg` (`eg launch THREAD [-p PROFILE] [-m MODEL]`),
`docs/eg.md`. Tests on the private tmux server.

### Slice O: the list by state, and the panel (built)

The layout, after T3 Code's. It began as an alternative behind `L`; the
list by place is gone, and `[tmux] sidebar` is read and ignored.

- The list holds threads and nothing else, in three groups: what needs
  you, what is working, what is idle, and what you settled (folded
  behind its count).
  A thread is a card: its workspace (and host, when there are two) with
  its state as a rune and a word and its age; its name, with ↗ for a PR;
  its branch, lines added and removed against main (read once per card,
  dropped on a Stop), and a mark per window (✳ Claude, ◈ Codex, ❯ a
  shell); and for one that needs you, what it waits on. Only the selected
  card is filled; one that needs you has a rail in its state's colour.
  The marks are ◆ waiting, ✕ failed, ● working, ○ idle, · done, ◇
  interrupted, » review, ◌ planned, · settled. Cards never animate. The
  list is 32 columns, or `desk_width` if that is less.
- The panel is a full-height pane at the right edge of the desk, 36
  columns, running `eg panel`; eg writes what it shows to a file. For the
  selected thread it shows its repositories with lines added and removed
  against main (`thread.stat`, read on selection, again after five
  seconds or an agent's Stop), its pull requests, open ones first: the one
  from the branch each worktree has out, and the thread's own branch,
  whoever opened them, and every one its agents opened with `gh pr create`
  from any branch, read from their transcripts and kept on the thread
  (`thread.prs`, gh on the host: open,
  draft, merged, or closed, checks passed ✓, failed ✗, and running ●, and
  the review; read on selection, again after a minute or a Stop, kept by
  the supervisor for 30 seconds), its agents, its shells, its services,
  and what can be done. It is marked `@eg_panel`, and the desk never counts
  it: pulls and releases swap the stage, so it never moves.
- eg keeps the one cursor: `l` or `→` moves it into the panel, `j` and
  `k` within it, `h` or `←` back. The desk follows it there as in the
  list. The panel starts folded to a 4-column strip, a mark and a count
  for its diff, its pull requests (↗ over ✗, ●, ✓, or their count),
  agents, shells, and services; `|` opens it and folds it again, remembered;
  `l` opens a folded one. It does not open when
  the window cannot hold the list, a stage of 40, and the panel.
- The drawer is the selected thread's shell, live, and nothing else.
  Folded there is no pane. `_` opens it, remembered: a pane of 10 rows
  under the lowest pane of the stage's column, eg's (`@eg_panel`), running
  a bare attach to the shell, f's viewer, through ssh for a box's; its
  border says `s types in it · _ folds` at the right (`@eg_hint`). Moving
  the cursor to another thread points the same pane at that thread's
  shell; folding, a thread with no shell, or the shell going onto the
  stage closes it and drops its viewer. Opened on a thread with no shell,
  it says so and stays open for the next thread that has one. `s` puts
  the keys in it, and prefix `g` brings them back. A spread, a release,
  or a kill on the desk gives it its height back, and eg does the same
  when the window changes size. eg has no prompt line: a line for an
  agent is typed in its own pane.
- The header's count of what needs you wears a ◉, which pings, rings
  going out and back for about a second, when that count grows.
- Not yet: a thread's title in its own words, a workspace's own services
  and tunnels (the list by place has them).

## Merge order

A first; everything else becomes a pane on it. Then B, since review is
the bottleneck. G next, since it changes what every other slice draws
into, then H on top of it. D, E, and F in any order. Docs with each slice for what
it changes, and a final pass on `docs/eg.md` and `AGENTS.md`.

## Rules for every slice

The rules in [threads.md](threads.md) hold: titles in the existing
style, the slice's files only, nothing on screen that a person or agent
did not cause, `go vet ./... && go test ./...` clean, integration tests
on the private tmux server and never the user's sessions.
