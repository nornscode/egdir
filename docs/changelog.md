# Changelog

What a person using eg would notice, one entry per week, newest first.
The week of 2026-11-02 had no changes to eg and has no entry.

## Week of 2026-11-16

- The list is threads by state, and nothing else. There are fewer keys.
- The drawer under the stage is the thread's live shell, and there is no prompt line.
- A new thread asks for its agent and a first message.
- The panel shows the thread's pull requests. Folded, it says how far each agent has got and what it is doing.
- A thread can be settled, then archived.
- Flashes are toasts. `m` opens the messages, and the footer counts new errors. An unreachable host's reason goes to the messages.
- The claude profile offers Sonnet and Haiku as well.

## Week of 2026-11-09

- A workspace names its services in `egdir.json`. `eg workspace up` runs them and the workspace's Postgres, each on its own port.
- A thread can run its own copy of a service, on its own port and its own copy of the database. Closing the thread stops it and drops the copy.
- `eg thread pr` pushes a thread's branch and opens a draft pull request for each repository it changed.
- `t` on a service, or `eg tunnel`, carries its port to the laptop.
- `eg workspace adopt` makes a workspace from checkouts already on the box.
- Inside tmux, eg's window is a desk. `n` pulls the agent that needs you beside the list, as its real pane.
- A thread whose agent stopped with new changes waits for review. `r` brings it up with its diff, and you can comment on it or hold it.
- `eg thread new --later` plans a thread to start when you are ready. A subagent's lines fold under the call that started it.
- The desk is eg's only mode, and it follows the selection. Enter replaces the pane on the desk, and `p` pins one beside it.
- The stage sits beside eg, so eg's width never moves. It empties on a row with nothing to show.
- `?` opens help and the palette in a tmux popup over the whole window. The footer names the keys for the selected row.
- An agent that is stuck fails. A tool-use heartbeat keeps a busy agent from reading as stuck.
- Making something opens the launcher, step by step. A launch takes a model from the profile.
- `L` groups the list by state, with threads as cards. A panel at the right of the desk shows the selected thread, and `|` folds it to a strip.
- The count of what needs you pings when it grows.

## Week of 2026-10-26

Including the first commits, on 2026-10-25.

- egdir began: a Linux box at home that hosts coding agents in tmux and configures itself from its own repository.
- `egdir status`, `tail`, and `send` read and drive any agent window on the box. Each agent's state comes from its own hooks.
- `eg` arrived: a Go harness and screen that lists agents on the laptop and the box. Enter hands you the real pane.
- Work is organized in threads: a branch with a worktree per repository, and an agent. `eg thread new` opens one in seconds.
- The panel shows the agent's conversation from its transcript, not a copy of its screen.
- Machines are now hosts. A workspace is a folder of repositories with a tmux session of its name.
- eg opens to a blank prompt. Type a folder or a git URL to make a workspace, then a sentence to start a thread.
