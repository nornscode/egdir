# egdir

Coding agents on machines you own, run from a terminal. Egdir is tmux plus conventions, a Go harness called `eg`, and a Linux box that stays on so the sessions keep going when the laptop closes. Egdir is the giant who sits on the mound and watches the herd.

Three nouns ([GLOSSARY.md](GLOSSARY.md)):

- A **host** is a machine: this laptop, the box at home, a cloud server. Each runs its own supervisor, and `eg` shows them all.
- A **workspace** is a folder on a host holding a stack of repositories side by side, with a tmux session of its name. Made rarely, kept running, remembered when stopped.
- A **thread** is one piece of work: a branch across the workspace's repositories, an agent, and the windows it opens. It opens in seconds and resumes after its windows are gone.

`eg` opens as a blank screen: a prompt and a footer that says `?` and `q`. Type a folder or a git URL and a workspace appears. Type a line on a workspace and a thread opens with an agent on it. Type a line on a thread and the agent gets it. `eg ls`, `eg thread new`, `eg send`, and the rest do the same from a shell or from another agent. Agents report their own state (working, waiting, idle, done) through hooks, and the attention queue is the ones that need a person.

```
go build -o ~/.local/bin/eg ./cmd/eg    # Go 1.27, pure Go
eg hooks                                # Claude Code sessions on this machine report state
eg                                      # the TUI; the supervisor starts on demand
```

See [docs/eg.md](docs/eg.md) for the harness and [docs/direction.md](docs/direction.md) for what it is trying to be: the terminal-first [HumanLayer](https://humanlayer.dev), the other answer to [T3 Code](https://github.com/pingdotgg/t3code).

## Where it stands

Phase 1, threads, and phase 2, hosts, workspaces, and the blank screen, are done ([threads.md](docs/threads.md), [hosts-and-workspaces.md](docs/hosts-and-workspaces.md)). Phase 3, [services](docs/services.md), is in progress: a workspace describes its stack in `egdir.json`, the same recipe schema the managed runtime uses. Next come workspace services on counted ports, a thread's own copy of a service with a database cloned from a template, tunnels, and `eg thread pr`. After that, moving a thread between hosts.

## The box

Any Linux machine that stays on, reached over plain ssh and mosh: the one at home, or a Hetzner server if there is none. Its tmux session `main` holds one window per repository under `~/projects`, each running Claude Code, and is the one workspace that predates threads; new work there opens as threads. Durability is the disk, git, and whatever backs the disk up. `egdir resume <name> [uuid]` brings a session back. The box does not know about Norns. Fulla, who runs on Norns, does: her existing `fulla-host` worker runs here and gives her tmux and shell tools under the name `egdir`, and a hook tells her when a session stops or asks something (`docs/fulla.md`).

## Agent-first

`AGENTS.md` is the one description of the box for agents. It is `egdir llms`, `man egdir`, and the global instructions every Claude Code session on the box reads (`~/.claude/CLAUDE.md`). Fulla reads it with `egdir_exec egdir llms`. Agents already understand tmux; that page is what makes them understand egdir, and `egdir help` and `eg help` are the rest.

The box configures itself: `~/.egdir` is a checkout of this repo, `egdir apply` pulls and re-runs the installer, and an agent on the box changes egdir by editing, applying, and opening a PR. The installer is idempotent and never restarts the tmux server. Egdir is built the same way: its own phases run as `eg` threads on this repository.

## Set up

On the laptop: `brew install mosh`, run `claude setup-token` for the box's Claude token, and make sure `ssh egdir` reaches the machine (a `Host egdir` entry in `~/.ssh/config`).

```
cp .env.example .env    # fill it in
bin/egdir-setup         # pushes secrets, installs packages, clones this repo on the box, installs
```

The bootstrap installs tmux, mosh, gh and friends with pacman or apt, masks sleep, and sets up Claude Code, the `egdir` CLI, the tmux service, `eg`, and `fulla-host`. Docker is yours to install if the machine lacks it. Re-running `bin/egdir-setup` or `egdir apply` on the box is how anything changes.

No machine at home? `brew install hcloud`, fill the Hetzner lines in `.env`, and `cloud/egdir-create` makes one with `cloud/cloud-init.yaml` and writes the ssh config entry. Then the same `bin/egdir-setup`.

Then `source local/egdir.sh` and run `egdir`. Bind `prefix g` in your local tmux to the mosh line at the bottom of that file. To see the box from the laptop's `eg`, add a `[hosts.box]` table with its `ssh =` to `~/.config/egdir/eg.toml` (`examples/eg.toml`).

## On the box

`egdir help`. Claude Code runs with `bypassPermissions`: the box is the sandbox. Change `~/.claude/settings.json` if you want prompts.

## Access

On the home network, `ssh egdir` and `mosh egdir`. Fulla reaches the box outbound through Norns, so she needs no door, and she is the path from outside the house. Attaching a terminal from outside needs a port forward on the router for ssh (key-only, fail2ban) and mosh's UDP range, which you add the day you want it. A port on the box reaches your laptop with `egdir-port 3000`.

For a cloud box, `cloud/cloud-init.yaml` opens exactly ssh and mosh on the public IP, key-only, root off, one user, fail2ban.

## Security

The box runs Claude Code with permissions bypassed, so assume anything on it can read anything the user can.

- A home machine has your LAN behind it; Claude on the box can reach anything the box can. Keep it a machine you would let a contractor use.
- The cloud variant's cloud-init carries no secrets, only your ssh public key.
- `~/.config/egdir/env` holds the Claude token, the GitHub PAT, and Fulla's Norns key. They have to be on the box to be useful. Scope the PAT to the repos the box works on, and treat the Norns key as Fulla's: it reaches her tenant, not yours.
- The Hetzner token never leaves the laptop.

## Restore

Transcripts live in `~/.claude/projects` on the disk; back that directory up with the rest of the home directory. A new machine is `bin/egdir-setup`, clone the projects, restore that directory, `egdir resume`.

## Managed workspaces: the Docker runtime

The [remote runtime](docs/remote-prototype.md) runs recipe-described workspaces on a Linux host with Docker: one terminal container with a real tmux session, a private Postgres, a network and persistent volumes per workspace, and several components (repositories) per workspace, each with its own directory, window, database, port, and environment. `bin/egdir-remote` creates them from local checkouts, tunnels their ports over SSH, attaches, stops, starts, exports changes, and destroys them. Recipes are JSON in `runtime/recipes/`, the same schema as a host workspace's `egdir.json`. The older [workspace plan](docs/workspaces.md) is its background.

Local capture and export, with Python 3.9+ and Git, from this repository:

```bash
bin/egdir-workspace capture --from ~/projects/my-app --to /tmp/my-app-workspace
bin/egdir-workspace export --from /tmp/my-app-workspace --to /tmp/my-app-result
```

Both create a new Git checkout. Capture includes tracked working files with staged and unstaged edits and deletions; `--include FILE` adds a non-ignored untracked file. Export also writes `.git/egdir-changes.patch`, the changes since capture. On an installed box: `egdir workspace capture|export`.

Tests: `go vet ./... && go test ./...` and `python3 -m unittest discover -s tests -v`.
