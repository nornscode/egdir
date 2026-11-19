#!/usr/bin/env python3
"""Host-side isolated workspace runtime. Never changes existing tmux sessions.

A workspace is one terminal container, one private Postgres, one Docker
network, and persistent code/home/database volumes. A recipe describes the
stack inside it: several components (repositories), each with its own
directory under /workspace, setup and run commands, port, and environment,
sharing the container, the tmux session `work`, and the database server.
"""
import argparse
import json
import os
from pathlib import Path, PurePosixPath
import re
import secrets
import shlex
import shutil
import socket
import string
import subprocess
import sys
import tempfile
import time
import urllib.error
from urllib.request import urlopen

ROOT = Path(__file__).resolve().parents[1]
STATE = Path(os.environ.get("EGDIR_STATE", str(Path.home() / ".local/state/egdir/workspaces")))
# Thread records sit beside the workspace records; the eg supervisor writes them.
THREADS = Path(os.environ.get("EGDIR_THREADS", str(STATE.parent / "threads")))
# The box's secrets: what ${NAME} in a component's env is filled from, the
# same file eg workspace up reads on a host. Values go only into the env
# files inside the container, never into a record or the compose file.
SECRETS = Path(os.environ.get("EGDIR_SECRETS", str(Path.home() / ".config/egdir/env")))
INCOMING = ROOT / "incoming"
OUTGOING = ROOT / "outgoing"
RECIPES = ROOT / "runtime/recipes"
LABEL = "dev.egdir.workspace"
MAIN = "main"  # the host workspace at ~/projects; every other tmux session is a host workspace too
RECIPE = "egdir.json"  # a host workspace's recipe, at the root of its folder, in the schema of runtime/recipes
NAME = r"[a-z][a-z0-9-]{0,39}"
DBNAME = r"[a-z][a-z0-9_]{0,62}"
HOME = "/home/workspace"
ENV_DIR = HOME + "/.egdir/env"

# Workspaces created before recipes existed. Their containers already carry
# DATABASE_URL, and their one component runs in a tmux window called "app".
LEGACY = {
    "smoke": {"version": 1, "name": "smoke", "image": "egdir-workspace:dev", "databases": ["workspace"],
              "components": {"app": {"path": ".", "run": "python app.py", "port": 4000, "ready": "/", "env": {}}}},
    "norns": {"version": 1, "name": "norns", "image": "egdir-workspace:norns", "databases": ["workspace", "workspace_test"],
              "components": {"app": {"path": ".", "run": "mix phx.server", "port": 4001, "ready": "/", "env": {}}}},
}


def run(*args, **kwargs):
    """Run a command, discarding its stdout unless asked; our own stdout is for results."""
    kwargs.setdefault("stdout", subprocess.DEVNULL)
    return subprocess.run(args, check=True, text=True, **kwargs)


def stream(*args, **kwargs):
    return subprocess.run(args, check=True, text=True, stdout=sys.stderr, **kwargs)


def output(*args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()


def quiet(*args):
    return subprocess.run(args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0


def now():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def name(value):
    if not re.fullmatch(NAME, value):
        raise argparse.ArgumentTypeError("use lowercase letters, digits, and hyphens; start with a letter")
    return value


# Records and secrets

def record_path(workspace):
    return STATE / (workspace + ".json")


def save(record):
    path = record_path(record["name"])
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(record, indent=2) + "\n")
    tmp.replace(path)


def load(value):
    path = record_path(value)
    if not path.is_file():
        for candidate in records():
            if candidate["id"] == value:
                return candidate
        raise ValueError(f"no workspace named {value}")
    return json.loads(path.read_text())


def records():
    for path in sorted(STATE.glob("*.json")):
        if not path.name.endswith(".compose.json"):
            yield json.loads(path.read_text())


# Threads: the eg supervisor writes one record per thread, a worktree per
# component under the thread's directory. See docs/threads.md. Membership
# is the directory: a window belongs to the thread whose dir holds its cwd.

def threads():
    """Thread records from the state directory, by name. No directory means no
    threads; a file that is not a thread record is skipped, so a half-written
    one never breaks status."""
    found = []
    for path in sorted(THREADS.glob("*.json")) if THREADS.is_dir() else []:
        try:
            record = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        if isinstance(record, dict) and record.get("name") and record.get("dir"):
            found.append(record)
    return found


def archived(record):
    """An archived thread's record; closed_at is what archived_at was called before."""
    return bool(record.get("archived_at") or record.get("closed_at"))


def thread_state(record):
    """open, settled (its windows stopped, its worktrees kept), or archived."""
    if archived(record):
        return "archived"
    return "settled" if record.get("settled_at") else "open"


def thread_of(path, workspace_id, records):
    """The name of the open thread of workspace_id whose directory holds path, or "".
    Paths compare as POSIX paths, since container paths are read from the host; the
    deepest directory wins, and a record without a workspace matches any."""
    cwd = PurePosixPath(path)
    best, depth = "", -1
    for record in records:
        if archived(record) or record.get("workspace_id", workspace_id) not in (workspace_id, ""):
            continue
        root = PurePosixPath(record["dir"])
        if (cwd == root or root in cwd.parents) and len(root.parts) > depth:
            best, depth = record["name"], len(root.parts)
    return best


# Host workspaces: every tmux session on the box is one, named after its folder
# (#{session_path}), with its repositories side by side and threads/ beside them.
# `main` is the one at ~/projects. eg's own grouped sessions (eg-*) share main's
# windows and are not workspaces.

def host_sessions():
    """Every tmux session on the box as name -> folder, eg's own excepted; {} when tmux is not running."""
    result = subprocess.run(["tmux", "list-sessions", "-F", "#{session_name}|#{session_path}"], capture_output=True, text=True)
    found = {}
    for line in result.stdout.splitlines() if result.returncode == 0 else []:
        sname, _, path = line.partition("|")
        if sname and not sname.startswith("eg-"):
            found[sname] = path
    return found


def work_folders():
    """Workspace folders under ~/work ($EGDIR_WORK) as name -> folder: the workspaces eg made or
    adopted on this box, whether or not their session is open. A running one is in host_sessions()
    too, and that entry wins, so a stopped workspace's threads still list under its name."""
    root = Path(os.environ.get("EGDIR_WORK") or Path.home() / "work")
    try:
        return {p.name: p.as_posix() for p in sorted(root.iterdir()) if p.is_dir() and not p.name.startswith(".")}
    except OSError:
        return {}


def folder_threads(sessions, found):
    """Threads a workspace folder holds under threads/ that no record describes yet: one open
    thread per directory, named after it, belonging to the folder's session."""
    recorded = {PurePosixPath(record["dir"]) for record in found}
    rows = []
    for sname, folder in sorted(sessions.items()):
        try:
            dirs = sorted(p for p in (Path(folder) / "threads").iterdir() if p.is_dir())
        except OSError:
            continue
        for path in dirs:
            if PurePosixPath(path.as_posix()) not in recorded:
                rows.append({"name": path.name, "dir": path.as_posix(), "workspace_id": sname})
    return rows


def session_holding(path, sessions):
    """The session whose folder's threads/ holds path, or ""."""
    target = PurePosixPath(path)
    for sname, folder in sessions.items():
        root = PurePosixPath(folder) / "threads"
        if root in target.parents:
            return sname
    return ""


def session_threads(sname, sessions, found):
    """The threads of host session sname: records addressed to it or held by its folder,
    and the folder's unrecorded thread directories, all tagged with the session."""
    folder = {sname: sessions[sname]} if sname in sessions else {}
    mine = [record for record in found
            if record.get("workspace_id") == sname or session_holding(record["dir"], folder) == sname]
    return [{**record, "workspace_id": sname} for record in mine] + folder_threads(folder, found)


def thread_rows(found=None, workspaces=None, sessions=None):
    """One row per thread for `egdir threads`: name, workspace, branch, open, settled, or archived, dir.
    A managed workspace shows by name, a host workspace by its session; any other id as itself.
    Threads are the supervisor's records plus the threads/ directories of each session's folder."""
    names = {w.get("id"): w["name"] for w in (records() if workspaces is None else workspaces)}
    sessions = {**work_folders(), **host_sessions()} if sessions is None else sessions
    found = threads() if found is None else found
    rows = []
    for record in [*found, *folder_threads(sessions, found)]:
        workspace = record.get("workspace_id") or "main"
        label = names.get(workspace) or session_holding(record["dir"], sessions) or workspace
        rows.append((record["name"], label, record.get("branch") or record["name"],
                     thread_state(record), record["dir"]))
    return sorted(rows, key=lambda row: (row[0], row[1]))


def secret_path(record):
    return STATE / (record["name"] + ".secret")


def write_secret(record, data):
    fd = os.open(secret_path(record), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as file:
        json.dump(data, file)


def secret(record):
    path = secret_path(record)
    if path.is_file():
        return json.loads(path.read_text())
    # Older workspaces kept the password only inside the database container. Recover it once.
    env = output("docker", "inspect", "--format", "{{range .Config.Env}}{{println .}}{{end}}", record["db"]).splitlines()
    password = next((line.split("=", 1)[1] for line in env if line.startswith("POSTGRES_PASSWORD=")), None)
    if not password:
        raise ValueError("no database password is recorded for this workspace")
    data = {"db_password": password}
    write_secret(record, data)
    return data


# Recipes

def load_recipe(ref):
    path = Path(ref)
    if path.suffix != ".json":
        if not re.fullmatch(NAME, ref):
            raise ValueError(f"invalid recipe name {ref!r}")
        path = RECIPES / (ref + ".json")
    if not path.is_file():
        raise ValueError(f"no recipe at {path}")
    try:
        return validate_recipe(json.loads(path.read_text()))
    except ValueError as error:
        raise ValueError(f"{path}: {error}") from None


def validate_recipe(recipe):
    if not isinstance(recipe, dict) or recipe.get("version") != 1:
        raise ValueError("recipe version must be 1")
    for key in ("name", "image"):
        if not isinstance(recipe.get(key), str) or not recipe[key]:
            raise ValueError(f"recipe needs a string {key}")
    if not re.fullmatch(NAME, recipe["name"]):
        raise ValueError("recipe name must be lowercase letters, digits, and hyphens")
    if "dockerfile" in recipe and not isinstance(recipe["dockerfile"], str):
        raise ValueError("dockerfile must be a string")
    databases = recipe.setdefault("databases", [])
    if not isinstance(databases, list) or len(set(databases)) != len(databases) \
            or not all(isinstance(d, str) and re.fullmatch(DBNAME, d) for d in databases):
        raise ValueError("databases must be a list of distinct names: lowercase letters, digits, underscores")
    components = recipe.get("components")
    if not isinstance(components, dict) or not components:
        raise ValueError("recipe needs at least one component")
    paths, ports = set(), set()
    for cname, component in components.items():
        if not re.fullmatch(NAME, cname) or cname in ("shell", "claude", "db"):
            raise ValueError(f"invalid component name {cname!r}")
        if not isinstance(component, dict):
            raise ValueError(f"component {cname} must be an object")
        path = PurePosixPath(component.setdefault("path", cname))
        if path.is_absolute() or ".." in path.parts or str(path) in paths:
            raise ValueError(f"component {cname}: path must be relative, inside the workspace, and unique")
        paths.add(str(path))
        for key in ("setup", "run", "seed", "source", "ready"):
            if key in component and not isinstance(component[key], str):
                raise ValueError(f"component {cname}: {key} must be a string")
        if "seed" in component and ".." in PurePosixPath(component["seed"]).parts:
            raise ValueError(f"component {cname}: seed must be a directory inside the runtime installation")
        port = component.get("port")
        if port is not None and (not isinstance(port, int) or isinstance(port, bool) or not 1 <= port <= 65535 or port in ports):
            raise ValueError(f"component {cname}: port must be a unique integer between 1 and 65535")
        if port is not None:
            ports.add(port)
        requires = component.setdefault("requires", [])
        if not isinstance(requires, list) or not all(isinstance(r, str) for r in requires):
            raise ValueError(f"component {cname}: requires must be a list of paths")
        env = component.setdefault("env", {})
        if not isinstance(env, dict) or not all(isinstance(k, str) and isinstance(v, str) for k, v in env.items()):
            raise ValueError(f"component {cname}: env must map strings to strings")
    if "." in paths and len(components) > 1:
        raise ValueError("a component at the workspace root cannot share the workspace with others")
    return recipe


def manifest(record):
    if "manifest" in record:
        return record["manifest"]
    return LEGACY[record["recipe"]]


def components(record):
    return manifest(record)["components"]


def workdir(record, cname):
    return str(PurePosixPath("/workspace") / components(record)[cname]["path"])


# Environment

def common_env(record, password):
    env = {"EGDIR_WORKSPACE": record["name"], "DB_HOST": "db", "DB_PORT": "5432",
           "DB_USER": "workspace", "DB_PASSWORD": password}
    for database in manifest(record)["databases"]:
        env["DB_URL_" + database] = f"postgresql://workspace:{password}@db:5432/{database}"
    if "manifest" not in record:
        env["DATABASE_URL"] = env["DB_URL_workspace"]
        env["TEST_DATABASE_URL"] = env.get("DB_URL_workspace_test", env["DB_URL_workspace"])
    return env


def host_secrets():
    """KEY=VALUE lines of SECRETS (an optional export prefix, quotes, # comments), or nothing when the file is missing."""
    values = {}
    try:
        text = SECRETS.read_text()
    except OSError:
        return values
    for line in text.splitlines():
        line = line.strip()
        if line.startswith("export "):
            line = line[len("export "):].strip()
        if not line or line.startswith("#"):
            continue
        key, sep, value = line.partition("=")
        if sep:
            values[key.strip()] = value.strip().strip("'\"")
    return values


def substitution_env(record, password):
    """What ${NAME} resolves against: the secrets, then the database variables, which win."""
    return {**host_secrets(), **common_env(record, password)}


def component_env(record, cname, common):
    component = components(record)[cname]
    env = {}
    if component.get("port") is not None:
        env["PORT"] = str(component["port"])
    for key, value in component["env"].items():
        try:
            env[key] = string.Template(value).substitute(common)
        except KeyError as error:
            raise ValueError(f"component {cname}: env {key} references unknown ${error.args[0]}"
                             f" (not a database variable and not in {SECRETS})") from None
        except ValueError:
            raise ValueError(f"component {cname}: env {key} has a malformed $ reference; write $$ for a literal $") from None
    return env


def env_file(cname):
    return f"{ENV_DIR}/{cname}"


def write_env_files(record):
    common = substitution_env(record, secret(record)["db_password"])
    for cname in components(record):
        content = "".join(f"{key}={shlex.quote(value)}\n" for key, value in component_env(record, cname, common).items())
        run("docker", "exec", "-i", "-u", "workspace", record["container"], "sh", "-c",
            f"umask 077 && mkdir -p {ENV_DIR} && cat > {env_file(cname)}", input=content)


def with_env(cname, command):
    file = env_file(cname)
    return f"if [ -f {file} ]; then set -a; . {file}; set +a; fi; {command}"


def docker(record, *args):
    return run("docker", "exec", record["container"], *args)


def exec_component(record, cname, command):
    stream("docker", "exec", "-u", "workspace", "-w", workdir(record, cname), record["container"],
           "bash", "-c", with_env(cname, command))


# Database

def db_ready(record):
    # The image's first-run init serves a temporary server on the unix socket only;
    # checking over TCP waits for the real one.
    return quiet("docker", "exec", record["db"], "pg_isready", "-h", "127.0.0.1", "-U", "workspace", "-d", "postgres")


def wait_db(record):
    streak = 0
    for _ in range(120):
        streak = streak + 1 if db_ready(record) else 0
        if streak == 2:
            return
        time.sleep(0.5)
    raise ValueError("database did not become ready; see `logs <name> db`")


def ensure_databases(record):
    wanted = manifest(record)["databases"]
    if not wanted:
        return
    existing = output("docker", "exec", record["db"], "psql", "-U", "workspace", "-d", "postgres",
                      "-XAtc", "SELECT datname FROM pg_database").split()
    for database in wanted:
        if database not in existing:
            run("docker", "exec", record["db"], "createdb", "-U", "workspace", database)


# tmux

def windows(record):
    result = subprocess.run(["docker", "exec", record["container"], "tmux", "list-windows", "-t", "work", "-F", "#{window_name}"],
                            capture_output=True, text=True)
    return result.stdout.split() if result.returncode == 0 else []


def ensure_session(record):
    if not quiet("docker", "exec", record["container"], "tmux", "has-session", "-t", "work"):
        docker(record, "tmux", "new-session", "-d", "-s", "work", "-n", "shell", "-c", "/workspace", "bash")


def ensure_windows(record):
    ensure_session(record)
    present = windows(record)
    for cname, component in components(record).items():
        if component.get("run") and cname not in present:
            docker(record, "tmux", "new-window", "-d", "-t", "work", "-n", cname, "-c", workdir(record, cname),
                   with_env(cname, component["run"] + "; exec bash"))


# Readiness

def host_address(record, cname):
    port = components(record)[cname].get("port")
    if port is None:
        return None
    result = subprocess.run(["docker", "port", record["container"], f"{port}/tcp"], capture_output=True, text=True)
    lines = result.stdout.split()
    return lines[0] if result.returncode == 0 and lines else None


def component_ready(record, cname):
    address = host_address(record, cname)
    if not address:
        return False
    try:
        with urlopen("http://" + address + components(record)[cname].get("ready", "/"), timeout=1) as response:
            return response.status < 500
    except urllib.error.HTTPError as error:
        return error.code < 500
    except (OSError, ValueError):
        return False


def wait_ready(record, timeout=240):
    pending = {c for c, spec in components(record).items() if spec.get("port") is not None}
    deadline = time.monotonic() + timeout
    while pending and time.monotonic() < deadline:
        pending = {c for c in pending if not component_ready(record, c)}
        if pending:
            time.sleep(0.5)
    if pending:
        raise ValueError("not ready: " + ", ".join(sorted(pending)) + "; see `logs <name> <component>`")


# Compose

def compose_document(record):
    spec = manifest(record)
    ports = sorted(c["port"] for c in spec["components"].values() if c.get("port") is not None)
    keys = common_env(record, "").keys()
    return {
        "services": {"app": {
            "image": spec["image"], "container_name": record["container"], "restart": "unless-stopped",
            "labels": {LABEL: record["id"]},
            "environment": {key: "${" + key + ":?}" for key in keys},
            "ports": [f"127.0.0.1::{port}" for port in ports],
            "networks": ["workspace"], "volumes": ["code:/workspace", "home:" + HOME]}},
        "networks": {"workspace": {"external": True, "name": record["network"]}},
        "volumes": {key: {"external": True, "name": volume} for key, volume in zip(("code", "home"), record["volumes"])},
    }


def compose_up(record):
    # Secrets are interpolated from this process's environment only; the file holds references.
    env = dict(os.environ, **common_env(record, secret(record)["db_password"]))
    run("docker", "compose", "-p", record["id"], "-f", record["compose"], "up", "-d", "--no-build", env=env)


# Lifecycle

def create(args):
    STATE.mkdir(parents=True, exist_ok=True, mode=0o700)
    source_dir = Path(args.source_dir).resolve() if args.source_dir else None
    if source_dir and (not source_dir.is_dir() or not source_dir.is_relative_to(INCOMING.resolve())):
        raise ValueError("--source-dir must be an uploaded directory under the runtime's incoming directory")
    try:
        record, sources, seeds = reserve(args, source_dir)
    except ValueError:
        # Nothing was reserved, so the upload has no owner; do not leave it behind.
        if source_dir:
            shutil.rmtree(source_dir, ignore_errors=True)
        raise
    try:
        provision(record, record["manifest"], source_dir, sources, seeds)
    except Exception as error:
        record["state"] = "failed"
        record["error"] = f"{type(error).__name__}: {error}"[:500]
        save(record)
        raise
    print(json.dumps(status(record), indent=2))


def reserve(args, source_dir):
    """Validate the recipe and sources, then write the record exclusively."""
    if args.name == MAIN:
        raise ValueError(f"'{MAIN}' names the box's own tmux session; pick another workspace name")
    ref = args.recipe
    if not ref and source_dir and (source_dir / "recipe.json").is_file():
        ref = str(source_dir / "recipe.json")
    spec = load_recipe(ref or "smoke")
    sources, seeds = {}, {}
    for cname, component in spec["components"].items():
        src = source_dir / cname if source_dir else None
        if src and src.is_dir():
            if not (src / ".git/egdir.json").is_file():
                raise ValueError(f"component {cname}: uploaded source is not an Egdir snapshot")
            missing = [r for r in component["requires"] if not (src / r).exists()]
            if missing:
                raise ValueError(f"component {cname}: source lacks {', '.join(missing)}")
            sources[cname] = json.loads((src / ".git/egdir.json").read_text())
        elif component.get("seed"):
            seed = (ROOT / component["seed"]).resolve()
            if not seed.is_relative_to(ROOT) or not seed.is_dir():
                raise ValueError(f"component {cname}: seed directory {component['seed']} is missing")
            seeds[cname] = seed
        else:
            raise ValueError(f"component {cname} needs a source; create with --from {cname}=PATH")
    path = record_path(args.name)
    if path.exists():
        raise ValueError(f"workspace {args.name} already exists (state {json.loads(path.read_text()).get('state')}); destroy it first")
    prefix = "egdir-ws-" + args.name + "-" + secrets.token_hex(4)
    record = {"version": 2, "name": args.name, "id": prefix, "container": prefix, "db": prefix + "-db",
              "network": prefix, "volumes": [prefix + "-code", prefix + "-home", prefix + "-db"],
              "recipe": spec["name"], "manifest": spec, "image": spec["image"], "state": "creating",
              "created": now(), "sources": sources, "source_dir": str(source_dir) if source_dir else None}
    # Exclusive reservation prevents duplicate creation for the same name.
    with path.open("x") as file:
        json.dump(record, file)
    return record, sources, seeds


def provision(record, spec, source_dir, sources, seeds):
    prefix = record["id"]
    write_secret(record, {"db_password": secrets.token_urlsafe(24)})
    label = LABEL + "=" + prefix
    run("docker", "network", "create", "--label", label, record["network"])
    for volume in record["volumes"]:
        run("docker", "volume", "create", "--label", label, volume)
    env = dict(os.environ, POSTGRES_PASSWORD=secret(record)["db_password"])
    run("docker", "run", "-d", "--name", record["db"], "--label", label, "--restart", "unless-stopped",
        "--network", record["network"], "--network-alias", "db", "-e", "POSTGRES_PASSWORD",
        "-e", "POSTGRES_USER=workspace", "-e", "POSTGRES_DB=" + (spec["databases"][0] if spec["databases"] else "workspace"),
        "-v", record["volumes"][2] + ":/var/lib/postgresql/data", "postgres:16-alpine", env=env)
    compose = STATE / (record["name"] + ".compose.json")
    compose.write_text(json.dumps(compose_document(record), indent=2) + "\n")  # JSON is valid YAML.
    record["compose"] = str(compose)
    save(record)
    compose_up(record)
    wait_db(record)
    ensure_databases(record)
    write_env_files(record)
    for cname in spec["components"]:
        directory = workdir(record, cname)
        run("docker", "exec", "-u", "0", record["container"], "mkdir", "-p", directory)
        origin = source_dir / cname if cname in sources else seeds[cname]
        run("docker", "cp", str(origin) + "/.", record["container"] + ":" + directory)
        run("docker", "exec", "-u", "0", record["container"], "chown", "-R", "workspace:workspace", directory)
        if cname in seeds and not quiet("docker", "exec", record["container"], "test", "-e", directory + "/.git"):
            exec_component(record, cname, "git init -q && git add -A && "
                           "git -c user.name=Egdir -c user.email=egdir@localhost commit -qm 'Seed workspace component'")
    for cname, component in spec["components"].items():
        if component.get("setup"):
            print(f"[{record['name']}] setup {cname}", file=sys.stderr, flush=True)
            exec_component(record, cname, component["setup"])
    ensure_windows(record)
    wait_ready(record)
    record["state"] = "ready"
    if source_dir:
        shutil.rmtree(source_dir)
        record["source_dir"] = None
    save(record)


def start(record):
    if record.get("state") == "failed":
        raise ValueError("workspace creation failed; destroy it and create it again")
    run("docker", "start", record["db"])
    wait_db(record)
    if record.get("compose"):
        compose_up(record)
    else:
        run("docker", "start", record["container"])
    if "manifest" in record:
        ensure_databases(record)
        write_env_files(record)
    ensure_windows(record)
    wait_ready(record)
    record["state"] = "ready"
    save(record)


def stop(record):
    run("docker", "stop", record["container"], record["db"])
    record["state"] = "stopped"
    save(record)


def resources(record):
    yield "container", record["container"]
    yield "container", record["db"]
    yield "network", record["network"]
    for volume in record["volumes"]:
        yield "volume", volume


def owner(kind, ref):
    """The workspace id a Docker resource is labelled with, None if it does not exist."""
    command = ["docker", "inspect", "--type", kind] if kind == "container" else ["docker", kind, "inspect"]
    path = ".Config.Labels" if kind == "container" else ".Labels"
    result = subprocess.run(command + ["--format", "{{index " + path + " \"" + LABEL + "\"}}", ref],
                            capture_output=True, text=True)
    return result.stdout.strip() if result.returncode == 0 else None


def destroy_plan(record):
    plan, foreign = [], []
    for kind, ref in resources(record):
        label = owner(kind, ref)
        if label is None:
            plan.append((kind, ref, "missing"))
        elif label == record["id"]:
            plan.append((kind, ref, "remove"))
        else:
            foreign.append(f"{kind} {ref}")
    if foreign:
        raise ValueError("refusing to destroy: not labelled for this workspace: " + ", ".join(foreign))
    return plan


def destroy(record, yes):
    plan = destroy_plan(record)
    print(f"Destroying workspace {record['name']} ({record['id']}). Data in these volumes is lost:")
    for kind, ref, action in plan:
        print(f"  {action:7} {kind} {ref}")
    if not yes:
        if not sys.stdin.isatty():
            raise ValueError("pass --yes to destroy without a prompt")
        if input(f"Type {record['name']} to confirm: ").strip() != record["name"]:
            raise ValueError("aborted")
    for kind, ref, action in plan:
        if action == "remove" and kind == "container":
            run("docker", "rm", "-f", ref)
    for kind, ref, action in plan:
        if action == "remove" and kind != "container":
            run("docker", kind, "rm", ref)
    for path in (record_path(record["name"]), secret_path(record), Path(record.get("compose") or "/nonexistent")):
        if path.is_file():
            path.unlink()
    source_dir = record.get("source_dir")
    if source_dir and Path(source_dir).resolve().is_relative_to(INCOMING.resolve()) and Path(source_dir).is_dir():
        shutil.rmtree(source_dir)
    print(f"destroyed {record['name']}")


# Inspection

def status(record):
    data = {key: value for key, value in record.items() if key != "manifest"}
    result = subprocess.run(["docker", "inspect", "--format", "{{json .State}}", record["container"]],
                            capture_output=True, text=True)
    data["runtime"] = json.loads(result.stdout) if result.returncode == 0 else None
    running = bool(data["runtime"] and data["runtime"].get("Running"))
    data["databases"] = {"container": record["db"], "private": True, "names": manifest(record)["databases"],
                         "ready": db_ready(record)}
    rows = window_rows(record) if running else []
    present = [row["name"] for row in rows]
    data["components"] = {}
    for cname, component in components(record).items():
        address = host_address(record, cname) if running else None
        data["components"][cname] = {
            "path": workdir(record, cname), "port": component.get("port"), "box_address": address,
            "ready": component_ready(record, cname) if address else False,
            "window": cname in present, "source": (record.get("sources") or {}).get(cname)}
    data["sessions"] = present
    data["windows"] = {row["name"]: row["state"] for row in rows}
    return data


def table(rows):
    header = ("NAME", "STATE", "RECIPE", "READY", "ON BOX (tunnel to reach)")
    lines = [header]
    for data in rows:
        comps = data["components"]
        ready = sum(1 for c in comps.values() if c["ready"])
        addresses = " ".join(f"{n}={c['box_address']}" for n, c in comps.items() if c["box_address"])
        lines.append((data["name"], data["state"], data["recipe"], f"{ready}/{len(comps)}", addresses or "-"))
    widths = [max(len(row[i]) for row in lines) for i in range(len(header))]
    return "\n".join("  ".join(cell.ljust(widths[i]) for i, cell in enumerate(row)).rstrip() for row in lines)


def logs(record, target, tail):
    if target == "db":
        os.execvp("docker", ["docker", "logs", "--tail", str(tail), record["db"]])
    if target not in components(record):
        raise ValueError(f"log targets: db, " + ", ".join(components(record)))
    if target not in windows(record):
        raise ValueError(f"no tmux window {target}; is the workspace running?")
    print(output("docker", "exec", record["container"], "tmux", "capture-pane", "-p", "-J", "-t", "work:" + target, "-S", str(-tail)))


def export(record, cname, destination, includes, thread=None):
    if cname is None:
        if len(components(record)) != 1:
            raise ValueError("--component is required: " + ", ".join(components(record)))
        cname = next(iter(components(record)))
    if cname not in components(record):
        raise ValueError(f"no component {cname}")
    destination = Path(destination).absolute()
    if destination.exists():
        raise ValueError("destination must not exist")
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".egdir-export-", dir=destination.parent) as tmp:
        copy = Path(tmp) / "copy"
        run("docker", "cp", f"{record['container']}:{workdir(record, cname)}/.", str(copy))
        command = [sys.executable, "-I", str(ROOT / "box/workspace.py"), "export", "--from", str(copy), "--to", str(destination)]
        for include in includes:
            command += ["--include", include]
        if thread:
            command += ["--thread", thread]
        run(*command)
    print(json.dumps({"component": cname, "destination": str(destination), "thread": thread}))


def inbox(record):
    """Unpack a tar stream from stdin into the workspace home's inbox directory."""
    run("docker", "exec", "-i", "-u", "workspace", record["container"], "sh", "-c",
        f"mkdir -p {HOME}/inbox && tar -xf - -C {HOME}/inbox", stdin=sys.stdin.buffer)
    print(output("docker", "exec", "-u", "workspace", record["container"], "ls", "-la", HOME + "/inbox"))


SHELLS = {"bash", "zsh", "sh", "fish", "dash", "ash"}


def window_state(command, recorded):
    """A window's state: what the agent's hooks last said, unless no agent runs in the pane."""
    if command in SHELLS:
        return "shell"
    return recorded or "-"


def event_file(wname):
    """A window's name as egdir-notify names its files: '%' is %25 and '/' is %2F, so a
    thread's window, THREAD/claude, is one file in the events directory."""
    return wname.replace("%", "%25").replace("/", "%2F")


def event_window(stem):
    """The window a hook file is named for: event_file undone."""
    return stem.replace("%2F", "/").replace("%25", "%")


def recorded_events(record):
    """The hook's event files inside the workspace, by window name."""
    result = subprocess.run(["docker", "exec", "-u", "workspace", record["container"], "sh", "-c",
                             "grep -H '' " + HOME + "/.local/state/egdir/events/*.json 2>/dev/null"],
                            capture_output=True, text=True)
    events = {}
    for line in result.stdout.splitlines():
        path, _, body = line.partition(":")
        try:
            events[event_window(PurePosixPath(path).stem)] = json.loads(body)
        except ValueError:
            continue
    return events


def window_rows(record):
    """Windows of the workspace's tmux session with path, last activity, bell flag, and state."""
    # No control characters as separators: tmux replaces them in some locales.
    result = subprocess.run(["docker", "exec", record["container"], "tmux", "list-windows", "-t", "work", "-F",
                             "#{window_activity}|#{window_bell_flag}|#{pane_current_command}|#{window_name}|#{pane_current_path}"],
                            capture_output=True, text=True)
    rows = []
    events = recorded_events(record) if result.returncode == 0 and result.stdout else {}
    known = threads()
    for line in result.stdout.splitlines() if result.returncode == 0 else []:
        activity, bell, command, wname, path = line.split("|", 4)
        event = events.get(wname) or {}
        rows.append({"name": wname, "path": path, "activity": int(activity), "bell": bell == "1",
                     "command": command, "state": window_state(command, event.get("state")),
                     "event": event.get("event"), "message": event.get("message"),
                     "thread": thread_of(path, record.get("id") or record["name"], known)})
    return rows


# Services of a host workspace: the components of its egdir.json that have a run command.
# A service is running when a process in one of the session's panes listens on a port: in
# the window named after the component (where `eg workspace up` runs it), else any pane of
# the session on the component's declared port. Observed from tmux, ss, and ps; nothing
# here starts or stops anything, and a workspace with no egdir.json has no service rows.

def host_services(folder):
    """The components of folder/egdir.json with a run command, in file order: name -> path, port, ready.
    Read leniently: a file eg would reject, or none, gives no services, and never breaks status."""
    try:
        components = json.loads((Path(folder) / RECIPE).read_text()).get("components")
    except (OSError, ValueError, AttributeError):
        return {}
    found = {}
    for cname, component in components.items() if isinstance(components, dict) else []:
        if not isinstance(component, dict) or not isinstance(component.get("run"), str) or not component["run"]:
            continue
        port, ready, path = component.get("port"), component.get("ready"), component.get("path")
        found[cname] = {"path": path if isinstance(path, str) and path else cname,
                        "port": port if isinstance(port, int) and not isinstance(port, bool) else None,
                        "ready": ready if isinstance(ready, str) and ready else None}
    return found


def session_panes(sname):
    """Every pane of host session sname as (pane pid, window name, window activity); [] when it is gone."""
    result = subprocess.run(["tmux", "list-panes", "-s", "-t", sname, "-F", "#{pane_pid}|#{window_name}|#{window_activity}"],
                            capture_output=True, text=True)
    panes = []
    for line in result.stdout.splitlines() if result.returncode == 0 else []:
        pid, wname, activity = line.split("|", 2)
        if pid.isdigit():
            panes.append((int(pid), wname, int(activity) if activity.isdigit() else 0))
    return panes


def parse_ss(text):
    """(port, pid) for each listening socket in `ss -ltnpH` output; a socket whose process ss
    cannot name has pid 0, and a port bound on v4 and v6 is one server."""
    found, seen = [], set()
    for line in text.splitlines():
        fields = line.split()
        if len(fields) < 4 or fields[0] != "LISTEN":
            continue
        _, _, port = fields[3].rpartition(":")
        pid = re.search(r"pid=(\d+)", line)
        if not port.isdigit() or int(port) in seen:
            continue
        seen.add(int(port))
        found.append((int(port), int(pid.group(1)) if pid else 0))
    return found


def listening_ports():
    """Listening TCP ports on this host with the pid that holds each, from ss; [] where ss is missing."""
    try:
        result = subprocess.run(["ss", "-ltnpH"], capture_output=True, text=True)
    except OSError:
        return []
    return parse_ss(result.stdout) if result.returncode == 0 else []


def parent_pids():
    """pid -> parent pid for every process, from ps; {} when ps fails."""
    try:
        result = subprocess.run(["ps", "-eo", "pid=,ppid="], capture_output=True, text=True)
    except OSError:
        return {}
    parents = {}
    for line in result.stdout.splitlines() if result.returncode == 0 else []:
        fields = line.split()
        if len(fields) == 2 and fields[0].isdigit() and fields[1].isdigit():
            parents[int(fields[0])] = int(fields[1])
    return parents


def owner_pane(pid, parents, pane_pids):
    """The pane pid that pid runs under (itself included), or None when no pane holds it."""
    seen = set()
    while pid and pid not in seen:
        if pid in pane_pids:
            return pid
        seen.add(pid)
        pid = parents.get(pid)
    return None


def service_ready(port, path):
    """Whether the service's ready path answers on 127.0.0.1:port, with a second to do it."""
    try:
        with urlopen(f"http://127.0.0.1:{port}{path}", timeout=1) as response:
            return response.status < 500
    except urllib.error.HTTPError as error:
        return error.code < 500
    except (OSError, ValueError):
        return False


def service_rows(sname, folder):
    """The running services of host session sname, whose folder holds the recipe: one row per
    component in recipe order, in status_rows' row shape, with the port in `message`. A service
    with no listener has no row; a window's activity is the row's when the service has one."""
    services = host_services(folder)
    panes = session_panes(sname) if services else []
    listeners = listening_ports() if panes else []
    if not listeners:
        return []
    parents, pane_pids = parent_pids(), {pid for pid, _, _ in panes}
    by_pane = {}
    for port, pid in listeners:
        owner = owner_pane(pid, parents, pane_pids)
        if owner is not None:
            by_pane.setdefault(owner, set()).add(port)
    rows = []
    for cname, spec in services.items():
        held = [(pid, wname, activity) for pid, wname, activity in panes if wname == cname and by_pane.get(pid)]
        if held:
            pid, wname, activity = held[0]
            port = min(by_pane[pid])
        else:
            held = [(pid, wname, activity) for pid, wname, activity in panes if spec["port"] in by_pane.get(pid, ())]
            if not held:
                continue
            _, wname, activity = held[0]
            port = spec["port"]
        state = "ready" if spec["ready"] and service_ready(port, spec["ready"]) else "running"
        rows.append({"name": cname, "window": wname, "port": port, "path": (PurePosixPath(folder) / spec["path"]).as_posix(),
                     "activity": activity, "bell": False, "command": None, "state": state,
                     "event": None, "message": None, "thread": ""})
    return rows


def status_line(label, row, fallback):
    """One tab-separated line for `egdir status`: label, state, thread or -, path, idle age, bell, last event."""
    idle = int(time.time()) - row["activity"] if row.get("activity") is not None else None
    age = "-" if idle is None else f"{idle}s" if idle < 60 else f"{idle // 60}m" if idle < 3600 else f"{idle // 3600}h"
    last = f"{row['event']} {(row['message'] or '')[:60]}".strip() if row["event"] else fallback
    return f"{label}\t{row['state']}\t{row['thread'] or '-'}\t{row['path']}\t{age}\t{'yes' if row['bell'] else '-'}\t{last}"


def status_rows():
    """Every window on the box for `egdir status`, one tab-separated line each: main's windows by
    name, every other host session's as session:window, each followed by the session's running
    services as session/component, then each running managed workspace's as workspace:window.
    Columns: label, state, thread or -, path, idle age, bell, last event; a service row's state
    is running, or ready when its ready path answers, and its last column names the port."""
    home = str(Path.home())

    def shown(path):
        return "~" + path[len(home):] if path == home or path.startswith(home + "/") else path

    for sname, folder in sorted(host_sessions().items(), key=lambda item: (item[0] != MAIN, item[0])):
        for row in main_windows(sname):
            print(status_line(row["name"] if sname == MAIN else f"{sname}:{row['name']}", {**row, "path": shown(row["path"])}, "-"))
        for row in service_rows(sname, folder):
            print(status_line(f"{sname}/{row['name']}", {**row, "path": shown(row["path"])}, f"port {row['port']}"))
    for record in records():
        if record.get("state") not in ("ready", "failed"):
            continue
        for row in window_rows(record):
            print(status_line(f"{record['name']}:{row['name']}", row, f"workspace {record['name']}"))


def main_windows(sname=MAIN):
    """Windows of a host tmux session, `main` by default, with state and thread, for a UI that shows both.
    State is the hook's event file for the window; a file another session's window wrote does not count."""
    result = subprocess.run(["tmux", "list-windows", "-t", sname, "-F",
                             "#{window_activity}|#{window_bell_flag}|#{pane_current_command}|#{window_name}|#{pane_current_path}"],
                            capture_output=True, text=True)
    rows = []
    events_dir = STATE.parent / "events"
    known = session_threads(sname, host_sessions(), threads()) if result.returncode == 0 and result.stdout else []
    for line in result.stdout.splitlines() if result.returncode == 0 else []:
        activity, bell, command, wname, path = line.split("|", 4)
        try:
            event = json.loads((events_dir / f"{event_file(wname)}.json").read_text())
        except (OSError, ValueError):
            event = {}
        if event.get("workspace") not in (None, "", sname):
            event = {}
        rows.append({"name": wname, "path": path, "activity": int(activity), "bell": bell == "1",
                     "command": command, "state": window_state(command, event.get("state")),
                     "event": event.get("event"), "message": event.get("message"),
                     "thread": thread_of(path, sname, known)})
    return rows


def snapshot():
    """Everything a UI shows, in one call: the box's main session and every workspace with its windows."""
    return {"host": socket.gethostname(), "at": int(time.time()), "main": main_windows(),
            "workspaces": [{**status(record), "window_rows": window_rows(record) if record.get("state") in ("ready", "failed") else []}
                           for record in records()]}


def host_session(value, command):
    """The host tmux session a tail, send, windows, or attach target names, or None for a managed
    workspace. A managed workspace of that name wins; then a session of that name; main always."""
    if command not in ("tail", "send", "windows", "attach"):
        return None
    if record_path(value).is_file() or any(record["id"] == value for record in records()):
        return None
    if value == MAIN or value in host_sessions():
        return value
    raise ValueError(f"no workspace or tmux session named {value}")


def host_main(args, sname=MAIN):
    """tail, send, windows, and attach against a host tmux session, `main` by default, instead of a workspace."""
    if args.command == "windows":
        print(json.dumps(main_windows(sname)))
        return
    present = [row["name"] for row in main_windows(sname)]
    if args.command == "attach":
        target = f"{sname}:{args.window}" if getattr(args, "window", None) else sname
        os.execvp("tmux", ["tmux", "attach", "-t", target])
    if args.window not in present:
        raise ValueError(f"no window '{args.window}' in {sname} (windows: {', '.join(present) or 'none'})")
    target = f"{sname}:{args.window}"
    if args.command == "tail":
        text = output("tmux", "capture-pane", "-p", "-t", target, "-S", f"-{args.lines}")
        print("\n".join(text.rstrip("\n").splitlines()[-args.lines:]))
    elif args.command == "send":
        run("tmux", "send-keys", "-t", target, "-l", "--", " ".join(args.text))
        run("tmux", "send-keys", "-t", target, "Enter")


def need_window(record, wname):
    if wname not in windows(record):
        raise ValueError(f"no window '{wname}' in {record['name']} (windows: {', '.join(windows(record)) or 'none; is it running?'})")
    return "work:" + wname


def tail(record, wname, lines):
    target = need_window(record, wname)
    text = output("docker", "exec", record["container"], "tmux", "capture-pane", "-p", "-t", target, "-S", f"-{lines}")
    print("\n".join(text.rstrip("\n").splitlines()[-lines:]))


def send(record, wname, text):
    target = need_window(record, wname)
    docker(record, "tmux", "send-keys", "-t", target, "-l", "--", text)
    docker(record, "tmux", "send-keys", "-t", target, "Enter")


def merge_hooks(existing, hooks):
    """The hook settings egdir ships, added to a settings document without touching anything else."""
    merged = dict(existing)
    merged["hooks"] = {**existing.get("hooks", {}), **hooks}
    return merged


def install_hooks(record):
    """egdir-notify and its hook settings inside the workspace, so its windows report a state."""
    run("docker", "cp", str(ROOT / "box/egdir-notify"), record["container"] + ":" + HOME + "/.local/bin/egdir-notify")
    hooks = json.loads((ROOT / "box/claude/settings.json").read_text())["hooks"]
    result = subprocess.run(["docker", "exec", "-u", "workspace", record["container"], "cat", HOME + "/.claude/settings.json"],
                            capture_output=True, text=True)
    try:
        existing = json.loads(result.stdout) if result.returncode == 0 and result.stdout.strip() else {}
    except ValueError:
        existing = {}
    merged = json.dumps(merge_hooks(existing, hooks), indent=2) + "\n"
    run("docker", "exec", "-i", "-u", "workspace", record["container"], "sh", "-c", "cat > " + HOME + "/.claude/settings.json",
        input=merged)
    if not quiet("docker", "exec", record["container"], "sh", "-c", "command -v python3"):
        print("the image has no python3, so egdir-notify cannot run: window state stays '-' until the image is rebuilt",
              file=sys.stderr)


def claude(record, import_auth):
    binary = (Path.home() / ".local/bin/claude").resolve(strict=True)
    ensure_session(record)
    docker(record, "mkdir", "-p", HOME + "/.local/bin", HOME + "/.claude")
    run("docker", "cp", str(binary), record["container"] + ":" + HOME + "/.local/bin/claude")
    install_hooks(record)
    if import_auth:
        run("docker", "cp", str(Path.home() / ".claude/.credentials.json"), record["container"] + ":" + HOME + "/.claude/.credentials.json")
    run("docker", "exec", "-u", "0", record["container"], "chown", "-R", "workspace:workspace", HOME + "/.local", HOME + "/.claude")
    docker(record, "chmod", "700", HOME + "/.claude")
    if import_auth:
        docker(record, "chmod", "600", HOME + "/.claude/.credentials.json")
        print("copied this host's Claude login; it is a private copy and its refresh is not synchronised")
    else:
        print("no credentials copied; run /login in the claude window, or pass --import-auth")
    if "claude" in windows(record):
        docker(record, "tmux", "select-window", "-t", "work:claude")
        print("claude window already open")
    else:
        docker(record, "tmux", "new-window", "-t", "work", "-n", "claude", "-c", "/workspace", "claude")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("build", help="build a recipe's image").add_argument("recipe", nargs="?", default="smoke")
    sub.add_parser("list", help="all workspaces").add_argument("--json", action="store_true")
    sub.add_parser("recipes", help="recipes installed on this host")
    sub.add_parser("status", help="window rows of running workspaces, tab separated, for egdir status")
    sub.add_parser("threads", help="thread records: name, workspace, branch, open, settled, or archived, dir")
    thread_of_parser = sub.add_parser("thread-of", help="the thread whose directory holds a path, or -")
    thread_of_parser.add_argument("path")
    thread_of_parser.add_argument("--workspace", default=MAIN, help="workspace id or host session the path belongs to (default main)")
    sub.add_parser("snapshot", help="JSON: the main session's windows and every workspace with its windows")
    for command in ("create", "inspect", "attach", "start", "stop", "destroy", "port", "logs", "export", "inbox", "claude",
                    "windows", "tail", "send"):
        p = sub.add_parser(command)
        if command in ("tail", "send", "windows", "attach"):
            p.add_argument("name", help="a managed workspace, else a tmux session on the box")
        else:
            p.add_argument("name", type=name)
        if command in ("tail", "send"):
            p.add_argument("window", help="tmux window inside the workspace (egdir runtime windows NAME)")
        if command == "attach":
            p.add_argument("window", nargs="?", help="land on this window")
        if command == "tail":
            p.add_argument("--lines", type=int, default=40)
        if command == "send":
            p.add_argument("text", nargs="+", help="typed into the window, then Enter")
        if command == "create":
            p.add_argument("--recipe", help="recipe name or path to a recipe JSON file")
            p.add_argument("--source-dir", help="uploaded snapshot directory with one subdirectory per component")
        if command == "destroy":
            p.add_argument("--yes", action="store_true")
        if command == "port":
            p.add_argument("component", nargs="?")
        if command == "logs":
            p.add_argument("target", nargs="?", default="db")
            p.add_argument("--tail", type=int, default=100)
        if command == "export":
            p.add_argument("--component")
            p.add_argument("--to", required=True)
            p.add_argument("--include", action="append", default=[])
            p.add_argument("--thread", help="also export this thread's branch as .git/egdir-thread.patch")
        if command == "claude":
            p.add_argument("--import-auth", action="store_true", help="copy only this host's Claude credential file into the workspace")
    args = parser.parse_args()
    try:
        if args.command == "build":
            spec = load_recipe(args.recipe)
            if not spec.get("dockerfile"):
                raise ValueError("recipe uses a prebuilt image; nothing to build")
            stream("docker", "build", "-t", spec["image"], "-f", str(ROOT / "runtime" / spec["dockerfile"]), str(ROOT / "runtime"))
        elif args.command == "recipes":
            for path in sorted(RECIPES.glob("*.json")):
                spec = load_recipe(str(path))
                print(spec["name"], " ".join(f"{c}:{s.get('port', '-')}" for c, s in spec["components"].items()))
        elif args.command == "status":
            status_rows()
        elif args.command == "threads":
            rows = [("NAME", "WORKSPACE", "BRANCH", "STATE", "DIR"), *thread_rows()]
            widths = [max(len(row[i]) for row in rows) for i in range(4)]
            for row in rows:
                print("  ".join([*(cell.ljust(widths[i]) for i, cell in enumerate(row[:4])), row[4]]))
        elif args.command == "thread-of":
            known, found = host_sessions(), threads()
            if args.workspace == MAIN or args.workspace in known:
                found = session_threads(args.workspace, known, found)
            print(thread_of(args.path, args.workspace, found) or "-")
        elif args.command == "snapshot":
            print(json.dumps(snapshot()))
        elif args.command == "create":
            create(args)
        elif args.command == "list":
            rows = [status(record) for record in records()]
            print(json.dumps(rows, indent=2) if args.json else table(rows))
        elif host_session(args.name, args.command):
            host_main(args, args.name)
        else:
            record = load(args.name)
            if args.command == "inspect":
                print(json.dumps(status(record), indent=2))
            elif args.command == "port":
                ports = {c: host_address(record, c) for c in components(record) if components(record)[c].get("port") is not None}
                if args.component:
                    if not ports.get(args.component):
                        raise ValueError(f"no published port for {args.component}; is the workspace running?")
                    print(ports[args.component].rsplit(":", 1)[-1])
                else:
                    print(json.dumps({c: a.rsplit(":", 1)[-1] for c, a in ports.items() if a}))
            elif args.command == "attach":
                ensure_session(record)
                target = "work:" + args.window if args.window else "work"
                os.execvp("docker", ["docker", "exec", "-it", record["container"], "tmux", "attach", "-t", target])
            elif args.command == "stop":
                stop(record)
            elif args.command == "start":
                start(record)
                print(json.dumps(status(record), indent=2))
            elif args.command == "destroy":
                destroy(record, args.yes)
            elif args.command == "logs":
                logs(record, args.target, args.tail)
            elif args.command == "export":
                export(record, args.component, args.to, args.include, args.thread)
            elif args.command == "inbox":
                inbox(record)
            elif args.command == "claude":
                claude(record, args.import_auth)
            elif args.command == "windows":
                print(json.dumps(window_rows(record)))
            elif args.command == "tail":
                tail(record, args.window, args.lines)
            elif args.command == "send":
                send(record, args.window, " ".join(args.text))
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"egdir runtime: {error}\n")


if __name__ == "__main__":
    main()
