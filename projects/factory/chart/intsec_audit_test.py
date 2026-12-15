"""The weekly INTSEC audit binding (HOME-235): its Agent, schedule and egress.

Off by default. These tests render the deploy values with the audit turned
on and check that the chart gives it its own Agent on the private Claude
image, Mythos through the broker relay for this actor only, a weekly job,
egress to the broker and the named public downloads only, and an itsaplan
key for INTSEC alone, outside the storyboard and the reviewer.
"""

from __future__ import annotations

import json
import os
import subprocess
from pathlib import Path
from typing import Any

import pytest
import yaml

from projects.factory.chart.render_helper import render as render_chart

_CHART = Path(__file__).resolve().parent
_DEPLOY = Path(os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy/values.yaml"))
_NS = "factory-intsec"
_IMAGE = "ghcr.io/jomcgi/homelab/projects/factory/harness/claude@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"
# The broker (actor JWT through the gateway) and the public repository.
_SOURCES = ["https://github.com"]


def _watched() -> list[str]:
    deploy = yaml.safe_load(_DEPLOY.read_text())
    namespaces = deploy["kagent"]["rbac"]["namespaces"]
    return namespaces if _NS in namespaces else namespaces + [_NS]


def _helm_args(
    *sets: str, enabled: bool = True, allowlist: dict | None = None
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
    # These tests cover the audit alone; intsec_triage_test.py covers the triage.
    args += ["--set", "intsecTriage.enabled=false"]
    # The deploy values turn the Workers AI route on (HOME-1458); these tests
    # start from the chart's default. --set-json, so a test's --set replaces it.
    args += ["--set-json", "intsecAudit.workersAI=false"]
    args += ["--set", "factoryRun.enabled=false"]
    if not enabled:
        args += ["--set", "intsecAudit.enabled=false"]
    if enabled:
        deploy = yaml.safe_load(_DEPLOY.read_text())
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


def _helm(*sets: str, enabled: bool = True, allowlist: dict | None = None):
    args = _helm_args(*sets, enabled=enabled, allowlist=allowlist)
    return subprocess.run(args, capture_output=True, text=True)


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


def _secret_keys(doc, name: str) -> set[str]:
    """The keys of Secret `name` that a workload reads through secretKeyRef.

    Fails when the Secret is referenced any other way (volume, envFrom).
    """
    found: set[str] = set()
    hits = [0]

    def walk(node):
        if isinstance(node, dict):
            ref = node.get("secretKeyRef")
            if isinstance(ref, dict) and ref.get("name") == name:
                found.add(ref.get("key"))
                hits[0] += 1
            for value in node.values():
                walk(value)
        elif isinstance(node, list):
            for value in node:
                walk(value)

    walk(doc)
    assert json.dumps(doc).count(f'"{name}"') == hits[0], name
    return found


def _fails(*sets: str, match: str, **kw) -> None:
    out = _helm(*sets, **kw)
    assert out.returncode != 0
    assert match in out.stderr, out.stderr


def test_off_by_default_renders_nothing():
    docs = _render(enabled=False)
    text = yaml.safe_dump_all(docs)
    assert not [
        d
        for d in docs
        # kagent's own Roles follow kagent.rbac.namespaces, which lists it.
        if (
            d["metadata"].get("namespace") == _NS
            and d["kind"] not in ("Role", "RoleBinding")
        )
        or (d["kind"] == "Namespace" and d["metadata"]["name"] == _NS)
    ]
    assert "factory-intsec-audit" not in text
    assert "factory-itsaplan-agent-homelab-intsec" not in text
    scripts = _one(docs, "ConfigMap", "factory-itsaplan-scripts", "factory")
    config = json.loads(scripts["data"]["config.json"])
    assert "homelab-intsec" not in [a["username"] for a in config["agents"]]


def test_binding_runs_claude_on_the_private_image_through_the_broker():
    docs = _render()
    agent = _one(docs, "Agent", "intsec-audit", _NS)
    assert agent["spec"]["harnessRef"] == {"name": "claude"}
    assert agent["spec"]["template"]["inline"]["modelConfig"] == {
        "name": "intsec-audit"
    }
    # No MCP servers and no tools beyond the harness.
    assert "tools" not in agent["spec"]["template"]["inline"]
    harness = _one(docs, "Harness", "claude", _NS)["spec"]
    assert harness["workload"] == {"image": _IMAGE}
    env = {e["name"]: e["value"] for e in harness["env"]}
    assert env["INTSEC_SANDBOX"] == "1"
    assert int(env["BASH_MAX_OUTPUT_LENGTH"]) > 20_000
    assert env["GIT_CONFIG_KEY_0"] == "credential.helper"
    assert env["GIT_CONFIG_VALUE_0"] == ""
    model = _one(docs, "ModelConfig", "intsec-audit", _NS)["spec"]
    assert model["provider"] == "Anthropic"
    assert model["model"] == "claude-mythos-5-2"
    assert model["anthropic"]["baseUrl"].startswith(
        "http://factory-broker.factory.svc."
    )
    assert model["actorJwt"] == {"audiences": ["factory-broker"]}
    broker = _one(docs, "ConfigMap", "factory-broker", "factory")
    config = yaml.safe_load(broker["data"]["config.yaml"])
    assert _NS in config["actorJwt"]["allowedAtespaces"]
    assert config["claude"]["modelAllowlist"][_SUBJECT] == ["claude-mythos-5-2"]


def test_egress_is_the_broker_and_github_only():
    docs = _render()
    agent = _one(docs, "Agent", "intsec-audit", _NS)
    assert agent["spec"]["egressPolicyRefs"] == [{"name": "intsec-audit-sources"}]
    policies = [d for d in docs if d["kind"] == "EgressPolicy"]
    ours = [p for p in policies if p["metadata"]["namespace"] == _NS]
    assert [p["metadata"]["name"] for p in ours] == ["intsec-audit-sources"]
    # No credential on any origin.
    assert ours[0]["spec"]["destinations"] == [{"origin": o} for o in _SOURCES]
    # Actor traffic leaves only through Substrate's egress gateway, which
    # admits only the relay (actor JWT) and these origins.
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
    # Nothing in the namespace holds a Secret or a credential injection.
    assert not [
        d
        for d in docs
        if d["metadata"].get("namespace") == _NS
        and d["kind"] in ("Secret", "OnePasswordItem", "RemoteMCPServer")
    ]


def test_the_job_runs_weekly_with_only_the_intsec_key():
    docs = _render()
    cron = _one(docs, "CronJob", "factory-intsec-audit", "factory")["spec"]
    assert cron["schedule"] == "17 4 * * 1"
    assert cron["concurrencyPolicy"] == "Forbid"
    job = cron["jobTemplate"]["spec"]
    assert job["backoffLimit"] == 0
    assert job["activeDeadlineSeconds"] == 28800 + 1800
    pod = job["template"]["spec"]
    assert pod["serviceAccountName"] == "factory-intsec-audit"
    writer = "factory-intsec-audit-writer"
    role = _one(docs, "Role", writer, "factory")
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["configmaps"],
            "resourceNames": [writer],
            "verbs": ["get", "update"],
        }
    ]
    service_pod = _one(docs, "Deployment", writer, "factory")["spec"]["template"][
        "spec"
    ]
    service = _one(docs, "Service", writer, "factory")
    (port,) = service["spec"]["ports"]
    (writer_container,) = service_pod["containers"]
    assert writer_container["args"] == ["intsec-writer", writer]
    assert service["spec"]["selector"] == {"app.kubernetes.io/name": writer}
    assert writer_container["ports"] == [
        {"name": port["targetPort"], "containerPort": 8080}
    ]
    writer_urls = [
        entry["value"]
        for entry in pod["containers"][0]["env"]
        if entry["name"] == "INTSEC_WRITER_URL"
    ]
    assert writer_urls == [f"http://{service['metadata']['name']}:{port['port']}"]
    assert service_pod["serviceAccountName"] == writer
    ingress = _one(docs, "NetworkPolicy", writer, "factory")["spec"]["ingress"]
    assert ingress == [
        {
            "from": [
                {
                    "podSelector": {
                        "matchLabels": {
                            "app.kubernetes.io/name": pod["serviceAccountName"]
                        }
                    }
                }
            ],
            "ports": [{"port": 8080, "protocol": "TCP"}],
        }
    ]
    binding = _one(docs, "RoleBinding", writer, "factory")
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": writer, "namespace": "factory"}
    ]
    assert pod["automountServiceAccountToken"] is False
    (container,) = pod["containers"]
    assert container["args"] == ["intsec-audit"]
    assert container["image"].startswith(
        "ghcr.io/jomcgi/homelab/projects/factory/connector"
    )
    secrets = [v["secret"]["secretName"] for v in pod["volumes"] if "secret" in v]
    assert secrets == ["factory-itsaplan-agent-homelab-intsec"]
    (token,) = [v for v in pod["volumes"] if v["name"] == "kagent-token"]
    assert token["projected"]["sources"][0]["serviceAccountToken"]["audience"] == (
        "kagent-invocation"
    )
    config = json.loads(
        _one(docs, "ConfigMap", "factory-intsec-audit", "factory")["data"][
            "config.json"
        ]
    )
    assert config["agentNamespace"] == _NS and config["agentName"] == "intsec-audit"
    assert config["agentKey"] == "homelab-intsec"
    assert config["project"] == "INTSEC" and config["label"] == "intsec"
    assert config["model"] == "claude-mythos-5-2"
    assert config["runTimeout"] == "28800s"
    # One subsystem per run, in a fixed order over the threat model's
    # trust-boundary controls.
    assert config["rotation"][:5] == [
        "projects/home-cluster/platform/edge",
        "projects/home-cluster/platform/edge-admission",
        "projects/factory/reviewer",
        "projects/factory/connector",
        "projects/factory/broker",
    ]
    assert len(config["rotation"]) == len(set(config["rotation"])) == 11
    # The job reaches only the itsaplan api and the kagent controller, and
    # each admits it.
    cnp = _one(docs, "CiliumNetworkPolicy", "factory-intsec-audit", "factory")["spec"]
    assert [list(r) for r in cnp["egress"]] == [
        ["toEndpoints", "toPorts"],
        ["toEndpoints", "toPorts"],
        ["toEndpoints", "toPorts"],
    ]
    assert "ingress" not in cnp
    selector = {"app.kubernetes.io/name": "factory-intsec-audit"}
    controller = _one(docs, "CiliumNetworkPolicy", "kagent-controller", "kagent")
    assert {
        "k8s:io.kubernetes.pod.namespace": "factory",
        **selector,
    } in [p["matchLabels"] for p in controller["spec"]["ingress"][0]["fromEndpoints"]]
    api = _one(docs, "CiliumNetworkPolicy", "factory-itsaplan-api", "factory")
    assert selector in [
        p["matchLabels"] for p in api["spec"]["ingress"][0]["fromEndpoints"]
    ]


def test_itsaplan_agent_is_intsec_only_and_outside_the_storyboard_and_reviewer():
    docs = _render()
    scripts = _one(docs, "ConfigMap", "factory-itsaplan-scripts", "factory")
    config = json.loads(scripts["data"]["config.json"])
    (agent,) = [a for a in config["agents"] if a["username"] == "homelab-intsec"]
    assert not agent.get("triggerOnAssign") and not agent.get("triggerOnMention")
    assert config["project"]["key"] == "HOME"
    # The connector gets no key for it, so no coding run or HOME write uses it.
    connector = _one(docs, "ConfigMap", "factory-connector", "factory")
    assert "homelab-intsec" not in json.dumps(connector["data"])
    assert _NS not in json.dumps(connector["data"])
    # Only the audit job mounts its key.
    # The bootstrap reads only its agent ID, to raise the key's rate limit.
    bootstrap = _one(docs, "Job", "factory-itsaplan-bootstrap")
    assert _secret_keys(bootstrap, "factory-itsaplan-agent-homelab-intsec") == {
        "agentId"
    }
    holders = [
        d
        for d in docs
        if "factory-itsaplan-agent-homelab-intsec" in json.dumps(d)
        and d["kind"] not in ("Secret", "Role")
        and d is not bootstrap
    ]
    # Only the v1 audit job and the isolated v2 intsec-apply worker mount its key.
    assert {(d["kind"], d["metadata"]["name"]) for d in holders} == {
        ("CronJob", "factory-intsec-audit"),
        ("Deployment", "intsec-apply"),
    }
    # The reviewer reviews no session of this binding, and the storyboard
    # reads HOME only with its own read-only key.
    reviewer = [d for d in docs if "reviewer" in d["metadata"]["name"]]
    assert _NS not in json.dumps(reviewer)
    assert "storyboard" not in json.dumps(
        [d for d in docs if d["metadata"].get("namespace") == _NS]
    )


def test_mythos_is_allowlisted_for_the_audit_actor_only():
    deploy = yaml.safe_load(_DEPLOY.read_text())
    base = dict(deploy["broker"]["claude"]["modelAllowlist"])
    base.pop(_SUBJECT, None)
    _fails(match=f"add {_SUBJECT}", allowlist=base)
    _fails(
        match="must list only claude-mythos-5-2",
        allowlist={**base, _SUBJECT: ["claude-mythos-5-2", "claude-opus-5-5"]},
    )
    _fails(
        match="for the audit actor only",
        allowlist={
            **base,
            _SUBJECT: ["claude-mythos-5-2"],
            "actor/discord-explorer/session-*": [
                "claude-opus-5-5",
                "claude-mythos-5-2",
            ],
        },
    )


@pytest.mark.parametrize(
    "sets, match",
    [
        (["intsecAudit.harnessImage=ghcr.io/x/claude:latest"], "digest-pinned"),
        (["intsecAudit.project=HOME"], "private project only"),
        (["intsecAudit.namespace=discord-explorer"], "audit Agent's alone"),
        (["intsecAudit.resources.cpu=2"], "runtimeDefaults"),
        (
            [
                "broker.claude.enabled=false",
                "discord.explorer.enabled=false",
                "planner.enabled=false",
                "reviewer.enabled=false",
            ],
            "intsecAudit needs broker.enabled and broker.claude.enabled",
        ),
    ],
)
def test_render_refuses_unsafe_values(sets, match):
    _fails(*sets, match=match)


def test_reserved_agent_name():
    _fails(
        "itsaplan.bootstrap.agents[0].username=homelab-intsec",
        "itsaplan.bootstrap.agents[0].name=x",
        match="reserved for the weekly INTSEC audit",
        enabled=False,
    )


def test_deploy_values_turn_the_audit_on_with_a_pinned_image():
    deploy = yaml.safe_load(_DEPLOY.read_text())
    audit = deploy["intsecAudit"]
    assert audit["enabled"] is True
    assert audit["harnessImage"].startswith(
        "ghcr.io/jomcgi/homelab/projects/factory/harness/claude@sha256:"
    )
    assert deploy["broker"]["claude"]["modelAllowlist"][_SUBJECT] == [
        "claude-mythos-5-2"
    ]
    assert _NS in deploy["kagent"]["rbac"]["namespaces"]


def test_workers_ai_opt_in_adds_one_destination_and_one_readable_secret():
    # HOME-1458. test_egress_is_the_broker_and_github_only covers the default.
    docs = _render("intsecAudit.workersAI=true")
    agent = _one(docs, "Agent", "intsec-audit", _NS)
    assert agent["spec"]["egressPolicyRefs"] == [
        {"name": "intsec-audit-sources"},
        {"name": "workers-ai"},
    ]
    ours = [
        p
        for p in docs
        if p["kind"] == "EgressPolicy" and p["metadata"]["namespace"] == _NS
    ]
    assert sorted(p["metadata"]["name"] for p in ours) == [
        "intsec-audit-sources",
        "workers-ai",
    ]
    assert _one(docs, "EgressPolicy", "workers-ai", _NS)["spec"]["destinations"] == [
        {
            "origin": "https://api.cloudflare.com",
            "authentication": {
                "header": "Authorization",
                "prefix": "Bearer ",
                "secretKeyRef": {"name": "factory-workers-ai", "key": "api-token"},
            },
        }
    ]
    # Only the Workers AI item is injectable, and the credential provider
    # reads that one Secret.
    assert [
        (d["kind"], d["metadata"]["name"])
        for d in docs
        if d["metadata"].get("namespace") == _NS
        and d["metadata"].get("labels", {}).get("substrate.ate.dev/injectable")
    ] == [("OnePasswordItem", "factory-workers-ai")]
    role = _one(docs, "Role", "factory-intsec-secret-reader", _NS)
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["factory-workers-ai"],
            "verbs": ["get"],
        }
    ]
    binding = _one(docs, "RoleBinding", "factory-intsec-secret-reader", _NS)
    assert binding["roleRef"] == {
        "apiGroup": "rbac.authorization.k8s.io",
        "kind": "Role",
        "name": "factory-intsec-secret-reader",
    }
    assert binding["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "k8s-credential-provider",
            "namespace": "ate-system",
        }
    ]
    # FACT-1: no pod spec names the token's Secret, and the opt-in adds it to
    # no other namespace.
    off = [d for d in _render() if "factory-workers-ai" in yaml.safe_dump(d)]
    named = [d for d in docs if "factory-workers-ai" in yaml.safe_dump(d)]
    added = [d for d in named if d not in off]
    assert sorted((d["kind"], d["metadata"]["namespace"]) for d in added) == [
        ("EgressPolicy", _NS),
        ("OnePasswordItem", _NS),
        ("Role", _NS),
    ]
