"""Verify default-off, on and rollback Grimoire play flags through Helm."""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent
DIGEST = "sha256:" + "0" * 64
CREATION = ("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "GRIMOIRE_CREATOR_EMAILS")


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
    ]
    for value in settings:
        command += ["--set", value]
    result = subprocess.run(
        command, capture_output=True, text=True, check=True, timeout=120
    )
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def api_env(docs):
    (api,) = [
        container
        for doc in docs
        if doc["kind"] == "Deployment"
        for container in doc["spec"]["template"]["spec"]["containers"]
    ]
    return api["env"]


def test_creation_restriction_is_default_off_and_only_changes_backend_env():
    def creation_env(docs):
        return {
            entry["name"]: entry["value"]
            for entry in api_env(docs)
            if entry["name"] in CREATION
        }

    defaults = render()
    assert creation_env(defaults) == {
        "GRIMOIRE_CREATION_RESTRICTION_ENABLED": "false",
        "GRIMOIRE_CREATOR_EMAILS": "",
    }
    enabled_empty = render("grimoire.campaignCreation.restrictionEnabled=true")
    assert creation_env(enabled_empty) == {
        "GRIMOIRE_CREATION_RESTRICTION_ENABLED": "true",
        "GRIMOIRE_CREATOR_EMAILS": "",
    }
    configured = render(
        "grimoire.campaignCreation.restrictionEnabled=true",
        "grimoire.campaignCreation.allowedEmails[0]=owner@example.test",
        "grimoire.campaignCreation.allowedEmails[1]=dm@example.test",
    )
    assert creation_env(configured) == {
        "GRIMOIRE_CREATION_RESTRICTION_ENABLED": "true",
        "GRIMOIRE_CREATOR_EMAILS": "owner@example.test,dm@example.test",
    }
    # Strip only the two permitted env entries; every resource, including
    # Secrets, routes and other feature flags, must match.
    for docs in (defaults, enabled_empty, configured):
        for doc in docs:
            if doc["kind"] == "Deployment":
                for container in doc["spec"]["template"]["spec"]["containers"]:
                    container["env"] = [
                        entry
                        for entry in container.get("env", [])
                        if entry["name"] not in CREATION
                    ]
    assert defaults == enabled_empty == configured


@pytest.mark.parametrize(
    "flag,env",
    [
        ("grimoire.transcript.enabled", "GRIMOIRE_TRANSCRIPT_ENABLED"),
        ("grimoire.chat.enabled", "GRIMOIRE_CHAT_ENABLED"),
        ("grimoire.factExtraction.enabled", "GRIMOIRE_FACT_EXTRACTION_ENABLED"),
        ("platformAuth.enforcementEnabled", "PLATFORM_AUTH_ENFORCEMENT_ENABLED"),
    ],
)
@pytest.mark.parametrize(
    "enabled,expected", ((None, "false"), (True, "true"), (False, "false"))
)
def test_switch_is_default_off_with_an_explicit_switch_and_rollback(
    flag, env, enabled, expected
):
    settings = () if enabled is None else (f"{flag}={str(enabled).lower()}",)
    values = [
        entry["value"] for entry in api_env(render(*settings)) if entry["name"] == env
    ]
    assert values == [expected]
    assert isinstance(values[0], str)
