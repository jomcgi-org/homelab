"""Check that the Cilium pins agree: GHCR mirror lock, Application, bootstrap."""

import json
import os
import re
import shutil
import subprocess
from pathlib import Path

import yaml

HERE = Path(__file__).parent
LOCK = json.loads((HERE / "chart-mirror.json").read_text())
APP = yaml.safe_load((HERE / "application.yaml").read_text())
BOOTSTRAP = (HERE.parents[1] / "bootstrap-gitops.sh").read_text()
CHART = APP["spec"]["sources"][0]


def test_mirror_lock_pins_the_upstream_archive():
    assert LOCK["chart"] == "cilium"
    assert LOCK["source"] == f"https://helm.cilium.io/cilium-{LOCK['version']}.tgz"
    assert re.fullmatch(r"[0-9a-f]{64}", LOCK["sha256"])
    assert re.fullmatch(r"sha256:[0-9a-f]{64}", LOCK["digest"])


def test_application_and_bootstrap_use_the_locked_version():
    assert CHART["repoURL"] == LOCK["repository"]
    assert CHART["chart"] == LOCK["chart"]
    assert CHART["targetRevision"] == LOCK["version"]
    command = (
        BOOTSTRAP.replace("\\\n", " ")
        .split("helm template cilium ", 1)[1]
        .split("| apply", 1)[0]
    )
    assert re.findall(
        r'-f "\$\{ROOT\}/projects/home-cluster/platform/cilium/([^"]+)"', command
    ) == [
        "values.yaml",
        "images-active.yaml",
    ]
    pin = re.search(r'^CILIUM_VERSION="([^"]+)"', BOOTSTRAP, re.M)
    assert pin and pin.group(1) == LOCK["version"]


def test_cni_safety_settings_stay():
    annotations = APP["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/sync-options"] == "Prune=false,Delete=false"
    assert annotations["argocd.argoproj.io/sync-wave"] == "-1"
    policy = APP["spec"]["syncPolicy"]
    assert policy["automated"] == {"prune": False, "selfHeal": True}
    assert "ServerSideApply=true" in policy["syncOptions"]
    assert policy["retry"]["limit"] == -1
    assert CHART["helm"]["releaseName"] == "cilium"
    assert CHART["helm"]["valueFiles"] == [
        "$values/projects/home-cluster/platform/cilium/values.yaml",
        "$values/projects/home-cluster/platform/cilium/images-active.yaml",
    ]


def test_old_certificate_job_does_not_mark_the_app_out_of_sync():
    # Argo CD reads the annotation from the live Job after its name has changed.
    values = yaml.safe_load((HERE / "values.yaml").read_text())
    assert values["certgen"]["annotations"]["job"] == {
        "argocd.argoproj.io/compare-options": "IgnoreExtraneous"
    }


def test_ci_rejects_wrong_published_digest(tmp_path, monkeypatch):
    """Exercise the main publication path with a registry that returns a stale tag."""
    project = tmp_path / "projects/home-cluster/platform/cilium"
    project.mkdir(parents=True)
    for name in ("chart-mirror.json", "images.lock", "check-images.sh"):
        shutil.copy(HERE / name, project)
    tools = tmp_path / "bazel-bin/external"
    tools.mkdir(parents=True)

    def executable(name, body):
        path = tools / name
        path.write_text("#!/bin/sh\nset -eu\n" + body)
        path.chmod(0o755)

    executable("bazel", "exit 0")
    executable(
        "helm",
        """sed 's|^quay.io/|image: ghcr.io/jomcgi/homelab/upstream-images/|' projects/home-cluster/platform/cilium/images.lock""",
    )
    executable(
        "crane",
        """echo "$1" >> calls
if [ "$1" = digest ]; then echo sha256:stale; fi""",
    )
    monkeypatch.setenv("PATH", f"{tools}:{os.environ['PATH']}")
    script = HERE.parents[3] / "bazel/helm/mirror-cilium-images.sh"
    result = subprocess.run(["bash", script.resolve(), "true", "HEAD"], cwd=tmp_path)
    assert result.returncode != 0
    assert (tmp_path / "calls").read_text().splitlines() == ["digest", "copy", "digest"]


def test_render_gate_rejects_an_extra_upstream_image(tmp_path):
    helm = tmp_path / "helm"
    helm.write_text('#!/bin/sh\ncat "$3"')
    helm.chmod(0o755)
    render = tmp_path / "render"
    images = (
        (HERE / "images.lock")
        .read_text()
        .replace("quay.io/", "image: ghcr.io/jomcgi/homelab/upstream-images/")
    )
    render.write_text(images)
    check = [HERE / "check-images.sh", render, helm]
    subprocess.run(check, check=True)
    for bad_image in (
        "quay.io/cilium/unlocked:latest",
        "ghcr.io/jomcgi/homelab/unpinned:latest",
    ):
        render.write_text(images + f"image: {bad_image}\n")
        assert subprocess.run(check).returncode != 0
