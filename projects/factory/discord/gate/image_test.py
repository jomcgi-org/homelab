"""Start the program of the release image with the limits of its deployment.

Docker runs on the workflow runner. The container has no network, a read-only
root and one writable folder, so a page is checked with nothing from outside.
The start of a private engine is a short copy from the image test of
projects/jomcgi-site.
"""

from __future__ import annotations

import contextlib
import json
import os
import shutil
import subprocess
import tempfile
import time
import uuid
from pathlib import Path


def run(command, *, env, timeout=30, stdin=None):
    result = subprocess.run(
        command, env=env, input=stdin, capture_output=True, timeout=timeout, check=False
    )
    assert result.returncode == 0, (
        f"command failed: {command}\n{result.stdout[:2000]}\n{result.stderr[:2000]}"
    )
    return result.stdout


def answers(docker, env):
    return (
        subprocess.run(
            [docker, "info"], env=env, capture_output=True, timeout=15, check=False
        ).returncode
        == 0
    )


@contextlib.contextmanager
def docker_engine():
    """The engine of the runner, or a private one without a bridge."""
    docker = shutil.which("docker")
    assert docker, "the image test needs Docker on the runner"
    env = {k: v for k, v in os.environ.items() if not k.startswith("DOCKER_")}
    env["DOCKER_HOST"] = "unix:///var/run/docker.sock"
    if answers(docker, env):
        yield docker, env
        return
    dockerd = shutil.which("dockerd")
    assert dockerd, "no Docker engine answers and dockerd is not installed"
    sudo = [] if os.geteuid() == 0 else ["sudo", "-n"]
    # The path of a Unix socket has a length limit, so TMPDIR is too long.
    with tempfile.TemporaryDirectory(prefix="gate-engine-", dir="/tmp") as tmp:
        env["DOCKER_HOST"] = f"unix://{tmp}/docker.sock"
        Path(tmp, "daemon.json").write_text("{}")
        with Path(tmp, "daemon.log").open("w+") as log:
            daemon = subprocess.Popen(
                [
                    *sudo,
                    dockerd,
                    f"--config-file={tmp}/daemon.json",
                    f"--host={env['DOCKER_HOST']}",
                    f"--data-root={tmp}/data",
                    f"--exec-root={tmp}/exec",
                    f"--pidfile={tmp}/docker.pid",
                    "--storage-driver=vfs",
                    "--bridge=none",
                    "--iptables=false",
                    "--ip6tables=false",
                    "--ip-forward=false",
                    "--ip-masq=false",
                ],
                env=env,
                stdout=log,
                stderr=subprocess.STDOUT,
            )
            try:
                deadline = time.monotonic() + 45
                while not answers(docker, env):
                    if time.monotonic() > deadline or daemon.poll() is not None:
                        log.seek(0)
                        raise AssertionError("no private engine:\n" + log.read())
                    time.sleep(0.5)
                yield docker, env
            finally:
                daemon.terminate()
                try:
                    daemon.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    daemon.kill()
                    daemon.wait(timeout=5)
                if sudo:
                    # The engine writes files of root into this folder.
                    owner = f"{os.getuid()}:{os.getgid()}"
                    run([*sudo, "chown", "-R", owner, tmp], env=env)


# It fills the memory of the browser, until the gate stops the browser.
HOSTILE = b"""<!doctype html><html lang="en"><title>Fill</title><script>
const a = [];
for (;;) a.push(new Uint8Array(1e8).fill(1));
</script></html>"""

# A part of the memory of a drawing is shared, and the gate does not count that.
DRAWINGS = b"""<!doctype html><html lang="en"><title>Draw</title><body><script>
for (;;) {
  const c = document.createElement("canvas");
  c.width = c.height = 2000;
  c.getContext("2d").fillRect(0, 0, 2000, 2000);
  document.body.append(c);
}
</script></body></html>"""

# The browser tool throws for this one where nothing can catch it.
THROWS = b"""<!doctype html><html lang="en"><title>Throw</title><script>
console.log(...Array(100001).fill(0));
</script></html>"""


def test_the_image_checks_a_page_without_a_network():
    layout = Path(os.environ["GATE_IMAGE"])
    index = json.loads((layout / "index.json").read_text())
    manifest = index["manifests"][0]["digest"].replace(":", "/")
    config = json.loads((layout / "blobs" / manifest).read_text())["config"]
    image = config["digest"]
    page = Path(os.environ["KIT_PAGE"]).read_bytes()
    name = "render-gate-" + uuid.uuid4().hex
    with docker_engine() as (docker, env):
        run([os.path.abspath(os.environ["GATE_LOADER"])], env=env, timeout=180)
        run(
            [
                docker,
                "run",
                "--detach",
                f"--name={name}",
                "--pull=never",
                "--network=none",
                "--read-only",
                "--cap-drop=ALL",
                "--security-opt=no-new-privileges",
                "--memory=3g",
                "--memory-swap=3g",
                "--pids-limit=512",
                # The browser unpacks into /tmp and starts there.
                "--tmpfs=/tmp:rw,exec,nosuid,size=1g,uid=65532,gid=65532",
                image,
            ],
            env=env,
            timeout=60,
        )

        def inside(script, **options):
            command = [docker, "exec", "--interactive", name, "/bin/bash", "-c", script]
            return run(command, env=env, **options)

        def call(line, body=b""):
            """One HTTP request from inside the container, which has no client."""
            head = (
                f"{line} HTTP/1.1\r\nHost: gate\r\nConnection: close\r\n"
                f"Content-Type: text/html\r\nContent-Length: {len(body)}\r\n\r\n"
            )
            answer = inside(
                "exec 3<>/dev/tcp/127.0.0.1/8080 && cat >&3 && cat <&3",
                stdin=head.encode() + body,
                timeout=90,
            )
            top, _, content = answer.partition(b"\r\n\r\n")
            return int(top.split()[1]), json.loads(content)

        def healthy():
            with contextlib.suppress(AssertionError):  # not listening yet
                return call("GET /healthz")[0] == 200
            return False

        try:
            assert inside("id -u").strip() == b"65532"
            deadline = time.monotonic() + 60
            while not healthy():
                assert time.monotonic() < deadline, "no browser in 60 seconds"
                time.sleep(0.5)

            def clean():
                start = time.monotonic()
                status, report = call("POST /check?screens=1", page)
                print(f"one call in the image: {time.monotonic() - start:.1f} s")
                assert status == 200
                assert report["lines"] == []
                assert len(report["screens"]) == 4

            def processes():
                """The number and the line of each process but this shell."""
                # Only the shell itself: another program would be in the list.
                lines = inside(
                    "echo $$; for f in /proc/[0-9]*/stat; do"
                    ' read -r line < "$f" && echo "$line"; done 2>/dev/null; true'
                )
                own, *stats = lines.decode().splitlines()
                return {pid: line for line in stats if (pid := line.split()[0]) != own}

            def size():
                return int(inside("du -sk /tmp").split()[0])

            def hostile(html, line):
                status, report = call("POST /check?screens=0", html)
                assert status == 200
                assert report["lines"] == [f"390 light {line}"]

            files = inside("ls -A /tmp/render-gate")
            clean()
            first = processes()
            clean()
            second = size()
            hostile(HOSTILE, "memory-limit: html: stopped (limit: 768 MiB)")
            clean()
            hostile(DRAWINGS, "memory-limit: html: stopped (limit: 768 MiB)")
            clean()
            hostile(THROWS, "crash: html: the check ended (limit: an answer)")
            for _ in range(3):
                clean()
            # No process is new after ten checks, also none that ended and that
            # its parent did not collect.
            deadline = time.monotonic() + 10
            while new := {
                pid: line for pid, line in processes().items() if pid not in first
            }:
                assert time.monotonic() < deadline, new
                time.sleep(0.5)
            assert size() - second <= 1024
            assert inside("ls -A /tmp/render-gate") == files
            for peak in ["memory.peak", "pids.peak"]:
                print(peak, inside(f"cat /sys/fs/cgroup/{peak} || true"))
            # The engine sends SIGKILL after 10 seconds, with exit code 137.
            run([docker, "stop", name], env=env)
            state = run(
                [docker, "inspect", "--format={{.State.ExitCode}}", name], env=env
            )
            assert state.strip() == b"0"
        finally:
            logs = subprocess.run(
                [docker, "logs", name], env=env, capture_output=True, check=False
            )
            print((logs.stdout + logs.stderr).decode(errors="replace"))
            subprocess.run(
                [docker, "rm", "--force", name],
                env=env,
                capture_output=True,
                check=False,
            )
