"""The INTSEC triage binding (HOME-86): its Agent, job and keys.

Off by default. These tests render the deploy values with the audit and the
triage turned on. They check that the Semgrep key reaches only the job pod,
never the agent's pod spec or sandbox (Done-when 3), that the Agent's egress
is the public repository only, and that the HOME identity is a separate
itsaplan agent.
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
_NS = "factory-intsec"
_IMAGE = "ghcr.io/jomcgi/homelab/projects/factory/harness/claude@sha256:" + "a" * 64
_SUBJECT = f"actor/{_NS}/session-*"
_SEMGREP_SECRET = "factory-semgrep-sync"
_JOB = "factory-intsec-triage"


def _helm_args(*sets: str, triage: bool = True, audit: bool = True) -> list[str]:
    deploy = yaml.safe_load(_DEPLOY.read_text())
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
        # The deploy values turn the Workers AI route on (HOME-1458); these
        # tests start from the chart's default. --set-json, so a test's
        # --set replaces it.
        "--set-json",
        "intsecAudit.workersAI=false",
        "--set",
        "factoryRun.enabled=false",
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


def _helm(*sets: str, triage: bool = True, audit: bool = True):
    args = _helm_args(*sets, triage=triage, audit=audit)
    return subprocess.run(args, check=False, capture_output=True, text=True)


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


def test_deploy_values_turn_the_triage_on():
    deploy = yaml.safe_load(_DEPLOY.read_text())
    assert deploy["intsecTriage"]["enabled"] is True
    assert deploy["intsecAudit"]["enabled"] is True


def test_off_renders_nothing():
    # With only the audit on, the triage stays off too.
    for docs in (_render(triage=False, audit=False), _render(triage=False)):
        assert "intsec-triage" not in yaml.safe_dump_all(docs)
        scripts = _one(docs, "ConfigMap", "factory-itsaplan-scripts", "factory")
        config = json.loads(scripts["data"]["config.json"])
        assert "homelab-intsec-fix" not in [a["username"] for a in config["agents"]]


def test_semgrep_key_is_not_in_the_agent_pod_spec_or_sandbox():
    """Done-when 3: only the job pod in the factory namespace has the key."""
    docs = _render()
    # Of the pods the triage adds, only the job mounts the Semgrep Secret.
    mounts = [
        (d["kind"], d["metadata"]["name"], d["metadata"].get("namespace"))
        for d in docs
        if d["kind"] in ("CronJob", "Deployment", "StatefulSet", "Job", "Pod")
        and _SEMGREP_SECRET in json.dumps(d.get("spec", {}))
        and "triage" in d["metadata"]["name"]
    ]
    assert mounts == [("CronJob", _JOB, "factory")]
    # Nothing in the agent namespace names Semgrep's API, a Secret, a
    # credential injection or an MCP server.
    agent_ns = [d for d in docs if d["metadata"].get("namespace") == _NS]
    assert agent_ns
    for d in agent_ns:
        text = json.dumps(d).lower()
        assert "semgrep" not in text, d["metadata"]["name"]
        assert "secretkeyref" not in text and "secretname" not in text
        assert "envfrom" not in text
        assert d["kind"] not in ("Secret", "OnePasswordItem", "RemoteMCPServer")
    agent = _one(docs, "Agent", "intsec-triage", _NS)["spec"]
    assert "tools" not in agent["template"]["inline"]
    assert agent["harnessRef"] == {"name": "intsec-triage"}
    harness = _one(docs, "Harness", "intsec-triage", _NS)["spec"]
    assert {e["name"] for e in harness["env"]} == {
        "GIT_TERMINAL_PROMPT",
        "GIT_CONFIG_COUNT",
        "GIT_CONFIG_KEY_0",
        "GIT_CONFIG_VALUE_0",
    }
    assert all("valueFrom" not in e for e in harness["env"])
    pool = _one(docs, "WorkerPool", "intsec-triage", _NS)["spec"]
    assert "env" not in json.dumps(pool["template"])
    # Egress: the public repository with no credential, and the broker relay
    # through Substrate's gateway; never semgrep.dev.
    assert agent["egressPolicyRefs"] == [{"name": "intsec-triage-sources"}]
    egress = _one(docs, "EgressPolicy", "intsec-triage-sources", _NS)["spec"]
    assert egress == {"destinations": [{"origin": "https://github.com"}]}
    # The job reads the key from a file; no environment variable holds it.
    pod = _one(docs, "CronJob", _JOB, "factory")["spec"]["jobTemplate"]["spec"][
        "template"
    ]["spec"]
    (container,) = pod["containers"]
    assert all(
        "valueFrom" not in e or "fieldRef" in e["valueFrom"] for e in container["env"]
    )
    (semgrep,) = [v for v in pod["volumes"] if v["name"] == "semgrep"]
    assert semgrep["secret"] == {
        "secretName": _SEMGREP_SECRET,
        "items": [{"key": "token", "path": "key"}],
    }


def test_the_job_runs_every_15_minutes_with_its_two_itsaplan_keys():
    docs = _render()
    cron = _one(docs, "CronJob", _JOB, "factory")["spec"]
    assert cron["schedule"] == "7-59/15 * * * *"
    assert cron["concurrencyPolicy"] == "Forbid"
    job = cron["jobTemplate"]["spec"]
    assert job["backoffLimit"] == 0
    pod = job["template"]["spec"]
    assert pod["serviceAccountName"] == _JOB
    writer = "factory-intsec-triage-writer"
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
    assert container["args"] == ["intsec-triage"]
    secrets = sorted(v["secret"]["secretName"] for v in pod["volumes"] if "secret" in v)
    assert secrets == [
        "factory-dependabot-triage-token",
        "factory-itsaplan-agent-homelab-intsec",
        "factory-itsaplan-agent-homelab-intsec-fix",
        "factory-semgrep-sync",
    ]
    config = json.loads(_one(docs, "ConfigMap", _JOB, "factory")["data"]["config.json"])
    assert config["agentNamespace"] == _NS and config["agentName"] == "intsec-triage"
    assert config["agentKey"] == "homelab-intsec"
    assert config["fixAgentKey"] == "homelab-intsec-fix"
    assert config["project"] == "INTSEC" and config["fixProject"] == "HOME"
    assert config["syncAgent"] == "intsec-sync" and config["syncLabel"] == "semgrep"
    assert config["assignee"] == "joe"
    # The job reaches only the itsaplan api, the kagent controller and
    # semgrep.dev, and the api and the controller admit it.
    cnp = _one(docs, "CiliumNetworkPolicy", _JOB, "factory")["spec"]
    assert cnp["egress"][2] == {
        "toFQDNs": [
            {"matchName": "semgrep.dev"},
            {"matchName": "api.github.com"},
        ],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    }
    assert cnp["egress"][3]["toEndpoints"] == [
        {"matchLabels": {"app.kubernetes.io/name": writer}}
    ]
    assert len(cnp["egress"]) == 4 and "ingress" not in cnp
    selector = {"app.kubernetes.io/name": _JOB}
    controller = _one(docs, "CiliumNetworkPolicy", "kagent-controller", "kagent")
    assert {"k8s:io.kubernetes.pod.namespace": "factory", **selector} in [
        p["matchLabels"] for p in controller["spec"]["ingress"][0]["fromEndpoints"]
    ]
    api = _one(docs, "CiliumNetworkPolicy", "factory-itsaplan-api", "factory")
    assert selector in [
        p["matchLabels"] for p in api["spec"]["ingress"][0]["fromEndpoints"]
    ]


def test_home_identity_is_a_separate_agent_only_the_job_holds():
    docs = _render()
    scripts = _one(docs, "ConfigMap", "factory-itsaplan-scripts", "factory")
    config = json.loads(scripts["data"]["config.json"])
    (agent,) = [a for a in config["agents"] if a["username"] == "homelab-intsec-fix"]
    assert not agent.get("triggerOnAssign") and not agent.get("triggerOnMention")
    # One source for the dismiss label: the chart value reaches both the
    # bootstrap (homelab-intsec's labels) and the job's config.
    (audit,) = [a for a in config["agents"] if a["username"] == "homelab-intsec"]
    assert audit["labels"] == ["needs-dismissal"]
    job = json.loads(_one(docs, "ConfigMap", _JOB, "factory")["data"]["config.json"])
    assert job["dismissLabel"] == "needs-dismissal"
    docs = _render("intsecTriage.dismissLabel=joe-dismisses")
    config = json.loads(
        _one(docs, "ConfigMap", "factory-itsaplan-scripts", "factory")["data"][
            "config.json"
        ]
    )
    (audit,) = [a for a in config["agents"] if a["username"] == "homelab-intsec"]
    assert audit["labels"] == ["joe-dismisses"]
    # The bootstrap reads only its agent ID, to raise the key's rate limit.
    bootstrap = _one(docs, "Job", "factory-itsaplan-bootstrap")
    assert _secret_keys(bootstrap, "factory-itsaplan-agent-homelab-intsec-fix") == {
        "agentId"
    }
    holders = [
        (d["kind"], d["metadata"]["name"])
        for d in docs
        if "factory-itsaplan-agent-homelab-intsec-fix" in json.dumps(d)
        and d["kind"] not in ("Secret", "Role")
        and d is not bootstrap
    ]
    # Only the v1 triage job and the isolated v2 intsec-apply worker hold the fix key.
    assert set(holders) == {("CronJob", _JOB), ("Deployment", "intsec-apply")}
    connector = _one(docs, "ConfigMap", "factory-connector", "factory")
    assert "homelab-intsec-fix" not in json.dumps(connector["data"])


def test_render_refuses_unsafe_values():
    _fails(
        "intsecAudit.enabled=false",
        audit=False,
        match="intsecTriage needs intsecAudit.enabled",
    )
    _fails("intsecTriage.fixProject=INTSEC", match="not be the private INTSEC")
    _fails("intsecTriage.fixProject=OTHER", match="must be the bootstrap project")
    _fails("intsecTriage.name=intsec-audit", match="must differ")
    _fails("intsecTriage.semgrepSecret=", match="intsecTriage.semgrepSecret")
    _fails(
        "itsaplan.bootstrap.agents[0].username=homelab-intsec-fix",
        "itsaplan.bootstrap.agents[0].name=x",
        triage=False,
        audit=False,
        match="reserved for the daily INTSEC triage",
    )


def test_intsec_keys_get_the_raised_rate_limit():
    # The audit and triage read every INTSEC issue's history in a burst;
    # itsaplan's default 100 requests per 1 s gap failed the first triage run.
    docs = _render()
    pod = _one(docs, "Job", "factory-itsaplan-bootstrap")["spec"]["template"]["spec"]
    limits = {c["name"]: c for c in pod["containers"]}
    for container, secret in (
        ("intsec-audit-limit", "factory-itsaplan-agent-homelab-intsec"),
        ("intsec-fix-limit", "factory-itsaplan-agent-homelab-intsec-fix"),
    ):
        assert "rate_limit_max = 1000" in limits[container]["command"][-1]
        assert _secret_keys(limits[container], secret) == {"agentId"}
    off = _one(_render(triage=False), "Job", "factory-itsaplan-bootstrap")
    names = [c["name"] for c in off["spec"]["template"]["spec"]["containers"]]
    assert "intsec-fix-limit" not in names


def test_workers_ai_opt_in_reaches_the_triage_agent_through_the_audits_policy():
    # HOME-1458: the audit renders the one policy and item of the namespace.
    docs = _render("intsecAudit.workersAI=true")
    refs = {
        d["metadata"]["name"]: d["spec"]["egressPolicyRefs"]
        for d in docs
        if d["kind"] == "Agent" and d["metadata"]["namespace"] == _NS
    }
    assert refs == {
        "intsec-audit": [{"name": "intsec-audit-sources"}, {"name": "workers-ai"}],
        "intsec-triage": [{"name": "intsec-triage-sources"}, {"name": "workers-ai"}],
    }
    _one(docs, "EgressPolicy", "workers-ai", _NS)
    _one(docs, "OnePasswordItem", "factory-workers-ai", _NS)
    # The Semgrep key stays out of the agent namespace.
    for d in docs:
        if d["metadata"].get("namespace") == _NS:
            assert "semgrep" not in json.dumps(d).lower(), d["metadata"]["name"]


def _pod(docs):
    cron = _one(docs, "CronJob", _JOB, "factory")
    return cron["spec"]["jobTemplate"]["spec"]["template"]["spec"]


def test_the_dependabot_flag_mounts_a_write_token_in_the_job_pod_only():
    # The deploy values turn it on; with it off, nothing renders.
    docs = _render("intsecTriage.dependabot.enabled=false")
    pod = _pod(docs)
    assert "dependabot" not in {v["name"] for v in pod["volumes"]}
    assert not [
        d for d in docs if d["metadata"]["name"].startswith("factory-dependabot-triage")
    ]

    docs = _render()
    pod = _pod(docs)
    (container,) = pod["containers"]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["DEPENDABOT_TOKEN_FILE"] == "/var/run/secrets/dependabot/token"
    (volume,) = [v for v in pod["volumes"] if v["name"] == "dependabot"]
    assert volume["secret"] == {
        "secretName": "factory-dependabot-triage-token",
        "optional": True,
        "items": [{"key": "token", "path": "token"}],
    }
    # The same App's key, with write, on homelab only.
    roots = "factory-credentials"
    generator = _one(docs, "GithubAccessToken", "factory-dependabot-triage", roots)
    assert generator["spec"]["repositories"] == ["homelab"]
    assert generator["spec"]["permissions"] == {"vulnerability_alerts": "write"}
    assert generator["spec"]["auth"]["privateKey"]["secretRef"] == {
        "name": "factory-dependabot-sync",
        "key": "private-key",
    }
    sync = _one(docs, "GithubAccessToken", "factory-dependabot-sync", roots)
    assert sync["spec"]["permissions"] == {"vulnerability_alerts": "read"}
    reader = _one(docs, "Role", "factory-dependabot-triage-reader", roots)
    assert reader["rules"][0]["resourceNames"] == ["factory-dependabot-triage-token"]
    # No other workload mounts or reads the write token.
    for d in docs:
        workload = d["kind"] in ("CronJob", "Deployment", "StatefulSet", "Job")
        if workload and d["metadata"]["name"] != _JOB:
            assert "factory-dependabot-triage-token" not in json.dumps(d)
    policy = _one(docs, "CiliumNetworkPolicy", _JOB, "factory")
    fqdns = [
        n["matchName"] for r in policy["spec"]["egress"] for n in r.get("toFQDNs", [])
    ]
    assert fqdns == ["semgrep.dev", "api.github.com"]


def test_the_dependabot_flag_needs_the_sync_app():
    _fails(
        "semgrepSync.dependabot.enabled=false",
        match="intsecTriage.dependabot needs semgrepSync.dependabot",
    )
