"""Run explicitly on the prototype host; mutates only demo-a and demo-b."""
import importlib.util
import json
from pathlib import Path
import subprocess
import time
from urllib.request import Request, urlopen

spec = importlib.util.spec_from_file_location("runtime", Path(__file__).parents[1] / "box/runtime.py")
r = importlib.util.module_from_spec(spec)
spec.loader.exec_module(r)
a, b = r.load("demo-a"), r.load("demo-b")
assert a["network"] != b["network"]
assert set(a["volumes"]).isdisjoint(b["volumes"])
existing = r.output("docker", "inspect", "--format", "{{.Id}} {{.State.StartedAt}}", "orionctl-dev-orion")


def request(record, method="GET"):
    port = r.output("docker", "port", record["container"], "4000/tcp")
    for _ in range(30):
        try:
            with urlopen(Request("http://" + port, method=method), timeout=2) as response:
                return json.load(response)
        except OSError:
            time.sleep(0.3)
    raise AssertionError("app did not become ready")


before_a, before_b = request(a), request(b)
assert before_a["workspace"] == "demo-a" and before_b["workspace"] == "demo-b"
assert request(a, "POST")["visits"] == before_a["visits"] + 1
assert request(b) == before_b
for record in (a, b):
    assert not r.output("docker", "port", record["db"]), "database unexpectedly published"
    assert r.output("docker", "exec", record["container"], "id", "-u") == "1000"
r.docker(a, "sh", "-c", "printf persistent > /workspace/.egdir-smoke-marker")
b_session = r.output("docker", "exec", b["container"], "tmux", "display-message", "-p", "#{pid}")
subprocess.run(["python3", str(r.ROOT / "box/runtime.py"), "stop", "demo-a"], check=True)
subprocess.run(["python3", str(r.ROOT / "box/runtime.py"), "start", "demo-a"], check=True)
assert request(a)["visits"] == before_a["visits"] + 1
assert r.output("docker", "exec", a["container"], "cat", "/workspace/.egdir-smoke-marker") == "persistent"
assert request(b) == before_b
assert r.output("docker", "exec", b["container"], "tmux", "display-message", "-p", "#{pid}") == b_session
assert r.output("docker", "inspect", "--format", "{{.Id}} {{.State.StartedAt}}", "orionctl-dev-orion") == existing
print("PASS: app routing, independent database writes, private DB ports, non-root execution,")
print("      checkout/database persistence, other tmux session and existing Orion unchanged")
