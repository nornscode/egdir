# The box

The Linux machine egdir runs on: any machine that stays on, reached over ssh and mosh. Its tmux session `main` holds one window per repository under `~/projects`, each running Claude Code; it is the one workspace that predates threads. Durability is the disk, git, and whatever backs the disk up.

Fulla reaches the box outbound through Norns, so it needs no open port: her `fulla-host` worker runs here and gives her tmux and shell tools, and a hook tells her when a session stops or asks something ([fulla.md](fulla.md)).

## Set up

On the laptop: `brew install mosh`, `claude setup-token` for the box's Claude token, and a `Host egdir` entry in `~/.ssh/config`.

```
cp .env.example .env    # fill it in
bin/egdir-setup         # pushes secrets, installs packages, clones this repo on the box, installs
```

The installer puts in tmux, mosh, gh, Claude Code, the `egdir` CLI, `eg`, the tmux service, and `fulla-host`, and masks sleep. Docker is yours to install. Then `source local/egdir.sh` and run `egdir`, and bind `prefix g` in your local tmux to the mosh line at the bottom of that file. For the laptop's `eg` to show the box, add `[hosts.box]` with its `ssh =` to `~/.config/egdir/eg.toml` (`examples/eg.toml`).

## Access

`ssh egdir` and `mosh egdir` on the home network. From outside, a router port forward for ssh and mosh's UDP range, added the day you want it. A port on the box reaches the laptop with `egdir-port 3000`.

## Security

Claude Code on the box runs with `bypassPermissions`: the box is the sandbox, so anything on it can read anything the user can, and reach anything the box can on the LAN. Keep it a machine you would let a contractor use. `~/.config/egdir/env` holds the Claude token, the GitHub PAT, and Fulla's Norns key; scope the PAT to the repos the box works on.

## Restore

Transcripts live in `~/.claude/projects`; back that directory up with the home directory. A new machine is `bin/egdir-setup`, clone the projects, restore that directory, `egdir resume`.

## Managed workspaces: the Docker runtime

The [remote runtime](remote-prototype.md) runs recipe-described workspaces on the box with Docker: one container with a tmux session, a private Postgres, and several components (repositories), each with its own window, database, port, and environment. `bin/egdir-remote` creates them from local checkouts, tunnels their ports, attaches, stops, starts, exports changes, and destroys them. Recipes are JSON in `runtime/recipes/`.

`bin/egdir-workspace capture --from DIR --to DIR` copies a dirty checkout into a new Git checkout; `export` writes it out with the changes since capture as a patch. On the box: `egdir workspace capture|export`.
