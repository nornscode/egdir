# Coding-agent handoff: Egdir managed workspaces

Continue the managed-workspace prototype in `/Users/amackera/projects/egdir`.
The product direction is a keyboard-first, tmux-centered workspace manager:
projects know their repo and environment; workspaces are isolated copies on a
local or remote Linux host; sessions are real Claude/Codex/shell/tmux
processes; services, previews, databases, browsers, OAuth, and webhooks belong
to the workspace. Do not turn this into a GUI-first or mouse-first product.

## What has been built

1. `box/workspace.py` implements local Git source capture/export.
   `bin/egdir-workspace capture --from PATH --to PATH` copies tracked working
   files (including staged/unstaged edits and deletions); explicitly selected
   untracked files use `--include`. It leaves source files, HEAD, and index
   unchanged, rejects ignored files, LFS, submodules, conflicts, escaping
   symlinks, and concurrent source changes. `export` writes a binary-capable
   `.git/egdir-changes.patch` relative to the captured baseline.
2. `box/runtime.py` is a host-side prototype. It creates named Docker
   workspaces with separate networks, app/code/home/database volumes, a
   private Postgres container, a non-root terminal container, persistent tmux,
   loopback-only app ports, `inspect/list/start/stop/attach/claude` commands,
   and an optional Norns recipe.
3. `bin/egdir-remote` wraps the prototype over SSH. `tunnel NAME
   --local-port PORT` forwards a workspace app to the Mac. `create --recipe
   norns --from PATH` captures a local checkout, uploads it, and starts the
   remote Norns recipe. `docs/workspaces.md` and
   `docs/remote-prototype.md` describe the design and commands.
4. `tests/test_workspace.py` has five passing source-transfer tests.
   `tests/host_smoke.py` is a mutating integration test for the demo
   workspaces; read its scope before running.

## Remote host state

SSH target: `amackera@10.0.0.143`.
Prototype installation: `~/.local/share/egdir-prototype`.
Records: `~/.local/state/egdir/workspaces`.
Docker resources use label `dev.egdir.workspace`.
Existing host Norns containers are `nornsctl-dev-norns` and
`nornsctl-dev-postgres`; do not restart or modify them.

Running workspaces:

- `demo-a`, app loopback tunnel previously used `127.0.0.1:18400`.
- `demo-b`, app loopback tunnel previously used `127.0.0.1:18401`; Claude
  was installed and successfully answered `workspace agent ready` after the
  user re-authenticated.
- `norns-dev`, recipe `norns`, ready and running. It was created from local
  Norns commit `e42e028be70adcef49a8ec6ff00bb937e95a5310`, with a clean local
  checkout and no untracked files. Its fresh Postgres is isolated; its app is
  internal port 4001 and currently mapped on the host at `127.0.0.1:32771`.
  Its tmux session has `shell` and `app` windows. Its setup/dependency install
  and all migrations completed successfully. It has not yet been attached or
  tested through a Mac tunnel in this final recipe.

Useful commands from the repo:

```bash
export EGDIR_HOST=amackera@10.0.0.143
bin/egdir-remote inspect norns-dev
bin/egdir-remote tunnel norns-dev --local-port 18402
bin/egdir-remote attach norns-dev
```

Inside nested tmux, `Ctrl-b Ctrl-b d` may be needed to detach the inner
session. The currently running Norns app uses the dev configuration and fresh
database. It is separate from the host's Norns on port 4000.

## Immediate next work

First verify `norns-dev` from the Mac: open a tunnel on 18402, curl it, and
attach to its actual tmux session. Then fix and harden the prototype before
adding features:

- Add a real project manifest/recipe instead of hardcoded `smoke` and `norns`.
- Make source transfer robust: preserve `.git/egdir.json` metadata correctly,
  avoid copying snapshot internals into project runtime, and add export/import
  for arbitrary project files.
- Fix lifecycle bookkeeping and cleanup for partial failed creates; add an
  explicit destroy command with confirmation. Do not delete existing user
  resources implicitly.
- Persist the database password safely in the workspace record or secret
  store; currently runtime state relies on Compose-generated env handling.
- Ensure `start` recreates Norns Compose services and tmux windows reliably;
  ensure `stop/start` preserve volumes and do not affect other workspaces.
- Attach Claude/Codex as a real session without copying expired host OAuth
  tokens by default. Prefer explicit login or an approved credential flow.
- Add service discovery/readiness and stable workspace IDs. Keep databases
  private; previews bind to loopback and are forwarded over SSH.
- Add `destroy`, status JSON, logs, file inbox/artifact export, and then wire
  the runtime to project source capture. Browser isolation, stable HTTPS,
  OAuth callbacks, webhooks, tunnels beyond SSH, and Norns gard binding come
  after this vertical slice.

## Validation already completed

The host smoke test passed: demo-a and demo-b have independent networks and
databases; a write to demo-a did not change demo-b; demo-a files and DB data
survived stop/start; the existing Norns container's ID/start time was
unchanged; terminal attach/detach left tmux alive; both previews responded.
Local source tests and Python AST syntax checks passed. Run
`python3 -m unittest discover -s tests -v` from this repo.

The worktree is intentionally uncommitted and contains the user's prototype
changes. Preserve them, inspect diffs before editing, and do not reset or
discard them.
