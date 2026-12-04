import os
import subprocess
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from threading import Thread

import pytest


@pytest.mark.parametrize("status", [200, 503])
def test_receive_pack_discovery(tmp_path, status):
    requests = []
    env = dict(
        os.environ, GIT_CONFIG_COUNT="0", GIT_CONFIG_NOSYSTEM="1", HOME=str(tmp_path)
    )
    env["NO_PROXY"] = "127.0.0.1"

    def git(*args):
        return subprocess.check_output(["git", *args], cwd=tmp_path, env=env)

    git("init", "-q")
    git(
        "-c",
        "user.name=test",
        "-c",
        "user.email=test@example.org",
        "commit",
        "-qm",
        "fixture",
        "--allow-empty",
    )
    advertisement = git("receive-pack", "--stateless-rpc", "--advertise-refs", ".")

    class Receiver(BaseHTTPRequestHandler):
        def do_GET(self):
            requests.append(self.path)
            self.send_response(status)
            self.send_header(
                "Content-Type", "application/x-git-receive-pack-advertisement"
            )
            self.end_headers()
            self.wfile.write(b"001f# service=git-receive-pack\n0000" + advertisement)

    with HTTPServer(("127.0.0.1", 0), Receiver) as server:
        receiver = f"http://127.0.0.1:{server.server_port}/homelab.git"
        git("remote", "add", "origin", "https://github.com/jomcgi-org/homelab.git")
        git("remote", "set-url", "--push", "origin", receiver)
        worker = Thread(target=server.serve_forever)
        worker.start()
        try:
            result = subprocess.run(
                [Path(__file__).with_name("check-discovery").resolve(), receiver],
                cwd=tmp_path,
                env=env,
                text=True,
                capture_output=True,
                timeout=10,
            )
        finally:
            server.shutdown()
            worker.join()
    assert requests == ["/homelab.git/info/refs?service=git-receive-pack"]
    assert (result.returncode == 0) == (status == 200)


@pytest.mark.parametrize(
    "gateway_revision,receiver_revision", [("1", "2"), ("2", "1"), ("2", "2")]
)
def test_release_requires_both_candidate_revisions(
    monkeypatch, gateway_revision, receiver_revision
):
    import runpy
    from argparse import Namespace

    snapshot = runpy.run_path(str(Path(__file__).with_name("release-discovery")))[
        "snapshot"
    ]
    gateway = {"volumes": [{"name": "config", "configMap": {"name": "candidate"}}]}
    receiver = {
        "containers": [
            {"name": "receiver", "image": "image", "args": ["--index-sha256", "index"]}
        ]
    }
    states = iter(
        [
            (gateway, ("gw", 1, gateway_revision)),
            (receiver, ("rx", 1, receiver_revision)),
        ]
    )
    monkeypatch.setitem(
        snapshot.__globals__, "ready_deployment", lambda *_: next(states)
    )
    args = Namespace(
        gateway_config="candidate",
        receiver_image="image",
        index="index",
        gateway_revision="2",
        receiver_revision="2",
    )
    if gateway_revision == receiver_revision == "2":
        assert snapshot(args)["receiver"] == ("rx", 1, "2")
    else:
        with pytest.raises(SystemExit, match="differs from candidate"):
            snapshot(args)


@pytest.mark.parametrize("failed", ["discovery", "write", None])
def test_promotion_evidence_requires_both_probes(monkeypatch, capsys, failed):
    import runpy
    import sys

    main = runpy.run_path(str(Path(__file__).with_name("release-discovery")))["main"]
    receiver = "https://receiver.example/jomcgi-org/homelab.git"
    monkeypatch.setattr(
        sys,
        "argv",
        ["release", "1", "2", "config", "image", "index", receiver, "--", "coder"],
    )
    monkeypatch.setitem(main.__globals__, "snapshot", lambda args: {"gateway": "1"})
    commands = []

    def run(command, *, check, **kwargs):
        commands.append(command)
        assert check
        if failed == ("discovery" if len(commands) == 1 else "write"):
            raise subprocess.CalledProcessError(1, command)

    monkeypatch.setattr(subprocess, "run", run)
    if failed:
        with pytest.raises(subprocess.CalledProcessError):
            main()
        assert capsys.readouterr().out == ""
    else:
        main()
        assert capsys.readouterr().out.strip() == '{"gateway": "1"}'
    expected = [["coder", "projects/factory/push-guard/check-discovery", receiver]]
    if failed != "discovery":
        expected.append(
            [
                "coder",
                "bash",
                "projects/factory/push-guard/canary.sh",
                "https://receiver.example",
            ]
        )
    assert commands == expected
