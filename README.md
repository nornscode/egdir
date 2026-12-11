# egdir

Coding agents on machines you own, from a terminal. egdir is tmux and a Go harness called `eg`. It runs on your laptop, and it can also drive agents on a Linux box that stays on when the laptop closes.

A **host** is a machine. A **workspace** is a folder on it holding a stack of repositories, with a tmux session of its name. A **thread** is one piece of work: a branch across those repositories, its agents, and its windows. ([GLOSSARY.md](GLOSSARY.md))

You need Go and tmux.

```
go build -o ~/.local/bin/eg ./cmd/eg
eg hooks
eg
```

That is the whole setup on a laptop. With no configuration, `eg` has one host, this machine, and it lists the tmux sessions already running there. `eg hooks` adds a hook to Claude Code and Codex so that new sessions report their state.

The screen is blank: a prompt, and `?` and `q`. Type a folder or a git URL to make a workspace. Type a line on it to open a thread with an agent. Type a line on the thread to talk to the agent. Everything the screen does, `eg ls`, `eg thread new`, `eg send` do from a shell or another agent.

- [docs/eg.md](docs/eg.md): the harness.
- [docs/box.md](docs/box.md): setting up a box.
- [AGENTS.md](AGENTS.md): what every agent on the box reads.
- [docs/direction.md](docs/direction.md): the terminal-first [HumanLayer](https://humanlayer.dev). Phases: [threads](docs/threads.md) and [hosts and workspaces](docs/hosts-and-workspaces.md) done, [services](docs/services.md) done; [the desk](docs/desk.md) in progress.

## Adding a box

A box is optional. It is a second host, a Linux machine reached over ssh, where agents keep working while the laptop is closed. Set one up with [docs/box.md](docs/box.md), then add it to `~/.config/egdir/eg.toml`:

```
[hosts.local]
[hosts.box]
ssh = "you@box.local"
session = "main"
```

The laptop's `eg` then shows both hosts in one list. [examples/eg.toml](examples/eg.toml) has every setting.

Tests: `go vet ./... && go test ./...` and `python3 -m unittest discover -s tests -v`.

License: [MIT](LICENSE).
