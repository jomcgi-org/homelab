"""Expose df's block counts for the root of the ATE loop filesystem, and the
CPU throttling of the gVisor sandboxes on this node."""

import os
import re
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MOUNT = "/var/lib/ate"
# The host's cgroup v2 tree, mounted read-only. Each gVisor actor has a leaf
# <actor uid>-_sandbox under its worker container's scope; runsc caps it at the
# actor's CPU limit (cpu.max). A deleted leaf takes its counters with it, so
# the exporter adds each leaf's growth between scrapes to a counter per pod.
CGROUP = os.environ.get("ATE_EXPORTER_CGROUP", "/host/cgroup")
POD = re.compile(r"-pod([0-9a-f_]{36})\.slice$")
LEAF = "-_sandbox"
STATS = ("nr_periods", "nr_throttled")


def filesystem():
    with open("/proc/self/mountinfo") as mounts:
        for line in mounts:
            fields = line.split()
            if fields[4] == MOUNT and fields[3] == "/" and fields[2].startswith("7:"):
                break
        else:
            raise OSError("ATE loop mount unavailable")
    stat = os.statvfs(MOUNT)
    blocks = {
        "total": stat.f_blocks,
        "available": stat.f_bavail,
        "used": stat.f_blocks - stat.f_bfree,
    }
    return "".join(
        f'ate_filesystem_{name}_bytes{{mount="{MOUNT}"}} {count * stat.f_frsize}\n'
        for name, count in blocks.items()
    )


def read_leaves(root):
    """Return the pod uids on this node and {leaf path: (pod uid, {stat: value})}
    for every sandbox leaf."""
    pods, leaves = set(), {}
    for top, dirs, _ in os.walk(os.path.join(root, "kubepods.slice")):
        match = POD.search(top)
        if match:
            uid = match[1].replace("_", "-")
            pods.add(uid)
            for scope in dirs:
                scope_dir = os.path.join(top, scope)
                try:
                    names = os.listdir(scope_dir)
                except OSError:
                    continue
                for name in names:
                    if not name.endswith(LEAF):
                        continue
                    path = os.path.join(scope_dir, name)
                    values = {}
                    try:
                        with open(os.path.join(path, "cpu.stat")) as stat:
                            for line in stat:
                                key, _, value = line.partition(" ")
                                if key in STATS:
                                    values[key] = int(value)
                    except (OSError, ValueError):
                        continue
                    leaves[path] = (uid, values)
            dirs[:] = []  # a pod slice holds only container scopes
    return pods, leaves


class Sandboxes:
    """Monotonic per-pod sums of the sandbox leaves' cpu.stat growth."""

    def __init__(self, root):
        self.root = root
        self.lock = threading.Lock()
        self.last = {}
        self.totals = {}

    def collect(self):
        pods, leaves = read_leaves(self.root)
        with self.lock:
            for path, (uid, values) in leaves.items():
                totals = self.totals.setdefault(uid, dict.fromkeys(STATS, 0))
                before = self.last.get(path, {})
                for key in STATS:
                    now = values.get(key, 0)
                    # A leaf seen for the first time adds its whole history: it
                    # may be new since the last scrape. A smaller value is a
                    # reused leaf, which starts again from zero.
                    then = before.get(key, 0)
                    totals[key] += now - then if now >= then else now
                self.last[path] = values
            self.last = {p: v for p, v in self.last.items() if p in leaves}
            # A pod keeps its counters while it exists, with or without a leaf.
            self.totals = {u: t for u, t in self.totals.items() if u in pods}
            lines = []
            for uid, totals in sorted(self.totals.items()):
                lines.append(
                    f'ate_sandbox_cpu_periods_total{{pod_uid="{uid}"}} {totals["nr_periods"]}\n'
                )
                lines.append(
                    f'ate_sandbox_cpu_throttled_periods_total{{pod_uid="{uid}"}} {totals["nr_throttled"]}\n'
                )
            return "".join(lines)


SANDBOXES = Sandboxes(CGROUP)


def scratch_metrics(directory="/cleanup"):
    if os.path.lexists(os.path.join(directory, "service-failed")):
        return "claude_scratch_cleanup_failed 1\n"
    try:
        fd = os.open(
            os.path.join(directory, "cleanup.prom"),
            os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
        )
        with os.fdopen(fd, "rb") as stream:
            data = stream.read(256)
    except OSError:
        return ""
    if re.fullmatch(
        rb"claude_scratch_removed_sessions [0-9]+\nclaude_scratch_freed_bytes [0-9]+\nclaude_scratch_cleanup_failed [01]\n",
        data,
    ):
        return data.decode("ascii")
    return ""


def metrics():
    return (filesystem() + SANDBOXES.collect() + scratch_metrics()).encode()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/metrics":
            self.send_error(404)
            return
        try:
            body = metrics()
        except OSError:
            self.send_error(503, "ATE loop mount unavailable")
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    ThreadingHTTPServer(("", 8080), Handler).serve_forever()
