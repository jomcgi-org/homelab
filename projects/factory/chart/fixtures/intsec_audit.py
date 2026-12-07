"""Helm input configurations for the intsec audit assertions."""

import json
import yaml

_NS = "factory-intsec"
_IMAGE = "ghcr.io/jomcgi/homelab/projects/factory/harness/claude@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"


def expand(deploy, args, kwargs, chart):
    if "allowlist" in kwargs:
        models = dict(deploy["broker"]["claude"]["modelAllowlist"])
        models.pop("actor/factory-intsec/session-*", None)
        kwargs = {**kwargs, "allowlist": {**models, **kwargs["allowlist"]}}
    return args, kwargs


def command(
    chart, values, work, *sets: str, enabled: bool = True, allowlist: dict | None = None
) -> list[str]:
    def _watched() -> list[str]:
        deploy = yaml.safe_load(values.read_text())
        namespaces = deploy["kagent"]["rbac"]["namespaces"]
        return namespaces if _NS in namespaces else namespaces + [_NS]

    args = [
        "template",
        "factory",
        str(chart),
        "-n",
        "kagent",
        "-f",
        str(values),
    ]
    # These tests cover the audit alone; intsec_triage_test.py covers the triage.
    args += ["--set", "intsecTriage.enabled=false"]
    # The deploy values turn the Workers AI route on (HOME-1458); these tests
    # start from the chart's default. --set-json, so a test's --set replaces it.
    args += ["--set-json", "intsecAudit.workersAI=false"]
    if not enabled:
        args += ["--set", "intsecAudit.enabled=false"]
    if enabled:
        deploy = yaml.safe_load(values.read_text())
        models = dict(deploy["broker"]["claude"]["modelAllowlist"])
        models[_SUBJECT] = ["claude-mythos-5-2"]
        if allowlist is not None:
            models = allowlist
        args += [
            "--set",
            "intsecAudit.enabled=true",
            "--set",
            f"intsecAudit.harnessImage={_IMAGE}",
            "--set-json",
            f"kagent.rbac.namespaces={json.dumps(_watched())}",
            "--set-json",
            f"broker.claude.modelAllowlist={json.dumps(models)}",
        ]
    for s in sets:
        args += ["--set", s]
    return args
