"""Check that the allow list assigns each 1Password item that a deployed chart requests.

The policy only warns about an unassigned item, so a gap does not stop a rollout.
"""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

PLATFORM = Path(__file__).absolute().parents[1]

# The namespaces of the Applications whose namespace is not their folder's name.
NAMESPACES = {
    "bosun": ["factory-discord"],
    "broker": ["roam-broker"],
    "campaign": ["grimoire"],
    "corpus": ["grimoire"],
    "factory-storyboard": ["factory"],
    "jomcgi-site": ["jomcgi-site-dev", "jomcgi-site-prod"],
    "reaper": ["ate-system"],
    # A registry chart. Its deploy_test checks its one item.
    "scaleset-bridge": [],
}


def deployed():
    """Return the folder and namespace of each Application that releases a chart."""
    kustomization = yaml.safe_load((PLATFORM / "kustomization.yaml").read_text())
    folders = [
        entry.removesuffix("/deploy")
        for entry in kustomization["resources"]
        if entry.endswith("/deploy")
    ]
    return [
        (folder, namespace)
        for folder in folders
        for namespace in NAMESPACES.get(Path(folder).name, [Path(folder).name])
    ]


def with_digests(values):
    """Fill the empty image digests, which CI sets when it packages a chart."""
    if not isinstance(values, dict):
        return values
    return {
        key: "sha256:" + "0" * 64
        if key == "digest" and not value
        else with_digests(value)
        for key, value in values.items()
    }


def render(folder, namespace):
    folder = Path(os.path.normpath(PLATFORM / folder))
    # Bazel renders the charts that need their deploy values.
    if (rendered := folder / "deploy/manifests/all.yaml").exists():
        return rendered.read_text()
    command = [os.environ.get("HELM_BIN", "helm"), "template", folder.name]
    command += [folder / "chart", "--namespace", namespace, "--values", "-"]
    if (values := folder / "deploy/values.yaml").exists():
        command += ["--values", values]
    defaults = yaml.safe_load((folder / "chart/values.yaml").read_text())
    return subprocess.run(
        command,
        input=yaml.safe_dump(with_digests(defaults)),
        check=True,
        stdout=subprocess.PIPE,
        text=True,
    ).stdout


def unassigned(manifests, namespace):
    """Return the items in manifests that the list does not assign to their namespace."""
    admission = yaml.safe_load_all(
        (PLATFORM / "onepassword/admission.yaml").read_text()
    )
    lists = next(doc for doc in admission if doc["kind"] == "ConfigMap")["data"]
    items = [
        (doc["metadata"].get("namespace", namespace), doc["spec"]["itemPath"])
        for doc in yaml.safe_load_all(manifests)
        if doc and doc["kind"] == "OnePasswordItem"
    ]
    return [item for item in items if item[1] not in lists.get(item[0], "").split("\n")]


@pytest.mark.parametrize(("folder", "namespace"), deployed())
def test_every_item_of_a_deployed_chart_is_assigned(folder, namespace):
    assert unassigned(render(folder, namespace), namespace) == []


def test_an_unassigned_item_is_reported():
    item = "kind: OnePasswordItem\nmetadata: {}\nspec: {itemPath: other}\n"
    assert unassigned(item, "hikes") == [("hikes", "other")]
