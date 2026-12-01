"""Expose df's block counts only for the root of the ATE loop filesystem."""

import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MOUNT = "/var/lib/ate"


def metrics():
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
    ).encode()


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
