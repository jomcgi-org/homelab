"""Pin the human gate's rendered config (HOME-1769).

The deploy values and the chart templates get normal review. This test
renders them as Argo CD does and compares the config that sets the gate
with gate_config.json, which REVIEW.md "Joe decides" gates. A change that
reaches the gate, by any template or values trick, fails here until the
gated file changes with it.

The bundle and the active Git overlay are separate Bazel inputs. Until
the Application stops reading the Git overlay deploy/values.yaml, both
files must render the pinned config (HOME-1575).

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
_BUNDLED = Path(
    os.environ.get(
        "BUNDLED_VALUES", _ROOT / "projects/factory/chart/values-homelab.yaml"
    )
)
_GIT_VALUES = Path(
    os.environ.get("GIT_VALUES", _ROOT / "projects/factory/deploy/values.yaml")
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


_CONFIG_ENV: dict[str, dict] = {}
_CONFIG_KEYS: dict[str, list[str]] = {}


def _configs(values: Path) -> dict[str, dict]:
    _CONFIG_ENV.clear()
    _CONFIG_KEYS.clear()
    result = subprocess.run(
        [_HELM, "template", "factory", str(_CHART), "-n", "kagent", "-f", str(values)],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode:
        raise RuntimeError(result.stderr)
    out = result.stdout
    configs = {}
    for doc in yaml.safe_load_all(out):
        if not doc:
            continue
        if doc.get("kind") == "Deployment":
            # Pin where each service reads its config, so an ungated template
            # cannot point it at another file or key.
            pod = doc["spec"]["template"]["spec"]
            volumes = {v["name"]: v for v in pod.get("volumes") or []}
            for c in pod.get("containers", []):
                mounts = {m["mountPath"]: m for m in c.get("volumeMounts") or []}
                for e in c.get("env") or []:
                    if "CONFIG" not in e["name"]:
                        continue
                    value = e.get("value", e.get("valueFrom"))
                    mount = mounts.get(str(Path(str(value)).parent), {})
                    _CONFIG_ENV.setdefault(doc["metadata"]["name"], {})[e["name"]] = {
                        "value": value,
                        "mount": {k: mount.get(k) for k in ("subPath", "subPathExpr")},
                        "volume": volumes.get(mount.get("name"), {}),
                    }
            continue
        if doc.get("kind") != "ConfigMap":
            continue
        data = doc.get("data") or {}
        if "config.yaml" in data:
            name = doc["metadata"]["name"]
            assert name not in configs, f"two ConfigMaps named {name}"
            configs[name] = yaml.safe_load(data["config.yaml"])
            _CONFIG_KEYS[name] = sorted(data)
    return configs


def _bindings(bindings: list[dict], routine: set[str]) -> list[dict]:
    return [{k: v for k, v in sorted(b.items()) if k not in routine} for b in bindings]


def gate_config(values: Path = _BUNDLED) -> dict:
    c = _configs(values)
    reviewer = c["factory-reviewer"]
    connector = c["factory-connector"]
    services = (
        "factory-reviewer",
        "factory-connector",
        "factory-broker",
        "factory-review-broker",
    )
    return {
        "configEnv": {k: _CONFIG_ENV.get(k) for k in services},
        "configKeys": {k: _CONFIG_KEYS.get(k) for k in services},
        "reviewer": {
            "appId": reviewer.get("appId"),
            "checkName": reviewer.get("checkName"),
            "ruleIds": reviewer.get("ruleIds"),
            # The goal check's trust in the Arbiter's relax rulings.
            "holdRulings": reviewer.get("holdRulings"),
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


def test_renders_the_deployed_values_file():
    # The chart bundles projects/factory/chart/values-homelab.yaml, and Argo CD
    # reads projects/factory/deploy/values.yaml until the sources switch. A
    # BUILD edit that points a label at another file must not satisfy the pin.
    assert _BUNDLED.as_posix().endswith("projects/factory/chart/values-homelab.yaml"), (
        _BUNDLED
    )
    assert _BUNDLED.name == "values-homelab.yaml" and _BUNDLED.is_file()
    assert _GIT_VALUES.as_posix().endswith("projects/factory/deploy/values.yaml"), (
        _GIT_VALUES
    )
    assert _GIT_VALUES.name == "values.yaml" and _GIT_VALUES.is_file()


def test_gate_config_matches_the_gated_record():
    # Compare values, not text: the repository formatter rewraps the JSON.
    want = json.loads(_GOLDEN.read_text())
    for values in (_BUNDLED, _GIT_VALUES):
        got = json.loads(_text(gate_config(values)))
        assert got == want, (
            f"The human gate config rendered from {values} changed. If the "
            "change is intended, regenerate gate_config.json (see the module "
            "docstring); that file needs Joe's approval.\n" + _text(got)
        )


def test_update_rejects_divergent_git_gate(tmp_path):
    overlay = tmp_path / "git-values.yaml"
    values = yaml.safe_load(_GIT_VALUES.read_text())
    values["reviewer"]["checkName"] = "divergent-review-check"
    overlay.write_text(yaml.safe_dump(values))
    record = tmp_path / "gate_config.json"

    result = subprocess.run(
        [sys.executable, __file__, "--update"],
        env={
            **os.environ,
            "PYTHONPATH": os.pathsep.join(sys.path),
            "GIT_VALUES": str(overlay),
            "GATE_CONFIG": str(record),
        },
        capture_output=True,
        text=True,
    )

    assert json.loads(record.read_text()) == json.loads(_GOLDEN.read_text())
    assert result.returncode != 0
    assert f"The human gate config rendered from {overlay} changed" in result.stderr


if __name__ == "__main__" and sys.argv[1:] == ["--update"]:
    _GOLDEN.write_text(_text(gate_config()))
    test_gate_config_matches_the_gated_record()
