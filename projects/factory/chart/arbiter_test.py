"""The Arbiter (HOME-1445): its Agent, model entry and egress.

Off by default in the chart. The deploy values turn it on in observe mode,
and the last tests render them as they are. The other tests set each
Arbiter value themselves and check that the chart gives it its own Agent at
the highest effort, a model that is not Fable's through the broker relay,
egress to the broker and the public repository only, and no credential, job
or write authority.
"""

from __future__ import annotations

import json
import os
import subprocess
from pathlib import Path
from typing import Any

import yaml

from projects.factory.chart.render_helper import render as render_chart

_CHART = Path(__file__).resolve().parent
_DEPLOY = Path(os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy/values.yaml"))
_NS = "factory-arbiter"
_FABLE_NS = "factory-fable"
_MODEL = "claude-opus-5-5"
_FABLE_MODEL = "claude-fable-5-2"
_IMAGE = "ghcr.io/jomcgi-org/kagent/claude-harness@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"
_FABLE_SUBJECT = f"actor/{_FABLE_NS}/session-*"


def _deploy() -> dict:
    return yaml.safe_load(_DEPLOY.read_text())


def _base() -> dict:
    """The deploy allowlist without the Fable and Arbiter entries."""
    models = dict(_deploy()["broker"]["claude"]["modelAllowlist"])
    models.pop(_SUBJECT, None)
    models.pop(_FABLE_SUBJECT, None)
    return models


def _helm_args(
    *sets: str,
    enabled: bool = True,
    model: str = _MODEL,
    watch: bool = True,
    allowlist: dict | None = None,
) -> list[str]:
    args = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "-n",
        "kagent",
        "-f",
        str(_DEPLOY),
        "--set",
        "paused=false",
    ]
    # These tests cover the Arbiter alone; fable_test.py renders both, and
    # the deploy values' fable schedule and its planner Agent entry.
    schedules = [
        s for s in _deploy()["connector"]["plannerSchedules"] if not s.get("agent")
    ]
    args += ["--set", "fable.enabled=false", "--set", "connector.plannerAgents=null"]
    args += ["--set-json", f"connector.plannerSchedules={json.dumps(schedules)}"]
    args += ["--set", f"arbiter.enabled={json.dumps(enabled)}"]
    # The deploy values turn on the Arbiter's Workers AI route and the
    # reviewer's arbiter block (HOME-1445). Each test sets its own.
    args += [
        "--set",
        "arbiter.workersAI=false",
        "--set",
        "reviewer.enabled=true",
        "--set-json",
        "reviewer.arbiter={}",
    ]
    args += ["--set", "factoryRun.enabled=false"]
    watched = [n for n in _deploy()["kagent"]["rbac"]["namespaces"] if n != _NS]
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


def _helm(*sets: str, **kw):
    return subprocess.run(_helm_args(*sets, **kw), capture_output=True, text=True)


def _render(*sets: str, **kw) -> list[dict[str, Any]]:
    return render_chart(_helm_args(*sets, **kw))


def _one(docs, kind: str, name: str, namespace: str | None = None) -> dict:
    found = [
        d
        for d in docs
        if d["kind"] == kind
        and d["metadata"]["name"] == name
        and (namespace is None or d["metadata"].get("namespace") == namespace)
    ]
    assert len(found) == 1, (kind, name, namespace, len(found))
    return found[0]


def _fails(*sets: str, match: str, **kw) -> None:
    out = _helm(*sets, **kw)
    assert out.returncode != 0
    assert match in out.stderr, out.stderr


def _ours(docs) -> list[tuple[str, str]]:
    """The chart's own objects in the namespace, without kagent's Roles."""
    return sorted(
        (d["kind"], d["metadata"]["name"])
        for d in docs
        if d["metadata"].get("namespace") == _NS
        and not d["metadata"]["name"].startswith("kagent-")
    )


def test_off_by_default_renders_nothing():
    chart = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert chart["arbiter"]["enabled"] is False
    assert chart["arbiter"]["workersAI"] is False
    assert chart["arbiter"]["model"] == _MODEL
    assert chart["arbiter"]["effort"] == "xhigh"
    assert chart["arbiter"]["model"] != chart["fable"]["model"]
    off = _helm(enabled=False)
    assert off.returncode == 0, off.stderr
    assert _NS not in off.stdout


def test_enabled_renders_one_agent_at_the_highest_effort_and_nothing_else():
    docs = _render()
    assert (
        _one(docs, "Namespace", _NS)["metadata"]["labels"][
            "factory.jomcgi.dev/substrate-workers"
        ]
        == "true"
    )
    assert _ours(docs) == [
        ("Agent", "arbiter"),
        ("CiliumNetworkPolicy", "substrate-workers"),
        ("EgressPolicy", "arbiter-sources"),
        ("Harness", "claude"),
        ("ModelConfig", "arbiter"),
        ("ServiceAccount", "arbiter-worker"),
        ("WorkerPool", "arbiter"),
    ]
    agent = _one(docs, "Agent", "arbiter", _NS)["spec"]
    assert agent["harnessRef"] == {"name": "claude"}
    assert agent["template"]["inline"]["modelConfig"] == {"name": "arbiter"}
    assert "tools" not in agent["template"]["inline"]
    harness = _one(docs, "Harness", "claude", _NS)["spec"]
    assert harness["workload"] == {"image": _IMAGE}
    env = {e["name"]: e["value"] for e in harness["env"]}
    assert env == {
        "CLAUDE_CODE_EFFORT_LEVEL": "xhigh",
        "GIT_TERMINAL_PROMPT": "0",
        "GIT_CONFIG_COUNT": "1",
        "GIT_CONFIG_KEY_0": "credential.helper",
        "GIT_CONFIG_VALUE_0": "",
    }
    model = _one(docs, "ModelConfig", "arbiter", _NS)["spec"]
    assert model["provider"] == "Anthropic"
    assert model["model"] == _MODEL
    assert model["anthropic"]["baseUrl"].startswith(
        "http://factory-broker.factory.svc."
    )
    assert model["actorJwt"] == {"audiences": ["factory-broker"]}
    broker = _one(docs, "ConfigMap", "factory-broker", "factory")
    config = yaml.safe_load(broker["data"]["config.yaml"])
    assert _NS in config["actorJwt"]["allowedAtespaces"]
    assert _FABLE_NS not in config["actorJwt"]["allowedAtespaces"]
    assert config["claude"]["modelAllowlist"][_SUBJECT] == [_MODEL]


def test_the_arbiter_has_no_credential_and_no_write_path():
    docs = _render()
    agent = _one(docs, "Agent", "arbiter", _NS)
    assert agent["spec"]["egressPolicyRefs"] == [{"name": "arbiter-sources"}]
    # No credential on the one origin: the public repository, read-only.
    policy = _one(docs, "EgressPolicy", "arbiter-sources", _NS)
    assert policy["spec"]["destinations"] == [{"origin": "https://github.com"}]
    ours = [d for d in docs if d["metadata"].get("namespace") == _NS]
    assert not [
        d for d in ours if d["kind"] in ("Secret", "OnePasswordItem", "RemoteMCPServer")
    ]
    assert "github-git" not in json.dumps(ours)
    sa = _one(docs, "ServiceAccount", "arbiter-worker", _NS)
    assert sa["automountServiceAccountToken"] is False
    # Outside its namespace, only kagent's watch, the broker's relay config
    # and the connector's hold ruling caller name it: no broker binding mints
    # it a token, and the reviewer and the review broker do not know it.
    named = sorted(
        (d["kind"], d["metadata"]["name"])
        for d in docs
        if d["metadata"].get("namespace") != _NS
        and d["kind"] != "Namespace"
        and _NS in json.dumps(d)
    )
    assert named == [
        ("ConfigMap", "factory-broker"),
        ("ConfigMap", "factory-connector"),
        ("ConfigMap", "kagent-controller"),
    ], named
    connector = _connector_config(docs)
    assert sorted(k for k, v in _walk(connector) if v == _NS) == [
        "holdArbiter.kagentNamespace"
    ]
    broker = _one(docs, "ConfigMap", "factory-broker", "factory")
    config = yaml.safe_load(broker["data"]["config.yaml"])
    assert sorted(k for k, v in _walk(config) if v == _NS) == [
        "actorJwt.allowedAtespaces"
    ]


def _walk(node, path: str = ""):
    """Each (dotted path, scalar) in a config; a list keeps its key's path."""
    if isinstance(node, dict):
        for k, v in node.items():
            yield from _walk(v, f"{path}.{k}" if path else str(k))
    elif isinstance(node, list):
        for v in node:
            yield from _walk(v, path)
    else:
        yield path, node


def test_the_arbiter_never_judges_with_fables_model():
    _fails(match="arbiter.model must differ from fable.model", model=_FABLE_MODEL)
    # The check reads fable.model whether or not Fable is on.
    _fails(
        "fable.model=claude-opus-5-5",
        match="arbiter.model must differ from fable.model",
    )
    _render("fable.model=claude-sonnet-5-5")


def test_the_arbiter_actor_lists_only_its_model():
    base = _base()
    _fails(match=f"arbiter: add {_SUBJECT}", allowlist=base)
    _fails(
        match=f"{_SUBJECT} must list only {_MODEL}",
        allowlist={**base, _SUBJECT: [_MODEL, "claude-sonnet-5-5"]},
    )
    _fails(
        match=f"{_SUBJECT} must list only {_MODEL}",
        allowlist={**base, _SUBJECT: [_FABLE_MODEL]},
    )


def test_render_refuses_unsafe_values():
    # Empty passes the schema pattern, so the template guard refuses it.
    _fails("arbiter.harnessImage=", match="arbiter.harnessImage: set a digest-pinned")
    _fails("arbiter.harnessImage=ghcr.io/x/claude:latest", match="arbiter.harnessImage")
    _fails(match=f"arbiter: add namespace {_NS}", watch=False)
    out = _helm("arbiter.effort=extreme")
    assert out.returncode != 0
    assert "arbiter.effort" in out.stderr or "effort" in out.stderr, out.stderr
    out = _helm("arbiter.namespace=x")
    assert out.returncode != 0
    assert "additional propert" in out.stderr.lower(), out.stderr


def test_the_arbiter_pool_holds_more_than_one_session():
    # One stuck session must not stop the other rulings or the Agent's
    # golden snapshot build (HOME-1445, 2026-12-05): three workers by
    # default, set by arbiter.worker.replicas.
    pool = _one(_render(), "WorkerPool", "arbiter", _NS)
    assert pool["spec"]["replicas"] == 3
    pool = _one(_render("arbiter.worker.replicas=2"), "WorkerPool", "arbiter", _NS)
    assert pool["spec"]["replicas"] == 2
    for bad in ("0", "6"):
        out = _helm(f"arbiter.worker.replicas={bad}")
        assert out.returncode != 0
        assert "replicas" in out.stderr, out.stderr


def test_workers_ai_opt_in_adds_one_destination_and_one_readable_secret():
    off = _render()
    assert not [
        d
        for d in off
        if d["metadata"].get("namespace") == _NS and "workers-ai" in yaml.safe_dump(d)
    ]
    docs = _render("arbiter.workersAI=true")
    agent = _one(docs, "Agent", "arbiter", _NS)
    assert agent["spec"]["egressPolicyRefs"] == [
        {"name": "arbiter-sources"},
        {"name": "workers-ai"},
    ]
    policies = [
        d
        for d in docs
        if d["kind"] == "EgressPolicy" and d["metadata"]["namespace"] == _NS
    ]
    destinations = [x for p in policies for x in p["spec"]["destinations"]]
    assert destinations == [
        {"origin": "https://github.com"},
        {
            "origin": "https://api.cloudflare.com",
            "authentication": {
                "header": "Authorization",
                "prefix": "Bearer ",
                "secretKeyRef": {"name": "factory-workers-ai", "key": "api-token"},
            },
        },
    ]
    item = _one(docs, "OnePasswordItem", "factory-workers-ai", _NS)
    assert item["metadata"]["labels"]["substrate.ate.dev/injectable"] == "true"
    role = _one(docs, "Role", "factory-arbiter-secret-reader", _NS)
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["factory-workers-ai"],
            "verbs": ["get"],
        }
    ]
    binding = _one(docs, "RoleBinding", "factory-arbiter-secret-reader", _NS)
    assert binding["roleRef"]["name"] == "factory-arbiter-secret-reader"
    assert binding["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "k8s-credential-provider",
            "namespace": "ate-system",
        }
    ]
    # FACT-1: only the item, the policy and the reader Role name the token's
    # Secret, so no pod spec holds it.
    was = [d for d in off if "factory-workers-ai" in yaml.safe_dump(d)]
    named = [d for d in docs if "factory-workers-ai" in yaml.safe_dump(d)]
    added = [d for d in named if d not in was]
    assert sorted((d["kind"], d["metadata"]["namespace"]) for d in added) == [
        ("EgressPolicy", _NS),
        ("OnePasswordItem", _NS),
        ("Role", _NS),
    ]


def test_an_exact_subject_key_cannot_widen_the_atespace():
    # The broker prefers an exact subject key to the session-* entry.
    exact = "actor/{}/session-x".format(_NS)
    for models in (["claude-sonnet-5-5"], [_MODEL, "claude-sonnet-5-5"], []):
        _fails(
            match=f"{exact} must list only {_MODEL}",
            allowlist={**_base(), _SUBJECT: [_MODEL], exact: models},
        )
    _render(allowlist={**_base(), _SUBJECT: [_MODEL], exact: [_MODEL]})


def _reviewer_config(docs) -> dict:
    reviewer = _one(docs, "ConfigMap", "factory-reviewer", "factory")
    return yaml.safe_load(reviewer["data"]["config.yaml"])


def test_the_reviewers_arbiter_block_reaches_its_config_exactly():
    # HOME-1459: reviewer.arbiter becomes the reviewer's `arbiter` config.
    assert "arbiter" not in _reviewer_config(_render())
    docs = _render(
        "reviewer.arbiter.enabled=true",
        f"reviewer.arbiter.kagentNamespace={_NS}",
        "reviewer.arbiter.kagentAgent=arbiter",
        "reviewer.arbiter.timeout=10m",
        "reviewer.arbiter.vetoWindow=24h",
        "reviewer.arbiter.overturnThreshold=2",
        "reviewer.arbiter.overturnWindow=10",
        "reviewer.arbiter.proposerLogins={fable-bot}",
        "reviewer.arbiter.proposerBranchPrefixes={factory/fable-}",
        "reviewer.arbiter.proposerIssueAuthors={homelab-planner}",
    )
    assert _reviewer_config(docs)["arbiter"] == {
        "enabled": True,
        "kagentNamespace": _NS,
        "kagentAgent": "arbiter",
        "timeout": "10m",
        "vetoWindow": "24h",
        "overturnThreshold": 2,
        "overturnWindow": 10,
        "proposerLogins": ["fable-bot"],
        "proposerBranchPrefixes": ["factory/fable-"],
        "proposerIssueAuthors": ["homelab-planner"],
    }
    _one(docs, "Agent", "arbiter", _NS)
    # The service defaults the keys that values leave out.
    docs = _render(
        "reviewer.arbiter.enabled=true",
        "reviewer.arbiter.proposerIssueAuthors={homelab-planner}",
    )
    assert _reviewer_config(docs)["arbiter"] == {
        "enabled": True,
        "proposerIssueAuthors": ["homelab-planner"],
    }


def test_an_enabled_reviewer_arbiter_needs_a_proposer_entry():
    # An arbiter that can identify no proposer would judge its own proposals.
    _fails("reviewer.arbiter.enabled=true", match="needs a proposerLogins")
    _fails(
        "reviewer.arbiter.enabled=true",
        "reviewer.arbiter.kagentAgent=arbiter",
        "reviewer.arbiter.overturnWindow=10",
        match="needs a proposerLogins",
    )


def _deploy_docs(*sets: str) -> list[dict[str, Any]]:
    """The deploy values as they are, with optional overrides."""
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "-n",
        "kagent",
        "-f",
        str(_DEPLOY),
    ]
    for s in sets:
        argv += ["--set", s]
    out = subprocess.run(argv, capture_output=True, text=True)
    assert out.returncode == 0, out.stderr
    return [d for d in yaml.safe_load_all(out.stdout) if d]


# The reviewer's arbiter keys (reviewer/config/config.go, Arbiter). None of
# them gives the answer an effect: there is no enforce switch, so a values
# change cannot leave observe mode.
_REVIEWER_KEYS = {
    "enabled",
    "kagentNamespace",
    "kagentAgent",
    "timeout",
    "vetoWindow",
    "overturnThreshold",
    "overturnWindow",
    "proposerLogins",
    "proposerBranchPrefixes",
    "proposerIssueAuthors",
}


def test_deploy_values_turn_the_arbiter_on_in_observe_mode():
    # HOME-1445: Joe asked for the Arbiter in observe mode on 2026-12-03.
    deploy = _deploy()
    values = deploy["arbiter"]
    # The model and the effort stay the chart's: Opus 5.5 at xhigh.
    assert values == {
        "enabled": True,
        "harnessImage": deploy["fable"]["harnessImage"],
        "workersAI": True,
    }
    assert _NS in deploy["kagent"]["rbac"]["namespaces"]
    docs = _deploy_docs()
    assert _ours(docs) == [
        ("Agent", "arbiter"),
        ("CiliumNetworkPolicy", "substrate-workers"),
        ("EgressPolicy", "arbiter-sources"),
        ("EgressPolicy", "workers-ai"),
        ("Harness", "claude"),
        ("ModelConfig", "arbiter"),
        ("OnePasswordItem", "factory-workers-ai"),
        ("RemoteMCPServer", "factory-run"),
        ("Role", "factory-arbiter-secret-reader"),
        ("RoleBinding", "factory-arbiter-secret-reader"),
        ("ServiceAccount", "arbiter-worker"),
        ("WorkerPool", "arbiter"),
    ]
    # The `workers-ai` grant: the Agent lists the policy beside the public
    # repository.
    agent = _one(docs, "Agent", "arbiter", _NS)["spec"]
    assert agent["egressPolicyRefs"] == [
        {"name": "arbiter-sources"},
        {"name": "workers-ai"},
    ]
    harness = _one(docs, "Harness", "claude", _NS)["spec"]
    assert harness["workload"] == {"image": values["harnessImage"]}
    assert {"name": "CLAUDE_CODE_EFFORT_LEVEL", "value": "xhigh"} in harness["env"]
    model = _one(docs, "ModelConfig", "arbiter", _NS)["spec"]["model"]
    assert model == _MODEL
    assert model != _one(docs, "ModelConfig", "fable", _FABLE_NS)["spec"]["model"]
    broker = _one(docs, "ConfigMap", "factory-broker", "factory")
    config = yaml.safe_load(broker["data"]["config.yaml"])
    assert _NS in config["actorJwt"]["allowedAtespaces"]
    allowlist = config["claude"]["modelAllowlist"]
    assert allowlist[_SUBJECT] == [_MODEL]
    assert [k for k in allowlist if k.startswith(f"actor/{_NS}/")] == [_SUBJECT]
    assert (
        _NS
        in _one(docs, "ConfigMap", "kagent-controller", "kagent")["data"][
            "controller.yaml"
        ]
    )
    # The reviewer's block: on when v1 reviewer is enabled, with the service's
    # default Agent and timings, and one proposer entry.
    block = _reviewer_config(_deploy_docs("reviewer.enabled=true"))["arbiter"]
    assert block == {"enabled": True, "proposerIssueAuthors": ["factory-coordinator"]}
    assert set(block) <= _REVIEWER_KEYS
    # The proposer entry is the itsaplan account that files Fable's
    # proposals: the connector's own.
    connector = _one(docs, "ConfigMap", "factory-connector", "factory")
    coordinator = yaml.safe_load(connector["data"]["config.yaml"])["coordinator"]
    assert block["proposerIssueAuthors"] == [coordinator["key"]]
    schema = json.loads((_CHART / "values.schema.json").read_text())
    known = schema["properties"]["reviewer"]["properties"]["arbiter"]
    assert set(known["properties"]) == _REVIEWER_KEYS
    assert known["additionalProperties"] is False


def test_the_reviewer_service_accepts_the_deploy_arbiter_block():
    # The reviewer rejects an unknown key and an enabled arbiter with no
    # proposer, and then it does not start.
    checker = os.environ.get("CONFIG_CHECK_BIN")
    assert checker or "TEST_SRCDIR" not in os.environ, "Bazel sets CONFIG_CHECK_BIN"
    if not checker:
        return
    result = subprocess.run(
        [checker],
        input=yaml.safe_dump(_reviewer_config(_deploy_docs("reviewer.enabled=true"))),
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    assert json.loads(result.stdout)["Arbiter"] == {
        "Enabled": True,
        "KagentNamespace": _NS,
        "KagentAgent": "arbiter",
        "Timeout": 15 * 60 * 10**9,
        "VetoWindow": 24 * 3600 * 10**9,
        "OverturnThreshold": 2,
        "OverturnWindow": 10,
        "ProposerLogins": None,
        "ProposerBranchPrefixes": None,
        "ProposerIssueAuthors": ["factory-coordinator"],
    }


def _connector_config(docs) -> dict:
    connector = _one(docs, "ConfigMap", "factory-connector", "factory")
    return yaml.safe_load(connector["data"]["config.yaml"])


def test_hold_arbiter_is_off_in_the_chart_and_on_in_the_deploy_values():
    # Arbiter first on coder holds (Joe, 2026-12-05): enforce, not observe.
    chart = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert chart["connector"]["holdArbiter"] == {
        "enabled": False,
        "timeout": "15m",
        "maxInFlight": 2,
    }
    assert _deploy()["connector"]["holdArbiter"] == {"enabled": True}
    docs = _deploy_docs()
    assert _connector_config(docs)["holdArbiter"] == {
        "kagentNamespace": _NS,
        "kagentAgent": "arbiter",
        "timeout": "15m",
        "maxInFlight": 2,
    }
    # The goal check trusts relax rulings only while the connector asks.
    assert (
        _reviewer_config(_deploy_docs("reviewer.enabled=true"))["holdRulings"] is True
    )
    off = _render("connector.holdArbiter.enabled=false")
    assert "holdArbiter" not in _connector_config(off)
    assert "holdRulings" not in _reviewer_config(off)


def test_hold_arbiter_stays_off_without_the_arbiter_agent():
    # With no Agent to ask, holds wait for Joe and the goal check trusts no
    # ruling.
    docs = _render("connector.holdArbiter.enabled=true", enabled=False)
    assert "holdArbiter" not in _connector_config(docs)
    assert "holdRulings" not in _reviewer_config(docs)
