# egdir

One cloud dev box that hosts coding agents. Close the laptop; the sessions keep going. Egdir is the giant who sits on the mound and watches the herd.

A Hetzner box reached over plain ssh and mosh, Docker on it, tmux session `main` with one window per project under `~/projects`, each running Claude Code. Durability is the disk, git, and Hetzner backups. `egdir resume <name> [uuid]` brings a session back. The box does not know about Norns. Fulla, who runs on Norns, does: her existing `fulla-host` worker runs here and gives her tmux and shell tools under the name `egdir`, and a hook tells her when a session stops or asks something (`docs/fulla.md`).

## Agent-first

`AGENTS.md` is the one description of the box for agents. It is `egdir llms`, `man egdir`, and the global instructions every Claude Code session on the box reads (`~/.claude/CLAUDE.md`). Fulla reads it with `egdir_exec egdir llms`. Agents already understand tmux; that page is what makes them understand egdir, and `egdir help` is the rest.

The box configures itself: `~/.egdir` is a checkout of this repo, `egdir apply` pulls and re-runs the installer, and an agent on the box changes egdir by editing, applying, and opening a PR. The installer is idempotent and never restarts the tmux server.

## Laptop prerequisites

```
brew install hcloud mosh
claude setup-token                    # the OAuth token for the box
```

## Create

```
cp .env.example .env    # fill it in
bin/egdir-create        # Hetzner server from cloud-init.yaml, backups on
bin/egdir-setup         # waits for ssh, pushes secrets, clones this repo on the box, installs
```

Then `source local/egdir.sh` and run `egdir`. Bind `prefix g` in your local tmux to the mosh line at the bottom of that file.

## On the box

`egdir help`. Claude Code runs with `bypassPermissions`: the box is the sandbox. Change `~/.claude/settings.json` if you want prompts.

## Access

Plain ssh on the public IP, key-only, root login off, one allowed user, fail2ban watching. mosh's UDP range is open for roaming. Nothing else is inbound. `bin/egdir-create` writes a `Host egdir` entry in `~/.ssh/config`, so `ssh egdir` and `mosh egdir` just work. Fulla reaches the box outbound through Norns, so she needs no door. A port on the box reaches your laptop with `egdir-port 3000`.

## Security

The box runs Claude Code with permissions bypassed, so assume anything on it can read anything the user can.

- cloud-init carries no secrets, only your ssh public key.
- `~/.config/egdir/env` holds the Claude token, the GitHub PAT, and Fulla's Norns key. They have to be on the box to be useful. Scope the PAT to the repos the box works on, and treat the Norns key as Fulla's: it reaches her tenant, not yours.
- The Hetzner token never leaves the laptop.

## Restore

Hetzner backups run daily. Restore one to a new server, re-run `bin/egdir-setup`, and `egdir resume`. Transcripts live in `~/.claude/projects` on the disk.
