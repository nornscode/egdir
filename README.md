# egdir

One cloud dev box running Claude Code in tmux. Close the laptop; the session keeps going. Egdir is the giant who sits on the mound and watches the herd.

Hetzner box, Tailscale for access, Docker on it, every project a directory under `~/projects` with its own tmux window. Durability is the disk, git, and Hetzner backups. Resume a session with `claude --resume <uuid>` on the box. The box does not know about Norns. Fulla, who runs on Norns, does: a small Norns worker on the box gives her tools to see and drive it, and a hook tells her when a session stops or asks something (`docs/fulla.md`). Her triggers and parked questions are how work starts and gets answered while you are away.

## Laptop prerequisites

```
brew install hcloud mosh tailscale   # tailscale logged in to your tailnet
claude setup-token                    # the OAuth token for the box
```

## Create

```
cp .env.example .env    # fill it in
bin/egdir-create        # Hetzner server from cloud-init.yaml, backups on
bin/egdir-setup         # waits for Tailscale, pushes box/, installs claude, gh, tmux service
```

Then `source local/egdir.sh` and run `egdir`. Bind `prefix g` in your local tmux to the mosh line at the bottom of that file.

## On the box

- `egdir-new <name> [git-url]` opens a tmux window in `~/projects/<name>` running Claude Code, cloning first if a URL is given.
- Claude Code runs with `bypassPermissions`: the box is the sandbox. Change `~/.claude/settings.json` if you want prompts.
- `Notification` and `Stop` hooks post to `EGDIR_NOTIFY_URL` (Fulla) with the window name and session id.
- The tmux server is a systemd user service, so it survives logouts and comes back after a reboot. Claude sessions do not auto-resume after a reboot; `claude --resume` in the window does.

## Access

Tailscale SSH is the front door; port 22 stays open on the public IP, key-only, as the fallback. Everything else inbound is blocked. Ports on the box are reachable over Tailscale directly (`egdir:3000`), or `egdir-port 3000` for a literal localhost.

## Restore

Hetzner backups run daily. Restore one to a new server, re-run `bin/egdir-setup`, and `claude --resume`. The transcripts live in `~/.claude/projects` on the disk.
