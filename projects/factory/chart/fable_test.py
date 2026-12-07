"""The Fable reliability agent (HOME-1442): its Agent, model entry and egress.

Off by default. These tests render the deploy values with Fable turned on
and check that the chart gives it its own Agent on a Claude harness image,
the Fable model through the broker relay for this actor only, and egress to
the broker and the public repository only, with no credential and no job.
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
_NS = "factory-fable"
_ARBITER_NS = "factory-arbiter"
_MODEL = "claude-fable-5-2"
_ARBITER_MODEL = "claude-opus-5-5"
_IMAGE = "ghcr.io/jomcgi-org/kagent/claude-harness@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"
_ARBITER_SUBJECT = f"actor/{_ARBITER_NS}/session-*"
_EXPLORER = "actor/discord-explorer/session-*"


def _deploy() -> dict:
    return yaml.safe_load(_DEPLOY.read_text())


def _base() -> dict:
    """The deploy allowlist without the Fable and Arbiter entries."""
    models = dict(_deploy()["broker"]["claude"]["modelAllowlist"])
    models.pop(_SUBJECT, None)
    models.pop(_ARBITER_SUBJECT, None)
    return models


def _helm_args(
    *sets: str,
    enabled: bool = True,
    arbiter: bool = False,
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
    args += ["--set", "factoryRun.enabled=false"]
    if not enabled:
        # Off, the deploy values' fable schedule, its planner Agent entry,
        # watch and model entry go too: the entry needs the Agent.
        schedules = [
            s for s in _deploy()["connector"]["plannerSchedules"] if not s.get("agent")
        ]
        unwatched = [
            n
            for n in _deploy()["kagent"]["rbac"]["namespaces"]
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
            for n in _deploy()["kagent"]["rbac"]["namespaces"]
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


def test_disabled_fable_keeps_only_its_namespace():
    chart = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert chart["fable"]["enabled"] is False
    assert chart["fable"]["workersAI"] is False
    assert chart["fable"]["model"] == _MODEL
    # The plain deploy render, with no --set at all.
    out = subprocess.run(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(_CHART),
            "-n",
            "kagent",
            "-f",
            str(_DEPLOY),
        ],
        capture_output=True,
        text=True,
    )
    assert out.returncode == 0, out.stderr
    off = _helm(enabled=False)
    assert off.returncode == 0, off.stderr
    docs = [d for d in yaml.safe_load_all(off.stdout) if d]
    assert any(d["kind"] == "Namespace" and d["metadata"]["name"] == _NS for d in docs)
    assert not any(d["metadata"].get("namespace") == _NS for d in docs)


def test_enabled_renders_one_agent_on_the_relay_and_nothing_else():
    docs = _render()
    assert (
        _one(docs, "Namespace", _NS)["metadata"]["labels"][
            "factory.jomcgi.dev/substrate-workers"
        ]
        == "true"
    )
    assert _ours(docs) == [
        ("Agent", "fable"),
        ("CiliumNetworkPolicy", "substrate-workers"),
        ("EgressPolicy", "fable-sources"),
        ("Harness", "claude"),
        ("ModelConfig", "fable"),
        ("RemoteMCPServer", "memory"),
        ("Role", "factory-fable-secret-reader"),
        ("RoleBinding", "factory-fable-secret-reader"),
        ("ServiceAccount", "fable-worker"),
        ("WorkerPool", "fable"),
    ]
    agent = _one(docs, "Agent", "fable", _NS)["spec"]
    assert agent["harnessRef"] == {"name": "claude"}
    assert agent["template"]["inline"]["modelConfig"] == {"name": "fable"}
    assert agent["template"]["inline"]["tools"] == [
        {
            "mcp": {
                "server": {"kind": "RemoteMCPServer", "name": "memory"},
                "tools": ["recall", "retain"],
            }
        }
    ]
    harness = _one(docs, "Harness", "claude", _NS)["spec"]
    assert harness["workload"] == {"image": _IMAGE}
    env = {e["name"]: e["value"] for e in harness["env"]}
    assert env == {
        "GIT_TERMINAL_PROMPT": "0",
        "GIT_CONFIG_COUNT": "1",
        "GIT_CONFIG_KEY_0": "credential.helper",
        "GIT_CONFIG_VALUE_0": "",
    }
    model = _one(docs, "ModelConfig", "fable", _NS)["spec"]
    assert model["provider"] == "Anthropic"
    assert model["model"] == _MODEL
    assert model["anthropic"]["baseUrl"].startswith(
        "http://factory-broker.factory.svc."
    )
    assert model["actorJwt"] == {"audiences": ["factory-broker"]}
    sa = _one(docs, "ServiceAccount", "fable-worker", _NS)
    assert sa["automountServiceAccountToken"] is False
    broker = _one(docs, "ConfigMap", "factory-broker", "factory")
    config = yaml.safe_load(broker["data"]["config.yaml"])
    assert _NS in config["actorJwt"]["allowedAtespaces"]
    assert _ARBITER_NS not in config["actorJwt"]["allowedAtespaces"]
    assert config["claude"]["modelAllowlist"][_SUBJECT] == [_MODEL]
    # No job, binding or token for it anywhere else: only the broker config
    # and kagent's watch name the namespace.
    for d in docs:
        if d["kind"] in ("CronJob", "Job", "Deployment", "Secret"):
            assert _NS not in json.dumps(d), d["metadata"]["name"]


def test_egress_is_the_broker_and_github_only():
    docs = _render()
    agent = _one(docs, "Agent", "fable", _NS)
    assert agent["spec"]["egressPolicyRefs"] == [{"name": "fable-sources"}]
    # No credential on the one origin: the public repository, read-only.
    policy = _one(docs, "EgressPolicy", "fable-sources", _NS)
    assert policy["spec"]["destinations"] == [{"origin": "https://github.com"}]
    cnp = _one(docs, "CiliumNetworkPolicy", "substrate-workers", _NS)["spec"]
    assert cnp["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "atenet-egress",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
        }
    ]
    # Nothing in the namespace holds a Secret or a credential injection, and
    # the review broker writes no git token there.
    assert not [
        d
        for d in docs
        if d["metadata"].get("namespace") == _NS
        and d["kind"] in ("Secret", "OnePasswordItem")
    ]
    assert "github-git" not in json.dumps(
        [d for d in docs if d["metadata"].get("namespace") == _NS]
    )


def test_the_fable_model_is_allowlisted_for_the_fable_actor_only():
    base = _base()
    # The guards below would be vacuous if another actor already listed it.
    assert not [k for k, v in base.items() if _MODEL in v]
    _fails(match=f"fable: add {_SUBJECT}", allowlist=base)
    _fails(
        match=f"{_SUBJECT} must list only {_MODEL}",
        allowlist={**base, _SUBJECT: [_MODEL, "claude-opus-5-5"]},
    )
    _fails(
        match="is for the Fable actor only",
        allowlist={
            **base,
            _SUBJECT: [_MODEL],
            _EXPLORER: ["claude-opus-5-5", _MODEL],
        },
    )
    # Positive control: the same allowlist without the second lister renders.
    _render(allowlist={**base, _SUBJECT: [_MODEL], _EXPLORER: ["claude-opus-5-5"]})


def test_render_refuses_unsafe_values():
    # Empty passes the schema pattern, so the template guard refuses it.
    _fails("fable.harnessImage=", match="fable.harnessImage: set a digest-pinned")
    _fails("fable.harnessImage=ghcr.io/x/claude:latest", match="fable.harnessImage")
    _fails(match=f"fable: add namespace {_NS}", watch=False)
    # The schema admits only the documented keys.
    for key in ("namespace", "effort"):
        out = _helm(f"fable.{key}=x")
        assert out.returncode != 0
        assert "additional propert" in out.stderr.lower(), out.stderr
        assert key in out.stderr, out.stderr


def test_workers_ai_is_off_by_default():
    docs = _render()
    assert not [
        d
        for d in docs
        if d["metadata"].get("namespace") == _NS and "workers-ai" in yaml.safe_dump(d)
    ]


def test_workers_ai_opt_in_adds_one_destination_and_one_readable_secret():
    off = _render()
    docs = _render("fable.workersAI=true")
    agent = _one(docs, "Agent", "fable", _NS)
    assert agent["spec"]["egressPolicyRefs"] == [
        {"name": "fable-sources"},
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
    coder = _one(docs, "OnePasswordItem", "factory-workers-ai", "factory-r-homelab")
    assert item["spec"] == coder["spec"]
    role = _one(docs, "Role", "factory-fable-secret-reader", _NS)
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["hindsight-fable", "factory-workers-ai"],
            "verbs": ["get"],
        }
    ]
    binding = _one(docs, "RoleBinding", "factory-fable-secret-reader", _NS)
    assert binding["roleRef"] == {
        "apiGroup": "rbac.authorization.k8s.io",
        "kind": "Role",
        "name": "factory-fable-secret-reader",
    }
    assert binding["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "k8s-credential-provider",
            "namespace": "ate-system",
        }
    ]
    # FACT-1: only the item, the policy and the reader Role name the token's
    # Secret, so no pod spec holds it. The opt-in adds it to no other
    # namespace.
    was = [d for d in off if "factory-workers-ai" in yaml.safe_dump(d)]
    named = [d for d in docs if "factory-workers-ai" in yaml.safe_dump(d)]
    added = [d for d in named if d not in was]
    assert sorted((d["kind"], d["metadata"]["namespace"]) for d in added) == [
        ("EgressPolicy", _NS),
        ("OnePasswordItem", _NS),
        ("Role", _NS),
    ]
    assert _ours(docs) == sorted(
        _ours(off)
        + [
            ("EgressPolicy", "workers-ai"),
            ("OnePasswordItem", "factory-workers-ai"),
        ]
    )


def test_mythos_stays_with_the_audit_actor_when_both_agents_are_on():
    deploy = _deploy()
    mythos = deploy["intsecAudit"].get("model", "claude-mythos-5-2")
    assert deploy["intsecAudit"]["enabled"] is True
    docs = _render(arbiter=True)
    broker = _one(docs, "ConfigMap", "factory-broker", "factory")
    models = yaml.safe_load(broker["data"]["config.yaml"])["claude"]["modelAllowlist"]
    assert [k for k, v in models.items() if mythos in v] == [
        "actor/factory-intsec/session-*"
    ]
    assert [k for k, v in models.items() if _MODEL in v] == [_SUBJECT]
    _fails(
        match="for the audit actor only",
        arbiter=True,
        allowlist={
            **_base(),
            _SUBJECT: [_MODEL],
            _ARBITER_SUBJECT: [_ARBITER_MODEL],
            _EXPLORER: ["claude-opus-5-5", mythos],
        },
    )


def test_an_exact_subject_key_cannot_widen_the_atespace():
    # The broker prefers an exact subject key to the session-* entry.
    exact = "actor/{}/session-x".format(_NS)
    for models in (["claude-sonnet-5-5"], [_MODEL, "claude-sonnet-5-5"], []):
        _fails(
            match=f"{exact} must list only {_MODEL}",
            allowlist={**_base(), _SUBJECT: [_MODEL], exact: models},
        )
    _render(allowlist={**_base(), _SUBJECT: [_MODEL], exact: [_MODEL]})


def test_a_planner_agent_entry_reaches_the_connector_exactly():
    # HOME-1459: connector.plannerAgents becomes the connector's
    # planner.agents, beside the planner Agent's own keys.
    def planner(docs) -> dict:
        connector = _one(docs, "ConfigMap", "factory-connector", "factory")
        return yaml.safe_load(connector["data"]["config.yaml"])["planner"]

    off = _helm(enabled=False)
    assert off.returncode == 0, off.stderr
    without = planner([d for d in yaml.safe_load_all(off.stdout) if d])
    assert "agents" not in without
    # The deploy values name the Fable Agent (HOME-1442).
    docs = _render()
    connector = _one(docs, "ConfigMap", "factory-connector", "factory")
    schedules = yaml.safe_load(connector["data"]["config.yaml"])["plannerSchedules"]
    [weekly] = [schedule for schedule in schedules if schedule.get("agent") == "fable"]
    assert weekly["cron"] == "35 4 * * 1"
    assert weekly["inputs"] == ["reliability-evidence"]
    assert weekly["reproGate"] is True
    assert weekly["perRun"] == weekly["maxPerWeek"] == 2
    assert weekly["maxPerDay"] == weekly["maxDelegatedPerDay"] == 2
    assert planner(docs) == {
        **without,
        "agents": {
            "fable": {"kagentNamespace": _NS, "kagentAgent": "fable"},
            "tool-guidance": {
                "kagentNamespace": "factory-r-homelab-review",
                "kagentAgent": "tool-guidance",
            },
            "memory-audit": {
                "kagentNamespace": "factory-memory-audit",
                "kagentAgent": "homelab-planner",
            },
        },
    }
    _one(docs, "Agent", "fable", _NS)


def test_the_invariant_agents_run_only_on_agent_nodes():
    # Agent nodes (Joe, 2026-12-03, projects/home-cluster/README.md).
    docs = _render(arbiter=True)
    for ns in (_NS, _ARBITER_NS):
        pools = [
            d
            for d in docs
            if d["kind"] == "WorkerPool" and d["metadata"]["namespace"] == ns
        ]
        assert len(pools) == 1, ns
        # Fable keeps one worker; the Arbiter's pool has three.
        assert pools[0]["spec"]["replicas"] == (3 if ns == _ARBITER_NS else 1), ns
        affinity = pools[0]["spec"]["template"]["nodeAffinity"]
        terms = affinity["requiredDuringSchedulingIgnoredDuringExecution"]
        assert terms["nodeSelectorTerms"] == [
            {
                "matchExpressions": [
                    {
                        "key": "factory.jomcgi.dev/agents",
                        "operator": "In",
                        "values": ["true"],
                    }
                ]
            }
        ]
