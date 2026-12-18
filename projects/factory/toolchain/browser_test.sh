#!/usr/bin/env bash
# Run after bootstrap with its environment sourced.
set -euo pipefail
comparison="$(cd "$(dirname "$0")/../browser-comparison" && pwd)"
[[ "$(chromium --version)" == "Chromium 142.0.7444.59"* ]]
want_playwright="$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["dependencies"]["@playwright/cli"])' "$(dirname "$0")/browser/package.json")"
[[ "$(playwright-cli --version)" == "$want_playwright" ]]
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
python3 - "$comparison" "$work" <<'PY'
from functools import partial
from http.server import HTTPServer, SimpleHTTPRequestHandler
from pathlib import Path
import os
import subprocess
import sys
import time
from threading import Thread

comparison, work = map(Path, sys.argv[1:])
sys.path.insert(0, str(comparison))
from compare import adopt_descendants

# Adopt any orphan left by the capture so a leaked daemon fails this test.
adopt_descendants()
with HTTPServer(("127.0.0.1", 0), partial(SimpleHTTPRequestHandler, directory=comparison)) as server:
    Thread(target=server.serve_forever, daemon=True).start()
    command = [
        sys.executable, comparison / "capture.py",
        f"http://127.0.0.1:{server.server_port}/fixture.html",
        work / "fixture.png", "640", "480", "--fixture",
    ]
    with subprocess.Popen(command) as capture:
        peak_kib = 0
        while capture.poll() is None:
            processes = []
            for status in Path("/proc").glob("[0-9]*/status"):
                try:
                    fields = dict(line.split(":", 1) for line in status.read_text().splitlines() if ":" in line)
                    processes.append((int(fields["Pid"]), int(fields["PPid"]), int(fields.get("VmRSS", "0").split()[0])))
                except (FileNotFoundError, ProcessLookupError, PermissionError):
                    continue
            descendants = {capture.pid}
            while new := {pid for pid, parent, _ in processes if parent in descendants} - descendants:
                descendants.update(new)
            peak_kib = max(peak_kib, sum(rss for pid, _, rss in processes if pid in descendants))
            time.sleep(0.02)
        if capture.returncode:
            raise subprocess.CalledProcessError(capture.returncode, command)
        try:
            child, _ = os.waitpid(-1, os.WNOHANG)
        except ChildProcessError:
            pass
        else:
            raise RuntimeError(f"capture left a child process (waitpid returned {child})")
        print(f"Peak sampled capture process-tree RSS: {peak_kib} KiB")
PY
