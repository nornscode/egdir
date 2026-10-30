# Remote workspace runtime

A workspace is one terminal container, one private Postgres, one Docker
network, and persistent code, home, and database volumes on a Linux host.
A recipe describes the stack inside it: several components (repositories),
each with its own directory under `/workspace`, setup and run commands,
port, and environment, sharing the container, the tmux session `work`, and
the database server. The runtime installs separately from the existing
Egdir tmux setup and never restarts the host's tmux server.

## Install and run

From this repository, with a Linux host that has Docker and Python 3.9+:

```bash
export EGDIR_HOST=user@host
bin/egdir-remote install --build smoke        # copies the runtime, builds the image
bin/egdir-remote recipes
bin/egdir-remote create demo --recipe smoke-pair
bin/egdir-remote list
bin/egdir-remote tunnel demo --local-port 18400   # web -> 18400, api -> 18401
bin/egdir-remote attach demo
```

`attach` opens the workspace's real tmux session: a `shell` window plus
one window per component, each running that component's `run` command
in its directory with its environment loaded. `Ctrl-b d` detaches without
stopping anything. In nested tmux, `Ctrl-b Ctrl-b d` sends the prefix
through to the inner session.

Component ports bind only to the host's loopback and reach the laptop over
`tunnel`, which forwards every component (or `--component NAME`) starting
at `--local-port`. Databases are never published.

```bash
bin/egdir-remote inspect demo            # JSON: components, box_address (loopback on the box), readiness, windows
bin/egdir-remote logs demo web --tail 50 # what a component's tmux window shows
bin/egdir-remote logs demo db            # the Postgres container log
bin/egdir-remote stop demo               # containers stop; files and data stay
bin/egdir-remote start demo              # recreates services and tmux windows
bin/egdir-remote destroy demo            # lists what is lost, asks you to type the name
```

`destroy` removes only resources labelled `dev.egdir.workspace=<id>` for
that workspace and refuses if anything is labelled otherwise. A failed
create leaves its record in state `failed` for inspection; `destroy` cleans
it up. `--yes` skips the prompt for scripts.

## Picker

`bin/egdir-ui` is a keyboard picker over the same commands, made for a tmux
popup. In `~/.tmux.conf`:

```
bind e display-popup -E -w 90% -h 85% -e EGDIR_HOST=user@host "/path/to/egdir/bin/egdir-ui"
```

`j`/`k` move, Enter attaches (a new window of your session runs the real
tmux session; the popup closes), `t` opens a tunnel window, `l` shows a
component's or the database's log, `i` inspects, `s`/`x` start and stop,
`n` creates from a recipe, `d` destroys after you type the name, `c` adds a
Claude window, `w` reads a window inside the workspace, `m` types a line
into one (give Claude a task, or answer its prompt, without attaching),
`q` quits. `p` (or `:`) opens the command palette: type a few letters of
any action on any workspace or window, such as `mes norns cla` for
"message norns-dev:claude", and Enter runs it. `egdir-ui --palette` starts
there, which suits a second tmux binding such as `prefix C-p`. Normal keys pass through to whatever you attach
to; the picker only exists while the popup is open.

## Recipes

Recipes are JSON files in `runtime/recipes/`, installed with the runtime.
`--recipe-file PATH` uploads a recipe of your own with the sources instead.

```json
{
  "version": 1,
  "name": "norns",
  "image": "egdir-workspace:norns",
  "dockerfile": "Dockerfile.norns",
  "databases": ["norns", "norns_test"],
  "components": {
    "norns": {
      "source": "~/projects/norns",
      "requires": ["mix.exs"],
      "setup": "mix local.hex --force && mix local.rebar --force && mix deps.get && mix setup",
      "run": "mix phx.server",
      "port": 4001,
      "ready": "/",
      "env": {"DATABASE_URL": "${DB_URL_norns}", "TEST_DATABASE_URL": "${DB_URL_norns_test}"}
    }
  }
}
```

- `image` and optional `dockerfile` (under `runtime/`) are shared by the
  whole workspace: a stack with Elixir and Python components needs an
  image with both. `egdir-remote install --build NAME` builds it.
- `databases` are created on the workspace's own Postgres. Each one is
  offered to components as `${DB_URL_<name>}`; `DB_HOST`, `DB_PORT`,
  `DB_USER`, and `DB_PASSWORD` exist too. Write `$$` for a literal `$`.
- Each component gets `/workspace/<path>` (default: its name), a tmux
  window named after it, and an env file at `~/.egdir/env/<name>` in the
  workspace home that its `setup` and `run` commands source. `PORT` is set
  when `port` is declared. One component may use `"path": "."` only when
  it is alone.
- A component's checkout comes from `--from NAME=PATH` on create, or from
  its `source` default when that path exists on the laptop. `seed` names a
  directory shipped with the runtime for sample apps. `requires` lists
  files the checkout must contain.

Several repositories in one workspace is the normal case, because a
product is usually a few checkouts. Give each its own component; they share the
container, the session, and the database server, and each gets its own
database, port, and window.

## Sources and changes

`create --from` captures the local checkout with `box/workspace.py`
(tracked files including uncommitted edits; `--include NAME=FILE` adds an
untracked file), uploads the snapshot, and copies it into the workspace
with its history and `.git/egdir.json`. The laptop checkout is never
modified.

```bash
bin/egdir-remote create norns-dev --recipe norns --from norns=~/projects/norns
bin/egdir-remote export norns-dev --to /tmp/norns-result          # one component: no --component needed
bin/egdir-remote export demo --component web --to /tmp/web-result --include notes.txt
bin/egdir-remote upload demo ./design.md ./fixture.sql             # lands in ~/inbox inside the workspace
```

`export` copies the component out of the container and writes a new Git
checkout whose `.git/egdir-changes.patch` holds only the changes made since
capture, separate from the edits you started with. Components seeded from
the runtime's samples cannot be exported, since they have no captured
baseline.

## Agents

```bash
bin/egdir-remote claude demo                 # copies the host's claude binary, opens a claude window
bin/egdir-remote claude demo --import-auth   # also copies the host's Claude credential file
```

By default no credentials are copied; log in with `/login` in the window.
`--import-auth` copies a private snapshot of the host's login whose refresh
is not synchronised, so separate logins are preferable for long-lived use.
No permissions are bypassed inside the workspace.

`claude NAME` also installs egdir's hook, so the window reports a state:
`working`, `waiting` (it asked something), `idle`, `done`; `shell` means no
agent runs there. The picker shows it on the row, in yellow when an agent
is waiting. The image needs python3 for the hook; the Norns image has it
after a rebuild. Every window inside a workspace can be read and typed into without
attaching, the same way `egdir tail` and `egdir send` drive session `main`
on an installed box:

```bash
bin/egdir-remote windows norns-dev                      # JSON: name, state, path, last activity, bell
bin/egdir-remote tail norns-dev claude 60               # what the claude window shows
bin/egdir-remote send norns-dev claude fix the failing setup test
bin/egdir-remote send norns-dev claude y                # answer a prompt
```

On the box itself the target is `workspace:window`: `egdir tail
norns-dev:claude`, `egdir send norns-dev:claude y`, and `egdir status`
lists those windows after the ones in `main`. `egdir workspace <command>`
is the runtime CLI (list, create, start, stop, claude, destroy, ...). Fulla
runs those commands through `egdir_exec`. See the workspace plan.

## On the host

Records live in `~/.local/state/egdir/workspaces/<name>.json`, the
database password in `<name>.secret` (mode 600; compose files hold only
`${VAR:?}` references and are interpolated from the runtime's process
environment), and the installation under `~/.local/share/egdir-prototype`.
Uploads pass through `incoming/` and exports through `outgoing/` there and
are removed when done. `python3 ~/.local/share/egdir-prototype/box/runtime.py`
is the same CLI without the SSH wrapper.

Workspaces created before recipes (`demo-a`, `demo-b`, `norns-dev` on the
first host) keep working: their one component is called `app`, and their
password is recovered from the database container into a secret file the
first time `start` needs it.

`tests/host_smoke.py` is an explicit integration check for `demo-a` and
`demo-b`: it increments demo-a's counter and restarts it, and checks that
the host's `nornsctl-dev-norns` container was not restarted. Local unit
tests: `python3 -m unittest discover -s tests -v`.

## Not yet

Secrets for components (API keys an agent needs), browser isolation,
stable HTTPS ingress, OAuth callbacks, webhooks, tunnels beyond SSH, and
Norns gard binding. Separate Docker networks prevent accidental shared
services, not all outbound LAN access. Containers do not receive the
Docker socket.
