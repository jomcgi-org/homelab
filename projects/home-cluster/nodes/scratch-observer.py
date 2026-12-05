"""Run deletion as uid 1000. Keep privileged proc inspection in this parent."""

import os
import pwd
import socket
import subprocess


def busy(path, proc="/proc"):
    prefix = path + b"/"
    for pid in os.listdir(proc):
        if not pid.isdecimal():
            continue
        tasks = os.fsencode(f"{proc}/{pid}/task")
        try:
            with open(os.fsencode(f"{proc}/{pid}/maps"), "rb") as mappings:
                for mapping in mappings:
                    fields = mapping.rstrip(b"\n").split(None, 5)
                    if len(fields) == 6 and (
                        fields[5] == path or fields[5].startswith(prefix)
                    ):
                        return True
            threads = os.listdir(tasks)
        except FileNotFoundError:
            if os.path.exists(f"{proc}/{pid}"):
                raise
            continue
        for thread in threads:
            base = tasks + b"/" + thread
            try:
                descriptors = os.listdir(base + b"/fd")
            except FileNotFoundError:
                continue
            links = [base + b"/cwd"]
            links.extend(base + b"/fd/" + fd for fd in descriptors)
            for link in links:
                try:
                    target = os.readlink(link)
                except FileNotFoundError:
                    continue
                if target == path or target.startswith(prefix):
                    return True
    return False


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
