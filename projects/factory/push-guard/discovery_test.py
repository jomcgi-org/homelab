import json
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
    gateway = {
        "volumes": [{"name": "config", "configMap": {"name": "candidate"}}],
        "containers": [{"name": "agentgateway", "image": "gateway-image"}],
    }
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
        receipt = snapshot(args)
        assert receipt["gateway_image"] == "gateway-image"
        assert receipt["receiver"] == ("rx", 1, "2")
    else:
        with pytest.raises(SystemExit, match="differs from candidate"):
            snapshot(args)


@pytest.mark.parametrize(
    "failed", ["initial-spec", "final-spec", "discovery", "write", "rollout", None]
)
def test_promotion_evidence_requires_both_probes(monkeypatch, capsys, tmp_path, failed):
    import runpy
    import sys

    main = runpy.run_path(str(Path(__file__).with_name("release-discovery")))["main"]
    render = tmp_path / "render"
    render.touch()
    resource = {"kind": "Harness", "metadata": {"name": "test"}, "spec": {}}
    monkeypatch.setitem(
        main.__globals__,
        "candidate",
        lambda _: ("digest", [resource], ["image", ["--index-sha256", "index"]]),
    )
    receiver = "https://receiver.example/jomcgi-org/homelab.git"
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "release",
            "1",
            "2",
            "config",
            "image",
            "index",
            receiver,
            str(render),
            "--",
            "coder",
        ],
    )
    live_specs = iter(
        [
            {"drift": True} if failed == "initial-spec" else {},
            {"drift": True} if failed == "final-spec" else {},
        ]
    )
    monkeypatch.setattr(
        subprocess, "check_output", lambda cmd: json.dumps({"spec": next(live_specs)})
    )
    states = iter([{"gateway": "1"}, {"gateway": "2" if failed == "rollout" else "1"}])
    monkeypatch.setitem(main.__globals__, "snapshot", lambda args: next(states))
    commands = []

    def run(command, *, check, **kwargs):
        commands.append(command)
        print("probe status", file=kwargs["stdout"])
        assert check
        if failed == ("discovery" if len(commands) == 1 else "write"):
            raise subprocess.CalledProcessError(1, command)

    monkeypatch.setattr(subprocess, "run", run)
    if failed:
        with pytest.raises(
            SystemExit
            if failed in ("rollout", "initial-spec", "final-spec")
            else subprocess.CalledProcessError,
            match="Live candidate differs from render"
            if failed in ("initial-spec", "final-spec")
            else None,
        ):
            main()
        assert capsys.readouterr().out == ""
    else:
        main()
        assert (
            capsys.readouterr().out.strip()
            == '{"binding": "digest", "revisions": {"gateway": "1"}, "probes": {"receive-pack-discovery": "passed", "guarded-write": "passed"}}'
        )
    expected = [
        ["coder", "projects/factory/push-guard/check-discovery", receiver, "digest"]
    ]
    if failed == "initial-spec":
        expected = []
    elif failed != "discovery":
        expected.append(
            [
                "coder",
                "bash",
                "projects/factory/push-guard/canary.sh",
                "https://receiver.example",
                "digest",
            ]
        )
    assert commands == expected


@pytest.mark.parametrize(
    "field",
    [
        "replicas",
        "updatedReplicas",
        "availableReplicas",
        "readyReplicas",
        "observedGeneration",
    ],
)
def test_incomplete_rollout(monkeypatch, field):
    import json
    import runpy

    check = runpy.run_path(str(Path(__file__).with_name("release-discovery")))[
        "ready_deployment"
    ]
    status = dict.fromkeys(
        [
            "replicas",
            "updatedReplicas",
            "availableReplicas",
            "readyReplicas",
            "observedGeneration",
        ],
        2,
    )
    status[field] = 1
    doc = {
        "spec": {"replicas": 2, "template": {"spec": {}}},
        "status": status,
        "metadata": {
            "generation": 2,
            "uid": "uid",
            "annotations": {"deployment.kubernetes.io/revision": "2"},
        },
    }
    monkeypatch.setattr(subprocess, "check_output", lambda cmd: json.dumps(doc))
    with pytest.raises(SystemExit, match="rollout is incomplete"):
        check("ns", "candidate")


@pytest.mark.parametrize("script", ["check-discovery", "canary.sh"])
def test_wrong_workspace_rejected_before_git(tmp_path, script):
    marker = tmp_path / "called-git"
    git = tmp_path / "git"
    git.write_text('#!/bin/sh\ntouch "$GIT_MARKER"\nexit 1\n')
    git.chmod(0o755)
    result = subprocess.run(
        [
            "bash",
            Path(__file__).with_name(script).resolve(),
            "https://receiver.example",
            "wanted",
        ],
        cwd=tmp_path,
        env=dict(
            os.environ,
            PATH=f"{tmp_path}:{os.environ['PATH']}",
            GIT_MARKER=str(marker),
            FACTORY_PUSH_CANDIDATE="different",
        ),
        capture_output=True,
        text=True,
    )
    assert result.returncode == 1
    assert "staged candidate workspace" in result.stderr
    assert not marker.exists()


def test_stage_discovery_emits_only_isolated_resources():
    def resource(kind, name, spec):
        return {
            "kind": kind,
            "metadata": {"name": name, "namespace": "factory-r-homelab"},
            "spec": spec,
        }

    origin = "https://receiver.example"
    shared = [
        resource(
            "Agent",
            "homelab-codex",
            {
                "harnessRef": {"name": "codex"},
                "egressPolicyRefs": [{"name": "github-git"}, {"name": "tools"}],
            },
        ),
        resource(
            "Harness",
            "codex",
            {
                "env": [
                    {
                        "name": "GIT_CONFIG_KEY_2",
                        "value": f"url.{origin}/.pushInsteadOf",
                    }
                ]
            },
        ),
        resource(
            "EgressPolicy",
            "github-git",
            {
                "destinations": [
                    {"origin": "https://github.com"},
                    {
                        "origin": origin,
                        "authentication": {
                            "header": "Authorization",
                            "prefix": "Basic ",
                            "secretKeyRef": {"name": "github-git", "key": "basic"},
                        },
                    },
                ]
            },
        ),
        resource(
            "Deployment",
            "factory-push-guard",
            {
                "template": {
                    "spec": {
                        "containers": [
                            {
                                "name": "receiver",
                                "image": "image",
                                "args": ["--index-sha256", "index"],
                            }
                        ]
                    }
                }
            },
        ),
        resource("Secret", "github-git", {}),
    ]
    output = subprocess.check_output(
        [Path(__file__).with_name("stage-discovery")],
        input="\n---\n".join(map(json.dumps, shared)),
        text=True,
    )
    result = json.loads(output)
    assert result["kind"] == "List"
    harness, policy, agent = result["items"]
    assert [harness["kind"], policy["kind"], agent["kind"]] == [
        "Harness",
        "EgressPolicy",
        "Agent",
    ]
    meta = agent["metadata"]
    assert meta["name"].startswith("push-canary-")
    assert meta["namespace"] == "factory-r-homelab"
    assert harness["metadata"] == policy["metadata"] == meta
    assert agent["spec"]["harnessRef"] == {"name": meta["name"]}
    assert agent["spec"]["egressPolicyRefs"] == [
        {"name": meta["name"]},
        {"name": "tools"},
    ]
    assert policy["spec"] == shared[2]["spec"]


@pytest.mark.parametrize(
    ("phase", "retained"),
    [
        ("full", False),
        ("full", True),
        ("publish", False),
        ("cleanup", False),
        ("cleanup", True),
    ],
)
def test_canary_checks_github_after_successful_delete(tmp_path, phase, retained):
    git = tmp_path / "git"
    git.write_text(
        """#!/bin/sh
case "$1 $2" in
'remote get-url')
    if [ "$3" = --push ]; then echo https://receiver.example/jomcgi-org/homelab.git
    else echo https://github.com/jomcgi-org/homelab.git; fi ;;
'-c user.name=canary') echo test-tip ;;
'ls-remote --exit-code') printf 'test-tip\\t%s\\n' "$5" ;;
'ls-remote --refs')
    if [ "$FACTORY_PUSH_PHASE" = cleanup ] && [ ! -f "$DELETE_MARKER" ]; then
        printf 'test-tip\\t%s\\n' "$4"; exit 0
    fi
    test -f "$DELETE_MARKER" || exit 3
    if [ "$RETAINED" = yes ]; then printf 'test-tip\\t%s\\n' "$4"; fi ;;
'push --force-with-lease='*) case "$4" in :*) touch "$DELETE_MARKER";; esac ;;
esac
"""
    )
    git.chmod(0o755)
    result = subprocess.run(
        ["bash", Path(__file__).with_name("canary.sh"), "https://receiver.example"],
        env=dict(
            os.environ,
            PATH=f"{tmp_path}:{os.environ['PATH']}",
            RETAINED="yes" if retained else "no",
            DELETE_MARKER=str(tmp_path / "deleted"),
            FACTORY_PUSH_PHASE=phase,
            FACTORY_PUSH_PARENT="a" * 40,
            FACTORY_PUSH_PROBE_ID="b" * 32,
        ),
        capture_output=True,
        text=True,
    )
    if phase == "publish":
        assert result.returncode == 0 and "Published test-tip" in result.stdout
        assert not (tmp_path / "deleted").exists()
        return
    assert (tmp_path / "deleted").exists(), result.stderr
    assert result.returncode == int(retained)
    assert ("Verified guarded push" in result.stdout) == (not retained)
