"""Check that the deployed harness image pins match the image build bases."""

import json
import os
import re
import tarfile
from pathlib import Path

import yaml


_CHART = Path(__file__).resolve().parent
_VALUES = Path(os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy/values.yaml"))
_MODULE = Path(os.environ.get("MODULE_BAZEL", _CHART.parents[2] / "MODULE.bazel"))


def test_base_digest_matches_the_claude_harness_kagent_runs() -> None:
    # Deploy values override the chart's builtin harness images.
    values = yaml.safe_load(_VALUES.read_text())
    override = values["kagent"]["config"].get("harnessImages", {}).get("claude")
    with tarfile.open(
        os.environ.get("KAGENT_CHART", _CHART / "charts/kagent-1.0.1.tgz")
    ) as chart:
        member = chart.extractfile("kagent/files/builtin-harness-images.json")
        builtin = json.load(member)["claude"]
    deployed = override or builtin
    module = _MODULE.read_text()
    pull = re.search(r'oci\.pull\(\s*name = "claude_harness",(.*?)\n\)', module, re.S)
    assert pull, "MODULE.bazel has no claude_harness pull"
    image = re.search(r'image = "([^"]+)"', pull.group(1)).group(1)
    digest = re.search(r'digest = "([^"]+)"', pull.group(1)).group(1)
    assert deployed == f"{image}@{digest}"


def test_base_digest_matches_the_deployed_codex_harness() -> None:
    values = yaml.safe_load(_VALUES.read_text())
    deployed = values["kagent"]["config"]["harnessImages"]["codex"]
    module = _MODULE.read_text()
    pull = re.search(r'oci\.pull\(\s*name = "codex_harness",(.*?)\n\)', module, re.S)
    assert pull, "MODULE.bazel has no codex_harness pull"
    image = re.search(r'image = "([^"]+)"', pull.group(1)).group(1)
    digest = re.search(r'digest = "([^"]+)"', pull.group(1)).group(1)
    assert deployed == f"{image}@{digest}"
