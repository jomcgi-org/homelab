"""Credential boundaries in the shared repository binding."""

import os
from pathlib import Path

import pytest

from projects.factory.chart.render_helper import render


@pytest.fixture(params=["repositories", "reviewer-repositories", "planner"])
def binding(request):
    chart = Path(__file__).resolve().parent
    return render(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(chart),
            "-n",
            "kagent",
            "-f",
            os.environ.get("DEPLOY_VALUES", chart.parent / "deploy/values.yaml"),
            "--set",
            "clusterDomain=example.test",
            "--set-string",
            "repositories[0].memory.url=http://hindsight-api.hindsight.svc.example.test:8888/mcp/homelab/",
            "--show-only",
            f"templates/{request.param}.yaml",
        ]
    )


def resources(binding, kind):
    result = [doc for doc in binding if doc["kind"] == kind]
    assert result
    return result


# invariant: FACT-1
def check_harness(spec):
    entries = spec["env"]
    assert all(set(entry) == {"name", "value"} for entry in entries)
    env = {entry["name"]: entry["value"] for entry in entries}
    assert len(env) == len(entries)
    assert set(env) <= {
        "CLAUDE_CODE_EFFORT_LEVEL",
        "GIT_TERMINAL_PROMPT",
        "GIT_CONFIG_COUNT",
        "GIT_CONFIG_KEY_0",
        "GIT_CONFIG_VALUE_0",
        "GIT_CONFIG_KEY_1",
        "GIT_CONFIG_VALUE_1",
        "GIT_CONFIG_KEY_2",
        "GIT_CONFIG_VALUE_2",
        "FACTORY_CODE_MODE",
        "FACTORY_EXPLORER_URL",
    }
    assert env["GIT_CONFIG_VALUE_0"] == "Authorization: Basic factory-placeholder"
    assert env["GIT_CONFIG_KEY_1"] == "credential.helper"
    assert env["GIT_CONFIG_VALUE_1"] == ""
    assert "envFrom" not in spec


def test_sandbox_credentials(binding):
    for harness in resources(binding, "Harness"):
        check_harness(harness["spec"])
    for config in resources(binding, "ModelConfig"):
        spec = config["spec"]
        provider = {"OpenAI": "openAI", "Anthropic": "anthropic"}[spec["provider"]]
        assert set(spec) == {"provider", "model", provider, "actorJwt"}
        assert set(spec[provider]) <= {"baseUrl", "apiFormat"}
        assert spec[provider]["baseUrl"].startswith(
            "http://factory-broker.factory.svc.example.test/"
        )
        assert spec["actorJwt"] == {"audiences": ["factory-broker"]}


def test_rejects_secret_in_harness(binding):
    spec = resources(binding, "Harness")[0]["spec"]
    spec["env"].append(
        {
            "name": "GITHUB_TOKEN",
            "valueFrom": {"secretKeyRef": {"name": "github-git", "key": "basic"}},
        }
    )
    with pytest.raises(AssertionError):
        check_harness(spec)


# invariant: FACT-2
def check_worker_accounts(binding):
    accounts = {
        (d["metadata"]["namespace"], d["metadata"]["name"]): d
        for d in resources(binding, "ServiceAccount")
    }
    for pool in resources(binding, "WorkerPool"):
        template = pool["spec"]["template"]
        account = accounts[
            pool["metadata"]["namespace"], template["serviceAccountName"]
        ]
        assert account.get("automountServiceAccountToken") is False
        assert template.get("automountServiceAccountToken", False) is False
        assert not template.get("volumes")


def test_worker_accounts(binding):
    check_worker_accounts(binding)


def test_rejects_default_token_mount(binding):
    for account in resources(binding, "ServiceAccount"):
        account.pop("automountServiceAccountToken", None)
    with pytest.raises(AssertionError):
        check_worker_accounts(binding)


def test_factory_run_uses_actor_jwt_p384_cert_and_no_secret_env():
    chart = Path(__file__).resolve().parent
    docs = render(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(chart),
            "-n",
            "kagent",
            "-f",
            os.environ.get("DEPLOY_VALUES", chart.parent / "deploy/values.yaml"),
            "--set",
            "clusterDomain=example.test",
            "--set-string",
            "repositories[0].memory.url=http://hindsight-api.hindsight.svc.example.test:8888/mcp/homelab/",
            "--set",
            "factoryRun.enabled=true",
            "--set",
            "factoryRun.callers.coders={homelab}",
            "--set",
            "factoryRun.callers.reviewers={homelab}",
            "--set",
            "factoryRun.callers.planner=true",
        ]
    )
    (dep,) = [
        d
        for d in docs
        if d["kind"] == "Deployment" and d["metadata"]["name"] == "factory-run"
    ]
    spec = dep["spec"]["template"]["spec"]
    assert spec["automountServiceAccountToken"] is False
    (container,) = spec["containers"]
    assert "envFrom" not in container
    assert all("secretKeyRef" not in e.get("valueFrom", {}) for e in container["env"])
    vols = {v["name"]: v for v in spec["volumes"]}
    assert (
        vols["router-cert"]["projected"]["sources"][0]["podCertificate"]["keyType"]
        == "ECDSAP384"
    )
    remotes = [
        d
        for d in docs
        if d["kind"] == "RemoteMCPServer" and d["metadata"]["name"] == "factory-run"
    ]
    assert len(remotes) == 11
    for remote in remotes:
        assert remote["spec"]["actorJwt"] == {"audiences": ["factory-run"]}
        assert "headersFrom" not in remote["spec"]
