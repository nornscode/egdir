import importlib.util
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("runtime", Path(__file__).parents[1] / "box/runtime.py")
r = importlib.util.module_from_spec(spec)
spec.loader.exec_module(r)


def recipe(**overrides):
    base = {"version": 1, "name": "pair", "image": "img", "databases": ["web", "api"],
            "components": {"web": {"run": "serve", "port": 4000, "env": {"DATABASE_URL": "${DB_URL_web}"}},
                           "api": {"run": "serve", "port": 4010, "env": {"DATABASE_URL": "${DB_URL_api}"}}}}
    base.update(overrides)
    return base


class RecipeTests(unittest.TestCase):
    def test_shipped_recipes_are_valid(self):
        names = {r.load_recipe(str(p))["name"] for p in r.RECIPES.glob("*.json")}
        self.assertEqual(names, {"smoke", "smoke-pair", "norns"})

    def test_defaults(self):
        spec = r.validate_recipe(recipe())
        self.assertEqual(spec["components"]["web"]["path"], "web")
        self.assertEqual(spec["components"]["web"]["requires"], [])

    def test_rejections(self):
        bad = [
            recipe(version=2),
            recipe(databases=["web", "web"]),
            recipe(databases=["Web-Prod"]),
            recipe(components={}),
            recipe(components={"shell": {"run": "x"}}),
            recipe(components={"a": {"path": "../x"}}),
            recipe(components={"a": {"path": "/abs"}}),
            recipe(components={"a": {"path": "same"}, "b": {"path": "same"}}),
            recipe(components={"a": {"path": "."}, "b": {}}),
            recipe(components={"a": {"port": 4000}, "b": {"port": 4000}}),
            recipe(components={"a": {"port": "4000"}}),
            recipe(components={"a": {"port": True}}),
            recipe(components={"a": {"env": {"X": 1}}}),
            recipe(components={"a": {"seed": "../../etc"}}),
        ]
        for spec in bad:
            with self.assertRaises(ValueError, msg=json.dumps(spec)):
                r.validate_recipe(spec)

    def test_env_substitution(self):
        record = {"name": "demo", "manifest": r.validate_recipe(recipe())}
        common = r.common_env(record, "pw")
        self.assertEqual(common["DB_URL_api"], "postgresql://workspace:pw@db:5432/api")
        self.assertNotIn("DATABASE_URL", common)
        env = r.component_env(record, "api", common)
        self.assertEqual(env, {"PORT": "4010", "DATABASE_URL": "postgresql://workspace:pw@db:5432/api"})
        record["manifest"]["components"]["api"]["env"] = {"X": "${NOPE}"}
        with self.assertRaisesRegex(ValueError, "unknown \\$NOPE"):
            r.component_env(record, "api", common)
        record["manifest"]["components"]["api"]["env"] = {"X": "cost $5"}
        with self.assertRaisesRegex(ValueError, "literal"):
            r.component_env(record, "api", common)

    def test_legacy_records_keep_database_url(self):
        record = {"name": "demo-a", "recipe": "smoke", "db": "x-db"}
        self.assertEqual(list(r.components(record)), ["app"])
        self.assertEqual(r.workdir(record, "app"), "/workspace")
        common = r.common_env(record, "pw")
        self.assertEqual(common["DATABASE_URL"], "postgresql://workspace:pw@db:5432/workspace")
        norns = {"name": "norns-dev", "recipe": "norns", "db": "x-db"}
        self.assertEqual(r.common_env(norns, "pw")["TEST_DATABASE_URL"], "postgresql://workspace:pw@db:5432/workspace_test")

    def test_compose_document_references_secrets_only(self):
        record = {"name": "demo", "id": "egdir-ws-demo-1", "container": "egdir-ws-demo-1", "network": "egdir-ws-demo-1",
                  "volumes": ["c", "h", "d"], "manifest": r.validate_recipe(recipe())}
        doc = r.compose_document(record)
        app = doc["services"]["app"]
        self.assertEqual(app["ports"], ["127.0.0.1::4000", "127.0.0.1::4010"])
        self.assertEqual(app["environment"]["DB_URL_web"], "${DB_URL_web:?}")
        self.assertNotIn("pw", json.dumps(doc))
        self.assertEqual(app["labels"], {r.LABEL: "egdir-ws-demo-1"})
        self.assertEqual(doc["volumes"]["home"]["name"], "h")


class SecretTests(unittest.TestCase):
    def test_component_env_fills_from_the_secrets_file_and_the_compose_file_never_sees_it(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "env"
            path.write_text("# the box's secrets\nexport API_KEY='k-123'\nDB_HOST=should-lose\n\nPLAIN=yes\n")
            record = {"name": "demo", "id": "egdir-ws-demo-1", "container": "c", "network": "n", "volumes": ["c", "h", "d"],
                      "manifest": r.validate_recipe(recipe(components={
                          "web": {"run": "serve", "port": 4000, "env": {"KEY": "${API_KEY}", "HOST": "${DB_HOST}", "P": "${PLAIN}"}}}))}
            with patch.object(r, "SECRETS", path):
                common = r.substitution_env(record, "pw")
                env = r.component_env(record, "web", common)
                self.assertEqual((env["KEY"], env["HOST"], env["P"], env["PORT"]), ("k-123", "db", "yes", "4000"))
                doc = json.dumps(r.compose_document(record))
                self.assertNotIn("k-123", doc)
                self.assertNotIn("API_KEY", doc)
                record["manifest"]["components"]["web"]["env"]["MISSING"] = "${NOPE}"
                with self.assertRaises(ValueError) as caught:
                    r.component_env(record, "web", common)
                self.assertIn("unknown $NOPE", str(caught.exception))
                self.assertNotIn("k-123", str(caught.exception))
            with patch.object(r, "SECRETS", Path(temp) / "absent"):
                self.assertEqual(r.host_secrets(), {})


class StateTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.state = patch.object(r, "STATE", Path(self.temp.name))
        self.state.start()
        self.addCleanup(self.state.stop)

    def test_secret_file_is_private_and_reused(self):
        record = {"name": "demo", "db": "demo-db"}
        r.write_secret(record, {"db_password": "pw"})
        mode = stat.S_IMODE(os.stat(r.secret_path(record)).st_mode)
        self.assertEqual(mode, 0o600)
        with patch.object(r, "output", side_effect=AssertionError("must not inspect docker")):
            self.assertEqual(r.secret(record), {"db_password": "pw"})

    def test_secret_is_recovered_from_legacy_database_container(self):
        record = {"name": "legacy", "db": "legacy-db"}
        with patch.object(r, "output", return_value="POSTGRES_USER=workspace\nPOSTGRES_PASSWORD=old=pw\nPATH=/x"):
            self.assertEqual(r.secret(record), {"db_password": "old=pw"})
        self.assertTrue(r.secret_path(record).is_file())

    def test_destroy_plan_refuses_foreign_resources(self):
        record = {"name": "demo", "id": "egdir-ws-demo-1", "container": "egdir-ws-demo-1", "db": "egdir-ws-demo-1-db",
                  "network": "egdir-ws-demo-1", "volumes": ["egdir-ws-demo-1-code"]}
        labels = {"egdir-ws-demo-1": "egdir-ws-demo-1", "egdir-ws-demo-1-db": None,
                  "egdir-ws-demo-1-code": "egdir-ws-demo-1"}
        with patch.object(r, "owner", side_effect=lambda kind, ref: labels.get(ref, "egdir-ws-demo-1")):
            plan = r.destroy_plan(record)
        self.assertEqual([a for _, _, a in plan], ["remove", "missing", "remove", "remove"])
        labels["egdir-ws-demo-1-code"] = "nornsctl-dev"
        with patch.object(r, "owner", side_effect=lambda kind, ref: labels.get(ref, "egdir-ws-demo-1")):
            with self.assertRaisesRegex(ValueError, "refusing to destroy.*egdir-ws-demo-1-code"):
                r.destroy_plan(record)

    def test_destroy_without_tty_needs_yes(self):
        record = {"name": "demo", "id": "egdir-ws-demo-1", "container": "c", "db": "d", "network": "n", "volumes": []}
        with patch.object(r, "owner", return_value=None), patch("sys.stdin") as stdin:
            stdin.isatty.return_value = False
            with self.assertRaisesRegex(ValueError, "--yes"):
                r.destroy(record, yes=False)

    def test_load_by_id_and_table(self):
        r.save({"name": "demo", "id": "egdir-ws-demo-1", "state": "ready", "recipe": "pair"})
        self.assertEqual(r.load("egdir-ws-demo-1")["name"], "demo")
        with self.assertRaisesRegex(ValueError, "no workspace"):
            r.load("missing")
        rows = [{"name": "demo", "state": "ready", "recipe": "pair",
                 "components": {"web": {"ready": True, "box_address": "127.0.0.1:1"}, "api": {"ready": False, "box_address": None}}}]
        self.assertIn("1/2", r.table(rows))
        self.assertIn("web=127.0.0.1:1", r.table(rows))

    def test_send_and_tail_address_a_window_in_session_work(self):
        record = {"name": "demo", "container": "c"}
        calls = []
        with patch.object(r, "windows", return_value=["shell", "claude"]), \
                patch.object(r, "docker", side_effect=lambda rec, *a: calls.append(a)):
            r.send(record, "claude", "fix the tests")
        self.assertEqual(calls, [("tmux", "send-keys", "-t", "work:claude", "-l", "--", "fix the tests"),
                                 ("tmux", "send-keys", "-t", "work:claude", "Enter")])
        with patch.object(r, "windows", return_value=["shell"]):
            with self.assertRaisesRegex(ValueError, "no window 'claude'"):
                r.tail(record, "claude", 40)

    def test_box_cli_routes_workspace_targets_to_the_runtime(self):
        env = dict(os.environ, EGDIR_ROOT=self.temp.name, HOME=self.temp.name)
        (Path(self.temp.name) / "box").mkdir()
        (Path(self.temp.name) / "box/runtime.py").write_text("import sys; print(sys.argv[1:])")
        cli = str(Path(__file__).parents[1] / "box/egdir")
        out = subprocess.check_output([cli, "send", "demo:claude", "fix", "the tests"], env=env, text=True)
        self.assertEqual(out.strip(), "['send', 'demo', 'claude', '--', 'fix the tests']")
        out = subprocess.check_output([cli, "tail", "demo:claude", "5"], env=env, text=True)
        self.assertEqual(out.strip(), "['tail', 'demo', 'claude', '--lines', '5']")
        out = subprocess.check_output([cli, "workspace", "list", "--json"], env=env, text=True)
        self.assertEqual(out.strip(), "['list', '--json']")
        out = subprocess.check_output([cli, "threads"], env=env, text=True)
        self.assertEqual(out.strip(), "['threads']")

    def test_window_state_and_hook_merging(self):
        self.assertEqual(r.window_state("bash", "working"), "shell")
        self.assertEqual(r.window_state("claude", "waiting"), "waiting")
        self.assertEqual(r.window_state("claude", None), "-")
        hooks = {"Stop": [{"hooks": [{"type": "command", "command": "egdir-notify"}]}]}
        merged = r.merge_hooks({"theme": "dark", "hooks": {"PreToolUse": [{"hooks": []}]}}, hooks)
        self.assertEqual(merged["theme"], "dark")
        self.assertEqual(set(merged["hooks"]), {"PreToolUse", "Stop"})
        self.assertEqual(r.merge_hooks({}, hooks)["hooks"], hooks)
        shipped = json.loads((Path(__file__).parents[1] / "box/claude/settings.json").read_text())["hooks"]
        self.assertEqual(set(shipped), {"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "Stop", "SessionEnd", "PostToolUse",
                                        "SubagentStart", "SubagentStop", "StopFailure"})


def tmux_lines(*rows):
    """A fake `tmux list-windows` result in window_rows' format: activity|bell|command|name|path."""
    text = "".join(f"{activity}|{bell}|{command}|{wname}|{path}\n" for activity, bell, command, wname, path in rows)
    return subprocess.CompletedProcess([], 0, stdout=text, stderr="")


class ThreadTests(unittest.TestCase):
    """Thread records from the supervisor's state directory, matched to windows by directory."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        for name, attr in (("workspaces", "STATE"), ("threads", "THREADS")):
            (root / name).mkdir()
            patcher = patch.object(r, attr, root / name)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.write("fix-login", {"id": "th_1", "workspace_id": "main", "name": "fix-login", "branch": "fix-login",
                                 "dir": "/home/anson/threads/fix-login", "components": ["norns"],
                                 "created_at": "2026-10-30T10:00:00Z"})
        self.write("tidy", {"id": "th_2", "workspace_id": "egdir-ws-demo-1", "name": "tidy", "branch": "tidy",
                            "dir": "/workspace/threads/tidy", "components": ["web", "api"],
                            "created_at": "2026-10-30T11:00:00Z"})
        self.write("old", {"id": "th_3", "workspace_id": "main", "name": "old", "branch": "old",
                           "dir": "/home/anson/threads/old", "created_at": "2026-10-29T10:00:00Z",
                           "closed_at": "2026-10-30T09:00:00Z"})
        (r.THREADS / "broken.json").write_text("{not json")
        (r.THREADS / "empty.json").write_text("{}")

    def write(self, name, record):
        (r.THREADS / f"{name}.json").write_text(json.dumps(record))

    def test_records_skip_malformed_files(self):
        self.assertEqual([t["name"] for t in r.threads()], ["fix-login", "old", "tidy"])
        with patch.object(r, "THREADS", Path(self.temp.name) / "missing"):
            self.assertEqual(r.threads(), [])

    def test_windows_resolve_to_the_thread_holding_their_cwd(self):
        known = r.threads()
        cases = {
            "/home/anson/threads/fix-login/norns": "fix-login",
            "/home/anson/threads/fix-login": "fix-login",
            "/home/anson/threads/fix-login-2/norns": "",  # a sibling with a longer name is not inside
            "/home/anson/projects/norns": "",
            "/home/anson/threads/old/norns": "",  # archived threads do not claim windows
        }
        for path, expected in cases.items():
            self.assertEqual(r.thread_of(path, "main", known), expected, path)
        self.assertEqual(r.thread_of("/workspace/threads/tidy/web", "egdir-ws-demo-1", known), "tidy")
        # The same container path in another workspace is another workspace's directory.
        self.assertEqual(r.thread_of("/workspace/threads/tidy/web", "egdir-ws-other-2", known), "")

    def test_window_rows_and_status_carry_the_thread(self):
        main = tmux_lines((1700000000, 0, "node", "fix-login", "/home/anson/threads/fix-login/norns"),
                          (1700000000, 0, "bash", "fix-login-sh", "/home/anson/threads/fix-login/norns"),
                          (1700000000, 1, "node", "egdir", "/home/anson/projects/egdir"))
        with patch.object(r.subprocess, "run", side_effect=fake_tmux(sessions={}, windows={"main": main})):
            rows = r.main_windows()
        self.assertEqual([(row["name"], row["thread"], row["state"]) for row in rows],
                         [("fix-login", "fix-login", "-"), ("fix-login-sh", "fix-login", "shell"), ("egdir", "", "-")])
        r.save({"name": "demo", "id": "egdir-ws-demo-1", "container": "c", "state": "ready", "recipe": "pair"})
        work = tmux_lines((1700000000, 0, "node", "tidy", "/workspace/threads/tidy/web"),
                          (1700000000, 0, "node", "claude", "/workspace/web"))
        with patch.object(r.subprocess, "run", side_effect=fake_tmux(sessions={}, docker=work)), \
                patch.object(r, "recorded_events", return_value={}):
            rows = r.window_rows(r.load("demo"))
            self.assertEqual([row["thread"] for row in rows], ["tidy", ""])
            with patch("sys.stdout", new_callable=io.StringIO) as out:
                r.status_rows()
        lines = [line.split("\t") for line in out.getvalue().splitlines()]
        self.assertEqual([(cells[0], cells[2]) for cells in lines], [("demo:tidy", "tidy"), ("demo:claude", "-")])
        self.assertEqual(len(lines[0]), 7)

    def test_thread_rows_name_the_workspace(self):
        rows = r.thread_rows(workspaces=[{"id": "egdir-ws-demo-1", "name": "demo"}], sessions={})
        self.assertEqual(rows, [("fix-login", "main", "fix-login", "open", "/home/anson/threads/fix-login"),
                                ("old", "main", "old", "archived", "/home/anson/threads/old"),
                                ("tidy", "demo", "tidy", "open", "/workspace/threads/tidy")])


def fake_tmux(sessions, windows=None, docker=None, panes=None):
    """A subprocess.run stand-in: `tmux list-sessions` answers from sessions (name -> folder),
    `tmux list-windows -t NAME` from windows (name -> CompletedProcess), `tmux list-panes -s -t NAME`
    from panes (name -> list of (pid, window, activity)), and anything run through docker (a managed
    workspace's tmux) with docker. Nothing else is expected."""
    def run(argv, **kwargs):
        argv = list(argv)
        if argv[:2] == ["tmux", "list-sessions"]:
            text = "".join(f"{sname}|{folder}\n" for sname, folder in sessions.items())
            return subprocess.CompletedProcess(argv, 0 if sessions else 1, stdout=text, stderr="")
        if argv[:2] == ["tmux", "list-windows"]:
            sname = argv[argv.index("-t") + 1]
            if (windows or {}).get(sname) is None:
                return subprocess.CompletedProcess(argv, 1, stdout="", stderr=f"can't find session: {sname}\n")
            return windows[sname]
        if argv[:2] == ["tmux", "list-panes"]:
            sname = argv[argv.index("-t") + 1]
            if (panes or {}).get(sname) is None:
                return subprocess.CompletedProcess(argv, 1, stdout="", stderr=f"can't find session: {sname}\n")
            text = "".join(f"{pid}|{wname}|{activity}\n" for pid, wname, activity in panes[sname])
            return subprocess.CompletedProcess(argv, 0, stdout=text, stderr="")
        if argv[0] == "docker" and docker is not None:
            return docker
        raise AssertionError(f"unexpected command {argv}")
    return run


class HostSessionTests(unittest.TestCase):
    """Every tmux session on the box is a workspace: its windows show in `egdir status` as
    session:window, its folder's threads/ directories are threads, and tail and send reach it."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        for name, attr in (("workspaces", "STATE"), ("threads", "THREADS")):
            (self.root / name).mkdir()
            patcher = patch.object(r, attr, self.root / name)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.home = patch.object(r.Path, "home", return_value=self.root / "home")
        self.home.start()
        self.addCleanup(self.home.stop)
        self.work = self.root / "home/work/norns"
        (self.work / "threads/fix-login/norns").mkdir(parents=True)
        (self.work / "threads/q").mkdir()
        (self.work / "norns").mkdir()
        (self.root / "home/projects/egdir").mkdir(parents=True)
        self.sessions = {"main": str(self.root / "home/projects"), "norns": str(self.work), "eg-1": str(self.root / "home")}
        self.windows = {
            "main": tmux_lines((1700000000, 0, "node", "egdir", str(self.root / "home/projects/egdir"))),
            "norns": tmux_lines((1700000000, 0, "node", "fix-login", str(self.work / "threads/fix-login/norns")),
                                (1700000000, 1, "bash", "shell", str(self.work)),
                                (1700000000, 0, "node", "egdir", str(self.work / "norns"))),
            "eg-1": tmux_lines((1700000000, 0, "node", "egdir", str(self.root / "home/projects/egdir"))),
        }

    def event(self, window, **body):
        (self.root / "events").mkdir(exist_ok=True)
        (self.root / f"events/{window}.json").write_text(json.dumps({"event": "Stop", "state": "idle", **body}))

    def status(self, panes=None, listeners=(), parents=None, ready=False):
        with patch.object(r.subprocess, "run", side_effect=fake_tmux(self.sessions, self.windows, panes=panes)), \
                patch.object(r, "listening_ports", return_value=list(listeners)), \
                patch.object(r, "parent_pids", return_value=parents or {}), \
                patch.object(r, "service_ready", return_value=ready), \
                patch("sys.stdout", new_callable=io.StringIO) as out:
            r.status_rows()
        return [line.split("\t") for line in out.getvalue().splitlines()]

    def recipe(self, **components):
        (self.work / "egdir.json").write_text(json.dumps({"version": 1, "name": "norns", "image": "x", "databases": [],
                                                           "components": components}))

    def test_status_lists_every_session_with_state_thread_and_dir(self):
        self.event("fix-login", workspace="norns", state="waiting", message="Claude needs your permission to use Bash")
        self.event("egdir", workspace="main", event="Stop", state="idle")
        lines = self.status()
        self.assertEqual([(cells[0], cells[1], cells[2], cells[3]) for cells in lines], [
            ("egdir", "idle", "-", "~/projects/egdir"),
            ("norns:fix-login", "waiting", "fix-login", "~/work/norns/threads/fix-login/norns"),
            ("norns:shell", "shell", "-", "~/work/norns"),
            ("norns:egdir", "-", "-", "~/work/norns/norns"),  # main's event file is not this window's
        ])
        self.assertEqual(lines[1][6], "Stop Claude needs your permission to use Bash")
        self.assertEqual(lines[2][5], "yes")
        self.assertEqual([len(cells) for cells in lines], [7] * 4)

    def test_a_threads_window_reads_its_hook_file_with_the_slash_encoded(self):
        # A thread's window is THREAD/claude in tmux; egdir-notify names its file with %2F.
        self.windows["norns"] = tmux_lines((1700000000, 0, "node", "fix-login/claude", str(self.work / "threads/fix-login/norns")),
                                           (1700000000, 0, "bash", "fix-login/shell", str(self.work / "threads/fix-login/norns")))
        self.event("fix-login%2Fclaude", workspace="norns", state="waiting")
        lines = self.status()
        self.assertEqual([(cells[0], cells[1], cells[2]) for cells in lines if cells[0].startswith("norns:")], [
            ("norns:fix-login/claude", "waiting", "fix-login"),
            ("norns:fix-login/shell", "shell", "fix-login"),
        ])
        self.assertEqual((r.event_file("a/b%c"), r.event_window(r.event_file("a/b%c"))), ("a%2Fb%25c", "a/b%c"))

    def test_an_event_file_without_a_workspace_still_counts(self):
        self.event("egdir", state="working")
        lines = self.status()
        self.assertEqual([(cells[0], cells[1]) for cells in lines if cells[0].endswith("egdir")],
                         [("egdir", "working"), ("norns:egdir", "working")])

    def test_threads_come_from_records_and_workspace_folders(self):
        (r.THREADS / "tidy.json").write_text(json.dumps({
            "id": "th_1", "workspace_id": "ws_9", "name": "tidy", "branch": "tidy-up",
            "dir": str(self.work / "threads/fix-login"), "components": ["norns"]}))
        (r.THREADS / "old.json").write_text(json.dumps({
            "id": "th_2", "workspace_id": "main", "name": "old", "dir": str(self.root / "home/threads/old"),
            "closed_at": "2026-10-30T09:00:00Z"}))
        rows = r.thread_rows(workspaces=[], sessions={k: v for k, v in self.sessions.items() if k != "eg-1"})
        self.assertEqual(rows, [
            ("old", "main", "old", "archived", str(self.root / "home/threads/old")),
            ("q", "norns", "q", "open", str(self.work / "threads/q")),
            ("tidy", "norns", "tidy-up", "open", str(self.work / "threads/fix-login")),
        ])
        # A window in a recorded thread takes the record's name; one in an unrecorded directory, the directory's.
        known = r.session_threads("norns", self.sessions, r.threads())
        self.assertEqual(r.thread_of(str(self.work / "threads/fix-login/norns"), "norns", known), "tidy")
        self.assertEqual(r.thread_of(str(self.work / "threads/q/norns"), "norns", known), "q")
        self.assertEqual(r.thread_of(str(self.work / "norns"), "norns", known), "")
        known = r.session_threads("main", self.sessions, r.threads())
        self.assertEqual([record["name"] for record in known], ["old"])
        self.assertEqual(r.thread_of(str(self.root / "home/threads/old/norns"), "main", known), "")  # closed

    def test_services_show_while_a_pane_of_the_session_listens(self):
        """A component with run is a service; it has a row, after the session's windows, while a
        process under one of the session's panes listens: in the window named after it, else on
        its declared port. Columns stay the seven of a window row."""
        self.recipe(norns={"run": "mix phx.server", "port": 4000, "ready": "/"},
                    api={"path": "svc/api", "run": "node .", "port": 4010},
                    worker={"run": "mix run --no-halt"},  # listens on nothing: never a row
                    docs={})  # a repository and nothing more
        self.windows["norns"] = tmux_lines((1700000000, 0, "bash", "shell", str(self.work)),
                                           (1700000500, 0, "beam.smp", "norns", str(self.work / "norns")))
        panes = {"norns": [(100, "shell", 1700000000), (200, "norns", 1700000500)]}
        with patch.object(r.time, "time", return_value=1700000600):
            lines = self.status(panes=panes, listeners=[(22, 1), (4000, 250), (4010, 180), (5432, 999)],
                                parents={250: 210, 210: 200, 180: 100}, ready=True)
        self.assertEqual([(cells[0], cells[1], cells[2], cells[3], cells[4], cells[5], cells[6]) for cells in lines], [
            ("egdir", "-", "-", "~/projects/egdir", "10m", "-", "-"),
            ("norns:shell", "shell", "-", "~/work/norns", "10m", "-", "-"),
            ("norns:norns", "-", "-", "~/work/norns/norns", "1m", "-", "-"),
            ("norns/norns", "ready", "-", "~/work/norns/norns", "1m", "-", "port 4000"),  # its own window
            ("norns/api", "running", "-", "~/work/norns/svc/api", "10m", "-", "port 4010"),  # the declared port, under the shell; no ready path
        ])
        # Nothing listening under the session's panes: the windows, and no service rows.
        lines = self.status(panes=panes, listeners=[(4000, 777), (4010, 778)], parents={777: 1, 778: 1})
        self.assertEqual([cells[0] for cells in lines], ["egdir", "norns:shell", "norns:norns"])
        # ss missing or nothing listening at all: the same, and no error.
        self.assertEqual([cells[0] for cells in self.status(panes=panes)], ["egdir", "norns:shell", "norns:norns"])
        # A ready path that does not answer is running; none declared is running too.
        lines = self.status(panes=panes, listeners=[(4000, 200), (4010, 100)], ready=False)
        self.assertEqual([(cells[0], cells[1]) for cells in lines[3:]], [("norns/norns", "running"), ("norns/api", "running")])

    def test_host_services_read_the_recipe_leniently(self):
        self.assertEqual(r.host_services(self.work), {})
        (self.work / "egdir.json").write_text("{not json")
        self.assertEqual(r.host_services(self.work), {})
        (self.work / "egdir.json").write_text(json.dumps({"components": ["web"]}))
        self.assertEqual(r.host_services(self.work), {})
        (self.work / "egdir.json").write_text(json.dumps([1]))
        self.assertEqual(r.host_services(self.work), {})
        self.recipe(web={"run": "serve", "port": 4000, "ready": "/health"}, api={"run": "serve", "port": "4010", "ready": 3},
                    docs={"source": "x"}, bad="nope", empty={"run": ""})
        self.assertEqual(r.host_services(self.work), {
            "web": {"path": "web", "port": 4000, "ready": "/health"},
            "api": {"path": "api", "port": None, "ready": None},
        })

    def test_parse_ss_and_owner_pane(self):
        text = ("LISTEN 0 4096 0.0.0.0:22 0.0.0.0:* users:((\"sshd\",pid=812,fd=3))\n"
                "LISTEN 0 4096 [::]:22 [::]:* users:((\"sshd\",pid=812,fd=4))\n"
                "LISTEN 0 511 *:4000 *:* users:((\"beam.smp\",pid=4242,fd=19))\n"
                "LISTEN 0 128 127.0.0.1:5432 0.0.0.0:*\n"
                "junk line\n")
        self.assertEqual(r.parse_ss(text), [(22, 812), (4000, 4242), (5432, 0)])
        parents = {4242: 4200, 4200: 4100, 4100: 1, 7: 8, 8: 7}
        self.assertEqual(r.owner_pane(4242, parents, {4100, 9}), 4100)
        self.assertEqual(r.owner_pane(4100, parents, {4100}), 4100)
        self.assertIsNone(r.owner_pane(4242, parents, {9}))
        self.assertIsNone(r.owner_pane(7, parents, {9}))  # a cycle ends
        self.assertIsNone(r.owner_pane(0, parents, {0}))

    def test_threads_of_a_stopped_work_folder_still_list(self):
        """A workspace under ~/work with no session is still a workspace: egdir threads names its threads
        after the folder, and a running session of that name wins."""
        (self.root / "home/work/shop/threads/pay").mkdir(parents=True)
        (self.root / "home/work/.hidden/threads/no").mkdir(parents=True)
        with patch.dict(r.os.environ, {"EGDIR_WORK": str(self.root / "home/work")}), \
                patch.object(r.subprocess, "run", side_effect=fake_tmux({"norns": str(self.work)})):
            self.assertEqual(r.work_folders(), {"norns": str(self.work), "shop": str(self.root / "home/work/shop")})
            rows = r.thread_rows(workspaces=[])
        self.assertEqual(rows, [
            ("fix-login", "norns", "fix-login", "open", str(self.work / "threads/fix-login")),
            ("pay", "shop", "pay", "open", str(self.root / "home/work/shop/threads/pay")),
            ("q", "norns", "q", "open", str(self.work / "threads/q")),
        ])
        with patch.dict(r.os.environ, {"EGDIR_WORK": str(self.root / "nowhere")}):
            self.assertEqual(r.work_folders(), {})

    def test_tail_and_send_resolve_a_managed_workspace_first_then_a_session(self):
        r.save({"name": "norns", "id": "egdir-ws-norns-1", "container": "c", "state": "ready", "recipe": "norns"})
        with patch.object(r.subprocess, "run", side_effect=fake_tmux(self.sessions, self.windows)):
            self.assertIsNone(r.host_session("norns", "tail"))
            self.assertIsNone(r.host_session("egdir-ws-norns-1", "send"))
            self.assertEqual(r.host_session("main", "tail"), "main")
            with self.assertRaisesRegex(ValueError, "no workspace or tmux session named other"):
                r.host_session("other", "send")
            self.assertIsNone(r.host_session("other", "inspect"))
        (r.STATE / "norns.json").unlink()
        with patch.object(r.subprocess, "run", side_effect=fake_tmux(self.sessions, self.windows)):
            self.assertEqual(r.host_session("norns", "tail"), "norns")

    def test_host_main_addresses_the_named_session(self):
        calls = []

        def run(argv, **kwargs):
            argv = list(argv)
            if argv[:2] == ["tmux", "send-keys"]:
                calls.append(argv)
                return subprocess.CompletedProcess(argv, 0, stdout="", stderr="")
            return fake_tmux(self.sessions, self.windows)(argv, **kwargs)
        args = type("Args", (), {"command": "send", "window": "fix-login", "text": ["fix", "the tests"]})()
        with patch.object(r.subprocess, "run", side_effect=run):
            r.host_main(args, "norns")
            with self.assertRaisesRegex(ValueError, "no window 'nope' in norns"):
                r.host_main(type("Args", (), {"command": "send", "window": "nope", "text": ["x"]})(), "norns")
        self.assertEqual(calls, [["tmux", "send-keys", "-t", "norns:fix-login", "-l", "--", "fix the tests"],
                                 ["tmux", "send-keys", "-t", "norns:fix-login", "Enter"]])


if __name__ == "__main__":
    unittest.main()
