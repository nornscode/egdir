#!/usr/bin/env python3
"""Local source snapshots, the first piece of managed workspaces."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile


def git(root, *args, input_data=None):
    env = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_TERMINAL_PROMPT="0")
    # A caller's Git environment must not redirect reads or writes elsewhere.
    for key in list(env):
        if key.startswith("GIT_") and key not in {"GIT_OPTIONAL_LOCKS", "GIT_TERMINAL_PROMPT"}:
            del env[key]
    result = subprocess.run(
        ["git", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
         "-c", "commit.gpgsign=false", "-C", str(root), *args],
        env=env, input=input_data, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    if result.returncode:
        raise ValueError(result.stderr.decode(errors="replace").strip())
    return result.stdout


def paths(raw):
    return {os.fsdecode(p) for p in raw.split(b"\0") if p}


def inventory(root, includes):
    head = git(root, "rev-parse", "HEAD").strip().decode()
    entries = git(root, "ls-files", "--stage", "-z")
    tree = git(root, "ls-tree", "-rz", "HEAD")
    if any(e.startswith(b"160000 ") for e in entries.split(b"\0") + tree.split(b"\0")):
        raise ValueError("submodules are not supported yet")
    if any(e.split(b"\t", 1)[0].endswith((b" 1", b" 2", b" 3"))
           for e in entries.split(b"\0") if e):
        raise ValueError("resolve merge conflicts before capture")
    tracked = paths(git(root, "ls-files", "-z"))
    untracked = paths(git(root, "ls-files", "--others", "--exclude-standard", "-z"))
    if not set(includes) <= untracked:
        raise ValueError("--include must name an exact, non-ignored untracked file relative to the repo")
    names = sorted(tracked | set(includes))
    if names:
        attrs = git(root, "check-attr", "filter", "--", *names).splitlines()
        if any(line.endswith(b": lfs") for line in attrs):
            raise ValueError("Git LFS files are not supported yet")
    files = {}
    for name in names:
        p = root / name
        if not p.parent.resolve().is_relative_to(root):
            raise ValueError(f"path escapes source checkout: {name}")
        try:
            mode = p.lstat().st_mode
        except FileNotFoundError:
            continue
        if stat.S_ISLNK(mode):
            target = os.readlink(p)
            if Path(target).is_absolute() or not p.resolve().is_relative_to(root):
                raise ValueError(f"symlink escapes source checkout: {name}")
            data = os.fsencode(target)
            kind = "link"
        elif stat.S_ISREG(mode):
            data = p.read_bytes()
            if data.startswith(b"version https://git-lfs.github.com/spec/v1\n"):
                raise ValueError("Git LFS pointers are not supported yet")
            kind = "executable" if mode & stat.S_IXUSR else "file"
        else:
            raise ValueError(f"unsupported file type: {name}")
        files[name] = [kind, hashlib.sha256(data).hexdigest()]
    return {"head": head, "index": hashlib.sha256(entries).hexdigest(), "files": files}


def thread_patch(checkout, thread):
    """A thread's branch against the branch it grew from, as a patch, read from the clone's
    remote-tracking refs before the remote goes. The thread record does not keep the base
    branch yet, so it is main, else master. Returns the thread's metadata and the patch."""
    heads = {line.strip() for line in
             git(checkout, "for-each-ref", "--format=%(refname:short)", "refs/remotes/origin").decode().splitlines()}
    if "origin/" + thread not in heads:
        raise ValueError(f"source has no branch {thread}")
    base = next((b for b in ("main", "master") if "origin/" + b in heads and b != thread), None)
    if base is None:
        raise ValueError(f"no main or master branch to diff {thread} against")
    merge_base = git(checkout, "merge-base", "origin/" + base, "origin/" + thread).strip().decode()
    head = git(checkout, "rev-parse", "origin/" + thread).strip().decode()
    patch = git(checkout, "diff", "--binary", "--no-ext-diff", "--no-textconv", merge_base, head, "--")
    return {"name": thread, "branch": thread, "base": base, "merge_base": merge_base, "head": head}, patch


def capture(source, destination, includes=(), export=False, thread=None):
    """Copy a checkout's dirty source into a new Git checkout at destination. With export, also
    write the changes since capture as a patch; with thread, the thread's branch is carried over
    and its diff against the base branch written too, snapshot or not."""
    source = Path(source).resolve()
    root = Path(os.fsdecode(git(source, "rev-parse", "--show-toplevel")).strip()).resolve()
    destination = Path(destination).absolute()
    if destination.exists() or destination.is_symlink():
        raise ValueError("destination must not exist")
    if destination.resolve().is_relative_to(root):
        raise ValueError("destination must be outside the source checkout")
    before = inventory(root, includes)
    previous = None
    if export:
        metadata_path = Path(os.fsdecode(git(root, "rev-parse", "--absolute-git-dir")).strip()) / "egdir.json"
        if metadata_path.exists():
            previous = json.loads(metadata_path.read_text())
            if previous.get("version") != 1:
                raise ValueError("unsupported snapshot version")
            git(root, "cat-file", "-e", previous["baseline"] + "^{commit}")
        elif not thread:
            # A thread's branch is a change set on its own; anything else needs the capture baseline.
            raise ValueError("source is not an Egdir snapshot")
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".egdir-capture-", dir=destination.parent) as tmp:
        checkout = Path(tmp) / "checkout"
        git(destination.parent, "clone", "--no-local", "--no-checkout", "--", str(root), str(checkout))
        git(checkout, "update-ref", "--no-deref", "HEAD", before["head"])
        git(checkout, "read-tree", "--empty")
        # Write raw blobs: checkout/add filters could transform the captured bytes.
        copied = {}
        index_records = []
        for name, (kind, digest) in before["files"].items():
            src, dst = root / name, checkout / name
            dst.parent.mkdir(parents=True, exist_ok=True)
            if kind == "link":
                data = os.fsencode(os.readlink(src))
                dst.symlink_to(os.fsdecode(data))
            else:
                data = src.read_bytes()
                dst.write_bytes(data)
                dst.chmod(0o755 if kind == "executable" else 0o644)
            copied[name] = [kind, hashlib.sha256(data).hexdigest()]
            blob = git(checkout, "hash-object", "-w", "--stdin", input_data=data).strip()
            mode = {"link": b"120000", "executable": b"100755", "file": b"100644"}[kind]
            index_records.append(mode + b" " + blob + b"\t" + os.fsencode(name) + b"\0")
        if copied != before["files"] or inventory(root, includes) != before:
            raise ValueError("source changed during capture; retry when edits have stopped")
        git(checkout, "update-index", "-z", "--index-info", input_data=b"".join(index_records))
        git(checkout, "-c", "user.name=Egdir", "-c", "user.email=egdir@localhost",
            "commit", "--allow-empty", "-m", "Capture workspace source")
        snapshot = git(checkout, "rev-parse", "HEAD").strip().decode()
        baseline = previous["baseline"] if previous else snapshot
        metadata = {
            "version": 1, "base_commit": previous["base_commit"] if previous else before["head"],
            "baseline": baseline, "snapshot": snapshot,
            "source_digest": hashlib.sha256(json.dumps(before, sort_keys=True).encode()).hexdigest(),
            "included_untracked": list(includes),
        }
        if thread:
            metadata["thread"], patch = thread_patch(checkout, thread)
            (checkout / ".git" / "egdir-thread.patch").write_bytes(patch)
            # The branch leaves with the checkout, so the destination can check it out or push it.
            git(checkout, "branch", "-f", thread, "origin/" + thread)
        (checkout / ".git" / "egdir.json").write_text(json.dumps(metadata, indent=2) + "\n")
        if export and previous:
            patch = git(checkout, "diff", "--binary", "--no-ext-diff", "--no-textconv", baseline, snapshot, "--")
            (checkout / ".git" / "egdir-changes.patch").write_bytes(patch)
        # Do not retain a remote pointing back at the user's working repository.
        git(checkout, "remote", "remove", "origin")
        if destination.exists() or destination.is_symlink():
            raise ValueError("destination appeared during capture")
        checkout.rename(destination)
    return metadata


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    for name in ("capture", "export"):
        command = commands.add_parser(name)
        command.add_argument("--from", dest="source", required=True)
        command.add_argument("--to", dest="destination", required=True)
        command.add_argument("--include", action="append", default=[], metavar="FILE")
    commands.choices["export"].add_argument("--thread", metavar="NAME",
                                            help="also export this thread's branch as .git/egdir-thread.patch")
    args = parser.parse_args()
    try:
        result = capture(args.source, args.destination, args.include, args.command == "export",
                         getattr(args, "thread", None))
    except (ValueError, OSError, KeyError) as error:
        parser.exit(1, f"egdir workspace: {error}\n")
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
