# invariant: HOME-88-1
"""Prove the factory apko job publishes with the App and leaves the PR open."""

import os
import secrets
import subprocess
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent
JOB = "renovate-apko-lock-maintenance"


@pytest.fixture
def resources():
    output = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "renovate",
            str(CHART),
            "-f",
            str(CHART / "values-factory.yaml"),
        ],
        text=True,
    )
    return {
        doc["kind"]: doc
        for doc in yaml.safe_load_all(output)
        if doc and doc["metadata"]["name"] == JOB
    }


def check_job(resources):
    spec = resources["CronJob"]["spec"]
    assert spec["schedule"] == "0 1 * * 1"
    pod = spec["jobTemplate"]["spec"]["template"]["spec"]
    volumes = {v["name"]: v for v in pod["volumes"]}
    (init,) = pod["initContainers"]
    mounts = {m["mountPath"]: m["name"] for m in init["volumeMounts"]}
    env = {e["name"]: e["value"] for e in init["env"]}
    assert env["RENOVATE_USERNAME"] == "jomcgi-factory-renovate[bot]"
    secret = volumes[mounts[env["GITHUB_APP_CREDENTIALS_DIR"]]]["secret"]
    assert secret["secretName"] == "factory-renovate-gh-app"
    assert init["command"] == ["node", "--input-type=module", "--eval"]
    assert (
        init["args"][0].strip()
        == (CHART / "files/github-app-token.mjs").read_text().strip()
    )
    (worker,) = pod["containers"]
    inputs = {m["mountPath"]: m["name"] for m in worker["volumeMounts"]}
    assert inputs["/var/run/renovate-token"] == mounts[env["RENOVATE_TOKEN_DIR"]]
    assert volumes[inputs["/opt/renovate-apko"]]["configMap"]["name"] == JOB
    assert worker["args"] == ["/bin/bash", "/opt/renovate-apko/maintain.sh"]
    assert "MAINTENANCE_AUTOMERGE_ENABLED" not in {e["name"] for e in worker["env"]}, (
        "review bypass"
    )


def test_apko_job(resources):
    check_job(resources)


def test_enabling_automerge_breaks_review(resources):
    pod = resources["CronJob"]["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    pod["containers"][0]["env"].append(
        {"name": "MAINTENANCE_AUTOMERGE_ENABLED", "value": "true"}
    )
    with pytest.raises(AssertionError, match="review bypass"):
        check_job(resources)


def test_publisher_leaves_new_pr_open(resources, tmp_path):
    publisher = tmp_path / "publisher.mjs"
    publisher.write_text(resources["ConfigMap"]["data"]["pull-request.mjs"])
    runner = tmp_path / "run.mjs"
    runner.write_text("""
        import assert from 'node:assert/strict';
        const expectedToken = process.argv[2];
        process.argv[2] = 'publish';
        const expected = [
          ['GET', '/repos/jomcgi-org/homelab/pulls', []],
          ['POST', '/repos/jomcgi-org/homelab/pulls', {number: 12}],
          ['POST', '/repos/jomcgi-org/homelab/issues/12/labels', []],
        ];
        globalThis.fetch = async (url, options) => {
          const [method, path, result] = expected.shift();
          assert.equal(options.headers.Authorization, `Bearer ${expectedToken}`);
          assert.equal(options.method ?? 'GET', method);
          assert.equal(new URL(url).pathname, path);
          if (result.number) {
            assert.equal(JSON.parse(options.body).head, 'lock-maintenance/apko');
            assert.equal(JSON.parse(options.body).base, 'main');
          }
          return {ok: true, json: async () => result};
        };
        await import('./publisher.mjs');
        assert.equal(expected.length, 0);
    """)
    token = secrets.token_hex()
    env = dict(os.environ, MAINTENANCE_MODE="apko")
    env["RENOVATE_TOKEN"] = token
    env.pop("MAINTENANCE_AUTOMERGE_ENABLED", None)
    subprocess.run(
        [os.environ.get("NODE_BIN", "node"), runner, token], env=env, check=True
    )


def test_changed_locks_invoke_publisher(resources, tmp_path):
    # Redirect the container's filesystem paths into an isolated job directory.
    script = resources["ConfigMap"]["data"]["maintain.sh"]
    assert "MAINTENANCE_AUTOMERGE_ENABLED" not in script
    script = script.replace("/tmp/", f"{tmp_path}/")
    script = script.replace("/var/run/renovate-token/", f"{tmp_path}/")
    (tmp_path / "token").write_text(secrets.token_hex())
    (tmp_path / "git-author").write_text("Fixture <fixture@example.org>")
    repo = tmp_path / "dependency-maintenance"
    (repo / "projects").mkdir(parents=True)
    for name in ("bazel/sync/bazel-sync", "bazel/tools/format/run-generators.sh"):
        generator = repo / name
        generator.parent.mkdir(parents=True)
        generator.write_text("#!/bin/sh\nexit 0\n")
        generator.chmod(0o755)

    commands = {
        "git": 'test "$1" != diff',
        "node": """
            test "$RENOVATE_TOKEN" = "$(cat "$EXPECTED_TOKEN_FILE")"
            test "$MAINTENANCE_MODE" = apko
            test "$1" = /opt/renovate-apko/pull-request.mjs
            echo "$2" >> "$CALLS"
        """,
    }
    for name, body in commands.items():
        stub = tmp_path / name
        stub.write_text("#!/bin/sh\nset -eu\n" + body + "\n")
        stub.chmod(0o755)
    calls = tmp_path / "calls"
    env = dict(
        os.environ,
        HOME=str(tmp_path),
        PATH=f"{tmp_path}:{os.environ['PATH']}",
        CALLS=str(calls),
        EXPECTED_TOKEN_FILE=str(tmp_path / "token"),
    )
    subprocess.run(["bash", "-c", script], env=env, check=True)
    assert calls.read_text().splitlines()[-1] == "publish"
