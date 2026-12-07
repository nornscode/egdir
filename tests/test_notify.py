import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import unittest

NOTIFY = str(Path(__file__).parents[1] / "box/egdir-notify")


class NotifyTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.env = {**os.environ, "HOME": self.temp.name, "EGDIR_WINDOW": "norns", "TMUX": ""}
        self.env.pop("EGDIR_NOTIFY_URL", None)

    def hook(self, **fields):
        result = subprocess.run([NOTIFY], input=json.dumps(fields), text=True, capture_output=True, env=self.env)
        self.assertEqual(result.returncode, 0)
        if fields.get("hook_event_name") != "SessionStart":  # SessionStart says where the agent runs
            self.assertEqual(result.stdout, "")
        return json.loads((Path(self.temp.name) / ".local/state/egdir/events/norns.json").read_text())

    def test_states_follow_the_agents_hooks(self):
        self.assertEqual(self.hook(hook_event_name="SessionStart", session_id="s1")["state"], "idle")
        self.assertEqual(self.hook(hook_event_name="UserPromptSubmit")["state"], "working")
        self.assertEqual(self.hook(hook_event_name="PreToolUse")["state"], "working")
        self.assertEqual(self.hook(hook_event_name="PermissionRequest", tool_name="Bash")["state"], "waiting")
        self.assertEqual(self.hook(hook_event_name="Notification", notification_type="auth_success")["state"], "waiting")
        self.assertEqual(self.hook(hook_event_name="Notification", notification_type="idle_prompt")["state"], "idle")
        self.assertEqual(self.hook(hook_event_name="UserPromptSubmit")["state"], "working")
        self.assertEqual(self.hook(hook_event_name="Notification", notification_type="permission_prompt",
                                   message="Claude needs your permission to use Bash")["state"], "waiting")
        body = self.hook(hook_event_name="Stop", session_id="s1")
        self.assertEqual(body["state"], "idle")
        self.assertEqual(body["event"], "Stop")
        self.assertEqual(body["session_id"], "s1")
        self.assertEqual(self.hook(hook_event_name="SessionEnd")["state"], "done")

    def test_a_heartbeat_touches_only_its_own_file(self):
        events = Path(self.temp.name) / ".local/state/egdir/events"
        self.hook(hook_event_name="UserPromptSubmit")
        before = (events / "norns.json").read_text()
        # Neither Fulla's URL nor the supervisor's socket hears of it; the listeners stay unconnected.
        http = socket.create_server(("127.0.0.1", 0))
        self.addCleanup(http.close)
        self.env["EGDIR_NOTIFY_URL"] = f"http://127.0.0.1:{http.getsockname()[1]}/hook"
        unix = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.addCleanup(unix.close)
        unix.bind(str(events.parent / "eg.sock"))
        unix.listen()
        self.assertEqual(self.hook(hook_event_name="PostToolUse", tool_name="Bash")["event"], "UserPromptSubmit")
        for listener in (http, unix):
            listener.settimeout(0.05)
            with self.assertRaises(TimeoutError):
                listener.accept()
        self.assertEqual((events / "norns.json").read_text(), before)
        beat = json.loads((events / "norns.beat").read_text())
        self.assertEqual(beat["event"], "PostToolUse")
        self.assertEqual(beat["window"], "norns")
        self.assertNotIn("state", beat)

    def test_a_threads_window_is_one_file_with_its_slash_encoded(self):
        # A thread's window is THREAD/claude: its event and its heartbeat are one file each in
        # the events directory, named with the slash as %2F, and the body keeps the real name.
        self.env["EGDIR_WINDOW"] = "desk-K/claude"
        events = Path(self.temp.name) / ".local/state/egdir/events"
        for event in ("UserPromptSubmit", "PostToolUse", "Stop"):
            result = subprocess.run([NOTIFY], input=json.dumps({"hook_event_name": event}), text=True,
                                    capture_output=True, env=self.env)
            self.assertEqual((result.returncode, result.stdout), (0, ""))
        self.assertEqual(sorted(p.name for p in events.iterdir()), ["desk-K%2Fclaude.beat", "desk-K%2Fclaude.json"])
        body = json.loads((events / "desk-K%2Fclaude.json").read_text())
        self.assertEqual((body["window"], body["state"]), ("desk-K/claude", "idle"))
        self.assertEqual(json.loads((events / "desk-K%2Fclaude.beat").read_text())["window"], "desk-K/claude")
        self.assertFalse((events / "desk-K").exists())  # never a directory named for the thread

    def test_records_the_tmux_server_it_runs_on(self):
        self.env["TMUX"] = "/tmp/tmux-1000/egtest,123,0"
        self.assertEqual(self.hook(hook_event_name="Stop")["tmux_socket"], "/tmp/tmux-1000/egtest")

    def test_garbage_input_never_fails(self):
        result = subprocess.run([NOTIFY], input="not json", text=True, capture_output=True, env=self.env)
        self.assertEqual(result.returncode, 0)
        self.assertEqual(json.loads((Path(self.temp.name) / ".local/state/egdir/events/norns.json").read_text())["state"], None)


if __name__ == "__main__":
    unittest.main()



class SocketPush(unittest.TestCase):
    """The hook hands its event to the eg supervisor when its socket exists, and never fails without it."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.env = {**os.environ, "HOME": self.temp.name, "EGDIR_WINDOW": "claude", "TMUX": ""}
        self.state = Path(self.temp.name) / ".local/state/egdir"
        self.state.mkdir(parents=True)

    def hook(self, **fields):
        return subprocess.run([NOTIFY], input=json.dumps(fields), text=True, capture_output=True, env=self.env)

    def test_pushes_one_request_line(self):
        import socket
        import threading
        server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        server.bind(str(self.state / "eg.sock"))
        server.listen(1)
        got = []

        def accept():
            conn, _ = server.accept()
            with conn:
                got.append(conn.recv(65536))
        thread = threading.Thread(target=accept)
        thread.start()
        result = self.hook(hook_event_name="Stop", session_id="s1")
        thread.join(timeout=3)
        server.close()
        self.assertEqual(result.returncode, 0)
        self.assertEqual(len(got), 1)
        request = json.loads(got[0])
        self.assertEqual(request["v"], 1)
        self.assertEqual(request["method"], "event.report")
        params = request["params"]
        self.assertEqual((params["window"], params["event"], params["state"], params["session_id"]), ("claude", "Stop", "idle", "s1"))

    def test_silent_without_socket(self):
        result = self.hook(hook_event_name="Stop")
        self.assertEqual((result.returncode, result.stdout), (0, ""))
        self.assertTrue((self.state / "events/claude.json").exists())


class WorkspaceField(unittest.TestCase):
    """The report names its workspace: $EGDIR_WORKSPACE inside a managed one, else the pane's
    tmux session, so a report from any host session lands on that workspace instead of main."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        self.state = root / ".local/state/egdir"
        self.state.mkdir(parents=True)
        # A tmux that answers for one pane of session norns, recording how it was asked.
        (root / "bin").mkdir()
        (root / "bin/tmux").write_text("#!/bin/sh\necho \"$@\" >> \"$FAKE_TMUX_LOG\"\n"
                                       "case \"$*\" in *'#{session_name}}') echo norns ;; *'#W') echo claude ;; esac\n")
        (root / "bin/tmux").chmod(0o755)
        self.log = root / "tmux.log"
        self.env = {**os.environ, "HOME": self.temp.name, "PATH": f"{root / 'bin'}:{os.environ['PATH']}",
                    "TMUX": "/tmp/tmux-1000/egtest,123,0", "TMUX_PANE": "%7", "FAKE_TMUX_LOG": str(self.log)}
        for key in ("EGDIR_WINDOW", "EGDIR_WORKSPACE", "EGDIR_NOTIFY_URL"):
            self.env.pop(key, None)

    def hook(self, **fields):
        result = subprocess.run([NOTIFY], input=json.dumps(fields), text=True, capture_output=True, env=self.env)
        self.assertEqual((result.returncode, result.stdout), (0, ""))
        return json.loads((self.state / "events/claude.json").read_text())

    def pushed(self, **fields):
        import socket
        import threading
        server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        server.bind(str(self.state / "eg.sock"))
        server.listen(1)
        got = []

        def accept():
            conn, _ = server.accept()
            with conn:
                got.append(conn.recv(65536))
        thread = threading.Thread(target=accept)
        thread.start()
        body = self.hook(**fields)
        thread.join(timeout=3)
        server.close()
        (self.state / "eg.sock").unlink()
        return body, json.loads(got[0])["params"]

    def test_the_panes_session_is_the_workspace(self):
        body, params = self.pushed(hook_event_name="Stop", session_id="s1")
        self.assertEqual((body["window"], body["workspace"]), ("claude", "norns"))
        self.assertEqual((params["window"], params["workspace"]), ("claude", "norns"))
        asked = self.log.read_text().splitlines()
        self.assertEqual(asked, ["-S /tmp/tmux-1000/egtest display-message -p -t %7 #W",
                                 "-S /tmp/tmux-1000/egtest display-message -p -t %7 #{?#{@eg_home},#{@eg_home},#{session_name}}"])

    def test_egdir_workspace_wins_over_the_session(self):
        self.env["EGDIR_WORKSPACE"] = "egdir-ws-demo-1"
        body, params = self.pushed(hook_event_name="Stop")
        self.assertEqual((body["workspace"], params["workspace"]), ("egdir-ws-demo-1", "egdir-ws-demo-1"))
        self.assertNotIn("session_name", self.log.read_text())

    def test_outside_tmux_the_report_names_no_workspace(self):
        self.env.update(EGDIR_WINDOW="claude", TMUX="", TMUX_PANE="")
        body, params = self.pushed(hook_event_name="Stop")
        self.assertIsNone(body["workspace"])
        self.assertNotIn("workspace", params)
        self.assertFalse(self.log.exists())
