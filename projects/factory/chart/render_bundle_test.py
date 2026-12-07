"""Keep distinct value overrides when two profiles use the same temporary file."""

import json
import subprocess
from pathlib import Path
from unittest.mock import patch

from projects.factory.chart.fixtures import bundle


def test_bundle_reuses_only_identical_helm_inputs(tmp_path, monkeypatch):
    values = tmp_path / "values.yaml"
    values.write_text("{}")
    catalog = tmp_path / "cases.json"
    catalog.write_text(
        json.dumps([{"args": [name]} for name in ("on", "alias", "off")])
    )
    archive = tmp_path / "renders.zip"

    def command(chart, values, work, name):
        override = work / "override.yaml"
        override.write_text("enabled: " + ("false" if name == "off" else "true"))
        return ["template", "factory", str(chart), "-f", str(override)]

    def helm(argv, **kwargs):
        if Path(argv[-1]).read_text() == "enabled: false":
            return subprocess.CompletedProcess(argv, 1, "", "disabled")
        return subprocess.CompletedProcess(argv, 0, "kind: Service", "")

    with (
        patch.object(bundle.runpy, "run_path", return_value={"command": command}),
        patch.object(subprocess, "run", side_effect=helm) as render,
    ):
        bundle.build(tmp_path / "plan.py", catalog, tmp_path, values, "helm", archive)
        assert render.call_count == 2

    monkeypatch.setenv("VALUE_TEST_BUNDLE", str(archive))
    monkeypatch.setenv("HELM_BIN", str(tmp_path / "absent"))
    cases = bundle.RenderCases("sample")
    assert cases.documents("on") == cases.documents("alias") == [{"kind": "Service"}]
    failed = cases.result("off")
    assert failed.returncode == 1
    assert failed.stderr == "disabled"
