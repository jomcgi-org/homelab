"""`ci attest` against a fake attester, through a fake kubectl port-forward."""

import base64
import email.parser
import email.policy
import json
import os
import shutil
import subprocess
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import pytest

HERE = Path(__file__).parent


def git(root, *args):
    return subprocess.run(
        ["git", *args], cwd=root, check=True, capture_output=True, text=True
    ).stdout.strip()


@pytest.fixture
def checkout(tmp_path):
    root = tmp_path / "repo"
    tools = root / "bazel/tools/ci"
    tools.mkdir(parents=True)
    git(root, "init", "-q", "-b", "main")
    git(root, "config", "user.name", "Fixture")
    git(root, "config", "user.email", "fixture@example.test")
    for name in ("ci", "attest.py"):
        shutil.copyfile(HERE / name, tools / name)
    git(root, "add", ".")
    git(root, "commit", "-qm", "base")
    git(root, "update-ref", "refs/remotes/origin/main", "HEAD")
    (root / "a.txt").write_text("candidate\n")
    git(root, "add", ".")
    git(root, "commit", "-qm", "change")
    return root


@pytest.fixture
def attester():
    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            body = self.rfile.read(int(self.headers["Content-Length"]))
            head = f"Content-Type: {self.headers['Content-Type']}\r\n\r\n".encode()
            message = email.parser.BytesParser(policy=email.policy.HTTP).parsebytes(
                head + body
            )
            self.server.requests.append(
                (
                    self.path,
                    {
                        part.get_param("name", header="content-disposition"): (
                            part.get_payload(decode=True)
                        )
                        for part in message.iter_parts()
                    },
                )
            )
            status, answer = self.server.answer
            self.send_response(status)
            self.end_headers()
            self.wfile.write(answer)

        def log_message(self, *args):
            pass

    server = HTTPServer(("127.0.0.1", 0), Handler)
    server.requests = []
    threading.Thread(target=server.serve_forever, daemon=True).start()
    yield server
    server.shutdown()
    server.server_close()


def frames(*items):
    return b"".join(json.dumps(item).encode() + b"\n" for item in items)


PASSED = {
    "type": "result",
    "code": 0,
    "attestation": {
        "attestation_id": "cci-1",
        "expires_at": "2026-12-31T00:00:00Z",
    },
}


def run_ci(checkout, tmp_path, attester, *args, **env):
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir(exist_ok=True)
    kubectl = bin_dir / "kubectl"
    kubectl.write_text(
        "#!/usr/bin/env bash\n"
        f'echo "$$ $*" >"{tmp_path}/forward"\n'
        f"echo 'Forwarding from 127.0.0.1:{attester.server_port} -> 8081'\n"
        "exec sleep 30\n"
    )
    kubectl.chmod(0o755)
    (tmp_path / "kubeconfig").touch()
    return subprocess.run(
        ["bash", "bazel/tools/ci/ci", "attest", *args],
        cwd=checkout,
        capture_output=True,
        text=True,
        env={
            **os.environ,
            "HOME": str(tmp_path),
            "KUBECONFIG": str(tmp_path / "kubeconfig"),
            "PATH": f"{bin_dir}:{os.environ['PATH']}",
            **env,
        },
    )


def test_attest_sends_the_commit_and_prints_the_id(checkout, tmp_path, attester):
    attester.answer = (
        200,
        frames(
            {"type": "status", "message": "queued"},
            {"type": "ping"},
            {"type": "out", "b64": base64.b64encode(b"5 tests pass\n").decode()},
            PASSED,
        ),
    )
    run = run_ci(checkout, tmp_path, attester)
    assert run.returncode == 0, run.stderr
    assert "attester: queued\n5 tests pass\nattestation_id: cci-1\n" in run.stdout

    ((path, parts),) = attester.requests
    assert path == "/internal/v1/attest"
    assert set(parts) == {"meta", "bundle"}
    assert json.loads(parts["meta"]) == {
        "repository": "jomcgi-org/homelab",
        "merge_base": git(checkout, "rev-parse", "origin/main"),
        "head_sha": git(checkout, "rev-parse", "HEAD"),
        "tree_sha": git(checkout, "rev-parse", "HEAD^{tree}"),
    }
    bundle = tmp_path / "sent.bundle"
    bundle.write_bytes(parts["bundle"])
    assert git(checkout, "rev-parse", "HEAD") in git(
        checkout, "bundle", "list-heads", str(bundle)
    )

    pid, forward = (tmp_path / "forward").read_text().split(maxsplit=1)
    assert forward.strip() == "-n factory port-forward pod/factory-ci-attester-0 :8081"
    with pytest.raises(ProcessLookupError):
        os.kill(int(pid), 0)


@pytest.mark.parametrize(
    "answer,message",
    [
        (
            (422, b'{"factory_error":"profile_changed","detail":".bazelrc"}'),
            "refused (422): profile_changed: .bazelrc",
        ),
        ((502, b"no upstream"), "refused (502): no upstream"),
        (
            (200, frames({"type": "result", "code": 3, "error": "exit code 3"})),
            "exit code 3",
        ),
        ((200, frames({"type": "result", "code": 0})), "no attestation"),
        ((200, frames({**PASSED, "error": "not stored"})), "not stored"),
        ((200, frames({"type": "status", "message": "queued"})), "before the result"),
        ((200, b"not JSON\n"), "did not answer"),
    ],
)
def test_attest_fails_without_a_record(checkout, tmp_path, attester, answer, message):
    attester.answer = answer
    run = run_ci(checkout, tmp_path, attester)
    assert run.returncode == 1
    assert message in run.stderr
    assert "attestation_id" not in run.stdout


@pytest.mark.parametrize("change", ["tracked", "untracked", "no commit", "argument"])
def test_attest_needs_a_clean_commit_and_no_command(
    checkout, tmp_path, attester, change
):
    args, want = (), 1
    if change == "tracked":
        (checkout / "a.txt").write_text("dirty\n")
    elif change == "untracked":
        (checkout / "b.txt").write_text("new\n")
    elif change == "no commit":
        git(checkout, "reset", "-q", "--hard", "origin/main")
    else:
        args, want = ("//some:target",), 2
    run = run_ci(checkout, tmp_path, attester, *args)
    assert run.returncode == want
    assert attester.requests == []
    assert not (tmp_path / "forward").exists()


def test_attest_takes_a_server_url(checkout, tmp_path, attester):
    attester.answer = (200, frames(PASSED))
    run = run_ci(
        checkout,
        tmp_path,
        attester,
        CI_ATTEST_SERVER=f"http://127.0.0.1:{attester.server_port}",
    )
    assert run.returncode == 0, run.stderr
    assert not (tmp_path / "forward").exists()
