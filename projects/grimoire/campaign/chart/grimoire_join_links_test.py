"""Invitation rollout flags never provision credentials or bypass login broadly."""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent
DIGEST = "sha256:" + "0" * 64


def render(*settings):
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "grimoire-campaign",
        str(CHART),
        "--namespace",
        "grimoire",
        "--set",
        f"image.digest={DIGEST}",
        "--set",
        "route.enabled=true",
    ]
    for value in settings:
        command += ["--set", value]
    return subprocess.run(
        command, capture_output=True, text=True, timeout=120, check=False
    )


def documents(result):
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def containers(docs):
    return {
        c["name"]: {e["name"]: e for e in c.get("env", [])}
        for d in docs
        if d["kind"] == "Deployment"
        for c in d["spec"]["template"]["spec"]["containers"]
    }


def test_default_flags_provision_no_invitation_secret():
    envs = containers(documents(render()))
    assert set(envs) == {"api"}
    assert "GRIMOIRE_INVITATION_LINKS_ENABLED" not in envs["api"]
    assert "GRIMOIRE_INVITATION_API_TOKEN" not in envs["api"]
    assert "GRIMOIRE_INVITATION_FLOW_ID" not in envs["api"]
    assert envs["api"]["GRIMOIRE_INVITATION_ENROLLMENT_ENABLED"]["value"] == "false"


def test_only_exact_landing_is_anonymous():
    docs = documents(render())
    route = next(
        d
        for d in docs
        if d["kind"] == "HTTPRoute"
        and d["metadata"]["name"].endswith("grimoire-campaign-invitation")
    )
    assert route["spec"]["rules"][0]["matches"] == [
        {"path": {"type": "Exact", "value": "/grimoire/join"}}
    ]
    assert len(route["spec"]["rules"]) == 1
    assert any(
        d["kind"] == "BackendTrafficPolicy"
        and d["metadata"]["name"] == route["metadata"]["name"]
        for d in docs
    )


@pytest.mark.parametrize(
    "settings",
    [
        ("grimoire.invitationLinks.enrollmentEnabled=true",),
        (
            "grimoire.invitationLinks.enrollmentEnabled=true",
            "grimoire.invitationLinks.existingSecretName=reviewed-secret",
        ),
    ],
)
def test_enrollment_requires_explicit_existing_secret_and_flow(settings):
    assert render(*settings).returncode != 0


def test_enrollment_secret_only_referenced_in_backend_and_no_secret_provisioned():
    settings = (
        "grimoire.invitationLinks.enrollmentEnabled=true",
        "grimoire.invitationLinks.existingSecretName=reviewed-secret",
        "grimoire.invitationLinks.flowID=22222222-2222-4222-8222-222222222222",
    )
    docs = documents(render(*settings))
    envs = containers(docs)
    assert envs["api"]["GRIMOIRE_INVITATION_API_TOKEN"]["valueFrom"][
        "secretKeyRef"
    ] == {"name": "reviewed-secret", "key": "api-token"}
    # No worker receives it.
    for doc in docs:
        if doc["kind"] == "CronJob":
            assert "reviewed-secret" not in yaml.safe_dump(doc)
    assert not any(
        d["kind"] in ("Secret", "OnePasswordItem")
        and d["metadata"]["name"] == "reviewed-secret"
        for d in docs
    )
