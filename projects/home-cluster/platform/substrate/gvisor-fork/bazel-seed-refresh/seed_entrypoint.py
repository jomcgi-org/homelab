"""Warm Bazel 9.x Skyframe JVM seed entrypoint for gVisor KVM fork workers.

Runs inside ghcr.io/jomcgi-org/homelab/bazel-seed:main on Substrate's
substrate-bazel-rbe KVM fork WorkerPool (HOME-2496).

Lifecycle:
  1. Seed phase (offline, ATE_FORK_ALLOW_LOOPBACK=1):
     Warms the Bazel Skyframe JVM heap and loading/analysis cache offline
     against the baked-in /bazel-install, /repo-cache and /ws using the
     nativelink toolchain flags with remote execution/cache disabled, records
     the warm Bazel server_pid, and blocks on /proc/gvisor/checkpoint.
  2. Forked child phase (after restore, inside child netns with gateway egress):
     Binds port 80 (or BAZEL_SEED_PORT) and serves:
       GET  /healthz  200 JSON (Substrate wakeupProbe + seed metadata)
       POST /run      executes one Bazel command on the already-warm JVM against
                      NativeLink RBE (optional shallow git fetch/checkout first),
                      returns structured JSON, drains FIN and exits when
                      single_use is true (default).
"""

from __future__ import annotations

import http.server
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import time
from pathlib import Path

BAZEL_BIN = os.environ.get("BAZEL_BIN", "/usr/local/bin/bazel")
WORKSPACE = Path(os.environ.get("BAZEL_WORKSPACE", "/ws"))
INSTALL_BASE = os.environ.get("BAZEL_INSTALL_BASE", "/bazel-install")
OUTPUT_USER_ROOT = os.environ.get("BAZEL_OUTPUT_USER_ROOT", "/bazel-out")
META_FILE = Path(os.environ.get("BAZEL_SEED_META", "/etc/bazel-seed-meta.json"))
WARM_TARGETS = [
    t
    for t in os.environ.get(
        "BAZEL_WARM_TARGETS",
        "//projects/home-cluster/platform/nativelink/resources:nativelink_test",
    ).split()
    if t
]
PORT = int(os.environ.get("BAZEL_SEED_PORT", "80"))
CHECKPOINT = os.environ.get("BAZEL_SEED_CHECKPOINT", "1") != "0"
CHECKPOINT_PATH = os.environ.get("BAZEL_CHECKPOINT_PATH", "/proc/gvisor/checkpoint")
LINGER_SECONDS = float(os.environ.get("BAZEL_LINGER_SECONDS", "5"))
DEFAULT_NATIVELINK = os.environ.get(
    "NATIVELINK_ENDPOINT", "grpc://nativelink.nativelink.svc:50051"
)
MAX_OUTPUT_BYTES = 65536

ALLOWED_COMMANDS = frozenset({"build", "test", "query", "cquery", "aquery", "info"})
SAFE_REF_RE = re.compile(r"^[0-9A-Za-z][0-9A-Za-z._/-]{0,127}$")
SAFE_TARGET_RE = re.compile(r"^(?:@[0-9A-Za-z_.-]+)?//[0-9A-Za-z_./:-]+$")


def read_meta() -> dict:
    try:
        return json.loads(META_FILE.read_text())
    except (OSError, ValueError):
        return {}


def bazel_base_argv() -> list[str]:
    return [
        BAZEL_BIN,
        "--nohome_rc",
        "--max_idle_secs=0",
        f"--install_base={INSTALL_BASE}",
        f"--output_user_root={OUTPUT_USER_ROOT}",
    ]


def repo_cache_flags() -> list[str]:
    return [
        "--noexperimental_repository_cache_hardlinks",
        f"--repository_cache={OUTPUT_USER_ROOT}/repo-cache",
        f"--repo_contents_cache={OUTPUT_USER_ROOT}/repo-contents-cache",
    ]


def bazel_info_pid() -> int:
    done = subprocess.run(
        [*bazel_base_argv(), "info", "server_pid"],
        cwd=str(WORKSPACE),
        capture_output=True,
        text=True,
        check=True,
    )
    return int(done.stdout.strip().splitlines()[-1])


def warm_seed(targets: list[str]) -> tuple[int, float]:
    """Warm the Bazel Skyframe JVM offline with nativelink toolchain options."""
    start = time.monotonic()
    cached_lock = Path(OUTPUT_USER_ROOT) / "MODULE.bazel.lock"
    if cached_lock.exists():
        shutil.copyfile(cached_lock, WORKSPACE / "MODULE.bazel.lock")
    cmd = [
        *bazel_base_argv(),
        "build",
        "--nobuild",
        "--config=nativelink",
        "--remote_executor=",
        "--remote_cache=",
        "--noremote_accept_cached",
        "--noremote_upload_local_results",
        "--lockfile_mode=error",
        "--nofetch",
        *repo_cache_flags(),
        "--",
        *targets,
    ]
    done = subprocess.run(
        cmd,
        cwd=str(WORKSPACE),
        capture_output=True,
        text=True,
        check=False,
    )
    if done.returncode != 0:
        sys.stderr.write(done.stdout)
        sys.stderr.write(done.stderr)
        raise RuntimeError(f"seed warmup failed (rc={done.returncode})")
    pid = bazel_info_pid()
    elapsed_ms = round((time.monotonic() - start) * 1000.0, 1)
    return pid, elapsed_ms


def checkpoint(path: str = CHECKPOINT_PATH) -> None:
    """Block in gVisor KVM template checkpoint; forked children return here."""
    with open(path, "r+b", buffering=0) as f:
        f.write(b"1")
        result = f.read(64)
    if result != b"restore\n":
        raise RuntimeError(f"unexpected checkpoint result {result!r}")


def validate_run_request(body: dict) -> dict:
    command = str(body.get("command") or "test")
    if command not in ALLOWED_COMMANDS:
        raise ValueError(f"disallowed bazel command: {command!r}")

    raw_targets = body.get("targets")
    if raw_targets is None:
        targets = list(WARM_TARGETS)
    elif isinstance(raw_targets, list) and all(isinstance(t, str) for t in raw_targets):
        targets = list(raw_targets)
    else:
        raise ValueError("targets must be a list of strings")

    if command != "info":
        if not targets:
            raise ValueError("targets must be non-empty")
        for target in targets:
            if not SAFE_TARGET_RE.match(target):
                raise ValueError(f"invalid target label: {target!r}")

    raw_extra = body.get("extra_args") or []
    if not isinstance(raw_extra, list) or not all(
        isinstance(a, str) for a in raw_extra
    ):
        raise ValueError("extra_args must be a list of strings")

    git_ref = str(body.get("git_ref") or "").strip()
    if git_ref and (not SAFE_REF_RE.match(git_ref) or ".." in git_ref):
        raise ValueError(f"invalid git_ref: {git_ref!r}")

    remote_executor = str(body.get("remote_executor") or DEFAULT_NATIVELINK)
    remote_cache = str(body.get("remote_cache") or remote_executor)
    single_use = bool(body.get("single_use", True))
    timeout_seconds = float(body.get("timeout_seconds") or 600.0)
    if not (1.0 <= timeout_seconds <= 1700.0):
        raise ValueError("timeout_seconds must be between 1 and 1700")

    return {
        "command": command,
        "targets": targets,
        "extra_args": raw_extra,
        "git_ref": git_ref,
        "remote_executor": remote_executor,
        "remote_cache": remote_cache,
        "single_use": single_use,
        "timeout_seconds": timeout_seconds,
    }


def checkout_git_ref(git_ref: str, timeout_seconds: float) -> float:
    start = time.monotonic()
    for argv in (
        ["git", "fetch", "--depth=1", "origin", git_ref],
        ["git", "checkout", "-q", "-f", "FETCH_HEAD"],
    ):
        done = subprocess.run(
            argv,
            cwd=str(WORKSPACE),
            capture_output=True,
            text=True,
            timeout=timeout_seconds,
            check=False,
        )
        if done.returncode != 0:
            raise RuntimeError(
                f"{' '.join(argv)} failed (rc={done.returncode}): {done.stderr[-1000:]}"
            )
    sync_script = WORKSPACE / "bazel" / "sync" / "bazel-sync"
    if sync_script.exists():
        done = subprocess.run(
            [sys.executable, str(sync_script)],
            cwd=str(WORKSPACE),
            capture_output=True,
            text=True,
            timeout=min(timeout_seconds, 60.0),
            check=False,
        )
        if done.returncode != 0:
            raise RuntimeError(
                f"bazel-sync failed (rc={done.returncode}): {done.stderr[-1000:]}"
            )
    return round((time.monotonic() - start) * 1000.0, 1)


def execute_run(req: dict, seed_pid: int, seed_meta: dict) -> dict:
    start = time.monotonic()
    git_ms = 0.0
    if req["git_ref"]:
        git_ms = checkout_git_ref(req["git_ref"], min(req["timeout_seconds"], 120.0))

    child_pid = bazel_info_pid()
    cmd = [*bazel_base_argv(), req["command"]]
    if req["command"] in {"build", "test"}:
        cmd.extend(
            [
                "--config=nativelink",
                f"--remote_executor={req['remote_executor']}",
                f"--remote_cache={req['remote_cache']}",
                "--lockfile_mode=error",
                *repo_cache_flags(),
            ]
        )
    cmd.extend(req["extra_args"])
    if req["targets"]:
        cmd.append("--")
        cmd.extend(req["targets"])

    done = subprocess.run(
        cmd,
        cwd=str(WORKSPACE),
        capture_output=True,
        text=True,
        timeout=req["timeout_seconds"],
        check=False,
    )
    return {
        "ok": done.returncode == 0,
        "exit_code": done.returncode,
        "seed_server_pid": seed_pid,
        "child_server_pid": child_pid,
        "jvm_reused": child_pid == seed_pid,
        "seed_commit": seed_meta.get("revision", ""),
        "git_ms": git_ms,
        "duration_ms": round((time.monotonic() - start) * 1000.0, 1),
        "stdout": done.stdout[-MAX_OUTPUT_BYTES:],
        "stderr": done.stderr[-MAX_OUTPUT_BYTES:],
    }


def make_handler(seed_pid: int, seed_meta: dict, warm_ms: float):
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_args) -> None:
            pass

        def answer(self, status: int, payload: dict, close: bool = False) -> None:
            body = json.dumps(payload).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            if close:
                self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self) -> None:
            if self.path == "/healthz":
                self.answer(
                    200,
                    {
                        "ok": True,
                        "seed_server_pid": seed_pid,
                        "seed_warm_ms": warm_ms,
                        "seed_commit": seed_meta.get("revision", ""),
                        "warm_targets": WARM_TARGETS,
                    },
                )
            else:
                self.answer(404, {"ok": False, "error": "not found"})

        def do_POST(self) -> None:
            if self.path != "/run":
                self.answer(404, {"ok": False, "error": "not found"})
                return
            length = int(self.headers.get("Content-Length") or 0)
            raw = self.rfile.read(min(length, 1 << 20)) if length else b"{}"
            try:
                parsed = json.loads(raw.decode("utf-8") or "{}")
                if not isinstance(parsed, dict):
                    raise ValueError("body must be a JSON object")
                req = validate_run_request(parsed)
            except (ValueError, UnicodeDecodeError) as err:
                self.answer(400, {"ok": False, "error": str(err)}, close=True)
                return

            try:
                result = execute_run(req, seed_pid, seed_meta)
                status = 200
            except Exception as err:  # noqa: BLE001
                result = {
                    "ok": False,
                    "error": f"{type(err).__name__}: {err}",
                    "seed_server_pid": seed_pid,
                    "seed_commit": seed_meta.get("revision", ""),
                }
                status = 500

            self.answer(status, result, close=req["single_use"])
            self.wfile.flush()
            if req["single_use"]:
                self._drain_and_exit()

        def _drain_and_exit(self) -> None:
            sock = self.connection
            try:
                sock.shutdown(socket.SHUT_WR)
                sock.settimeout(LINGER_SECONDS)
                while sock.recv(4096):
                    pass
            except OSError:
                pass
            os._exit(0)

    return Handler


def main() -> int:
    meta = read_meta()
    seed_pid, warm_ms = warm_seed(WARM_TARGETS)
    print(
        f"SEED_READY pid={seed_pid} warm_ms={warm_ms} "
        f"commit={meta.get('revision', 'unknown')}",
        flush=True,
    )
    if CHECKPOINT:
        checkpoint()
    server = http.server.HTTPServer(
        ("0.0.0.0", PORT), make_handler(seed_pid, meta, warm_ms)
    )
    server.serve_forever()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
