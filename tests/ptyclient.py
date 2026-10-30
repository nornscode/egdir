#!/usr/bin/env python3
"""Attach a tmux client on a pseudo-terminal, for tests. Nothing else gives tmux a client
without a person: `ptyclient.py SECONDS [AFTER KEYS] -- tmux ... attach ...` keeps the
client for SECONDS and, with AFTER and KEYS, types KEYS (Python escapes, e.g. '\\x01g')
after AFTER seconds. Used by internal/supervisor/integration_test.go and by hand."""
import fcntl
import os
import pty
import select
import struct
import sys
import termios
import time


def main():
    args = sys.argv[1:]
    secs = float(args[0])
    after, keys = None, b""
    if args[1] != "--":
        after = float(args[1])
        keys = args[2].encode("latin1").decode("unicode_escape").encode("latin1")
        args = args[3:]
    else:
        args = args[1:]
    argv = args[1:] if args and args[0] == "--" else args
    pid, fd = pty.fork()
    if pid == 0:
        os.environ["TERM"] = "xterm-256color"
        os.execvp(argv[0], argv)
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 100, 0, 0))
    start, sent = time.time(), False
    while time.time() - start < secs:
        ready, _, _ = select.select([fd], [], [], 0.2)
        if ready:
            try:
                if not os.read(fd, 65536):
                    break
            except OSError:
                break
        if after is not None and not sent and time.time() - start > after:
            os.write(fd, keys)
            sent = True
    try:
        os.kill(pid, 15)
    except OSError:
        pass


if __name__ == "__main__":
    main()
