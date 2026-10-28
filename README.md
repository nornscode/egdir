# egdir

One cloud dev box that hosts coding agents. Close the laptop; the sessions keep going. Egdir is the giant who sits on the mound and watches the herd.

Any Linux machine that stays on, reached over plain ssh and mosh: the one at home, or a Hetzner server if there is none. tmux session `main` with one window per project under `~/projects`, each running Claude Code. Durability is the disk, git, and whatever backs the disk up. `egdir resume <name> [uuid]` brings a session back. The box does not know about Norns. Fulla, who runs on Norns, does: her existing `fulla-host` worker runs here and gives her tmux and shell tools under the name `egdir`, and a hook tells her when a session stops or asks something (`docs/fulla.md`).

## Agent-first

`AGENTS.md` is the one description of the box for agents. It is `egdir llms`, `man egdir`, and the global instructions every Claude Code session on the box reads (`~/.claude/CLAUDE.md`). Fulla reads it with `egdir_exec egdir llms`. Agents already understand tmux; that page is what makes them understand egdir, and `egdir help` is the rest.

The box configures itself: `~/.egdir` is a checkout of this repo, `egdir apply` pulls and re-runs the installer, and an agent on the box changes egdir by editing, applying, and opening a PR. The installer is idempotent and never restarts the tmux server.

## Set up

On the laptop: `brew install mosh`, run `claude setup-token` for the box's Claude token, and make sure `ssh egdir` reaches the machine (a `Host egdir` entry in `~/.ssh/config`).

```
cp .env.example .env    # fill it in
bin/egdir-setup         # pushes secrets, installs packages, clones this repo on the box, installs
```

The bootstrap installs tmux, mosh, gh and friends with pacman or apt, masks sleep, and sets up Claude Code, the `egdir` CLI, the tmux service, and `fulla-host`. Docker is yours to install if the machine lacks it. Re-running `bin/egdir-setup` or `egdir apply` on the box is how anything changes.

No machine at home? `brew install hcloud`, fill the Hetzner lines in `.env`, and `cloud/egdir-create` makes one with `cloud/cloud-init.yaml` and writes the ssh config entry. Then the same `bin/egdir-setup`.

Then `source local/egdir.sh` and run `egdir`. Bind `prefix g` in your local tmux to the mosh line at the bottom of that file.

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
