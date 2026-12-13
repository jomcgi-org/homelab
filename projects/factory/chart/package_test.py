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
    "codexTrial.image",
    "connector.image",
    "discord.hermesImage",
    "discordRender.image",
    "factoryRun.image",
    "githubReceiver.image",
    "itsaplan.webImage",
    "reviewer.image",
    "v2.artifacts.image",
    "v2.seeds.claudeImage",
    "v2.seeds.codexImage",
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


def test_application_keeps_git_values_until_a_compatible_release_exists() -> None:
    # This preparation release must still render with the pre-bundle chart
    # pin, including when an operator lowers the pin after publication.
    # The cutover PR changes this contract only after a bundled release is
    # published and available as its previous-release rollback target.
    app = yaml.safe_load(_APPLICATION.read_text())
    source, git_values = app["spec"]["sources"]
    helm = source["helm"]
    assert source["repoURL"] == "ghcr.io/jomcgi/homelab/charts"
    assert source["chart"] == "factory"
    assert helm["valueFiles"] == ["$values/projects/factory/deploy/values.yaml"]
    assert helm["skipCrds"] is True
    assert set(helm) == {"releaseName", "skipCrds", "valueFiles"}
    assert git_values == {
        "repoURL": "https://github.com/jomcgi-org/homelab.git",
        "targetRevision": "HEAD",
        "ref": "values",
    }
    assert _DEPLOY.is_file()


def test_readme_model_choice_matches_homelab_roles() -> None:
    readme = Path(os.environ.get("ROOT_README", _CHART.parents[2] / "README.md"))
    (row,) = (
        line
        for line in readme.read_text().splitlines()
        if line.startswith("| Model choice |")
    )
    deployment = yaml.safe_load(_DEPLOY.read_text())
    agents = deployment["agents"]
    planner = agents["planner"]
    source = "projects/factory/deploy/values.yaml"
    lines = _DEPLOY.read_text().splitlines()

    def linked_settings(label: str):
        link = re.escape(f"[{label}]({source}#L")
        match = re.search(link + r"(\d+)-L(\d+)\)", row)
        assert match, f"missing {label} link"
        start, end = map(int, match.groups())
        assert 1 <= start <= end <= len(lines)
        return yaml.safe_load("\n".join(lines[start - 1 : end]))

    labels = {
        "reviewer": f"reviewer on `{agents['reviewer']['model']}`",
        "planner": f"scheduled planner on {planner['harness'].title()} with `{planner['model']}`",
    }
    for role, label in labels.items():
        snippet = linked_settings(label)[role]
        assert snippet["model"] == agents[role]["model"]
        if role == "planner":
            assert snippet["harness"] == planner["harness"]

    arms = deployment["connector"]["bindings"]["homelab"]["arms"]
    assert linked_settings("Coder trial weights") == arms
    weights = {arm["name"]: arm["weight"] for arm in arms}
    assert weights.pop("control") == 80
    assert weights.pop("code-runner") == 20
    assert set(weights.values()) == {0}
    assert "put 80% on `control` and 20% on `code-runner`" in row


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
    # Exercise the values as shipped and the repository-read rollback.
    settings = (
        []
        if enable_repository_reads
        else ["--set", "observe.repositoryReads.homelab=false"]
    )
    overrides = settings.copy()
    pinned = settings.copy()
    for path in _IMAGES:
        image = dict(_lookup_path(published, path))
        # An unstamped release build leaves the tag as the "{STABLE_IMAGE_TAG}"
        # placeholder, which YAML reads as a mapping and the schema rejects.
        # Fixture and stamped release builds have string tags and need no pin.
        if not isinstance(image["tag"], str):
            image["tag"] = "unstamped"
            pinned += ["--set-json", f"{path}={json.dumps(image)}"]
        overrides += ["--set-json", f"{path}={json.dumps(image)}"]
    # Compare all rendered bytes, including ConfigMaps and hooks. Only CI's
    # generated image values may differ from the source render.
    rendered = _render(archive, values / "values-homelab.yaml", *pinned)
    assert rendered == _render(_CHART, _DEPLOY, *overrides)
    docs = [doc for doc in yaml.safe_load_all(rendered) if doc]
    (coder,) = [
        doc
        for doc in docs
        if doc["kind"] == "Agent"
        and doc["metadata"]["namespace"] == "factory-r-homelab"
        and doc["metadata"]["name"] == "homelab-codex"
    ]
    prompt = coder["spec"]["template"]["inline"]["systemPrompt"]
    activation = (_CHART / "testdata/activation.rendered.txt").read_text().rstrip("\n")
    assert activation in prompt.split("\n\n")
    for service, name in (
        ("broker", "factory-broker"),
        ("connector", "factory-connector"),
        ("itsaplan", "factory-itsaplan-web"),
        ("reviewer", "factory-reviewer"),
        ("discordRender", "factory-discord-render"),
    ):
        (deployment,) = [
            doc
            for doc in docs
            if doc["kind"] == "Deployment" and doc["metadata"]["name"] == name
        ]
        containers = {
            c["name"]: c["image"]
            for c in deployment["spec"]["template"]["spec"]["containers"]
        }
        # The connector pod also runs the runbook owner sidecar from the
        # connector image (HOME-597); the reviewer's runs in its own pod
        # (HOME-1411).
        if service == "connector":
            owner = _lookup_path(published, "connector.image")
            assert containers.pop("runbook-owner") == (
                f"{owner['repository']}@{owner['digest']}"
            )
        if service == "reviewer":
            # The model-verifier sidecar runs the pinned model image, not a
            # published chart image (HOME-1384).
            harness = containers.pop("model-verifier", None)
            assert harness is None or "/harness/model@sha256:" in harness
        (name,) = containers
        image_key = "webImage" if service == "itsaplan" else "image"
        image = _lookup_path(published, f"{service}.{image_key}")
        assert containers[name] == f"{image['repository']}@{image['digest']}"
        if service == "itsaplan":
            assert deployment["spec"]["template"]["spec"]["imagePullSecrets"] == [
                {"name": published["imagePullSecret"]["name"]}
            ]
    # The reviewer's runbook owner runs the published connector image.
    (runbook,) = [
        doc
        for doc in docs
        if doc["kind"] == "Deployment"
        and doc["metadata"]["name"] == "factory-reviewer-runbook"
    ]
    owner = _lookup_path(published, "connector.image")
    assert [c["image"] for c in runbook["spec"]["template"]["spec"]["containers"]] == [
        f"{owner['repository']}@{owner['digest']}"
    ]
    # The homelab server agent's Hermes Harness runs the published digest,
    # the only form the Harness CRD admits.
    (harness,) = [
        doc
        for doc in docs
        if doc["kind"] == "Harness"
        and doc["metadata"]["namespace"] == "discord-1501965852042330302"
    ]
    image = published["discord"]["hermesImage"]
    assert harness["spec"]["workload"]["image"] == (
        f"{image['repository']}@{image['digest']}"
    )
