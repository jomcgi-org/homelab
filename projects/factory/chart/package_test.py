"""Prepare bundled values while ArgoCD keeps using the compatible git values."""

from __future__ import annotations

import json
import os
import re
import subprocess
import tarfile
from pathlib import Path

import pytest
import yaml

_CHART = Path(__file__).resolve().parent
_APPLICATION = Path(
    os.environ.get("APPLICATION", _CHART.parent / "deploy/application.yaml")
)
_DEPLOY = Path(os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy/values.yaml"))
_IMAGES = (
    "broker.image",
    "factoryRun.image",
    "githubReceiver.image",
    "itsaplan.webImage",
    "observe.image",
    "v2.artifacts.image",
    "v2.ciAttester.image",
    "v2.seeds.claudeImage",
    "v2.seeds.codexImage",
    "v2.seeds.evaluatorImage",
    "v2.seeds.replayEvaluatorImage",
    "v2.temporal.image",
    "v2.worker.image",
)


def _lookup_path(mapping: dict, path: str) -> dict:
    cur = mapping
    for part in path.split("."):
        cur = cur[part]
    return cur


@pytest.fixture(scope="module")
def package(tmp_path_factory: pytest.TempPathFactory) -> tuple[Path, Path]:
    # Both chart consumers exercise helm_package with distinct fixture image pins.
    archive = Path(os.environ["CHART_PACKAGE"])
    values = tmp_path_factory.mktemp("packaged-values")
    with tarfile.open(archive) as chart:
        for name in ("values.yaml", "values-homelab.yaml"):
            member = chart.extractfile(f"factory/{name}")
            assert member is not None, f"package is missing {name}"
            (values / name).write_bytes(member.read())
    return archive, values


def test_application_targets_factory_namespace_with_git_values() -> None:
    app = yaml.safe_load(_APPLICATION.read_text())
    source, git_values = app["spec"]["sources"]
    helm = source["helm"]
    assert source["repoURL"] == "ghcr.io/jomcgi/homelab/charts"
    assert source["chart"] == "factory"
    assert app["spec"]["destination"]["namespace"] == "factory"
    assert helm["valueFiles"] == ["$values/projects/factory/deploy/values.yaml"]
    assert helm["skipCrds"] is True
    assert set(helm) == {"releaseName", "skipCrds", "valueFiles"}
    assert git_values == {
        "repoURL": "https://github.com/jomcgi-org/homelab.git",
        "targetRevision": "HEAD",
        "ref": "values",
    }
    assert _DEPLOY.is_file()


def _render(chart: Path, values: Path, *overrides: str) -> str:
    app = yaml.safe_load(_APPLICATION.read_text())
    helm = app["spec"]["sources"][0]["helm"]
    result = subprocess.run(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            helm["releaseName"],
            str(chart),
            "--namespace",
            app["spec"]["destination"]["namespace"],
            "--values",
            str(values),
            *overrides,
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode:
        raise RuntimeError(result.stderr)
    return result.stdout


def test_homelab_values_are_packaged_without_becoming_defaults(
    package: tuple[Path, Path],
) -> None:
    _, values = package
    assert (values / "values-homelab.yaml").read_bytes() == _DEPLOY.read_bytes()
    expected = yaml.safe_load((_CHART / "values.yaml").read_text())
    published = yaml.safe_load((values / "values.yaml").read_text())
    for path in _IMAGES:
        image = _lookup_path(published, path)
        exp_image = _lookup_path(expected, path)
        assert image["repository"] == exp_image["repository"]
        if os.environ.get("CHART_PACKAGE_FIXTURE") == "1":
            assert image["tag"] == "test"
        else:
            assert image["tag"]
        assert re.fullmatch(r"sha256:[0-9a-f]{64}", image["digest"])
        for field in ("repository", "tag", "digest"):
            exp_image[field] = image[field]
    # The only changes to reusable defaults are the image pins from CI.
    assert published == expected
    assert published["factoryRun"]["enabled"] is False
    assert published["v2"]["enabled"] is False


@pytest.mark.parametrize("enable_repository_reads", [False, True])
def test_packaged_render_matches_the_source_with_published_images(
    package: tuple[Path, Path],
    enable_repository_reads: bool,
) -> None:
    archive, values = package
    published = yaml.safe_load((values / "values.yaml").read_text())
    settings = (
        []
        if enable_repository_reads
        else [
            "--set",
            "observe.repositoryReads.homelab=false",
            # Without these reads, a v2 coder has no egress rule for its catalog.
            "--set",
            "v2.factoryRun.enabled=false",
        ]
    )
    overrides = settings.copy()
    pinned = settings.copy()
    for path in _IMAGES:
        image = dict(_lookup_path(published, path))
        if not isinstance(image["tag"], str):
            image["tag"] = "unstamped"
            pinned += ["--set-json", f"{path}={json.dumps(image)}"]
        overrides += ["--set-json", f"{path}={json.dumps(image)}"]
    rendered = _render(archive, values / "values-homelab.yaml", *pinned)
    assert rendered == _render(_CHART, _DEPLOY, *overrides)
    docs = [doc for doc in yaml.safe_load_all(rendered) if doc]
    # Zero kagent resources or v1 runtime Deployments render.
    assert not [doc for doc in docs if "kagent" in json.dumps(doc).lower()]
    for service, name in (
        ("broker", "factory-broker"),
        ("factoryRun", "factory-run"),
        ("githubReceiver", "factory-github-receiver"),
        ("itsaplan", "factory-itsaplan-web"),
        ("observe", "factory-observe"),
        ("v2.artifacts", "factory-artifacts"),
        ("v2.ciAttester", "factory-ci-attester"),
        ("v2.temporal", "temporal-server"),
        ("v2.worker", "review-apply"),
    ):
        (deployment,) = [
            doc
            for doc in docs
            if doc["kind"] in ("Deployment", "StatefulSet")
            and doc["metadata"]["name"] == name
        ]
        containers = {
            c["name"]: c["image"]
            for c in deployment["spec"]["template"]["spec"]["containers"]
        }
        if service == "v2.worker":
            harness = containers.pop("model-verifier", None)
            assert harness is None or "/harness/model@sha256:" in harness
        (cname,) = containers
        image_key = "webImage" if service == "itsaplan" else "image"
        image = _lookup_path(published, f"{service}.{image_key}")
        assert containers[cname] == f"{image['repository']}@{image['digest']}"
        if service == "itsaplan":
            assert deployment["spec"]["template"]["spec"]["imagePullSecrets"] == [
                {"name": published["imagePullSecret"]["name"]}
            ]
    assert not [
        doc
        for doc in docs
        if doc["kind"] == "Deployment"
        and doc["metadata"]["name"]
        in {
            "factory-connector",
            "factory-reaper",
            "factory-reviewer",
            "factory-reviewer-runbook",
            "factory-discord-bridge",
        }
    ]
