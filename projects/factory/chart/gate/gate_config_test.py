"""Pin the human gate's rendered config (HOME-1769).

The deploy values and the chart templates get normal review. This test
renders them as Argo CD does and compares the config that sets the gate
with gate_config.json, which REVIEW.md "Joe decides" gates. A change that
reaches the gate, by any template or values trick, fails here until the
gated file changes with it.

For review-apply, the record pins the gate and verdict policy and the
credentials. Each field of its config is classified below, and a field that is
not classified fails the test.

Regenerate: python3 projects/factory/chart/gate/gate_config_test.py --update
"""

from __future__ import annotations

import json
import os
import re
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

# review-apply fields that set the gate or a verdict.
_REVIEW_APPLY_POLICY = {
    "authorApproved",
    "generatedPaths",
    "humanApprovers",
    "humanGateLabels",
    "humanGatePaths",
    "maxDiffFiles",
    "maxDiffLines",
    "requiredCheckAppId",
    "requiredChecks",
    "reviewAppId",
    "reviewAuthors",
    "reviewBaseBranches",
    "reviewCheckName",
    "reviewShadowMode",
    "semgrepAppId",
    "semgrepCheckName",
    "skipLabels",
    "trustedCommenters",
}

# review-apply fields that name a credential, trust root or verdict endpoint.
_REVIEW_APPLY_CREDENTIALS = {
    "artifactsTokenFile",
    "artifactsUrl",
    "brokerTokenFile",
    "brokerUrl",
    "githubApiBaseUrl",
    "modelVerifierUrl",
    "reviewBrokerTokenFile",
    "reviewBrokerUrl",
    "temporalTlsCa",
    "temporalTlsCert",
    "temporalTlsKey",
}

# review-apply fields that get normal review: plumbing, the agent and the model.
_REVIEW_APPLY_UNGATED = {
    "buildId",
    "itsaplanUrl",
    "metricsAddr",
    "namespace",
    # It only starts a turn earlier. The verdict still reads requiredChecks.
    "reviewCandidateCIEnabled",
    "reviewFullCheckout",
    "reviewQuotaPauseEnabled",
    "reviewResidentEnabled",
    "reviewResidentPool",
    "reviewResidentTemplate",
    "reviewerAtespace",
    "reviewerCli",
    "reviewerModel",
    "reviewerPool",
    "reviewerTemplate",
    "role",
    "taskQueue",
    "temporalAddress",
    "temporalServerName",
    "useBuildIdForVersioning",
}

# A name like these is pinned without a classification. "checkout" is no check.
_GATED_NAME = re.compile(
    r"tokenfile|keyfile|secret|tls|cert|gate|approver|approved|commenter"
    r"|check(?!out)|shadow|semgrep",
    re.IGNORECASE,
)


_CONFIG_ENV: dict[str, dict] = {}
_CONFIG_KEYS: dict[str, list[str]] = {}


def _configs() -> dict[str, dict]:
    result = subprocess.run(
        [
            _HELM,
            "template",
            "factory",
            str(_CHART),
            "-n",
            "factory",
            "-f",
            str(_DEPLOY),
        ],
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
                for arg in c.get("args") or []:
                    if not isinstance(arg, str) or not arg.startswith("--config="):
                        continue
                    value = arg.removeprefix("--config=")
                    mount = mounts.get(str(Path(value).parent), {})
                    _CONFIG_ENV.setdefault(doc["metadata"]["name"], {})["--config"] = {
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


def _pinned_review_apply(config: dict) -> dict:
    """Give the gated fields, and fail on a field that nobody classified."""
    pinned = {
        k: v
        for k, v in sorted(config.items())
        if k in _REVIEW_APPLY_POLICY | _REVIEW_APPLY_CREDENTIALS
        or _GATED_NAME.search(k)
    }
    unknown = sorted(set(config) - set(pinned) - _REVIEW_APPLY_UNGATED)
    assert not unknown, (
        f"review-apply-config has fields that are not classified: {unknown}. "
        "Add each one to the policy, credential or ungated set in "
        "gate_config_test.py; that file needs Joe's approval."
    )
    return pinned


def gate_config() -> dict:
    c = _configs()
    env_services = (
        "review-apply",
        "factory-broker",
        "factory-review-broker",
    )
    key_services = (
        "review-apply-config",
        "factory-broker",
        "factory-review-broker",
    )
    return {
        "configEnv": {k: _CONFIG_ENV.get(k) for k in env_services},
        "configKeys": {k: _CONFIG_KEYS.get(k) for k in key_services},
        "reviewApply": _pinned_review_apply(c["review-apply-config"]),
        "broker": {"github": c["factory-broker"].get("github")},
        "reviewBroker": {
            "githubReview": c["factory-review-broker"].get("githubReview")
        },
    }


def _text(config: dict) -> str:
    return json.dumps(config, indent=2, sort_keys=True) + "\n"


def test_renders_the_deployed_values_file():
    # Argo CD reads projects/factory/deploy/values.yaml. A BUILD edit that
    # points the label at another file must not satisfy the pin.
    assert _DEPLOY.as_posix().endswith("projects/factory/deploy/values.yaml"), _DEPLOY
    assert _DEPLOY.name == "values.yaml" and _DEPLOY.is_file()


def test_gate_config_matches_the_gated_record():
    # Compare values, not text: the repository formatter rewraps the JSON.
    want = json.loads(_GOLDEN.read_text())
    got = json.loads(_text(gate_config()))
    assert got == want, (
        "The rendered human gate config changed. If the change is intended, "
        "regenerate gate_config.json (see the module docstring); that file "
        "needs Joe's approval.\n" + _text(got)
    )


def test_an_unclassified_review_apply_field_fails():
    for field in ("mergeWithoutReview", "humanapproval", "newUrl"):
        error = ""
        try:
            _pinned_review_apply({"humanApprovers": ["jomcgi"], field: True})
        except AssertionError as e:
            error = str(e)
        assert f"'{field}'" in error, f"{field} passed without a classification"


def test_gate_and_credential_fields_are_always_pinned():
    known = _REVIEW_APPLY_POLICY | _REVIEW_APPLY_CREDENTIALS
    future = {
        "githubPrivateKeyFile",
        "newTokenFile",
        "webhookSecretName",
        "tlsMinVersion",
        "brokerCertPath",
        "gateMode",
        "extraApprovers",
        "autoApproved",
        "commenterTeams",
        "optionalChecks",
        "shadowRepos",
        "semgrepAuthor",
    }
    config = {k: "x" for k in known | future}
    assert _pinned_review_apply(config) == config

    # The deployed config has each known field, so none can go without a record.
    deployed = _configs()["review-apply-config"]
    assert known <= set(deployed)
    record = json.loads(_GOLDEN.read_text())["reviewApply"]
    assert {k: deployed[k] for k in known} == {k: record[k] for k in known}


def test_plumbing_fields_are_not_in_the_record():
    plumbing = {k: "x" for k in _REVIEW_APPLY_UNGATED}
    assert _pinned_review_apply(plumbing) == {}
    record = json.loads(_GOLDEN.read_text())["reviewApply"]
    assert not _REVIEW_APPLY_UNGATED & set(record)


if __name__ == "__main__" and sys.argv[1:] == ["--update"]:
    _GOLDEN.write_text(_text(gate_config()))
