"""Exercise the Bazel runfile and source-checkout entry points."""

from unittest.mock import patch

from projects.factory.chart import render_helper


def test_source_checkout_shares_one_deploy_render(monkeypatch):
    monkeypatch.delenv("VALUE_TEST_RENDER", raising=False)
    render_helper._manifest.cache_clear()
    render_helper._deploy_documents.cache_clear()
    try:
        with patch.object(render_helper.subprocess, "run") as helm:
            helm.return_value.stdout = "kind: Deployment\n"
            assert render_helper.deploy_manifest() == helm.return_value.stdout
            assert render_helper.deploy_documents() == [{"kind": "Deployment"}]
            helm.assert_called_once()
    finally:
        render_helper._manifest.cache_clear()
        render_helper._deploy_documents.cache_clear()


def test_bazel_consumers_read_generated_files(tmp_path, monkeypatch):
    manifest = tmp_path / "deploy.yaml"
    manifest.write_text(
        "---\n# Source: factory/templates/sample.yaml\nkind: Deployment\n"
    )
    override = tmp_path / "override.yaml"
    override.write_text("kind: Service\n")
    monkeypatch.setenv("VALUE_TEST_RENDER_NO_REPOSITORY_READS", str(override))
    monkeypatch.setenv("VALUE_TEST_RENDER", str(manifest))
    monkeypatch.setenv("VALUE_TEST_RENDER_BINDING", str(manifest))
    monkeypatch.setenv("HELM_BIN", str(tmp_path / "absent"))
    render_helper._manifest.cache_clear()
    render_helper._deploy_documents.cache_clear()
    render_helper._rendered_templates.cache_clear()
    try:
        docs = render_helper.deploy_documents()
        docs.clear()
        assert render_helper.deploy_documents() == [{"kind": "Deployment"}]
        assert render_helper.deploy_documents("no_repository_reads") == [
            {"kind": "Service"}
        ]
        assert render_helper.rendered_template("sample", binding=True) == [
            {"kind": "Deployment"}
        ]
    finally:
        render_helper._manifest.cache_clear()
        render_helper._deploy_documents.cache_clear()
        render_helper._rendered_templates.cache_clear()
