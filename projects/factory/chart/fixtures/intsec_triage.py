"""Helm input configurations for the intsec triage assertions."""

import json
import yaml

_NS = "factory-intsec"
_IMAGE = "ghcr.io/jomcgi/homelab/projects/factory/harness/claude@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"


def command(
    chart, values, work, *sets: str, triage: bool = True, audit: bool = True
) -> list[str]:
    deploy = yaml.safe_load(values.read_text())
    args = [
        "template",
        "factory",
        str(chart),
        "-n",
        "kagent",
        "-f",
        str(values),
        # The deploy values turn the Workers AI route on (HOME-1458); these
        # tests start from the chart's default. --set-json, so a test's
        # --set replaces it.
        "--set-json",
        "intsecAudit.workersAI=false",
    ]
    if not audit:
        args += ["--set", "intsecAudit.enabled=false"]
    if audit:
        models = dict(deploy["broker"]["claude"]["modelAllowlist"])
        models[_SUBJECT] = ["claude-mythos-5-2"]
        args += [
            "--set",
            "intsecAudit.enabled=true",
            "--set",
            f"intsecAudit.harnessImage={_IMAGE}",
            "--set-json",
            "kagent.rbac.namespaces="
            + json.dumps(deploy["kagent"]["rbac"]["namespaces"] + [_NS]),
            "--set-json",
            f"broker.claude.modelAllowlist={json.dumps(models)}",
        ]
    # The deploy values turn the triage on; triage=False turns it off.
    args += ["--set", f"intsecTriage.enabled={'true' if triage else 'false'}"]
    for s in sets:
        args += ["--set", s]
    return args
