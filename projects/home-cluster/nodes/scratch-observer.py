"""Run deletion as uid 1000. Keep privileged proc inspection in this parent."""

import os
import pwd
import socket
import subprocess


# What Linux answers for a process, thread or descriptor that is gone.
GONE = (FileNotFoundError, ProcessLookupError)


def uses(process, path):
    """Return whether a process maps, opens or works in path."""
    prefix = path + b"/"
    try:
        with open(process + b"/maps", "rb") as mappings:
            for mapping in mappings:
                fields = mapping.rstrip(b"\n").split(None, 5)
                if len(fields) == 6 and (
                    fields[5] == path or fields[5].startswith(prefix)
                ):
                    return True
        threads = os.listdir(process + b"/task")
    except GONE:
        if os.path.exists(process):
            raise
        return False
    for thread in threads:
        base = process + b"/task/" + thread
        try:
            descriptors = os.listdir(base + b"/fd")
        except GONE:
            continue
        links = [base + b"/cwd"]
        links.extend(base + b"/fd/" + fd for fd in descriptors)
        for link in links:
            try:
                target = os.readlink(link)
            except GONE:
                continue
            if target == path or target.startswith(prefix):
                return True
    return False


def busy(path, proc="/proc"):
    """Return whether any process maps, opens or works in path."""
    seen = set()
    # A process can start a child in path and end before its turn. Read the new
    # processes too, until a listing has none.
    for _ in range(100):
        new = [pid for pid in os.listdir(proc) if pid.isdecimal() and pid not in seen]
        if not new:
            return False
        if any(uses(os.fsencode(f"{proc}/{pid}"), path) for pid in new):
            return True
        seen.update(new)
    raise OSError("processes start faster than the scan reads them")


def main():
    user = pwd.getpwuid(1000)
    parent, child = socket.socketpair()
    env = dict(os.environ, HOME=user.pw_dir, SCRATCH_OBSERVER_FD=str(child.fileno()))
    with subprocess.Popen(
        [
            "/usr/local/libexec/node-disk-gc.sh",
            "--apply",
            "--scratch-only",
            "--scratch-days",
            "1",
        ],
        user=user.pw_uid,
        group=user.pw_gid,
        extra_groups=[],
        env=env,
        pass_fds=(child.fileno(),),
    ) as process:
        child.close()
        with parent, parent.makefile("rb") as requests:
            for line in requests:
                try:
                    reply = b"busy" if busy(line.rstrip(b"\n")) else b"clear"
                except OSError:
                    reply = b"unknown"
                parent.sendall(reply + b"\n")
        return process.wait()


if __name__ == "__main__":
    raise SystemExit(main())
