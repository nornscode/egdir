import json
import os
from pathlib import Path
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
