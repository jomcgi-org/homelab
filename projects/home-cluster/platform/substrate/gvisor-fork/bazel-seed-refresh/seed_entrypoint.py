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
       POST /run-jit  starts the pre-baked GitHub Actions Runner.Listener in
                      ephemeral --jitconfig mode in the background, returns
                      202 Accepted immediately, and exits the actor when the
                      runner completes its single job (HOME-2497).
"""

from __future__ import annotations

import base64
import http.server
import json
import os
import re
import socket
import subprocess
import sys
import threading
import time
from pathlib import Path

BAZEL_BIN = os.environ.get("BAZEL_BIN", "/usr/local/bin/bazel")
WORKSPACE = Path(os.environ.get("BAZEL_SEED_WORKSPACE", "/ws"))
INSTALL_BASE = os.environ.get("BAZEL_INSTALL_BASE", "/bazel-install")
OUTPUT_USER_ROOT = os.environ.get("BAZEL_OUTPUT_USER_ROOT", "/bazel-out")
META_FILE = Path(os.environ.get("BAZEL_SEED_META", "/etc/bazel-seed-meta.json"))
RUNNER_DIR = Path(os.environ.get("ACTIONS_RUNNER_DIR", "/opt/actions-runner"))
RUNNER_BIN = Path(
    os.environ.get("ACTIONS_RUNNER_BIN", str(RUNNER_DIR / "bin" / "Runner.Listener"))
)
SYSTEM_CA_BUNDLE = Path(
    os.environ.get("SYSTEM_CA_BUNDLE", "/etc/ssl/certs/ca-certificates.crt")
)
EGRESS_MITM_CA = Path(
    os.environ.get("EGRESS_MITM_CA", "/etc/substrate/ca/egress-mitm.crt")
)
COMBINED_CA_BUNDLE = Path(
    os.environ.get("COMBINED_CA_BUNDLE", "/tmp/substrate-ca-bundle.crt")
)
WARM_TARGETS = [
    t
    for t in os.environ.get(
        "BAZEL_WARM_TARGETS",
        "//projects/home-cluster/platform/nativelink/resources:nativelink_test",
    ).split()
    if t
]
DEFAULT_WARM_QUERY = (
    "let all_tests = tests(//...) in "
    'tests(rdeps(deps($all_tests), set("//projects/home-cluster/platform/nativelink/resources:nativelink_test.py")))'
)
WARM_QUERY = os.environ.get("BAZEL_WARM_QUERY", DEFAULT_WARM_QUERY).strip()
PORT = int(os.environ.get("BAZEL_SEED_PORT", "80"))
CHECKPOINT = os.environ.get("BAZEL_SEED_CHECKPOINT", "1") != "0"
CHECKPOINT_PATH = os.environ.get("BAZEL_CHECKPOINT_PATH", "/proc/gvisor/checkpoint")
LINGER_SECONDS = float(os.environ.get("BAZEL_LINGER_SECONDS", "5"))
DEFAULT_NATIVELINK = os.environ.get(
    "NATIVELINK_ENDPOINT", "grpc://nativelink.nativelink.svc:50051"
)
MAX_OUTPUT_BYTES = 65536
MAX_JIT_CONFIG_BYTES = 65536

ALLOWED_COMMANDS = frozenset({"build", "test", "query", "cquery", "aquery", "info"})
SAFE_REF_RE = re.compile(r"^[0-9A-Za-z][0-9A-Za-z._/-]{0,127}$")
SAFE_TARGET_RE = re.compile(r"^(?:@[0-9A-Za-z_.-]+)?//[0-9A-Za-z_./:-]+$")
SAFE_RUNNER_NAME_RE = re.compile(r"^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$")
SAFE_ENDPOINT_RE = re.compile(r"^grpcs?://[0-9A-Za-z._:-]{1,253}$")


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


def warm_seed(targets: list[str], warm_query: str = WARM_QUERY) -> tuple[int, float]:
    """Warm the Bazel Skyframe JVM offline with query universe + nativelink targets."""
    start = time.monotonic()
    cached_lock = Path(OUTPUT_USER_ROOT) / "MODULE.bazel.lock"
    workspace_lock = WORKSPACE / "MODULE.bazel.lock"
    if cached_lock.exists():
        cached_bytes = cached_lock.read_bytes()
        if not workspace_lock.exists() or workspace_lock.read_bytes() != cached_bytes:
            workspace_lock.write_bytes(cached_bytes)
    # Match runtime fetch mode (default --fetch) so forked children do not flip
    # Skyframe's repository fetch PrecomputedValue; seed sandbox has loopback-only
    # networking and Layer 2 already verified 100% offline boot with --nofetch.
    if warm_query:
        query_cmd = [
            *bazel_base_argv(),
            "query",
            "--keep_going",
            "--lockfile_mode=error",
            "--output=label",
            *repo_cache_flags(),
            warm_query,
        ]
        q_done = subprocess.run(
            query_cmd,
            cwd=str(WORKSPACE),
            capture_output=True,
            text=True,
            check=False,
        )
        if q_done.returncode not in (0, 3):
            sys.stderr.write(q_done.stdout)
            sys.stderr.write(q_done.stderr)
            raise RuntimeError(f"seed query warmup failed (rc={q_done.returncode})")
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


def build_ca_bundle(
    system_ca: Path = SYSTEM_CA_BUNDLE,
    egress_ca: Path = EGRESS_MITM_CA,
    output_path: Path = COMBINED_CA_BUNDLE,
) -> Path | None:
    """Combine system roots and Substrate's egress-mitm CA when mounted."""
    if not egress_ca.exists():
        return system_ca if system_ca.exists() else None
    parts: list[str] = []
    if system_ca.exists():
        parts.append(system_ca.read_text(encoding="utf-8").strip())
    egress_pem = egress_ca.read_text(encoding="utf-8").strip()
    if egress_pem:
        parts.append(egress_pem)
    if not parts:
        return None
    output_path.parent.mkdir(parents=True, exist_ok=True)
    output_path.write_text("\n\n".join(parts) + "\n", encoding="utf-8")
    return output_path


def tls_env(
    system_ca: Path = SYSTEM_CA_BUNDLE,
    egress_ca: Path = EGRESS_MITM_CA,
    output_path: Path = COMBINED_CA_BUNDLE,
) -> dict[str, str]:
    """Environment variables so .NET, Node, git, curl, and Python trust egress-mitm."""
    extra: dict[str, str] = {}
    bundle = build_ca_bundle(system_ca, egress_ca, output_path)
    if bundle is not None:
        bundle_str = str(bundle)
        extra["SSL_CERT_FILE"] = bundle_str
        extra["GIT_SSL_CAINFO"] = bundle_str
        extra["CURL_CA_BUNDLE"] = bundle_str
        extra["REQUESTS_CA_BUNDLE"] = bundle_str
    if egress_ca.exists():
        extra["NODE_EXTRA_CA_CERTS"] = str(egress_ca)
    return extra


def validate_jit_request(body: dict) -> dict:
    raw_jit = body.get("jit_config")
    if not isinstance(raw_jit, str) or not raw_jit.strip():
        raise ValueError("jit_config must be a non-empty string")
    jit_config = raw_jit.strip()
    if len(jit_config) > MAX_JIT_CONFIG_BYTES:
        raise ValueError("jit_config exceeds maximum size")
    try:
        decoded = base64.b64decode(jit_config.encode("ascii"), validate=True)
        parsed = json.loads(decoded.decode("utf-8"))
    except (ValueError, UnicodeDecodeError) as err:
        raise ValueError("jit_config must be valid base64-encoded JSON") from err
    if not isinstance(parsed, dict):
        raise ValueError("jit_config JSON payload must be an object")

    runner_name = str(body.get("runner_name") or "").strip()
    if runner_name and not SAFE_RUNNER_NAME_RE.match(runner_name):
        raise ValueError(f"invalid runner_name: {runner_name!r}")

    nativelink_endpoint = str(
        body.get("nativelink_endpoint") or DEFAULT_NATIVELINK
    ).strip()
    if not SAFE_ENDPOINT_RE.match(nativelink_endpoint):
        raise ValueError(f"invalid nativelink_endpoint: {nativelink_endpoint!r}")

    raw_work_dir = str(body.get("work_dir") or "/tmp/runner-work").strip()
    work_path = Path(raw_work_dir)
    if (
        not work_path.is_absolute()
        or ".." in work_path.parts
        or not str(work_path).startswith("/tmp/")
    ):
        raise ValueError(f"work_dir must stay under /tmp/: {raw_work_dir!r}")

    return {
        "jit_config": jit_config,
        "runner_name": runner_name,
        "nativelink_endpoint": nativelink_endpoint,
        "work_dir": str(work_path),
    }


def build_runner_env(req: dict, seed_pid: int, seed_meta: dict) -> dict[str, str]:
    env = dict(os.environ)
    env.update(tls_env())
    env.update(
        {
            "HOME": "/tmp",
            "USER": "root",
            "RUNNER_ALLOW_RUNASROOT": "1",
            "DOTNET_EnableDiagnostics": "0",
            "DOTNET_EnableWriteXorExecute": "0",
            "BAZEL_WARM_WORKSPACE": str(WORKSPACE),
            "BAZEL_INSTALL_BASE": INSTALL_BASE,
            "BAZEL_OUTPUT_USER_ROOT": OUTPUT_USER_ROOT,
            "BAZEL_SEED_SERVER_PID": str(seed_pid),
            "BAZEL_SEED_COMMIT": str(seed_meta.get("revision", "")),
            "NATIVELINK_ENDPOINT": req["nativelink_endpoint"],
            "RUNNER_WORKDIR": req["work_dir"],
        }
    )
    return env


def checkout_git_ref(git_ref: str, timeout_seconds: float) -> float:
    start = time.monotonic()
    git_env = {**os.environ, **tls_env()}
    for argv in (
        ["git", "fetch", "--depth=1", "origin", git_ref],
        ["git", "checkout", "-q", "-f", "FETCH_HEAD"],
    ):
        done = subprocess.run(
            argv,
            cwd=str(WORKSPACE),
            env=git_env,
            capture_output=True,
            text=True,
            timeout=timeout_seconds,
            check=False,
        )
        if done.returncode != 0:
            raise RuntimeError(
                f"{' '.join(argv)} failed (rc={done.returncode}): {done.stderr[-1000:]}"
            )
    sync_all = WORKSPACE / "bazel" / "sync" / "sync-all.sh"
    sync_script = WORKSPACE / "bazel" / "sync" / "bazel-sync"
    if sync_all.exists():
        sync_argv = ["bash", str(sync_all)]
    elif sync_script.exists():
        sync_argv = [sys.executable, str(sync_script)]
    else:
        sync_argv = []
    if sync_argv:
        done = subprocess.run(
            sync_argv,
            cwd=str(WORKSPACE),
            capture_output=True,
            text=True,
            timeout=min(timeout_seconds, 60.0),
            check=False,
        )
        if done.returncode != 0:
            raise RuntimeError(
                f"{sync_argv[-1]} failed (rc={done.returncode}): {done.stderr[-1000:]}"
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


def make_handler(
    seed_pid: int,
    seed_meta: dict,
    warm_ms: float,
    exit_fn=os._exit,
):
    jit_lock = threading.Lock()
    jit_state: dict[str, object] = {"started": False, "pid": None, "runner_name": ""}

    def _watch_runner(proc: subprocess.Popen, runner_name: str) -> None:
        rc = proc.wait()
        print(
            f"RUNNER_DONE name={runner_name or 'unknown'} pid={proc.pid} rc={rc}",
            flush=True,
        )
        time.sleep(0.5)
        exit_fn(rc if rc >= 0 else 128 + (-rc))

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
                with jit_lock:
                    started = bool(jit_state["started"])
                    runner_pid = jit_state["pid"]
                self.answer(
                    200,
                    {
                        "ok": True,
                        "seed_server_pid": seed_pid,
                        "seed_warm_ms": warm_ms,
                        "seed_commit": seed_meta.get("revision", ""),
                        "warm_targets": WARM_TARGETS,
                        "runner_present": RUNNER_BIN.exists(),
                        "runner_started": started,
                        "runner_pid": runner_pid,
                    },
                )
            else:
                self.answer(404, {"ok": False, "error": "not found"})

        def _read_json_body(self, max_bytes: int = 1 << 20) -> dict:
            length = int(self.headers.get("Content-Length") or 0)
            raw = self.rfile.read(min(length, max_bytes)) if length else b"{}"
            parsed = json.loads(raw.decode("utf-8") or "{}")
            if not isinstance(parsed, dict):
                raise ValueError("body must be a JSON object")
            return parsed

        def _handle_run_jit(self) -> None:
            try:
                parsed = self._read_json_body(max_bytes=128 * 1024)
                req = validate_jit_request(parsed)
            except (ValueError, UnicodeDecodeError) as err:
                self.answer(400, {"ok": False, "error": str(err)}, close=True)
                return

            if not RUNNER_BIN.exists():
                self.answer(
                    503,
                    {"ok": False, "error": f"runner binary missing: {RUNNER_BIN}"},
                    close=True,
                )
                return

            with jit_lock:
                if jit_state["started"]:
                    self.answer(
                        409,
                        {
                            "ok": False,
                            "error": "runner already started in this single-use actor",
                            "runner_pid": jit_state["pid"],
                        },
                        close=True,
                    )
                    return
                jit_state["started"] = True

            try:
                Path(req["work_dir"]).mkdir(parents=True, exist_ok=True)
                env = build_runner_env(req, seed_pid, seed_meta)
                proc = subprocess.Popen(
                    [str(RUNNER_BIN), "run", "--jitconfig", req["jit_config"]],
                    cwd=str(RUNNER_DIR),
                    env=env,
                    stdin=subprocess.DEVNULL,
                )
            except Exception as err:  # noqa: BLE001
                with jit_lock:
                    jit_state["started"] = False
                self.answer(
                    500,
                    {"ok": False, "error": f"{type(err).__name__}: {err}"},
                    close=True,
                )
                return

            with jit_lock:
                jit_state["pid"] = proc.pid
                jit_state["runner_name"] = req["runner_name"]

            print(
                f"RUNNER_STARTED name={req['runner_name'] or 'unknown'} "
                f"pid={proc.pid} seed_server_pid={seed_pid}",
                flush=True,
            )
            self.answer(
                202,
                {
                    "ok": True,
                    "runner_pid": proc.pid,
                    "runner_name": req["runner_name"],
                    "seed_server_pid": seed_pid,
                    "seed_commit": seed_meta.get("revision", ""),
                },
                close=True,
            )
            self.wfile.flush()

            watcher = threading.Thread(
                target=_watch_runner,
                args=(proc, req["runner_name"]),
                daemon=True,
            )
            watcher.start()

        def do_POST(self) -> None:
            if self.path == "/run-jit":
                self._handle_run_jit()
                return
            if self.path != "/run":
                self.answer(404, {"ok": False, "error": "not found"})
                return
            try:
                parsed = self._read_json_body()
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
            exit_fn(0)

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
