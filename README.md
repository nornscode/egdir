# egdir

Coding agents on machines you own, from a terminal. tmux, a Go harness called `eg`, and a Linux box that stays on when the laptop closes.

A **host** is a machine. A **workspace** is a folder on it holding a stack of repositories, with a tmux session of its name. A **thread** is one piece of work: a branch across those repositories, its agents, and its windows. ([GLOSSARY.md](GLOSSARY.md))

```
go build -o ~/.local/bin/eg ./cmd/eg
eg hooks
eg
```

The screen is blank: a prompt, and `?` and `q`. Type a folder or a git URL to make a workspace. Type a line on it to open a thread with an agent. Type a line on the thread to talk to the agent. Everything the screen does, `eg ls`, `eg thread new`, `eg send` do from a shell or another agent.

- [docs/eg.md](docs/eg.md): the harness.
- [docs/box.md](docs/box.md): setting up the box.
- [AGENTS.md](AGENTS.md): what every agent on the box reads.
- [docs/direction.md](docs/direction.md): the terminal-first [HumanLayer](https://humanlayer.dev). Phases: [threads](docs/threads.md) and [hosts and workspaces](docs/hosts-and-workspaces.md) done, [services](docs/services.md) done; [the desk](docs/desk.md) in progress.

Tests: `go vet ./... && go test ./...` and `python3 -m unittest discover -s tests -v`.

License: [MIT](LICENSE).
