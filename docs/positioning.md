# Positioning

egdir is for people who work in a terminal and run several coding agents at once, on machines they own. It suits one person or a small team with a box that stays on.

It refuses to be an app. There is no web, desktop, or mobile client. It is not a multiplexer: tmux draws the panes, and eg never redraws a terminal. It runs no model loop and has no adapter per agent; the agent's own hooks and transcript say what it is doing. Nothing appears on the screen that a person or an agent did not cause.

Three sentences for someone who knows the field. egdir is the terminal-first HumanLayer: workspaces of several repositories, threads of work you can read, steer, and review, and agents that keep running after the laptop closes. It takes T3 Code's thread as the unit of work, but runs the real agent in a real tmux pane instead of headless behind an app. Everything is tmux, conventions, and one CLI, so a person and an agent drive it the same way.

The nearest alternatives, and the difference from each. Claims about them are from their own pages and are dated in [landscape.md](landscape.md).

- HumanLayer: the same object model, as an IDE and cloud for teams. egdir stays in tmux on your own hosts.
- T3 Code: the same thread, behind a server and an app that run agents headless. egdir keeps the agent's own terminal.
- Herdr: a multiplexer that knows agent state. egdir uses tmux as it is and adds threads, workspaces, and services above it.
- Claude Squad: tmux and a worktree per agent. egdir groups worktrees across several repositories into one thread, with its own services.
- Conductor: a Mac app. egdir is a terminal and a Linux box.
- Claude Code's own `claude agents`: one screen for its own sessions. egdir runs those sessions in tmux on hosts you own, inside threads and workspaces.

The reasoning is in [direction.md](direction.md). Where this page and that one disagree, that one is right.
