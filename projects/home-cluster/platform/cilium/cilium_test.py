"""Check that the Cilium pins agree: GHCR mirror lock, Application, bootstrap."""

import json
import re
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
