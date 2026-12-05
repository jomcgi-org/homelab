"""Pin the human gate's rendered config (HOME-1769).

The deploy values and the chart templates get normal review. This test
renders them as Argo CD does and compares the config that sets the gate
with gate_config.json, which REVIEW.md "Joe decides" gates. A change that
reaches the gate, by any template or values trick, fails here until the
gated file changes with it.

Regenerate: python3 projects/factory/chart/gate/gate_config_test.py --update
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import yaml

_HERE = Path(__file__).resolve().parent
_ROOT = _HERE.parents[3]
_CHART = Path(os.environ.get("FACTORY_CHART", _HERE.parent / "Chart.yaml")).parent
_DEPLOY = Path(
    os.environ.get("DEPLOY_VALUES", _ROOT / "projects/factory/deploy/values.yaml")
)
_GOLDEN = Path(os.environ.get("GATE_CONFIG", _HERE / "gate_config.json"))
_HELM = os.environ.get("HELM_BIN", "helm")

# Binding fields that choose an agent, a model or a runtime, not the gate.
# Every other field, including a new one, is pinned.
_REVIEWER_ROUTINE = {"kagentAgent", "kagentNamespace", "runtime"}
_CONNECTOR_ROUTINE = {
    "agents",
    "arms",
    "kagentAgent",
    "kagentNamespace",
    "maxRebaseRounds",
    "maxReviewRounds",
    "runtime",
}


def _configs() -> dict[str, dict]:
    result = subprocess.run(
        [_HELM, "template", "factory", str(_CHART), "-n", "kagent", "-f", str(_DEPLOY)],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode:
        raise RuntimeError(result.stderr)
    out = result.stdout
    configs = {}
    for doc in yaml.safe_load_all(out):
        if not doc or doc.get("kind") != "ConfigMap":
            continue
        data = doc.get("data") or {}
        if "config.yaml" in data:
            name = doc["metadata"]["name"]
            assert name not in configs, f"two ConfigMaps named {name}"
            configs[name] = yaml.safe_load(data["config.yaml"])
    return configs


def _bindings(bindings: list[dict], routine: set[str]) -> list[dict]:
    return [{k: v for k, v in sorted(b.items()) if k not in routine} for b in bindings]


def gate_config() -> dict:
    c = _configs()
    reviewer = c["factory-reviewer"]
    connector = c["factory-connector"]
    return {
        "reviewer": {
            "appId": reviewer.get("appId"),
            "checkName": reviewer.get("checkName"),
            "ruleIds": reviewer.get("ruleIds"),
            "bindings": _bindings(reviewer["bindings"], _REVIEWER_ROUTINE),
        },
        "connector": {"bindings": _bindings(connector["bindings"], _CONNECTOR_ROUTINE)},
        "broker": {"github": c["factory-broker"].get("github")},
        "reviewBroker": {
            "githubReview": c["factory-review-broker"].get("githubReview")
        },
    }


def _text(config: dict) -> str:
    return json.dumps(config, indent=2, sort_keys=True) + "\n"


def test_gate_config_matches_the_gated_record():
    # Compare values, not text: the repository formatter rewraps the JSON.
    want = json.loads(_GOLDEN.read_text())
    got = json.loads(_text(gate_config()))
    assert got == want, (
        "The rendered human gate config changed. If the change is intended, "
        "regenerate gate_config.json (see the module docstring); that file "
        "needs Joe's approval.\n" + _text(got)
    )


if __name__ == "__main__" and sys.argv[1:] == ["--update"]:
    _GOLDEN.write_text(_text(gate_config()))
