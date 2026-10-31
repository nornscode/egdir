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
        self.assertEqual(set(shipped), {"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "Stop", "SessionEnd"})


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
            "/home/anson/threads/old/norns": "",  # closed threads do not claim windows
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
        with patch.object(r.subprocess, "run", return_value=main):
            rows = r.main_windows()
        self.assertEqual([(row["name"], row["thread"], row["state"]) for row in rows],
                         [("fix-login", "fix-login", "-"), ("fix-login-sh", "fix-login", "shell"), ("egdir", "", "-")])
        r.save({"name": "demo", "id": "egdir-ws-demo-1", "container": "c", "state": "ready", "recipe": "pair"})
        work = tmux_lines((1700000000, 0, "node", "tidy", "/workspace/threads/tidy/web"),
                          (1700000000, 0, "node", "claude", "/workspace/web"))
        with patch.object(r.subprocess, "run", return_value=work), patch.object(r, "recorded_events", return_value={}):
            rows = r.window_rows(r.load("demo"))
            self.assertEqual([row["thread"] for row in rows], ["tidy", ""])
            with patch("sys.stdout", new_callable=io.StringIO) as out:
                r.status_rows()
        lines = [line.split("\t") for line in out.getvalue().splitlines()]
        self.assertEqual([(cells[0], cells[2]) for cells in lines], [("demo:tidy", "tidy"), ("demo:claude", "-")])
        self.assertEqual(len(lines[0]), 7)

    def test_thread_rows_name_the_workspace(self):
        rows = r.thread_rows(workspaces=[{"id": "egdir-ws-demo-1", "name": "demo"}])
        self.assertEqual(rows, [("fix-login", "main", "fix-login", "open", "/home/anson/threads/fix-login"),
                                ("old", "main", "old", "closed", "/home/anson/threads/old"),
                                ("tidy", "demo", "tidy", "open", "/workspace/threads/tidy")])


if __name__ == "__main__":
    unittest.main()
