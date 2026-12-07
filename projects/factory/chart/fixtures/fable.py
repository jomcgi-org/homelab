"""Helm input configurations for the fable assertions."""

import json
import yaml

_NS = "factory-fable"
_ARBITER_NS = "factory-arbiter"
_MODEL = "claude-fable-5-2"
_ARBITER_MODEL = "claude-opus-5-5"
_IMAGE = "ghcr.io/jomcgi-org/kagent/claude-harness@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"
_ARBITER_SUBJECT = f"actor/{_ARBITER_NS}/session-*"


def expand(deploy, args, kwargs, chart):
    if "allowlist" in kwargs:
        models = dict(deploy["broker"]["claude"]["modelAllowlist"])
        models.pop("actor/factory-fable/session-*", None)
        models.pop("actor/factory-arbiter/session-*", None)
        kwargs = {**kwargs, "allowlist": {**models, **kwargs["allowlist"]}}
    return args, kwargs


def command(
    chart,
    values,
    work,
    *sets: str,
    enabled: bool = True,
    arbiter: bool = False,
    watch: bool = True,
    allowlist: dict | None = None,
) -> list[str]:
    deploy = yaml.safe_load(values.read_text())

    def _base() -> dict:
        """The deploy allowlist without the Fable and Arbiter entries."""
        models = dict(deploy["broker"]["claude"]["modelAllowlist"])
        models.pop(_SUBJECT, None)
        models.pop(_ARBITER_SUBJECT, None)
        return models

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
        "fable.workersAI=false",
    ]
    args += ["--set", f"fable.enabled={json.dumps(enabled)}"]
    args += ["--set", f"arbiter.enabled={json.dumps(arbiter)}"]
    # arbiter_test.py renders the deploy values' Arbiter (HOME-1445): its
    # Workers AI route and the reviewer's arbiter block.
    args += ["--set", "arbiter.workersAI=false", "--set-json", "reviewer.arbiter={}"]
    if not enabled:
        # Off, the deploy values' fable schedule, its planner Agent entry,
        # watch and model entry go too: the entry needs the Agent.
        schedules = [
            s for s in deploy["connector"]["plannerSchedules"] if not s.get("agent")
        ]
        unwatched = [
            n
            for n in deploy["kagent"]["rbac"]["namespaces"]
            if n not in (_NS, _ARBITER_NS)
        ]
        args += ["--set-json", "connector.plannerAgents=null"]
        args += ["--set-json", f"connector.plannerSchedules={json.dumps(schedules)}"]
        args += ["--set-json", f"kagent.rbac.namespaces={json.dumps(unwatched)}"]
        args += ["--set-json", f"broker.claude.modelAllowlist={json.dumps(_base())}"]
    if enabled or arbiter:
        models = _base()
        watched = [
            n
            for n in deploy["kagent"]["rbac"]["namespaces"]
            if n not in (_NS, _ARBITER_NS)
        ]
        if enabled:
            models[_SUBJECT] = [_MODEL]
            if watch:
                watched.append(_NS)
            args += ["--set", f"fable.harnessImage={_IMAGE}"]
        if arbiter:
            models[_ARBITER_SUBJECT] = [_ARBITER_MODEL]
            watched.append(_ARBITER_NS)
            args += ["--set", f"arbiter.harnessImage={_IMAGE}"]
        if allowlist is not None:
            models = allowlist
        args += [
            "--set-json",
            f"kagent.rbac.namespaces={json.dumps(sorted(set(watched)))}",
            "--set-json",
            f"broker.claude.modelAllowlist={json.dumps(models)}",
        ]
    for s in sets:
        args += ["--set", s]
    return args
