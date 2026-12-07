# Landscape (as of 2026-10-29)

Notes from the session that shaped egdir. Vendor blogs and competitor comparison pages make up most of the sources; treat numbers as claims.

## Multiplexers and workspaces

- **Herdr** (herdr.dev, Apache 2.0): "tmux for agents". A background server owns the agent processes, so closing the lid does not stop them; restores layout after restart. Sidebar marks every pane working, blocked, idle or done by reading pane text. CLI and socket API are the same surface agents drive: split panes, prompt each other, wait until another agent is blocked. Detects 22 agents. Remote machines over ssh (`herdr machine add`); Herdr Cloud on a waitlist. Claims ~45k stars and 1.6M installs. Ships an `agent-guide.md` meant to be pasted into an agent.
- **Rex** (superlogical.com/rex, read 2026-12-07): a multiplexer on libghostty with its own server, ssh and Tailscale remotes, macOS and iPhone clients, a CLI, Lua, an event stream, and the "Program Status" escape sequence (OSC 7501) that herdr-core also implements. "Free, forever", with no account; no source licence was found. Its pages say nothing about worktrees, review, or subagents.
- **Claude Code itself**: `claude agents` is a single screen to start, monitor and manage multiple sessions; remote control drives a session from another device; cloud sessions run on Anthropic's machines.
- **Claude Squad** (AGPL): tmux plus a git worktree per agent, terminal TUI. **Conductor** (Mac app, cloud on paid plans). **Nimbalyst**, **Emdash**, **dmux**, **Superset**, **T3 Code**, **cmux**: alive. **Crystal** and **Vibe Kanban**: fading.
- **HumanLayer** (humanlayer.dev): began as an approvals SDK (`require_approval`, `human_as_tool`, "outer loop" agents that contact humans first), which is Norns's `ask_human` idea. Now "the multiplayer coding agent workspace": an IDE plus cloud for teams, tasks grouping sessions, artifacts and worktrees, a local daemon running many sessions, cloud daemons for long-running work so "agents keep working even if you close your laptop", team comments feeding back to agents, a QRSPI methodology. BYOK Claude Code, Codex, Copilot. Free to three people, $100 per user per month after, not yet open source. The approvals SDK appears deprecated (competitor-sourced claim).

## What none of them has

An agent above the agents that is awake when you are not: one that messages you when the PR goes green, starts the nightly job, holds a question for days, and knows your calendar. Every tool above shows you the herd. That gap is Fulla, and it is the only reason Norns is in this picture.

## Decisions taken from this

- Do not build or compete with a multiplexer. tmux draws the terminals. Never build on herdr or herdr-core, its nearest competitor (decided 2026-12-07); a second multiplexer behind one seam, Rex the likeliest, is parked in [best-in-breed.md](best-in-breed.md) until someone will run it.
- No per-tool adapters in Fulla. Exec plus a tool's own agent guide is the universal adapter (`docs/fulla.md`).
- HumanLayer's pivot from approvals to workspace says the manager does not sell on its own. Irrelevant while this is a tool for one person; a warning if it ever becomes a product.
