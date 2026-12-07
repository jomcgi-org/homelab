"""Exercise PLAT-15 through the application-aware render checker."""

import io
import sys
from pathlib import Path

import pytest
import yaml

from content_rules import main


def test_apps_project_denies_cluster_resources():
    project = yaml.safe_load(
        Path("projects/home-cluster/platform/apps-project.yaml").read_text()
    )
    assert project["metadata"]["name"] == "apps"
    assert not project["spec"].get("clusterResourceWhitelist")


@pytest.fixture
def render(tmp_path, monkeypatch):
    app = tmp_path / "application.yaml"
    app.write_text("spec: {project: apps, destination: {namespace: demo}}")
    monkeypatch.setenv("ARGOCD_APPLICATION", str(app))

    def run(doc, *exemptions, namespace="demo"):
        monkeypatch.setattr(sys, "stdin", io.StringIO(yaml.safe_dump(doc)))
        return main(["content_rules", namespace, *exemptions])

    return run


def test_destination_namespace(render):
    doc = {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "example"}}
    assert render(doc) == 0
    doc["metadata"]["namespace"] = "demo"
    assert render(doc) == 0
    with pytest.raises(
        SystemExit, match="differs from the apps Application destination"
    ):
        render(doc, namespace="other")


def test_cross_namespace_exemption_rejected(render, capsys):
    doc = {
        "apiVersion": "v1",
        "kind": "ConfigMap",
        "metadata": {"name": "example", "namespace": "other"},
    }
    assert render(doc, "ConfigMap/other/example") == 1
    assert (
        "namespace other is not the release namespace demo" in capsys.readouterr().out
    )


def test_cluster_scoped_resource_rejected(render, capsys):
    assert (
        render({"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": "demo"}})
        == 1
    )
    assert "cluster-scoped or unclassified" in capsys.readouterr().out
