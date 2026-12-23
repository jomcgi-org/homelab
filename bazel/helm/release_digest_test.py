"""Check which changes give a chart release a new digest (release-digest.py)."""

import importlib.util
import io
import os
import subprocess
import tarfile
from pathlib import Path

import pytest

HERE = Path(__file__).parent
SPEC = importlib.util.spec_from_file_location(
    "release_digest", HERE / "release-digest.py"
)
script = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(script)

A, B = ("sha256:" + letter * 64 for letter in "ab")
OLD_TAG, NEW_TAG = "2026.12.23.12.00.54-ce7d61dcd", "2026.12.24.08.15.02-0123456789ab"

PACKAGE = {
    "Chart.yaml": (
        "annotations:\n"
        "  example.com/owner: demo\n"
        '  homelab.jomcgi.dev/source-commit: "1111"\n'
        "apiVersion: v2\n"
        "appVersion: 1.0.0\n"
        "dependencies:\n"
        "- name: library\n"
        "  version: 0.3.0\n"
        "name: demo\n"
        "version: 0.1.0\n"
    ),
    "values.yaml": (
        "replicas: 2\n"
        "api:\n"
        "  # The digest wins.\n"
        f'  digest: "{A}"\n'
        "  repository: ghcr.io/example/api\n"
        f"  tag: {OLD_TAG}\n"
        "worker:\n"
        f'  tag: "{OLD_TAG}"\n'
        "\n"
        "# The digest wins.\n"
        f"  digest: {A} # filled by the build\n"
        "handmade:\n"
        "  tag: v1.2.3\n"
        f"  digest: {A}\n"
        "tagged:\n"
        "  repository: ghcr.io/example/tagged\n"
        f"  tag: {OLD_TAG}\n"
        "  sidecar:\n"
        f"    digest: {A}\n"
    ),
    "templates/app.yaml": "kind: Deployment\nversion: 1\n",
    "charts/library/Chart.yaml": "name: library\nversion: 0.3.0\n",
    "charts/library/BUILD": "# one target\n",
}
DEPLOY = {
    "deploy/application.yaml": (
        "sources:\n"
        "  - chart: demo\n"
        "    targetRevision: 0.1.0\n"
        "  - ref: values\n"
        "    targetRevision: HEAD\n"
    ),
    "deploy/application-prod.yaml": (
        "source:\n  chart: demo\n  targetRevision: 0.0.9\n"
    ),
    "deploy/values.yaml": "size: 1\n",
    "deploy/BUILD": "# one target\n",
    "deploy/runbook.md": "About the alerts.\n",
    "dev/deploy/values.yaml": "size: 1\n",
    "server/main.go": "package main\n",
}


def edit(files, path, old, new):
    """A copy of the files with one place changed."""
    assert files[path].count(old) == 1, (path, old)
    return files | {path: files[path].replace(old, new)}


def without(files, path):
    return {name: text for name, text in files.items() if name != path}


def in_values(old, new):
    return edit(PACKAGE, "values.yaml", old, new), DEPLOY


def in_chart_yaml(old, new):
    return edit(PACKAGE, "Chart.yaml", old, new), DEPLOY


@pytest.fixture
def digest(tmp_path, monkeypatch):
    def run(package, deploy, untracked=(), mtime=0):
        repo = tmp_path / f"repo{len(list(tmp_path.iterdir()))}"
        for name, text in deploy.items():
            path = repo / "projects/demo" / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)
        subprocess.run(["git", "init", "--quiet", repo], check=True)
        subprocess.run(["git", "-C", repo, "add", "--all"], check=True)
        for name in untracked:
            (repo / "projects/demo" / name).write_text("left by a tool\n")
        with tarfile.open(repo / "demo.tgz", "w:gz") as archive:
            for name, text in package.items():
                member = tarfile.TarInfo(f"demo/{name}")
                member.size, member.mtime = len(text), mtime
                archive.addfile(member, io.BytesIO(text.encode()))
        monkeypatch.chdir(repo)
        return script.release_digest("demo.tgz", "projects/demo/chart")

    return run


@pytest.mark.parametrize(
    "package, deploy",
    [
        pytest.param(
            *in_chart_yaml("version: 0.1.0", "version: 7.0.0"), id="chart version"
        ),
        pytest.param(*in_chart_yaml('"1111"', '"2222"'), id="source commit"),
        pytest.param(
            *in_chart_yaml('  homelab.jomcgi.dev/source-commit: "1111"\n', ""),
            id="no source commit",
        ),
        pytest.param(
            *in_values(f"api\n  tag: {OLD_TAG}", f"api\n  tag: {NEW_TAG}"),
            id="build tag below the digest",
        ),
        pytest.param(
            *in_values(f'  tag: "{OLD_TAG}"', f'  tag: "{NEW_TAG}"'),
            id="build tag above the digest",
        ),
        pytest.param(
            PACKAGE,
            edit(DEPLOY, "deploy/application.yaml", "0.1.0", "0.2.0"),
            id="version that the Application names",
        ),
        pytest.param(
            PACKAGE,
            edit(DEPLOY, "deploy/application-prod.yaml", "0.0.9", "0.1.0"),
            id="promotion to production",
        ),
        pytest.param(PACKAGE, without(DEPLOY, "deploy/BUILD"), id="BUILD file"),
        pytest.param(
            PACKAGE,
            edit(DEPLOY, "deploy/runbook.md", "alerts", "metrics"),
            id="Markdown file beside the deploy files",
        ),
        pytest.param(
            without(PACKAGE, "charts/library/BUILD")
            | {"charts/library/defs.bzl": "", "charts/library/BUILD.bazel": ""},
            DEPLOY,
            id="BUILD files of a library chart",
        ),
        pytest.param(
            PACKAGE,
            DEPLOY | {"server/main.go": "package other\n"},
            id="file outside the release",
        ),
    ],
)
def test_same_release(digest, package, deploy):
    assert digest(package, deploy) == digest(PACKAGE, DEPLOY)


def test_same_release_from_another_build(digest):
    """Build order, build time and files that git does not track do not count."""
    reverse = dict(reversed(PACKAGE.items()))
    assert digest(reverse, DEPLOY, ["deploy/render.log"], mtime=9) == digest(
        PACKAGE, DEPLOY
    )


def test_same_release_in_the_registry(tmp_path):
    """push.sh.tpl packages the built chart again, and Helm can drop files then."""
    built, helm = (
        Path(os.environ[name]).resolve() for name in ("CHART_PACKAGE", "HELM_BIN")
    )
    with tarfile.open(built) as archive:
        archive.extractall(tmp_path / "chart", filter="data")
    (chart,) = (tmp_path / "chart").iterdir()
    subprocess.run([helm, "package", chart, "--destination", tmp_path], check=True)
    (published,) = tmp_path.glob("*.tgz")
    assert script.package_files(published) == script.package_files(built)


@pytest.mark.parametrize("built", ["", "annotations: {}\n"])
def test_annotations_only_for_the_source_commit(digest, built):
    """The publish adds the annotation to a chart that has no annotations."""
    published = edit(PACKAGE, "Chart.yaml", "  example.com/owner: demo\n", "")
    block = 'annotations:\n  homelab.jomcgi.dev/source-commit: "1111"\n'
    package = edit(published, "Chart.yaml", block, built)
    assert digest(published, DEPLOY) == digest(package, DEPLOY)


@pytest.mark.parametrize(
    "package, deploy",
    [
        pytest.param(
            *in_chart_yaml("appVersion: 1.0.0", "appVersion: 1.0.1"), id="appVersion"
        ),
        pytest.param(
            *in_chart_yaml("  version: 0.3.0", "  version: 0.3.1"), id="dependency"
        ),
        pytest.param(*in_chart_yaml("owner: demo", "owner: other"), id="annotation"),
        pytest.param(*in_values("replicas: 2", "replicas: 3"), id="value"),
        pytest.param(
            *in_values(f'  digest: "{A}"', f'  digest: "{B}"'), id="image digest"
        ),
        pytest.param(*in_values("v1.2.3", "v1.2.4"), id="handmade tag"),
        pytest.param(
            *in_values(f"tagged\n  tag: {OLD_TAG}", f"tagged\n  tag: {NEW_TAG}"),
            id="build tag without a digest",
        ),
        pytest.param(
            edit(PACKAGE, "templates/app.yaml", "version: 1", "version: 2"),
            DEPLOY,
            id="template",
        ),
        pytest.param(
            edit(PACKAGE, "charts/library/Chart.yaml", "0.3.0", "0.3.1"),
            DEPLOY,
            id="subchart",
        ),
        pytest.param(
            PACKAGE | {"templates/new.yaml": ""}, DEPLOY, id="new empty template"
        ),
        pytest.param(
            without(PACKAGE, "templates/app.yaml"), DEPLOY, id="removed template"
        ),
        pytest.param(
            without(PACKAGE, "templates/app.yaml")
            | {"templates/web.yaml": PACKAGE["templates/app.yaml"]},
            DEPLOY,
            id="renamed template",
        ),
        pytest.param(
            PACKAGE,
            edit(DEPLOY, "deploy/values.yaml", "size: 1", "size: 2"),
            id="deploy value",
        ),
        pytest.param(
            PACKAGE,
            edit(DEPLOY, "dev/deploy/values.yaml", "size: 1", "size: 2"),
            id="deploy value of dev",
        ),
        pytest.param(
            PACKAGE,
            edit(DEPLOY, "deploy/application.yaml", "HEAD", "stable"),
            id="git ref that the Application names",
        ),
        pytest.param(
            PACKAGE,
            edit(DEPLOY, "deploy/application-prod.yaml", "demo", "other"),
            id="chart that the Application of production names",
        ),
        pytest.param(
            PACKAGE | {"files/prompt.md": "Be kind.\n"},
            DEPLOY,
            id="Markdown file in the package",
        ),
    ],
)
def test_new_release(digest, package, deploy):
    assert digest(package, deploy) != digest(PACKAGE, DEPLOY)


def test_only_an_application_leaves_its_version_out(digest):
    """A version in another deploy file is content."""
    pins = [
        DEPLOY | {"deploy/other.yaml": f"targetRevision: 0.{n}.0\n"} for n in (1, 2)
    ]
    assert digest(PACKAGE, pins[0]) != digest(PACKAGE, pins[1])
