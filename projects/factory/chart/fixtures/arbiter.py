"""Helm input configurations for the arbiter assertions."""

import json
import yaml

_NS = "factory-arbiter"
_FABLE_NS = "factory-fable"
_MODEL = "claude-opus-5-5"
_IMAGE = "ghcr.io/jomcgi-org/kagent/claude-harness@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"
_FABLE_SUBJECT = f"actor/{_FABLE_NS}/session-*"


def expand(deploy, args, kwargs, chart):
    if "allowlist" in kwargs:
        models = dict(deploy["broker"]["claude"]["modelAllowlist"])
        models.pop("actor/factory-arbiter/session-*", None)
        models.pop("actor/factory-fable/session-*", None)
        kwargs = {**kwargs, "allowlist": {**models, **kwargs["allowlist"]}}
    return args, kwargs


def command(
    chart,
    values,
    work,
    *sets: str,
    enabled: bool = True,
    model: str = _MODEL,
    watch: bool = True,
    allowlist: dict | None = None,
) -> list[str]:
    deploy = yaml.safe_load(values.read_text())

    def _base() -> dict:
        """The deploy allowlist without the Fable and Arbiter entries."""
        models = dict(deploy["broker"]["claude"]["modelAllowlist"])
        models.pop(_SUBJECT, None)
        models.pop(_FABLE_SUBJECT, None)
        return models

    args = [
        "template",
        "factory",
        str(chart),
        "-n",
        "kagent",
        "-f",
        str(values),
    ]
    # These tests cover the Arbiter alone; fable_test.py renders both, and
    # the deploy values' fable schedule and its planner Agent entry.
    schedules = [
        s for s in deploy["connector"]["plannerSchedules"] if not s.get("agent")
    ]
    args += ["--set", "fable.enabled=false", "--set", "connector.plannerAgents=null"]
    args += ["--set-json", f"connector.plannerSchedules={json.dumps(schedules)}"]
    args += ["--set", f"arbiter.enabled={json.dumps(enabled)}"]
    # The deploy values turn on the Arbiter's Workers AI route and the
    # reviewer's arbiter block (HOME-1445). Each test sets its own.
    args += ["--set", "arbiter.workersAI=false", "--set-json", "reviewer.arbiter={}"]
    watched = [n for n in deploy["kagent"]["rbac"]["namespaces"] if n != _NS]
    if not enabled:
        # Off, the deploy values' watch and model entry go too.
        args += [
            "--set-json",
            f"kagent.rbac.namespaces={json.dumps(watched)}",
            "--set-json",
            f"broker.claude.modelAllowlist={json.dumps(_base())}",
        ]
    if enabled:
        models = _base()
        models[_SUBJECT] = [model]
        if allowlist is not None:
            models = allowlist
        if watch:
            watched.append(_NS)
        args += [
            "--set",
            f"arbiter.harnessImage={_IMAGE}",
            "--set",
            f"arbiter.model={model}",
            "--set-json",
            f"kagent.rbac.namespaces={json.dumps(sorted(set(watched)))}",
            "--set-json",
            f"broker.claude.modelAllowlist={json.dumps(models)}",
        ]
    for s in sets:
        args += ["--set", s]
    return args
