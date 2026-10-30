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

    def test_garbage_input_never_fails(self):
        result = subprocess.run([NOTIFY], input="not json", text=True, capture_output=True, env=self.env)
        self.assertEqual(result.returncode, 0)
        self.assertEqual(json.loads((Path(self.temp.name) / ".local/state/egdir/events/norns.json").read_text())["state"], None)


if __name__ == "__main__":
    unittest.main()
