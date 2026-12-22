"""Unit tests for the warm Bazel seed entrypoint packaged by bazel-warm-seed.yml."""

from __future__ import annotations

import base64
import http.server
import importlib.util
import json
import threading
import urllib.error
import urllib.request
from pathlib import Path
from types import SimpleNamespace

import pytest

_HERE = Path(__file__).resolve().parent


def _load_entrypoint():
    spec = importlib.util.spec_from_file_location(
        "seed_entrypoint", _HERE / "seed_entrypoint.py"
    )
    module = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    spec.loader.exec_module(module)
    return module


def test_seed_entrypoint_validates_requests_and_blocks_bad_inputs() -> None:
    ep = _load_entrypoint()
    req = ep.validate_run_request(
        {
            "command": "test",
            "targets": [
                "//projects/home-cluster/platform/nativelink/resources:nativelink_test"
            ],
            "git_ref": "a1b2c3d4e5f6",
        }
    )
    assert req["command"] == "test"
    assert req["single_use"] is True
    assert req["remote_executor"] == "grpc://nativelink.nativelink.svc:50051"

    with pytest.raises(ValueError, match="disallowed bazel command"):
        ep.validate_run_request({"command": "run"})

    with pytest.raises(ValueError, match="invalid git_ref"):
        ep.validate_run_request({"git_ref": "--upload-pack=evil"})

    with pytest.raises(ValueError, match="invalid git_ref"):
        ep.validate_run_request({"git_ref": "main..HEAD"})

    with pytest.raises(ValueError, match="invalid target label"):
        ep.validate_run_request({"targets": [";rm -rf /"]})


def test_seed_entrypoint_execute_run_reports_jvm_reuse(monkeypatch) -> None:
    ep = _load_entrypoint()
    seen_cmds: list[list[str]] = []

    def fake_run(cmd, **kwargs):
        seen_cmds.append(cmd)
        if cmd[-2:] == ["info", "server_pid"]:
            return SimpleNamespace(returncode=0, stdout="42\n", stderr="")
        return SimpleNamespace(returncode=0, stdout="PASSED", stderr="")

    monkeypatch.setattr(ep.subprocess, "run", fake_run)
    req = ep.validate_run_request(
        {
            "command": "test",
            "targets": [
                "//projects/home-cluster/platform/nativelink/resources:nativelink_test"
            ],
        }
    )
    res = ep.execute_run(req, seed_pid=42, seed_meta={"revision": "deadbeef"})
    assert res["ok"] is True
    assert res["jvm_reused"] is True
    assert res["seed_server_pid"] == 42
    assert res["child_server_pid"] == 42
    assert res["seed_commit"] == "deadbeef"
    assert "--config=nativelink" in seen_cmds[1]
    assert "--remote_executor=grpc://nativelink.nativelink.svc:50051" in seen_cmds[1]


def test_seed_entrypoint_combines_egress_mitm_ca_bundle(tmp_path: Path) -> None:
    ep = _load_entrypoint()
    sys_ca = tmp_path / "sys.crt"
    egress_ca = tmp_path / "egress.crt"
    out_ca = tmp_path / "combined.crt"
    sys_ca.write_text("SYS-CERT\n")
    egress_ca.write_text("MITM-CERT\n")

    env = ep.tls_env(sys_ca, egress_ca, out_ca)
    assert env["SSL_CERT_FILE"] == str(out_ca)
    assert env["GIT_SSL_CAINFO"] == str(out_ca)
    assert env["NODE_EXTRA_CA_CERTS"] == str(egress_ca)
    assert out_ca.read_text() == "SYS-CERT\n\nMITM-CERT\n"


def test_seed_entrypoint_validates_jit_request() -> None:
    ep = _load_entrypoint()
    valid_jit = base64.b64encode(json.dumps({".runner": "{}"}).encode()).decode()
    req = ep.validate_jit_request(
        {
            "jit_config": valid_jit,
            "runner_name": "gh-bazel-1",
            "nativelink_endpoint": "grpc://nativelink.nativelink.svc:50051",
            "work_dir": "/tmp/runner-work",
        }
    )
    assert req["jit_config"] == valid_jit
    assert req["runner_name"] == "gh-bazel-1"

    with pytest.raises(ValueError, match="non-empty"):
        ep.validate_jit_request({})
    with pytest.raises(ValueError, match="base64-encoded JSON"):
        ep.validate_jit_request({"jit_config": "not-base64!!!"})
    with pytest.raises(ValueError, match="under /tmp/"):
        ep.validate_jit_request({"jit_config": valid_jit, "work_dir": "/etc/evil"})
    with pytest.raises(ValueError, match="invalid runner_name"):
        ep.validate_jit_request({"jit_config": valid_jit, "runner_name": "../bad"})


def test_seed_entrypoint_run_jit_starts_once_and_exits_on_completion(
    tmp_path: Path, monkeypatch
) -> None:
    ep = _load_entrypoint()
    runner_dir = tmp_path / "runner"
    runner_bin = runner_dir / "bin" / "Runner.Listener"
    runner_bin.parent.mkdir(parents=True)
    runner_bin.write_text("#!/bin/sh\n")

    monkeypatch.setattr(ep, "RUNNER_DIR", runner_dir)
    monkeypatch.setattr(ep, "RUNNER_BIN", runner_bin)
    monkeypatch.setattr(ep, "EGRESS_MITM_CA", tmp_path / "missing-mitm.crt")

    release = threading.Event()
    exited: list[int] = []
    exit_done = threading.Event()
    spawned: dict[str, object] = {}

    class FakeProc:
        pid = 777

        def wait(self) -> int:
            release.wait(timeout=5)
            return 0

    def fake_popen(cmd, **kwargs):
        spawned["cmd"] = cmd
        spawned["cwd"] = kwargs.get("cwd")
        spawned["env"] = kwargs.get("env")
        return FakeProc()

    def fake_exit(code: int) -> None:
        exited.append(code)
        exit_done.set()

    monkeypatch.setattr(ep.subprocess, "Popen", fake_popen)

    handler = ep.make_handler(
        seed_pid=42,
        seed_meta={"revision": "deadbeef"},
        warm_ms=1234.5,
        exit_fn=fake_exit,
    )
    server = http.server.HTTPServer(("127.0.0.1", 0), handler)
    port = server.server_address[1]
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        jit = base64.b64encode(json.dumps({".runner": "{}"}).encode()).decode()
        body = json.dumps(
            {
                "jit_config": jit,
                "runner_name": "gh-bazel-42",
                "work_dir": str(tmp_path / "work").replace(str(tmp_path), "/tmp"),
            }
        ).encode()
        req = urllib.request.Request(
            f"http://127.0.0.1:{port}/run-jit",
            data=body,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=5) as resp:
            assert resp.status == 202
            data = json.loads(resp.read().decode())
        assert data["ok"] is True
        assert data["runner_pid"] == 777
        assert data["seed_server_pid"] == 42
        assert spawned["cmd"] == [str(runner_bin), "run", "--jitconfig", jit]
        assert spawned["cwd"] == str(runner_dir)
        assert spawned["env"]["RUNNER_ALLOW_RUNASROOT"] == "1"
        assert spawned["env"]["BAZEL_SEED_SERVER_PID"] == "42"
        assert spawned["env"]["BAZEL_WARM_WORKSPACE"] == "/ws"

        # Second call on the same single-use actor must fail with 409.
        with pytest.raises(urllib.error.HTTPError) as exc_info:
            urllib.request.urlopen(req, timeout=5)
        assert exc_info.value.code == 409

        release.set()
        assert exit_done.wait(timeout=5)
        assert exited == [0]
    finally:
        server.shutdown()
        server.server_close()


def test_warm_seed_preserves_matching_lockfile_and_omits_nofetch(
    tmp_path: Path, monkeypatch
) -> None:
    ep = _load_entrypoint()
    ws = tmp_path / "ws"
    out_root = tmp_path / "bazel-out"
    ws.mkdir()
    out_root.mkdir()
    ws_lock = ws / "MODULE.bazel.lock"
    cached_lock = out_root / "MODULE.bazel.lock"
    ws_lock.write_text('{"lockFileVersion": 11}\n')
    cached_lock.write_text('{"lockFileVersion": 11}\n')
    before_stat = ws_lock.stat()

    monkeypatch.setattr(ep, "WORKSPACE", ws)
    monkeypatch.setattr(ep, "OUTPUT_USER_ROOT", str(out_root))

    seen_cmds: list[list[str]] = []

    def fake_run(cmd, **kwargs):
        seen_cmds.append(cmd)
        if cmd[-2:] == ["info", "server_pid"]:
            return SimpleNamespace(returncode=0, stdout="42\n", stderr="")
        return SimpleNamespace(returncode=0, stdout="", stderr="")

    monkeypatch.setattr(ep.subprocess, "run", fake_run)

    pid, _ = ep.warm_seed(["//demo:test"])
    assert pid == 42
    assert "query" in seen_cmds[0]
    assert "--nofetch" not in seen_cmds[0]
    assert "--lockfile_mode=error" in seen_cmds[0]
    assert "deps($all_tests)" in seen_cmds[0][-1]
    assert "build" in seen_cmds[1]
    assert "--nofetch" not in seen_cmds[1]
    assert "--lockfile_mode=error" in seen_cmds[1]
    # Matching lockfile bytes must not rewrite or churn mtime/inode.
    after_stat = ws_lock.stat()
    assert after_stat.st_mtime_ns == before_stat.st_mtime_ns
    assert after_stat.st_ino == before_stat.st_ino
