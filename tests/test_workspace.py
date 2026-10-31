import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("workspace", Path(__file__).parents[1] / "box/workspace.py")
w = importlib.util.module_from_spec(spec)
spec.loader.exec_module(w)


class CaptureTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.src = self.base / "source with spaces"
        self.src.mkdir()
        for args in [("init", "-q"), ("config", "user.name", "Test"),
                     ("config", "user.email", "test@example.com")]:
            w.git(self.src, *args)
        for name in ("edited", "deleted", "staged-delete", "binary"):
            (self.src / name).write_text("original\n")
        (self.src / ".gitignore").write_text("secret\n")
        w.git(self.src, "add", ".")
        w.git(self.src, "commit", "-qm", "Initial")

    def test_capture_export_and_patch_roundtrip(self):
        (self.src / "edited").write_text("staged\n")
        w.git(self.src, "add", "edited")
        (self.src / "edited").write_text("unstaged\n")
        (self.src / "deleted").unlink()
        w.git(self.src, "rm", "staged-delete")
        (self.src / "binary").write_bytes(b"\x00\xff\x01")
        for name in ("chosen file", "other", "secret"):
            (self.src / name).write_text(name)
        (self.src / "link").symlink_to("edited")
        index = (self.src / ".git/index").read_bytes()
        head = w.git(self.src, "rev-parse", "HEAD")
        target = self.base / "workspace"
        info = w.capture(self.src, target, ["chosen file", "link"])
        self.assertEqual(index, (self.src / ".git/index").read_bytes())
        self.assertEqual(head, w.git(self.src, "rev-parse", "HEAD"))
        self.assertEqual((target / "edited").read_text(), "unstaged\n")
        self.assertEqual((target / "binary").read_bytes(), b"\x00\xff\x01")
        self.assertTrue((target / "link").is_symlink())
        for name in ("deleted", "staged-delete", "other", "secret"):
            self.assertFalse((target / name).exists())
        self.assertEqual(w.git(target, "status", "--porcelain"), b"")
        (target / "edited").write_text("agent edit\n")
        (target / "binary").write_bytes(b"\x00\xff\x02")
        (target / "chosen file").unlink()
        (target / "agent new").write_text("new\n")
        exported = self.base / "export"
        result = w.capture(target, exported, ["agent new"], export=True)
        self.assertEqual(result["baseline"], info["baseline"])
        delta = (exported / ".git/egdir-changes.patch").read_bytes()
        self.assertIn(b"-unstaged", delta)
        self.assertNotIn(b"-original", delta)
        self.assertIn(b"GIT binary patch", delta)
        w.git(exported, "checkout", "--detach", info["baseline"])
        w.git(exported, "apply", "--index", ".git/egdir-changes.patch")
        self.assertEqual(w.git(exported, "write-tree").strip(),
                         w.git(exported, "rev-parse", result["snapshot"] + "^{tree}").strip())
        self.assertEqual(index, (self.src / ".git/index").read_bytes())
        self.assertEqual((self.src / "edited").read_text(), "unstaged\n")

    def test_export_thread_carries_the_branch_and_its_patch(self):
        # A thread is a branch with a worktree beside the checkout; its patch is the branch against main.
        w.git(self.src, "branch", "-M", "main")
        worktree = self.base / "threads" / "fix-login" / "source"
        worktree.parent.mkdir(parents=True)
        w.git(self.src, "worktree", "add", "-q", "-b", "fix-login", str(worktree))
        (worktree / "edited").write_text("on the thread\n")
        (worktree / "thread-only").write_text("new on the thread\n")
        w.git(worktree, "add", ".")
        w.git(worktree, "commit", "-qm", "Thread change")
        # main moves on too; the patch is against the merge base, not main's tip.
        (self.src / "deleted").write_text("changed on main\n")
        w.git(self.src, "commit", "-qam", "Main change")
        (self.src / "edited").write_text("dirty\n")
        exported = self.base / "export"
        result = w.capture(self.src, exported, export=True, thread="fix-login")
        self.assertEqual(result["thread"]["base"], "main")
        self.assertEqual(result["thread"]["head"], w.git(self.src, "rev-parse", "fix-login").strip().decode())
        patch_bytes = (exported / ".git/egdir-thread.patch").read_bytes()
        self.assertIn(b"+on the thread", patch_bytes)
        self.assertIn(b"thread-only", patch_bytes)
        self.assertNotIn(b"changed on main", patch_bytes)
        self.assertFalse((exported / ".git/egdir-changes.patch").exists())
        self.assertEqual(w.git(exported, "rev-parse", "fix-login").strip().decode(), result["thread"]["head"])
        self.assertEqual(w.git(exported, "remote"), b"")
        self.assertEqual((exported / "edited").read_text(), "dirty\n")
        with self.assertRaisesRegex(ValueError, "no branch nope"):
            w.capture(self.src, self.base / "other", export=True, thread="nope")
        with self.assertRaisesRegex(ValueError, "not an Egdir snapshot"):
            w.capture(self.src, self.base / "other", export=True)
        self.assertFalse((self.base / "other").exists())

    def test_refuses_ignored_and_escaping_paths(self):
        (self.src / "secret").write_text("private")
        (self.src / "escape").symlink_to("../outside")
        for includes in (["secret"], ["../outside"], ["escape"]):
            with self.assertRaises(ValueError):
                w.capture(self.src, self.base / "target", includes)
        self.assertFalse((self.base / "target").exists())

    def test_refuses_lfs_and_submodules(self):
        (self.src / ".gitattributes").write_text("binary filter=lfs\n")
        with self.assertRaisesRegex(ValueError, "LFS"):
            w.capture(self.src, self.base / "target")
        (self.src / ".gitattributes").unlink()
        head = w.git(self.src, "rev-parse", "HEAD").strip().decode()
        w.git(self.src, "update-index", "--add", "--cacheinfo", f"160000,{head},submodule")
        with self.assertRaisesRegex(ValueError, "submodules"):
            w.capture(self.src, self.base / "target")

    def test_concurrent_edit_is_not_published(self):
        original = w.inventory
        calls = 0

        def changing_inventory(*args):
            nonlocal calls
            calls += 1
            if calls == 2:
                (self.src / "edited").write_text("concurrent change")
            return original(*args)

        with patch.object(w, "inventory", side_effect=changing_inventory):
            with self.assertRaisesRegex(ValueError, "source changed"):
                w.capture(self.src, self.base / "target")
        self.assertFalse((self.base / "target").exists())
        self.assertEqual(list(self.base.glob(".egdir-capture-*")), [])

    def test_existing_and_nested_destination(self):
        for target in (self.src, self.src / "nested"):
            with self.assertRaises(ValueError):
                w.capture(self.src, target)


if __name__ == "__main__":
    unittest.main()
