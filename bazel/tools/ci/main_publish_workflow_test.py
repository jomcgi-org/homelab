"""Verify the instant-start main publish workflow stays main-only and safe."""

from __future__ import annotations

from pathlib import Path

import yaml

_WORKFLOW = Path(__file__).parents[3] / ".github/workflows/main-publish-bazel-fork.yml"


def _load() -> dict:
    return yaml.safe_load(_WORKFLOW.read_text())


def test_main_publish_never_triggers_on_prs_or_queue() -> None:
    doc = _load()
    triggers = doc[True]  # PyYAML parses unquoted `on:` as boolean True
    assert "pull_request" not in triggers
    assert "pull_request_target" not in triggers
    assert "merge_group" not in triggers
    assert "workflow_dispatch" in triggers
    assert triggers["workflow_dispatch"]["inputs"]["dry_run"]["default"] is True


def test_main_publish_uses_main_environment_and_no_cancel() -> None:
    doc = _load()
    assert doc["concurrency"]["cancel-in-progress"] is False
    job = doc["jobs"]["main-publish"]
    assert job["runs-on"] == "homelab-bazel-fork"
    assert job["environment"] == "main-publish"


def test_main_publish_steps_reuse_warm_jvm_and_avoid_docker_cli() -> None:
    doc = _load()
    step = doc["jobs"]["main-publish"]["steps"][0]
    run = step["run"]
    assert 'export BAZEL_CONFIG="nativelink"' in run
    assert "./bazel/images/push/push-changed.sh" in run
    assert (
        "./bazel/helm/write-back-versions.sh .chart-version-records --record-publication"
        in run
    )
    assert "chore(charts): publish" in run
    assert "docker login" not in run
    assert '".docker", "config.json"' in run
