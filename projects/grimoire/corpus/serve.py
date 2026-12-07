"""Serve the Grimoire corpus read API.

``--check`` imports the application, prints its route paths and exits. The
image test runs it, so a missing dependency fails the build and not the pod.
"""

import sys

import uvicorn

from grimoire.app import app

PORT = 8080


def main(argv):
    if argv == ["--check"]:
        for path in sorted(app.openapi()["paths"]):
            print(path)
        return
    if argv:
        raise SystemExit(f"usage: serve [--check], got {argv}")
    uvicorn.run(app, host="0.0.0.0", port=PORT, server_header=False)


if __name__ == "__main__":
    main(sys.argv[1:])
