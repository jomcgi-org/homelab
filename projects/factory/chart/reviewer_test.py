"""Reviewer resources, credential separation and both ends of every network path."""

from __future__ import annotations

import hashlib
import json
import os
import re
import shutil
import subprocess
import tempfile
from pathlib import Path
from typing import Any

import pytest
import yaml

from projects.factory.chart.render_helper import render as render_chart

_CHART = Path(__file__).resolve().parent
_DEPLOY = Path(os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy/values.yaml"))
_REVIEW_NS = "factory-r-homelab-review"
_SUBJECT = "system:serviceaccount:factory:factory-reviewer"
_KEEP = {
    "argocd.argoproj.io/sync-options": "Prune=false,Delete=false",
    "helm.sh/resource-policy": "keep",
}
_TWO_REPOSITORIES = [
    "connector.enabled=false",
    "repositories[0].name=homelab",
    "repositories[0].owner=jomcgi-org",
    "repositories[0].repo=homelab",
    "repositories[0].baseBranch=main",
    "repositories[0].namespace=factory-r-homelab",
    "repositories[0].agent=codex",
    "repositories[1].name=second",
    "repositories[1].owner=example",
    "repositories[1].repo=second",
    "repositories[1].baseBranch=trunk",
    "repositories[1].namespace=factory-r-second",
    "repositories[1].agent=codex",
    "kagent.rbac.namespaces={kagent,factory-r-homelab,factory-r-homelab-review,factory-r-second,factory-r-second-review}",
]


def test_toolchain_grant_stays_with_the_opted_in_coding_binding() -> None:
    docs = _render(_TWO_REPOSITORIES + ["repositories[0].toolchain=homelab"])
    policies = [
        d
        for d in docs
        if d["kind"] == "EgressPolicy" and d["metadata"]["name"] == "homelab-tools"
    ]
    assert [d["metadata"]["namespace"] for d in policies] == ["factory-r-homelab"]
    for agent in (d for d in docs if d["kind"] == "Agent"):
        enabled = agent["metadata"]["namespace"] == "factory-r-homelab"
        assert (
            {"name": "homelab-tools"} in agent["spec"]["egressPolicyRefs"]
        ) == enabled
        prompt = agent["spec"]["template"]["inline"]["systemPrompt"]
        assert ("toolchain/bootstrap.sh" in prompt) == enabled
        assert (
            "python3 -m pytest projects/factory/chart/broker_admission_test.py"
            in prompt
        ) == enabled


def _helm_args(
    overrides: list[str] | None = None,
    *,
    enable: bool = True,
    chart: Path = _CHART,
) -> list[str]:
    args = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(chart),
        "-n",
        "kagent",
        "-f",
        str(_DEPLOY),
        # The Discord bot is chart_test.py's; these renders leave it out.
        "--set",
        "discord.agent.enabled=false",
        "--set",
        "discord.bridge.enabled=false",
        "--set",
        "discord.backfill.enabled=false",
        "--set",
        "discord.operator.enabled=false",
        "--set",
        "discord.serverAgents.homelab.enabled=false",
        "--set",
        "discord.serverAgents.unsafe.enabled=false",
        "--set",
        "discord.unsafe.enabled=false",
        # Goal reasons need the connector, which many renders turn off; the
        # tests that cover them opt in with an override.
        "--set",
        "reviewer.goalReasons.enabled=false",
        # The reaper's pod access covers the two real pool namespaces; these
        # tests rename namespaces, so they leave autoscaling to its own tests.
        "--set",
        "agents.codex.autoscaling.enabled=false",
        "--set",
        "agents.reviewer.autoscaling.enabled=false",
        # The deploy values run the scheduled planner (HOME-40); planner_test.py
        # covers it.
        "--set",
        "planner.enabled=false",
        "--set",
        "factoryRun.enabled=false",
        "--set",
        "broker.claude.enabled=false",
        "--set",
        "discord.explorer.enabled=false",
        "--set",
        "intsecAudit.enabled=false",
        "--set",
        "intsecTriage.enabled=false",
        "--set",
        "fable.enabled=false",
        # arbiter_test.py renders the deploy values' Arbiter and the
        # reviewer's arbiter block (HOME-1445). --set-json, so a test's own
        # block replaces the empty one.
        "--set",
        "arbiter.enabled=false",
        "--set-json",
        "reviewer.arbiter={}",
        # The receiver needs Cilium, which some renders turn off;
        # chart_test.py covers it.
        "--set",
        "githubReceiver.enabled=false",
        # The deploy values give each agent the Workers AI route (HOME-1458);
        # these tests start from the chart's default egress. --set-json, so
        # a test's own override replaces it.
        "--set-json",
        'agents.codex.egress=["github-git"]',
        "--set-json",
        'agents.reviewer.egress=["github-git"]',
    ]
    if enable:
        args += [
            "--set",
            "reviewer.enabled=true",
            "--set",
            "kagent.rbac.namespaces={kagent,factory-r-homelab,factory-r-homelab-review}",
        ]
    else:
        args += ["--set", "reviewer.enabled=false"]
    for override in overrides or []:
        # JSON lists and objects; Helm's own list syntax is {a,b}.
        value = override.split("=", 1)[1]
        json_value = value.startswith("[") or value.startswith('{"')
        args += ["--set-json" if json_value else "--set", override]
    return args


def _helm(
    overrides: list[str] | None = None,
    *,
    enable: bool = True,
    chart: Path = _CHART,
) -> str:
    args = _helm_args(overrides, enable=enable, chart=chart)
    result = subprocess.run(args, capture_output=True, text=True, check=False)
    if result.returncode:
        raise RuntimeError(result.stderr)
    return result.stdout


def test_workers_ai_opt_in_gives_only_the_reviewer_the_route() -> None:
    # HOME-1458: the coder's Agent stays without the route, and the token's
    # item renders only for the coding binding (HOME-926) and the reviewer.
    off = _render()
    assert not [
        d
        for d in off
        if d["metadata"].get("namespace") == _REVIEW_NS
        and "workers-ai" in yaml.safe_dump(d)
    ]
    docs = _render(["agents.reviewer.egress={github-git,workers-ai}"])
    assert [
        (d["metadata"]["namespace"], d["metadata"]["name"])
        for d in docs
        if d["kind"] == "Agent"
        and {"name": "workers-ai"} in d["spec"].get("egressPolicyRefs", [])
    ] == [(_REVIEW_NS, "homelab-reviewer"), (_REVIEW_NS, "homelab-reviewer-interdiff")]
    agent = _in(docs, "Agent", _REVIEW_NS, "homelab-reviewer")["spec"]
    assert agent["egressPolicyRefs"] == [{"name": "github-git"}, {"name": "workers-ai"}]
    item = _in(docs, "OnePasswordItem", _REVIEW_NS, "factory-workers-ai")
    assert item["metadata"]["labels"]["substrate.ate.dev/injectable"] == "true"
    coder = _in(docs, "OnePasswordItem", "factory-r-homelab", "factory-workers-ai")
    assert item["spec"] == coder["spec"]
    policy = _in(docs, "EgressPolicy", _REVIEW_NS, "workers-ai")["spec"]
    assert (
        policy == _in(docs, "EgressPolicy", "factory-r-homelab", "workers-ai")["spec"]
    )
    assert len(policy["destinations"]) == 1
    # FACT-1: no pod spec names the token's Secret. The review namespace binds
    # the credential provider's ClusterRole, which needs no Secret name.
    named = [d for d in docs if "factory-workers-ai" in yaml.safe_dump(d)]
    assert {d["kind"] for d in named} <= {"EgressPolicy", "OnePasswordItem", "Role"}
    assert {d["metadata"]["namespace"] for d in named} == {
        "factory-r-homelab",
        _REVIEW_NS,
    }
    reader = _in(docs, "RoleBinding", _REVIEW_NS, "substrate-credential-provider")
    assert reader["roleRef"]["kind"] == "ClusterRole"


def _render(overrides: list[str] | None = None) -> list[dict[str, Any]]:
    return render_chart(_helm_args(overrides))


def _in(
    docs: list[dict[str, Any]], kind: str, ns: str | None, name: str
) -> dict[str, Any]:
    found = [
        d
        for d in docs
        if d["kind"] == kind
        and d["metadata"]["name"] == name
        and d["metadata"].get("namespace") == ns
    ]
    assert len(found) == 1, (kind, ns, name, len(found))
    return found[0]


def _config(
    docs: list[dict[str, Any]], name: str, ns: str = "factory"
) -> dict[str, Any]:
    return yaml.safe_load(_in(docs, "ConfigMap", ns, name)["data"]["config.yaml"])


def _pod(docs: list[dict[str, Any]], name: str, ns: str = "factory") -> dict[str, Any]:
    return _in(docs, "Deployment", ns, name)["spec"]["template"]["spec"]


def _reviewer(docs: list[dict[str, Any]]) -> dict[str, Any]:
    pod = _pod(docs, "factory-reviewer")
    (container,) = [c for c in pod["containers"] if c["name"] == "reviewer"]
    return container


def test_off_is_absent_and_renders_as_without_the_reviewer_templates() -> None:
    assert (
        yaml.safe_load((_CHART / "values.yaml").read_text())["reviewer"]["enabled"]
        is False
    )
    rendered = _helm(enable=False)
    docs = [d for d in yaml.safe_load_all(rendered) if d]
    assert not any(
        "review" in d["metadata"]["name"] for d in docs if d["kind"] == "Namespace"
    )
    assert not any(d["metadata"]["name"] == "factory-reviewer" for d in docs)
    broker = _config(docs, "factory-broker")
    assert "githubReview" not in broker
    assert "reviewBindings" not in broker
    assert "reviewerSubjects" not in broker["tokenReview"]
    with tempfile.TemporaryDirectory() as tmp:
        bare = Path(tmp) / "chart"
        shutil.copytree(_CHART, bare)
        for template in (bare / "templates").glob("reviewer*.yaml"):
            template.unlink()
        assert rendered == _helm(enable=False, chart=bare)


def test_deploy_values_enable_the_reviewer() -> None:
    # What ArgoCD applies is locked by connector_test's render hash; here, the
    # deploy values turn the reviewer on as rendered by the enabled tests.
    deploy = yaml.safe_load(_DEPLOY.read_text())
    assert deploy["reviewer"]["enabled"] is True
    assert _REVIEW_NS in deploy["kagent"]["rbac"]["namespaces"]
    # The required check gates merges: the reviewer enqueues nothing, and the
    # connector waits for its check before enqueueing the factory's PRs.
    assert deploy["reviewer"]["bindings"]["homelab"]["enqueueAuthors"] == []
    # The reviewer keeps one comment on each PR, written as its App's bot.
    assert deploy["reviewer"]["commentAuthor"] == "jomcgi-factory-review[bot]"
    # Revision rounds quote the goal check's private reasons (HOME-251).
    assert deploy["reviewer"]["goalReasons"]["enabled"] is True
    # A head with an earlier reviewed head's tree keeps that review.
    assert deploy["reviewer"]["reuseUnchangedTree"] is True
    assert deploy["connector"]["bindings"]["homelab"]["reviewerCheck"] == {
        "name": "factory review",
        "appId": 5758326,
    }


def test_comments_are_off_unless_an_author_is_set() -> None:
    # Unset (the chart default), the config names no author and the reviewer
    # posts no comment. The deploy values set it, so clear it here.
    values = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert values["reviewer"]["commentAuthor"] == ""
    off_docs = _render(["reviewer.commentAuthor="])
    assert "commentAuthor" not in _config(off_docs, "factory-reviewer")
    assert (
        "commentAuthor"
        not in _config(off_docs, "factory-review-broker", "factory-review-broker")[
            "githubReview"
        ]
    )
    bot = "jomcgi-factory-review[bot]"
    docs = _render([f"reviewer.commentAuthor={bot}"])
    assert _config(docs, "factory-reviewer")["commentAuthor"] == bot
    # The broker writes the comment, editing only the bot's, with its own
    # comment token from its code defaults, never from chart values that
    # could widen the check token.
    broker = _config(docs, "factory-review-broker", "factory-review-broker")[
        "githubReview"
    ]
    assert broker["commentAuthor"] == bot
    assert "commentPermissions" not in broker
    assert "connectorPermissions" not in broker


def test_comment_contents_write_is_off_unless_set() -> None:
    # Off (the chart default), the broker config does not name the option,
    # so the comment token asks for what it did before. The deploy values
    # turn it on (HOME-952).
    values = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert values["reviewer"]["commentContentsWrite"] is False
    deploy = yaml.safe_load(_DEPLOY.read_text())
    assert deploy["reviewer"]["commentContentsWrite"] is True
    for docs in (_render(["reviewer.commentContentsWrite=false"]),):
        assert (
            "commentContentsWrite"
            not in _config(docs, "factory-review-broker", "factory-review-broker")[
                "githubReview"
            ]
        )
    # On, only the review broker's githubReview gains it: the author broker
    # and the reviewer's own config do not.
    docs = _render(["reviewer.commentContentsWrite=true"])
    review = _config(docs, "factory-review-broker", "factory-review-broker")
    assert review["githubReview"]["commentContentsWrite"] is True
    assert "commentPermissions" not in review["githubReview"]
    assert "commentContentsWrite" not in yaml.safe_dump(_config(docs, "factory-broker"))
    assert "commentContentsWrite" not in _config(docs, "factory-reviewer")


def test_unchanged_tree_reuse_is_off_unless_set() -> None:
    # The chart default sends every head to a full review; the deploy values
    # turn reuse on, and the reviewer reads it from its config.
    values = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert values["reviewer"]["reuseUnchangedTree"] is False
    off = _render(["reviewer.reuseUnchangedTree=false"])
    assert "reuseUnchangedTree" not in _config(off, "factory-reviewer")
    assert _config(_render(), "factory-reviewer")["reuseUnchangedTree"] is True


def test_one_kept_identity_and_private_image() -> None:
    docs = _render(
        ["reviewer.image.digest=sha256:" + "c" * 64, "reviewer.modelChecks=false"]
    )
    deploy = _in(docs, "Deployment", "factory", "factory-reviewer")
    assert deploy["spec"]["replicas"] == 2
    polling = _in(
        _render(["reviewer.githubStateWakeups=false"]),
        "Deployment",
        "factory",
        "factory-reviewer",
    )
    assert polling["spec"]["replicas"] == 1
    assert deploy["spec"]["strategy"] == {"type": "Recreate"}
    pod = _pod(docs, "factory-reviewer")
    assert pod["serviceAccountName"] == "factory-reviewer"
    assert pod["automountServiceAccountToken"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    _in(docs, "OnePasswordItem", "factory", "ghcr-imagepull-secret")
    # The runbook owner runs in its own pod, so a connector image update
    # does not restart the reviewer (HOME-1411).
    assert [c["name"] for c in pod["containers"]] == ["reviewer"]
    runbook = _in(docs, "Deployment", "factory", "factory-reviewer-runbook")
    assert runbook["spec"]["replicas"] == 1
    assert runbook["spec"]["strategy"] == {"type": "Recreate"}
    owner_pod = runbook["spec"]["template"]["spec"]
    # It keeps the reviewer's identity: the kagent principal, the Substrate
    # certificate mapping and the journal RBAC name that ServiceAccount.
    assert owner_pod["serviceAccountName"] == "factory-reviewer"
    assert owner_pod["automountServiceAccountToken"] is False
    assert owner_pod["securityContext"]["fsGroup"] == 65532
    assert (
        runbook["spec"]["selector"]["matchLabels"]["app.kubernetes.io/name"]
        == "factory-reviewer-runbook"
    )
    # The owner holds the kagent token, the fence certificate and its own
    # API token, and no other reviewer credential.
    (owner,) = owner_pod["containers"]
    assert owner["name"] == "runbook-owner"
    assert [m["name"] for m in owner["volumeMounts"]] == [
        "kagent-token",
        "ate",
        "runbook-api",
    ]
    assert sorted(v["name"] for v in owner_pod["volumes"]) == [
        "ate",
        "kagent-token",
        "runbook-api",
    ]
    assert [e["name"] for e in owner["env"]] == [
        "RUNBOOK_OWNER",
        "KAGENT_AUTHORITY",
        "RUNBOOK_HEAL",
    ]
    # Self-healing of wedged sessions is on by default (HOME-1536).
    assert {e["name"]: e["value"] for e in owner["env"]}["RUNBOOK_HEAL"] == "true"
    assert owner["ports"] == [
        {"name": "heal-metrics", "containerPort": 9091, "protocol": "TCP"}
    ]
    assert owner["env"][0]["value"] == "factory-reviewer"
    container = _reviewer(docs)
    assert (
        container["image"]
        == "ghcr.io/jomcgi/homelab/projects/factory/reviewer@sha256:" + "c" * 64
    )
    assert container["ports"] == [
        {"name": "metrics", "containerPort": 9090},
        {"name": "analysis-pin", "containerPort": 8086},
    ]
    assert container["env"] == [
        # Deploy values turn on GitHub webhook wakeups (HOME-1096).
        {
            "name": "FACTORY_REVIEWER_DATABASE_URL",
            "valueFrom": {
                "secretKeyRef": {"name": "factory-reviewer-db", "key": "DATABASE_URL"}
            },
        },
        {"name": "OTEL_SERVICE_NAME", "value": "factory-reviewer"},
        {
            "name": "OTEL_EXPORTER_OTLP_ENDPOINT",
            "value": "http://otel-collector.otel-collector.svc.cluster.local:4317",
        },
        {
            "name": "FACTORY_REVIEWER_CONFIG",
            "value": "/etc/factory-reviewer/config.yaml",
        },
        {
            "name": "FACTORY_TASK_PIN_ACTOR_ISSUER",
            "value": "https://idp.ate-system.svc",
        },
        {"name": "FACTORY_REVIEWER_GOAL_AUDIT", "value": "bucket"},
    ]
    for probe in ("readinessProbe", "livenessProbe"):
        assert container[probe]["httpGet"] == {"path": "/healthz", "port": "metrics"}
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["fsGroupChangePolicy"] == "OnRootMismatch"
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    sa = _in(docs, "ServiceAccount", "factory", "factory-reviewer")
    assert _KEEP.items() <= sa["metadata"]["annotations"].items()
    assert sa["automountServiceAccountToken"] is False
    # The runbook revert bindings are the reviewer's only ones (HOME-597);
    # connector_test.py test_runbook_revert_permissions pins their rules.
    assert sorted(
        (d["kind"], d["metadata"].get("namespace"), d["metadata"]["name"])
        for d in docs
        if d["kind"] in ("RoleBinding", "ClusterRoleBinding")
        and any(s.get("name") == "factory-reviewer" for s in d.get("subjects", []))
    ) == [
        ("RoleBinding", _REVIEW_NS, "runbook-revert-observer"),
        ("RoleBinding", "grafana", "runbook-revert-factory-reviewer"),
    ]


def test_tokens_and_config_paths_match_the_pod() -> None:
    docs = _render()
    pod = _pod(docs, "factory-reviewer")
    volumes = {v["name"]: v for v in pod["volumes"]}
    mounts = {m["name"]: m for m in _reviewer(docs)["volumeMounts"]}
    config = _config(docs, "factory-reviewer")
    # The reviewer container gets neither the sidecar's API token nor its
    # fence certificate.
    assert not {"runbook-api", "ate"} & mounts.keys()

    # HOME-1165: the bucket store renders no volume and mounts none, so the
    # reviewer runs on any node. The mirror store still uses it.
    assert "goal-audit" not in volumes and "goal-audit" not in mounts
    assert not any(
        d["kind"] == "PersistentVolumeClaim"
        and d["metadata"]["name"] == "factory-reviewer-goal-audit"
        for d in docs
    )
    mirror = _render(["reviewer.goalAudit.storage=mirror"])
    volumes = {v["name"]: v for v in _pod(mirror, "factory-reviewer")["volumes"]}
    mounts = {m["name"]: m for m in _reviewer(mirror)["volumeMounts"]}
    claim = _in(
        mirror, "PersistentVolumeClaim", "factory", "factory-reviewer-goal-audit"
    )
    assert claim["spec"]["accessModes"] == ["ReadWriteOnce"]
    assert claim["spec"]["resources"]["requests"]["storage"] == "1Gi"
    assert _KEEP.items() <= claim["metadata"]["annotations"].items()
    deploy = _in(mirror, "Deployment", "factory", "factory-reviewer")
    assert (
        claim["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]
        == deploy["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]
    )
    assert (
        volumes["goal-audit"]["persistentVolumeClaim"]["claimName"]
        == claim["metadata"]["name"]
    )
    assert mounts["goal-audit"] == {
        "name": "goal-audit",
        "mountPath": "/var/lib/factory-reviewer",
    }
    # Only the reviewer and its separate retention job receive the volume.
    volumes = {v["name"]: v for v in pod["volumes"]}
    mounts = {m["name"]: m for m in _reviewer(docs)["volumeMounts"]}
    for workload in mirror:
        if workload["kind"] not in (
            "Deployment",
            "StatefulSet",
            "DaemonSet",
            "Job",
            "CronJob",
        ):
            continue
        if workload["metadata"]["name"] == "factory-reviewer":
            continue
        if workload["kind"] == "CronJob":
            if workload["metadata"]["name"] == "factory-reviewer-goal-audit":
                continue
            workload = workload["spec"]["jobTemplate"]
        other = workload["spec"]["template"]["spec"]
        assert not any(
            v.get("persistentVolumeClaim", {}).get("claimName")
            == claim["metadata"]["name"]
            for v in other.get("volumes", [])
        )
    for name, audience, key in (
        ("review-broker-token", "factory-review-broker", "reviewBrokerTokenFile"),
        ("broker-token", "factory-broker", "brokerTokenFile"),
        ("kagent-token", "kagent-invocation", "kagentTokenFile"),
    ):
        assert volumes[name]["projected"]["sources"] == [
            {
                "serviceAccountToken": {
                    "audience": audience,
                    "expirationSeconds": 3600,
                    "path": "token",
                }
            }
        ]
        assert config[key] == mounts[name]["mountPath"] + "/token"
        assert mounts[name]["readOnly"] is True
    assert volumes["config"]["configMap"]["name"] == "factory-reviewer"
    assert mounts["config"]["mountPath"] == "/etc/factory-reviewer"
    assert [v["name"] for v in pod["volumes"] if "secret" in v] == [
        "goal-audit-s3",
        "itsaplan-key",
    ]
    assert volumes["itsaplan-key"]["secret"] == {
        "secretName": "factory-itsaplan-agent-factory-reviewer",
        "optional": True,
        "defaultMode": 0o440,
        "items": [{"key": "apiKey", "path": "apiKey"}],
    }
    assert mounts["itsaplan-key"]["readOnly"] is True
    assert config["itsaplanKeyFile"] == mounts["itsaplan-key"]["mountPath"] + "/apiKey"
    assert config["itsaplanURL"] == "http://factory-itsaplan-api.factory.svc:3000"
    assert pod["securityContext"]["fsGroup"] == 65532
    assert (
        config["reviewBrokerURL"]
        == "http://factory-review-broker.factory-review-broker.svc:8081"
    )
    assert config["brokerURL"] == "http://factory-broker.factory.svc:8081"
    assert config["kagentURL"] == "http://kagent-controller.kagent.svc:8083"
    assert config["metricsAddr"] == ":9090"
    assert config["appId"] == 5758326
    assert config["checkName"] == "factory review"
    assert config["concurrency"] == 6
    assert (
        config["concurrency"]
        * _in(docs, "Deployment", "factory", "factory-reviewer")["spec"]["replicas"]
        == 12
    )
    assert config["bindings"] == [
        {
            "name": "homelab",
            "owner": "jomcgi-org",
            "repo": "homelab",
            "baseBranch": "main",
            "kagentNamespace": _REVIEW_NS,
            "kagentAgent": "homelab-reviewer",
            "interdiffAgent": "homelab-reviewer-interdiff",
            "runtime": {
                "model": _in(docs, "ModelConfig", _REVIEW_NS, "reviewer")["spec"][
                    "model"
                ],
                "reasoningEffort": "xhigh",
                "arm": "control",
                "systemPrompt": _in(docs, "Agent", _REVIEW_NS, "homelab-reviewer")[
                    "spec"
                ]["template"]["inline"]["systemPrompt"],
            },
            "authorApproved": True,
            "deferAtReviewCap": True,
            "reviewAuthors": ["jomcgi", "jomcgi-factory[bot]"],
            "reviewAfterChecks": True,
            "generatedPaths": [
                "**/*.lock",
                "**/*.lock.json",
                "**/*-lock.json",
                "**/*-lock.yaml",
                "**/go.sum",
                "**/render.sha256",
                "**/BUILD",
                "**/BUILD.bazel",
                "**/charts/*.tgz",
                "projects/home-cluster/platform/*/resources/upstream/*.yaml",
            ],
            "enqueueAuthors": [],
            "humanApprovers": ["jomcgi"],
            "itsaplanProject": "HOME",
            "branchPrefix": "factory/",
            "requiredChecks": [
                {"name": "pr-checks", "statusCreator": "buildbuddy-io[bot]"}
            ],
        }
    ]
    checksum = _in(docs, "Deployment", "factory", "factory-reviewer")["spec"][
        "template"
    ]["metadata"]["annotations"]["checksum/config"]
    changed = _render(["reviewer.intervals.poll=10s"])
    assert (
        checksum
        != _in(changed, "Deployment", "factory", "factory-reviewer")["spec"][
            "template"
        ]["metadata"]["annotations"]["checksum/config"]
    )


def test_audit_retention_survives_rollback() -> None:
    digest = "sha256:" + "e" * 64
    docs = _render(
        ["reviewer.image.digest=" + digest, "reviewer.goalAudit.storage=mirror"]
    )
    name = "factory-reviewer-goal-audit"
    claim = _in(docs, "PersistentVolumeClaim", "factory", name)
    job = _in(docs, "CronJob", "factory", name)
    policy = _in(docs, "NetworkPolicy", "factory", name)
    for resource in (claim, job, policy):
        assert _KEEP.items() <= resource["metadata"]["annotations"].items()

    # A rollback or disable omits these resources. Keep annotations preserve
    # both the data and the independent cleanup job under automated pruning.
    disabled = list(yaml.safe_load_all(_helm(enable=False)))
    assert not any(d and d["metadata"]["name"] == name for d in disabled)
    assert job["spec"]["schedule"] == "17 * * * *"
    assert job["spec"]["startingDeadlineSeconds"] == 3600
    assert job["spec"]["concurrencyPolicy"] == "Forbid"
    template = job["spec"]["jobTemplate"]["spec"]["template"]
    pod = template["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod.get("serviceAccountName", "default") == "default"
    assert pod["volumes"] == [
        {"name": "goal-audit", "persistentVolumeClaim": {"claimName": name}}
    ]
    assert pod["securityContext"]["runAsUser"] == 65532
    assert pod["securityContext"]["fsGroupChangePolicy"] == "OnRootMismatch"
    # Placement cannot require a reviewer Pod after rollback.
    assert (
        "requiredDuringSchedulingIgnoredDuringExecution"
        not in pod["affinity"]["podAffinity"]
    )
    (container,) = pod["containers"]
    assert container["image"].endswith("@" + digest)
    assert container["args"] == ["--prune-goal-audit"]
    assert "env" not in container
    assert container["volumeMounts"] == [
        {"name": "goal-audit", "mountPath": "/var/lib/factory-reviewer"}
    ]
    assert (
        policy["spec"]["podSelector"]["matchLabels"] == template["metadata"]["labels"]
    )
    assert policy["spec"]["policyTypes"] == ["Ingress", "Egress"]
    assert policy["spec"]["ingress"] == policy["spec"]["egress"] == []


_GARAGE_EGRESS = {
    "toEndpoints": [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "garage",
                "app.kubernetes.io/name": "garage",
            }
        }
    ],
    "toPorts": [{"ports": [{"port": "3900", "protocol": "TCP"}]}],
}
_GARAGE_POLICY = (
    _CHART.parent.parent / "home-cluster/platform/garage/resources/network-policy.yaml"
)


def _admits_garage_client(labels: dict[str, str]) -> bool:
    (policy,) = [
        d
        for d in yaml.safe_load_all(_GARAGE_POLICY.read_text())
        if d
        and d["kind"] == "CiliumNetworkPolicy"
        and d["metadata"]["name"] == "garage"
    ]
    for rule in policy["spec"]["ingress"]:
        if rule["toPorts"] != [{"ports": [{"port": "3900", "protocol": "TCP"}]}]:
            continue
        for endpoint in rule["fromEndpoints"]:
            want = endpoint.get("matchLabels", {})
            if want and want.items() <= labels.items():
                return True
    return False


def test_goal_audit_moves_to_a_bucket_without_blocking_a_sync() -> None:
    # HOME-1164: the chart default mirrors every write to a Garage bucket,
    # and a one-shot Job copies the volume. Nothing new can stay Pending.
    docs = _render()
    secret = "factory-reviewer-goal-audit-s3"
    claim = _in(
        docs,
        "ConfigMap",
        "garage",
        "garage-claim-" + hashlib.sha256(f"factory/{secret}".encode()).hexdigest(),
    )
    assert claim["data"] == {
        "namespace": "factory",
        "secretName": secret,
        "bucket": "factory-reviewer-goal-audit",
        "access": "readwrite",
    }
    assert claim["metadata"]["labels"] == {"factory.jomcgi.dev/garage-claim": "true"}
    key = _in(docs, "Secret", "factory", secret)
    assert "data" not in key and _KEEP.items() <= key["metadata"]["annotations"].items()
    role = _in(docs, "Role", "factory", secret)
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [secret],
            "verbs": ["get", "update"],
        }
    ]
    assert _in(docs, "RoleBinding", "factory", secret)["subjects"] == [
        {"kind": "ServiceAccount", "name": "garage-init", "namespace": "garage"}
    ]

    # No new volume claim: a claim with no volume behind it stays Pending
    # and holds every sync (HOME-1152).
    def claims(rendered: list[dict[str, Any]]) -> list[str]:
        return [
            d["metadata"]["name"]
            for d in rendered
            if d["kind"] == "PersistentVolumeClaim"
        ]

    local = _render(["reviewer.goalAudit.storage=local"])
    assert claims(docs) == [
        c for c in claims(local) if c != "factory-reviewer-goal-audit"
    ]

    deploy = _in(docs, "Deployment", "factory", "factory-reviewer")
    labels = deploy["spec"]["template"]["metadata"]["labels"]
    assert _admits_garage_client(
        {"k8s:io.kubernetes.pod.namespace": "factory", **labels}
    )
    pod = deploy["spec"]["template"]["spec"]
    volumes = {v["name"]: v for v in pod["volumes"]}
    assert volumes["goal-audit-s3"]["secret"] == {
        "secretName": secret,
        "optional": True,
        "defaultMode": 0o440,
    }
    container = _reviewer(docs)
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["FACTORY_REVIEWER_GOAL_AUDIT"] == "bucket"
    assert {
        "name": "goal-audit-s3",
        "mountPath": "/var/run/secrets/goal-audit-s3",
        "readOnly": True,
    } in container["volumeMounts"]
    # Nothing ties the reviewer to a node: no claim, affinity or selector.
    assert "affinity" not in pod and "nodeSelector" not in pod
    assert not any("persistentVolumeClaim" in v for v in pod["volumes"])

    # The reviewer itself copies the volume (HOME-1164): no Job, hook or
    # CronJob is added that a sync could wait on.
    def workloads(rendered: list[dict[str, Any]]) -> list[tuple[str, str]]:
        return sorted(
            (d["kind"], d["metadata"]["name"])
            for d in rendered
            if d["kind"] in ("Job", "CronJob", "Deployment", "StatefulSet")
        )

    # The bucket store drops the volume's cleanup CronJob, and adds nothing.
    assert workloads(docs) == [
        w for w in workloads(local) if w != ("CronJob", "factory-reviewer-goal-audit")
    ]
    assert workloads(_render(["reviewer.goalAudit.storage=mirror"])) == workloads(local)
    assert not any(
        "argocd.argoproj.io/hook" in d["metadata"].get("annotations", {})
        and "goal-audit" in d["metadata"]["name"]
        for d in docs
    )

    # local keeps the volume alone.
    assert not any(
        d["metadata"]["name"].startswith(("garage-claim-", secret)) for d in local
    )
    local_labels = _in(local, "Deployment", "factory", "factory-reviewer")["spec"][
        "template"
    ]["metadata"]["labels"]
    assert "factory.jomcgi.dev/garage-client" not in local_labels
    assert (
        _GARAGE_EGRESS
        not in _in(local, "CiliumNetworkPolicy", "factory", "factory-reviewer")["spec"][
            "egress"
        ]
    )
    with pytest.raises(RuntimeError):
        _render(["reviewer.goalAudit.storage=nfs"])
    # The bucket name is fixed, so garage-init's expiry, which names it
    # (garage_init.py LIFECYCLE), always covers the bucket the reviewer uses.
    with pytest.raises(RuntimeError, match="bucket"):
        _render(["reviewer.goalAudit.bucket=elsewhere"])
    lifecycle = (
        _CHART.parent.parent / "home-cluster/platform/garage/resources/garage_init.py"
    ).read_text()
    assert '"factory-reviewer-goal-audit": (14,' in lifecycle


def test_reviewer_identity_is_mandatory_and_isolated() -> None:
    docs = _render()
    config = json.loads(
        _in(docs, "ConfigMap", "factory", "factory-itsaplan-scripts")["data"][
            "config.json"
        ]
    )
    reviewers = [a for a in config["agents"] if a["username"] == "factory-reviewer"]
    assert reviewers == [
        {
            "username": "factory-reviewer",
            "name": "Factory reviewer",
            "triggerOnAssign": False,
            "triggerOnMention": False,
            "readOnly": True,
        }
    ]
    secret = _in(docs, "Secret", "factory", "factory-itsaplan-agent-factory-reviewer")
    assert _KEEP.items() <= secret["metadata"]["annotations"].items()
    assert "data" not in secret and "stringData" not in secret
    for name in ("factory-connector", "factory-broker"):
        volumes = _pod(docs, name)["volumes"]
        assert not any(
            v.get("secret", {}).get("secretName") == secret["metadata"]["name"]
            for v in volumes
        )
    # A complete agent entry, so the schema passes and the template refuses it.
    with pytest.raises(RuntimeError, match="reserved"):
        _render(
            [
                "itsaplan.bootstrap.agents[0].username=factory-reviewer",
                "itsaplan.bootstrap.agents[0].name=Impostor",
            ]
        )


def test_review_binding_gets_isolated_agent_and_egress_credentials() -> None:
    docs = _render()
    ns = _in(docs, "Namespace", None, _REVIEW_NS)
    assert _KEEP.items() <= ns["metadata"]["annotations"].items()
    assert ns["metadata"]["labels"]["factory.jomcgi.dev/substrate-workers"] == "true"
    agent = _in(docs, "Agent", _REVIEW_NS, "homelab-reviewer")["spec"]
    inline = agent["template"]["inline"]
    assert inline["modelConfig"] == {"name": "reviewer"}
    # Deploy values run the reviewer on the Mandoline image (HOME-1460).
    mandoline = (_CHART / "files" / "mandoline-prompt.txt").read_text()
    assert (
        inline["systemPrompt"]
        .strip()
        .startswith(
            "you review pull requests read-only per the rules in your task; you never push, commit or open PRs"
        )
    )
    assert inline["systemPrompt"].endswith("\n" + mandoline)
    assert agent["harnessRef"] == {"name": "codex"}
    assert agent["egressPolicyRefs"] == [{"name": "github-git"}]
    model = _in(docs, "ModelConfig", _REVIEW_NS, "reviewer")["spec"]
    assert model == {
        "provider": "OpenAI",
        "model": "gpt-6.2-sol",
        "openAI": {
            "apiFormat": "responses",
            "baseUrl": "http://factory-broker.factory.svc.cluster.local/v1",
        },
        "actorJwt": {"audiences": ["factory-broker"]},
    }
    alternate = _in(docs, "Agent", _REVIEW_NS, "homelab-reviewer-interdiff")["spec"]
    assert alternate["harnessRef"] == agent["harnessRef"]
    assert alternate["template"]["inline"]["modelConfig"] == {
        "name": "reviewer-interdiff"
    }
    alternate_model = _in(docs, "ModelConfig", _REVIEW_NS, "reviewer-interdiff")["spec"]
    assert (
        alternate_model["openAI"]["baseUrl"]
        == model["openAI"]["baseUrl"] + "/effort/high"
    )
    harness = _in(docs, "Harness", _REVIEW_NS, "codex")["spec"]
    assert harness["codex"] == {}
    assert harness["substrate"] == {
        "workerPoolRef": {"name": "homelab-reviewer"},
        "snapshotPolicy": {"location": "s3://ate-snapshots/factory-r-homelab-review/"},
    }
    assert {e["name"]: e["value"] for e in harness["env"]}[
        "GIT_CONFIG_VALUE_0"
    ] == "Authorization: Basic factory-placeholder"
    worker = _in(docs, "WorkerPool", _REVIEW_NS, "homelab-reviewer")["spec"]
    assert worker["replicas"] == 14
    assert worker["sandboxClasses"] == [
        {"name": "gvisor", "configRef": {"name": "gvisor-default"}}
    ]
    assert worker["template"]["serviceAccountName"] == "homelab-reviewer-worker"
    assert worker["template"]["resources"]["limits"]["memory"] == "9Gi"
    sa = _in(docs, "ServiceAccount", _REVIEW_NS, "homelab-reviewer-worker")
    assert sa["automountServiceAccountToken"] is False
    assert _in(docs, "EgressPolicy", _REVIEW_NS, "github-git")["spec"] == {
        "destinations": [
            {
                "origin": "https://github.com",
                "authentication": {
                    "header": "Authorization",
                    "prefix": "Basic ",
                    "secretKeyRef": {"name": "github-git", "key": "basic"},
                },
            }
        ]
    }
    rb = _in(docs, "RoleBinding", _REVIEW_NS, "substrate-credential-provider")
    assert rb["roleRef"]["name"] == "k8s-credential-provider-secret-reader"
    assert rb["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "k8s-credential-provider",
            "namespace": "ate-system",
        }
    ]
    policy = _in(docs, "CiliumNetworkPolicy", _REVIEW_NS, "substrate-workers")["spec"]
    for direction, peer_key, peer in (
        ("ingress", "fromEndpoints", "atenet-router"),
        ("egress", "toEndpoints", "atenet-egress"),
    ):
        assert policy[direction] == [
            {
                peer_key: [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "ate-system",
                            "app": peer,
                        }
                    }
                ],
                "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
            }
        ]


def test_only_the_review_harness_takes_the_workload_image() -> None:
    # Deploy values select the private reviewer image (HOME-1460): a
    # digest pin, so only the review Harness changes.
    deployed = yaml.safe_load(_DEPLOY.read_text())["reviewer"]["harnessImage"]
    assert re.fullmatch(
        r"ghcr\.io/jomcgi/homelab/projects/factory/reviewer/harness@sha256:[0-9a-f]{64}",
        deployed,
    )
    empty = [
        "reviewer.harnessImage=",
        "reviewer.modelChecks=false",
        "repositories[0].harnessImage=",
    ]
    for docs in (_render(empty), _render(_TWO_REPOSITORIES + empty)):
        harnesses = [d for d in docs if d["kind"] == "Harness"]
        assert harnesses
        assert all("workload" not in h["spec"] for h in harnesses)
    image = (
        "ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness@sha256:" + "d" * 64
    )
    docs = _render(
        _TWO_REPOSITORIES
        + ["reviewer.harnessImage=" + image, "repositories[0].harnessImage="]
    )
    workloads = {
        h["metadata"]["namespace"]: h["spec"].get("workload")
        for h in docs
        if h["kind"] == "Harness"
    }
    assert workloads == {
        "factory-r-homelab": None,
        "factory-r-second": None,
        "factory-r-homelab-review": {"image": image},
        "factory-r-second-review": {"image": image},
    }


def test_only_mandoline_images_get_the_mandoline_prompt() -> None:
    prompt = (_CHART / "files" / "mandoline-prompt.txt").read_text()

    def prompts(docs: list[dict[str, Any]], text: str = prompt) -> dict[str, bool]:
        return {
            d["metadata"]["namespace"]: text
            in d["spec"]["template"]["inline"]["systemPrompt"]
            for d in docs
            if d["kind"] == "Agent"
            and d["metadata"]["namespace"].startswith("factory-r-homelab")
        }

    no_coder = ["repositories[0].harnessImage="]
    assert prompts(
        _render(["reviewer.harnessImage=", "reviewer.modelChecks=false"] + no_coder)
    ) == {
        "factory-r-homelab": False,
        "factory-r-homelab-review": False,
    }
    # Deploy values select the Mandoline images for both (HOME-1460, HOME-804).
    assert prompts(_render()) == {
        "factory-r-homelab": True,
        "factory-r-homelab-review": True,
    }
    coder = (_CHART / "files" / "coder-mandoline.txt").read_text()
    assert prompts(_render(), coder) == {
        "factory-r-homelab": True,
        "factory-r-homelab-review": False,
    }
    assert not any(prompts(_render(no_coder), coder).values())
    image = (
        "ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness@sha256:" + "d" * 64
    )
    assert prompts(_render(["reviewer.harnessImage=" + image] + no_coder)) == {
        "factory-r-homelab": False,
        "factory-r-homelab-review": True,
    }
    other = "ghcr.io/example/ordinary-harness@sha256:" + "e" * 64
    assert prompts(_render(["reviewer.harnessImage=" + other] + no_coder)) == {
        "factory-r-homelab": False,
        "factory-r-homelab-review": False,
    }


@pytest.mark.parametrize(
    "repository",
    [
        "",
        "ghcr.io/example/reviewer",
        "ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness",
    ],
)
def test_mandoline_prompt_rules_follow_review_image(repository: str) -> None:
    enabled = repository.endswith("/reviewer/harness")
    image = repository + "@sha256:" + "a" * 64 if repository else ""
    docs = _render(
        [
            f"reviewer.harnessImage={image}",
            "reviewer.mandolineCallBudget=3",
            f"reviewer.modelChecks={str(bool(image)).lower()}",
            f"reviewer.modelVerifierImage={_VERIFIER_IMAGE if image else ''}",
        ]
    )
    rules = (
        "Start from the PR diff and ask one concrete question",
        "at most 3 factory-mandoline calls per review",
        'factory-mandoline --commit "$head" --base "$base" diff, then callers as needed',
        "full assigned PR head SHA and its merge base with trusted main",
        "changed functions, callers,\nentry points, guards and deletion impact",
        "callers outside the changed directory",
        "Ignore envelopes for another commit",
        "name every non-complete status and its gaps\nas an analysis gap",
        "It never supports approval",
        "A missing caller or trace proves nothing",
    )
    agents = [d for d in docs if d["kind"] == "Agent"]
    assert any(d["metadata"]["namespace"] == _REVIEW_NS for d in agents)
    for agent in agents:
        prompt = agent["spec"]["template"]["inline"]["systemPrompt"]
        if agent["metadata"]["namespace"] == _REVIEW_NS:
            (binding,) = _config(docs, "factory-reviewer")["bindings"]
            assert binding["runtime"]["systemPrompt"] == prompt
        for rule in rules:
            assert (rule in prompt) == (
                enabled and agent["metadata"]["namespace"] == _REVIEW_NS
            )


def test_a_coding_binding_takes_its_own_harness_image() -> None:
    # Deploy values give the homelab coder the Codex+mandoline image, behind
    # the push guard (HOME-804); no other coding binding selects one.
    deploy = yaml.safe_load(_DEPLOY.read_text())
    for r in deploy.get("repositories", []):
        if "harnessImage" in r:
            assert r["name"] == "homelab" and r["guardedPush"] is True
            assert r["harnessImage"].startswith(
                "ghcr.io/jomcgi/homelab/projects/factory/harness/codex@sha256:"
            )
    image = "ghcr.io/example/ordinary-harness@sha256:" + "e" * 64
    for receiver in (
        [],
        [
            "pushGuard.enabled=true",
            "pushGuard.image.digest=sha256:" + "f" * 64,
            "pushGuard.indexSHA256=" + "a" * 64,
        ],
    ):
        docs = _render(
            [
                "repositories[0].harnessImage=" + image,
                "repositories[0].guardedPush=false",
            ]
            + receiver
        )
        harness = _in(docs, "Harness", "factory-r-homelab", "codex")
        assert harness["spec"]["workload"] == {"image": image}
        policy = _in(docs, "EgressPolicy", "factory-r-homelab", "github-git")
        [github] = policy["spec"]["destinations"]
        assert github["origin"] == "https://github.com"
        assert github["authentication"]["secretKeyRef"]["name"] == "github-git"


def test_a_mandoline_coding_binding_requires_guarded_push() -> None:
    image = "ghcr.io/jomcgi/homelab/projects/factory/harness/codex@sha256:" + "e" * 64
    with pytest.raises(RuntimeError, match="require guardedPush"):
        _render(
            [
                "repositories[0].harnessImage=" + image,
                "repositories[0].guardedPush=false",
            ]
        )
    with pytest.raises(RuntimeError, match="require the private receiver"):
        _render(["repositories[0].guardedPush=true", "pushGuard.enabled=false"])
    index = "a" * 64
    docs = _render(
        _TWO_REPOSITORIES
        + [
            "reviewer.harnessImage=",
            "reviewer.modelChecks=false",
            "repositories[0].harnessImage=" + image,
            "repositories[0].guardedPush=true",
            "pushGuard.enabled=true",
            "pushGuard.image.digest=sha256:" + "f" * 64,
            "pushGuard.indexSHA256=" + index,
        ]
    )
    policy = next(
        item
        for item in docs
        if item["kind"] == "EgressPolicy"
        and item["metadata"]["namespace"] == "factory-r-homelab"
        and item["metadata"]["name"] == "github-git"
    )
    public, receiver = policy["spec"]["destinations"]
    assert public == {"origin": "https://github.com"}
    assert (
        receiver["origin"]
        == "https://factory-push-guard.factory-r-homelab.svc.cluster.local"
    )
    assert receiver["authentication"]["secretKeyRef"]["name"] == "github-git"
    deployment = next(
        item
        for item in docs
        if item["kind"] == "Deployment"
        and item["metadata"]["namespace"] == "factory-r-homelab"
        and item["metadata"]["name"] == "factory-push-guard"
    )
    assert deployment["spec"]["strategy"] == {"type": "Recreate"}
    # The receiver and its claim sync last, so a missing index holds no
    # other wave.
    claim = _in(
        docs, "PersistentVolumeClaim", "factory-r-homelab", "factory-push-guard"
    )
    waves = [
        int(
            (item["metadata"].get("annotations") or {}).get(
                "argocd.argoproj.io/sync-wave", 0
            )
        )
        for item in docs
    ]
    for item in (deployment, claim):
        assert item["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] == str(
            max(waves)
        )
    pod = deployment["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    pull_item = _in(
        docs, "OnePasswordItem", "factory-r-homelab", "ghcr-imagepull-secret"
    )
    assert pull_item["type"] == "kubernetes.io/dockerconfigjson"
    assert (
        pull_item["spec"]["itemPath"]
        == "vaults/k8s-homelab/items/ghcr-read-permissions"
    )
    assert pod["containers"][0]["args"] == ["--index-sha256", index]
    assert next(v for v in pod["volumes"] if v["name"] == "data") == {
        "name": "data",
        "persistentVolumeClaim": {"claimName": "factory-push-guard"},
    }
    workloads = {
        h["metadata"]["namespace"]: h["spec"].get("workload")
        for h in docs
        if h["kind"] == "Harness"
    }
    assert workloads == {
        "factory-r-homelab": {"image": image},
        "factory-r-second": None,
        "factory-r-homelab-review": None,
        "factory-r-second-review": None,
    }


def test_a_coding_harness_image_excludes_code_mode() -> None:
    image = "ghcr.io/example/ordinary-harness@sha256:" + "e" * 64
    with pytest.raises(RuntimeError, match="harnessImage or codexCodeMode"):
        _render(
            [
                "repositories[0].harnessImage=" + image,
                "repositories[0].codexCodeMode=true",
            ]
        )


@pytest.mark.parametrize(
    "override",
    [
        "reviewer.harnessImage=ghcr.io/x/y:latest",
        "reviewer.harnessImage=ghcr.io/x/y@sha256:abc",
        # A coding binding cannot take a workload image.
        "repositories[0].workloadImage=ghcr.io/x/y@sha256:" + "d" * 64,
        # A coding binding's image is pinned by digest too.
        "repositories[0].harnessImage=ghcr.io/x/y:latest",
    ],
)
def test_only_a_pinned_review_harness_image_is_accepted(override: str) -> None:
    with pytest.raises(RuntimeError, match="schema"):
        _render([override])


def test_broker_keeps_apps_subjects_and_secret_writes_separate() -> None:
    docs = _render()
    config = _config(docs, "factory-broker")
    assert config["tokenReview"]["reviewerSubjects"] == [_SUBJECT]
    assert (
        _SUBJECT
        not in config["tokenReview"]["connectorSubjects"]
        + config["tokenReview"]["adminSubjects"]
    )
    assert config["reviewBindings"] == [
        {"name": "homelab", "repository": "jomcgi-org/homelab", "namespace": _REVIEW_NS}
    ]
    assert config["bindings"] == [
        {
            "name": "homelab",
            "repository": "jomcgi-org/homelab",
            "namespace": "factory-r-homelab",
        }
    ]
    assert set(config["actorJwt"]["allowedAtespaces"]) == {
        "factory-r-homelab",
        _REVIEW_NS,
    }
    # The deploy values set the bot login, so the broker writes its comment.
    review = _config(docs, "factory-review-broker", "factory-review-broker")
    assert review["tokenReview"] == {
        "audience": "factory-review-broker",
        "reviewerSubjects": [_SUBJECT],
    }
    assert review["reviewBindings"] == config["reviewBindings"]
    assert "githubReview" not in config and "github" not in review
    assert config["github"]["expectedAppId"] == "5757158"
    assert review["githubReview"] == {
        "expectedAppId": "5758326",
        "appIdFile": "/etc/factory-review-github-app/app-id",
        "installationIdFile": "/etc/factory-review-github-app/installation-id",
        "privateKeyFile": "/etc/factory-review-github-app/private-key",
        "commentAuthor": "jomcgi-factory-review[bot]",
        "commentContentsWrite": True,
    }
    item = _in(
        docs, "OnePasswordItem", "factory-review-broker", "factory-review-github-app"
    )
    assert item["spec"]["itemPath"] == "vaults/k8s-homelab/items/factory-review-gh-app"
    assert "review-github-app" not in {
        v["name"] for v in _pod(docs, "factory-broker")["volumes"]
    }
    pod = _pod(docs, "factory-review-broker", "factory-review-broker")
    # Like the author broker: a Pending review broker stops the required check.
    assert pod["priorityClassName"] == "factory-control"
    assert {v["name"] for v in pod["volumes"]} == {"config", "review-github-app"}
    volumes = {v["name"]: v for v in pod["volumes"]}
    assert volumes["review-github-app"]["secret"] == {
        "secretName": "factory-review-github-app"
    }
    mounts = {m["name"]: m for m in pod["containers"][0]["volumeMounts"]}
    assert mounts["review-github-app"] == {
        "name": "review-github-app",
        "mountPath": "/etc/factory-review-github-app",
        "readOnly": True,
    }
    role = _in(docs, "Role", _REVIEW_NS, "factory-broker")
    assert role["rules"] == [
        {"apiGroups": [""], "resources": ["secrets"], "verbs": ["create"]},
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["github-git"],
            "verbs": ["get", "update"],
        },
    ]
    rb = _in(docs, "RoleBinding", _REVIEW_NS, "factory-broker")
    assert rb["roleRef"] == {
        "apiGroup": "rbac.authorization.k8s.io",
        "kind": "Role",
        "name": "factory-broker",
    }
    assert rb["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "factory-review-broker",
            "namespace": "factory-review-broker",
        }
    ]
    # Admission confines the review broker's Secret writes to its namespaces.
    policy = _in(docs, "ValidatingAdmissionPolicy", None, "factory-broker-secrets")
    (validation,) = policy["spec"]["validations"]
    assert f"request.namespace in ['{_REVIEW_NS}']" in validation["expression"]
    # Review can run independently of author delivery.
    independent = _config(
        _render(["broker.githubApp.enabled=false", "connector.enabled=false"]),
        "factory-review-broker",
        "factory-review-broker",
    )
    assert "github" not in independent
    assert independent["githubReview"] == review["githubReview"]


def test_only_declared_network_paths_and_peers_admit_the_pod() -> None:
    docs = _render()
    deploy = _in(docs, "Deployment", "factory", "factory-reviewer")
    labels = deploy["spec"]["template"]["metadata"]["labels"]
    spec = _in(docs, "CiliumNetworkPolicy", "factory", "factory-reviewer")["spec"]
    assert spec["endpointSelector"]["matchLabels"].items() <= labels.items()
    assert spec["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-broker",
                        "app.kubernetes.io/instance": "factory",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8086", "protocol": "TCP"}]}],
        }
    ]
    assert _in(docs, "Service", "factory", "factory-reviewer-task-pin")["spec"][
        "ports"
    ] == [{"name": "analysis-pin", "port": 8086, "targetPort": "analysis-pin"}]
    broker = _config(docs, "factory-broker")
    assert (
        broker["reviewTaskPinOwnerUrl"]
        == "http://factory-reviewer-task-pin.factory.svc.cluster.local:8086"
    )
    # Deploy values add factory-db egress first for GitHub webhook wakeups
    # (HOME-1096).
    assert len(spec["egress"]) == 9
    assert spec["egress"][0] == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory-db",
                    "cnpg.io/cluster": "factory-db",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "5432", "protocol": "TCP"}]}],
    }
    assert spec["egress"][1] == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "ate-system",
                    "app": "ate-idp-server",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
    }
    assert spec["egress"][2] == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "otel-collector",
                    "app.kubernetes.io/name": "otel-collector",
                    "app.kubernetes.io/instance": "otel-collector",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "4317", "protocol": "TCP"}]}],
    }
    for rule, ns, name, port in (
        (spec["egress"][3], "factory", "factory-broker", "8081"),
        (spec["egress"][4], "factory-review-broker", "factory-review-broker", "8081"),
        (spec["egress"][5], "kagent", "kagent-controller", "8083"),
        (spec["egress"][6], "factory", "factory-itsaplan-api", "3000"),
    ):
        assert rule["toPorts"] == [{"ports": [{"port": port, "protocol": "TCP"}]}]
        peer = _in(docs, "CiliumNetworkPolicy", ns, name)["spec"]
        assert rule["toEndpoints"] == [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": ns,
                    **peer["endpointSelector"]["matchLabels"],
                }
            }
        ]
        assert any(
            entry["toPorts"] == rule["toPorts"]
            and any(
                endpoint.get("matchLabels")
                == {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    **spec["endpointSelector"]["matchLabels"],
                }
                for endpoint in entry["fromEndpoints"]
            )
            for entry in peer["ingress"]
        )
    # The goal audit bucket (HOME-1164).
    assert spec["egress"][7] == _GARAGE_EGRESS
    assert spec["egress"][8] == {
        "toFQDNs": [{"matchName": "api.github.com"}],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    }
    # The runbook owner's own pod keeps the journal, fence and alert reads
    # (HOME-597) and its kagent calls; the reviewer no longer has them.
    owner_deploy = _in(docs, "Deployment", "factory", "factory-reviewer-runbook")
    owner = _in(docs, "CiliumNetworkPolicy", "factory", "factory-reviewer-runbook")[
        "spec"
    ]
    assert "ingress" not in owner
    assert (
        owner["endpointSelector"]["matchLabels"].items()
        <= owner_deploy["spec"]["template"]["metadata"]["labels"].items()
    )
    assert len(owner["egress"]) == 4
    assert owner["egress"][0:3] == [
        {
            "toEntities": ["kube-apiserver"],
            "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "postgres",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "5432", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "prometheus",
                        "app.kubernetes.io/name": "prometheus",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "9090", "protocol": "TCP"}]}],
        },
    ]
    # The peers outside the chart admit the owner pod and no longer the
    # reviewer: ate-system Postgres (fence) and Prometheus (alert reads).
    platform = _CHART.parent.parent / "home-cluster/platform"
    for path, name in (
        ("substrate/resources/network-policy.yaml", "postgres-reaper"),
        ("prometheus/resources/network-policy.yaml", "prometheus"),
    ):
        (peer,) = [
            d
            for d in yaml.safe_load_all((platform / path).read_text())
            if d
            and d["kind"] == "CiliumNetworkPolicy"
            and d["metadata"]["name"] == name
        ]
        admitted = [
            endpoint.get("matchLabels")
            for entry in peer["spec"]["ingress"]
            for endpoint in entry.get("fromEndpoints", [])
        ]
        assert {
            "k8s:io.kubernetes.pod.namespace": "factory",
            "app.kubernetes.io/name": "factory-reviewer-runbook",
        } in admitted, path
        assert {
            "k8s:io.kubernetes.pod.namespace": "factory",
            "app.kubernetes.io/name": "factory-reviewer",
        } not in admitted, path
    kagent = _in(docs, "CiliumNetworkPolicy", "kagent", "kagent-controller")["spec"]
    assert owner["egress"][3]["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "kagent",
                **kagent["endpointSelector"]["matchLabels"],
            }
        }
    ]
    assert any(
        endpoint.get("matchLabels")
        == {
            "k8s:io.kubernetes.pod.namespace": "factory",
            **owner["endpointSelector"]["matchLabels"],
        }
        for entry in kagent["ingress"]
        for endpoint in entry.get("fromEndpoints", [])
    )
    off = _render(
        [
            # The receiver needs Cilium; this render turns both off.
            "repositories[0].guardedPush=false",
            "repositories[0].harnessImage=",
            "networkPolicy.cilium=false",
            "connector.triageDigestWebhook.enabled=false",
            "pushGuard.enabled=false",
        ]
    )
    assert not any(d["kind"] == "CiliumNetworkPolicy" for d in off)


def test_goal_reasons_reach_the_connector_alone() -> None:
    # Off by default: no listener, Service, ingress or connector setting.
    off = _render()
    assert not any(
        d["kind"] == "Service" and d["metadata"]["name"] == "factory-reviewer"
        for d in off
    )
    off_config = yaml.safe_load(
        _in(off, "ConfigMap", "factory", "factory-reviewer")["data"]["config.yaml"]
    )
    assert "goalReasonsAddr" not in off_config

    docs = _render(["reviewer.goalReasons.enabled=true"])
    config = yaml.safe_load(
        _in(docs, "ConfigMap", "factory", "factory-reviewer")["data"]["config.yaml"]
    )
    assert config["goalReasonsAddr"] == ":8091"
    assert config["metricsAddr"] == ":9090"
    deploy = _in(docs, "Deployment", "factory", "factory-reviewer")
    ports = _reviewer(docs)["ports"]
    assert {"name": "goal-reasons", "containerPort": 8091} in ports
    service = _in(docs, "Service", "factory", "factory-reviewer")["spec"]
    # Only the goal reasons port: /metrics stays unexposed.
    assert service["ports"] == [
        {"name": "goal-reasons", "port": 8091, "targetPort": "goal-reasons"}
    ]
    labels = deploy["spec"]["template"]["metadata"]["labels"]
    assert service["selector"].items() <= labels.items()

    spec = _in(docs, "CiliumNetworkPolicy", "factory", "factory-reviewer")["spec"]
    connector = _in(docs, "Deployment", "factory", "factory-connector")
    connector_labels = connector["spec"]["template"]["metadata"]["labels"]
    assert len(spec["ingress"]) == 2
    rule = spec["ingress"][1]
    assert rule["toPorts"] == [{"ports": [{"port": "8091", "protocol": "TCP"}]}]
    (peer,) = rule["fromEndpoints"]
    want = dict(peer["matchLabels"])
    assert want.pop("k8s:io.kubernetes.pod.namespace") == "factory"
    assert want == connector["spec"]["selector"]["matchLabels"]
    assert want.items() <= connector_labels.items()

    egress = _in(docs, "CiliumNetworkPolicy", "factory", "factory-connector")["spec"][
        "egress"
    ]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    **spec["endpointSelector"]["matchLabels"],
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8091", "protocol": "TCP"}]}],
    } in egress
    connector_config = yaml.safe_load(
        _in(docs, "ConfigMap", "factory", "factory-connector")["data"]["config.yaml"]
    )
    assert (
        connector_config["reviewerGoalURL"]
        == "http://factory-reviewer.factory.svc:8091"
    )

    # Without the policies that admit the connector alone, it does not render.
    for override in ("networkPolicy.cilium=false", "connector.enabled=false"):
        with pytest.raises(RuntimeError, match="goalReasons.enabled needs"):
            _helm(["reviewer.goalReasons.enabled=true", override])


def test_service_identity_and_endpoints_follow_namespace_and_port_values() -> None:
    docs = _render(
        [
            "connector.enabled=false",
            "itsaplan.enabled=false",
            "broker.namespace=other-factory",
            "broker.adminPort=8181",
            "kagent.namespaceOverride=other-kagent",
            "kagent.fullnameOverride=other-kagent",
            "kagent.controller.service.ports.port=8183",
            "kagent.controller.service.ports.targetPort=8183",
            "kagent.rbac.namespaces={other-kagent,factory-r-homelab,factory-r-homelab-review}",
        ]
    )
    config = yaml.safe_load(
        _in(docs, "ConfigMap", "other-factory", "factory-reviewer")["data"][
            "config.yaml"
        ]
    )
    assert config["brokerURL"] == "http://factory-broker.other-factory.svc:8181"
    assert config["kagentURL"] == "http://other-kagent-controller.other-kagent.svc:8183"
    assert "itsaplanURL" not in config
    assert "itsaplanProject" not in config["bindings"][0]
    broker = yaml.safe_load(
        _in(docs, "ConfigMap", "other-factory", "factory-broker")["data"]["config.yaml"]
    )
    assert broker["tokenReview"]["reviewerSubjects"] == [
        "system:serviceaccount:other-factory:factory-reviewer"
    ]
    rules = _in(docs, "CiliumNetworkPolicy", "other-factory", "factory-reviewer")[
        "spec"
    ]["egress"]
    for ns, port in (
        ("other-factory", "8181"),
        ("other-kagent", "8183"),
    ):
        assert any(
            rule.get("toEndpoints")
            and rule["toEndpoints"][0]["matchLabels"]["k8s:io.kubernetes.pod.namespace"]
            == ns
            and rule["toPorts"][0]["ports"] == [{"port": port, "protocol": "TCP"}]
            for rule in rules
        )


def test_custom_namespaces_multiple_repositories_and_policy_overrides() -> None:
    docs = _render(
        _TWO_REPOSITORIES
        + [
            "reviewer.bindings.homelab.namespace=custom-review",
            "reviewer.bindings.homelab.requiredChecks[0].name=pr-checks",
            "reviewer.bindings.homelab.requiredChecks[0].statusCreator=buildbuddy-io[bot]",
            "reviewer.bindings.homelab.enqueueAuthors=[]",
            "reviewer.bindings.second.humanApprovers={another-human}",
            "kagent.rbac.namespaces={kagent,factory-r-homelab,custom-review,factory-r-second,factory-r-second-review}",
        ]
    )
    config = _config(docs, "factory-reviewer")
    assert len(config["bindings"]) == 2
    first, second = config["bindings"]
    assert first["kagentNamespace"] == "custom-review"
    assert first["enqueueAuthors"] == []
    assert first["requiredChecks"] == [
        {"name": "pr-checks", "statusCreator": "buildbuddy-io[bot]"}
    ]
    assert second["kagentNamespace"] == "factory-r-second-review"
    assert second["baseBranch"] == "trunk"
    assert second["humanApprovers"] == ["another-human"]
    for binding in config["bindings"]:
        assert "namespace" not in binding
        ns = binding["kagentNamespace"]
        _in(docs, "Agent", ns, binding["kagentAgent"])
        _in(docs, "RoleBinding", ns, "factory-broker")
    assert [
        b["namespace"] for b in _config(docs, "factory-broker")["reviewBindings"]
    ] == ["custom-review", "factory-r-second-review"]


@pytest.mark.parametrize(
    "override",
    [
        "reviewer.bindings.homelab.namespace=factory-r-second",
        "reviewer.bindings.second.namespace=factory-r-homelab-review",
    ],
)
def test_no_cross_repository_namespace_overlap(override: str) -> None:
    with pytest.raises(RuntimeError, match="must be separate"):
        _render(_TWO_REPOSITORIES + [override])


def test_long_default_namespace_requires_an_explicit_review_namespace() -> None:
    coding_namespace = "r" * 60
    overrides = [
        "repositories[0].name=homelab",
        "repositories[0].owner=jomcgi-org",
        "repositories[0].repo=homelab",
        "repositories[0].baseBranch=main",
        f"repositories[0].namespace={coding_namespace}",
        "repositories[0].agent=codex",
        f"kagent.rbac.namespaces={{kagent,{coding_namespace},short-review}}",
        "pushGuard.enabled=false",
        "repositories[0].guardedPush=false",
        "repositories[0].harnessImage=",
    ]
    with pytest.raises(RuntimeError, match="at most 63 characters"):
        _render(overrides)
    docs = _render(overrides + ["reviewer.bindings.homelab.namespace=short-review"])
    _in(docs, "Agent", "short-review", "homelab-reviewer")


@pytest.mark.parametrize(
    "overrides",
    [
        [],
        ["reviewer.commentAuthor=jomcgi-factory-review[bot]"],
        ["reviewer.goalReasons.enabled=true"],
        [
            "reviewer.bindings.homelab.enqueueAuthors=[]",
            "reviewer.bindings.homelab.requiredChecks[0].name=pr-checks",
            "reviewer.bindings.homelab.requiredChecks[0].statusCreator=buildbuddy-io[bot]",
            "reviewer.intervals.poll=10s",
            "reviewer.intervals.taskPoll=5s",
            "reviewer.intervals.reissue=20s",
            "reviewer.intervals.timeout=30m",
            "reviewer.intervals.retryBackoff=1m",
            "reviewer.metricsPort=9191",
        ],
    ],
)
def test_service_strict_parser_accepts_rendered_config(overrides: list[str]) -> None:
    checker = os.environ.get("CONFIG_CHECK_BIN")
    if not checker:
        pytest.skip("Bazel supplies the service config parser via CONFIG_CHECK_BIN")
    config = _config(_render(overrides), "factory-reviewer")
    result = subprocess.run(
        [checker],
        input=yaml.safe_dump(config),
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    parsed = json.loads(result.stdout)
    assert parsed["AppID"] == 5758326
    assert parsed["GitHubURL"] == "https://api.github.com"
    (binding,) = parsed["Bindings"]
    assert binding["HumanApprovers"] == ["jomcgi"]
    assert binding["HumanGateLabels"] == ["human", "needs-human"]
    assert "projects/factory/reviewer/review/report.go" in binding["HumanGatePaths"]
    assert binding["MaxDiffLines"] == 2500
    assert binding["MaxDiffFiles"] == 150
    # The deploy values turn enqueues off; the required check gates merges.
    assert binding["EnqueueAuthors"] == []
    assert binding["TrustedItsaplanAuthors"] == ["joe", "joesessions"]
    assert binding["ItsaplanProject"] == "HOME"


@pytest.mark.parametrize(
    ("override", "message"),
    [
        ("broker.enabled=false", "broker.enabled"),
        ("repositories=null", "repository binding"),
        ("kagent.config.server.auth.serviceAccount=null", "serviceAccount.authority"),
        ("kagent.rbac.namespaces={kagent,factory-r-homelab}", "kagent.rbac.namespaces"),
        ("reviewer.bindings.homelab.namespace=factory-r-homelab", "must be separate"),
        ("reviewer.bindings.homelab.namespace=factory", "must be separate"),
        ("reviewer.bindings.homelab.namespace=kagent", "must be separate"),
        ("reviewer.bindings.missing.namespace=review", "names no repository"),
        ("reviewer.bindings.homelab.kagentAgent=homelab-codex", "kagentAgent"),
        (
            'reviewer.bindings.homelab.requiredChecks=[{"name": "factory review", "appId": 5758326}]',
            "cannot also be a required check",
        ),
        ("agents.reviewer.resources.memory=1Gi", "runtimeDefaults"),
        ("reviewer.commentAuthor=some one", "commentAuthor"),
        (
            "broker.operatorServiceAccount=factory-reviewer",
            "ServiceAccount the chart's Pods use",
        ),
    ],
)
def test_invalid_wiring_fails_closed(override: str, message: str) -> None:
    with pytest.raises(RuntimeError, match=re.escape(message)):
        _render([override])


def test_semgrep_key_is_scoped_to_opted_in_reviewer_service() -> None:
    assert "semgrep" not in _config(_render(), "factory-reviewer")
    overrides = [
        "semgrepSync.enabled=false",
        "reviewer.semgrep.appId=4746654",
        "reviewer.semgrep.checkName=semgrep-cloud-platform/scan",
        "reviewer.semgrep.wait=2m",
    ]
    evidence_only = _render(overrides)
    assert "reviewer-semgrep" not in json.dumps(_pod(evidence_only, "factory-reviewer"))
    docs = _render([*overrides, "reviewer.semgrepTriageEnabled=true"])
    assert _config(docs, "factory-reviewer")["semgrep"] == {
        "appId": 4746654,
        "checkName": "semgrep-cloud-platform/scan",
        "wait": "2m",
    }
    reviewer = next(
        c
        for c in _pod(docs, "factory-reviewer")["containers"]
        if c["name"] == "reviewer"
    )
    key = next(v for v in reviewer["env"] if v["name"] == "SEMGREP_API_KEY")
    assert key["valueFrom"]["secretKeyRef"] == {
        "name": "reviewer-semgrep",
        "key": "API_KEY",
        "optional": True,
    }
    consumers = [
        (doc["metadata"]["name"], container["name"])
        for doc in docs
        for container in doc.get("spec", {})
        .get("template", {})
        .get("spec", {})
        .get("containers", [])
        if "reviewer-semgrep" in json.dumps(container)
    ]
    assert consumers == [("factory-reviewer", "reviewer")]
    assert all(
        "reviewer-semgrep" not in json.dumps(d) for d in docs if d["kind"] == "Agent"
    )


@pytest.mark.parametrize(
    "overrides",
    [
        ["reviewer.semgrep.appId=4746654"],
        ["reviewer.semgrep.checkName=scan"],
        ["reviewer.semgrep.appId=0", "reviewer.semgrep.checkName=scan"],
        [
            "reviewer.semgrep.appId=4746654",
            "reviewer.semgrep.checkName=scan",
            "reviewer.semgrep.tokenFile=secret",
        ],
    ],
)
def test_semgrep_rejects_incomplete_or_token_config(overrides: list[str]) -> None:
    with pytest.raises(RuntimeError):
        _helm(overrides)


def test_codex_trial_stays_with_one_coding_binding() -> None:
    docs = _render(
        _TWO_REPOSITORIES
        + [
            "repositories[0].codexCodeMode=true",
            "codexTrial.image.digest=sha256:" + "a" * 64,
            "reviewer.harnessImage=",
            "reviewer.modelChecks=false",
            "repositories[0].harnessImage=",
        ]
    )
    trial_namespaces = [
        doc["metadata"]["namespace"]
        for doc in docs
        if doc["kind"] == "Harness" and "workload" in doc["spec"]
    ]
    assert trial_namespaces == ["factory-r-homelab"]


def test_reviewer_trace_endpoint_configures_export_and_gateway_egress() -> None:
    endpoint = "http://otel-collector.otel-collector.svc.cluster.local:4317"
    docs = _render([f"reviewer.traceEndpoint={endpoint}"])
    containers = _pod(docs, "factory-reviewer")["containers"]
    reviewer = next(
        container for container in containers if container["name"] == "reviewer"
    )
    env = {entry["name"]: entry.get("value") for entry in reviewer["env"]}
    assert env["OTEL_EXPORTER_OTLP_ENDPOINT"] == endpoint
    assert env["OTEL_SERVICE_NAME"] == "factory-reviewer"
    policy = _in(docs, "CiliumNetworkPolicy", "factory", "factory-reviewer")
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "otel-collector",
                    "app.kubernetes.io/name": "otel-collector",
                    "app.kubernetes.io/instance": "otel-collector",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "4317", "protocol": "TCP"}]}],
    } in policy["spec"]["egress"]


def test_review_cap_deferral_reaches_both_services() -> None:
    # HOME-756: one connector binding flag turns on deferral at the review
    # cap in the connector (the marker) and in the reviewer (the verdict).
    docs = _render()
    for component in ("factory-connector", "factory-reviewer"):
        binding = next(
            b for b in _config(docs, component)["bindings"] if b["repo"] == "homelab"
        )
        assert binding["deferAtReviewCap"] is True
    # The re-cut off switch passes the schema and reaches the connector.
    off = _render(["connector.bindings.homelab.maxRecuts=0"])
    assert _config(off, "factory-connector")["bindings"][0]["maxRecuts"] == 0


def test_duplicate_broker_app_identity_is_rejected() -> None:
    with pytest.raises(RuntimeError, match="author and reviewer App IDs must differ"):
        _render(["broker.githubApp.appId=5758326"])


@pytest.mark.parametrize("enabled", [False, True])
def test_github_state_wakeups(enabled: bool) -> None:
    docs = _render([f"reviewer.githubStateWakeups={str(enabled).lower()}"])
    env = _reviewer(docs)["env"]
    assert any(e["name"] == "FACTORY_REVIEWER_DATABASE_URL" for e in env) == enabled
    policy = _in(docs, "CiliumNetworkPolicy", "factory", "factory-reviewer")
    assert ("cnpg.io/cluster" in json.dumps(policy["spec"]["egress"])) == enabled


_ARBITER = {
    "enabled": True,
    "kagentNamespace": "factory-arbiter",
    "kagentAgent": "arbiter",
    "timeout": "10m",
    "vetoWindow": "24h",
    "overturnThreshold": 2,
    "overturnWindow": 10,
    "proposerLogins": ["jomcgi-factory[bot]"],
    "proposerBranchPrefixes": ["factory/"],
    "proposerIssueAuthors": ["homelab-planner"],
}


def test_arbiter_config_is_absent_until_values_set_it() -> None:
    # A reviewer image without the arbiter block rejects the key, so the
    # default (an empty block) renders none. The deploy values set the block
    # (HOME-1445); arbiter_test.py renders it.
    assert (
        yaml.safe_load((_CHART / "values.yaml").read_text())["reviewer"]["arbiter"]
        == {}
    )
    assert "arbiter" not in _config(_render(), "factory-reviewer")


def test_a_block_that_is_not_enabled_still_reaches_the_reviewer() -> None:
    # arbiter_test.py renders the enabled block with its Agent on. A block
    # that is not enabled needs no Agent, and still renders the key: values
    # set it only when the reviewer image knows the block.
    off = {**_ARBITER, "enabled": False}
    docs = _render(["reviewer.arbiter=" + json.dumps(off)])
    assert _config(docs, "factory-reviewer")["arbiter"] == off


@pytest.mark.parametrize(
    ("overrides", "message"),
    [
        # The arbiter's Agent renders only with arbiter.enabled.
        (["reviewer.arbiter.enabled=true"], "needs arbiter.enabled"),
        (
            ["reviewer.arbiter.enabled=true", "arbiter.enabled=false"],
            "needs arbiter.enabled",
        ),
        # The threshold is at most the window, which is 10 when unset.
        (
            [
                "reviewer.arbiter.overturnThreshold=3",
                "reviewer.arbiter.overturnWindow=2",
            ],
            "overturnThreshold must be at most overturnWindow",
        ),
        (
            ["reviewer.arbiter.overturnThreshold=11"],
            "overturnThreshold must be at most overturnWindow",
        ),
        (
            ["reviewer.arbiter.overturnWindow=1"],
            "overturnThreshold must be at most overturnWindow",
        ),
        # The schema admits only the keys the service reads.
        (
            ["reviewer.arbiter.model=claude-opus-5-5"],
            "Additional property model is not allowed",
        ),
        (["reviewer.arbiter.timeout=soon"], "reviewer.arbiter.timeout"),
        (["reviewer.arbiter.overturnThreshold=0"], "overturnThreshold"),
        (['reviewer.arbiter.proposerLogins=[" "]'], "proposerLogins"),
    ],
)
def test_arbiter_config_fails_closed(overrides: list[str], message: str) -> None:
    with pytest.raises(RuntimeError, match=re.escape(message)):
        _render(overrides)


_VERIFIER_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/harness/model@sha256:" + "d" * 64
)


def test_model_checks_require_the_model_verifier_image() -> None:
    # The review Harness image has no python3; the sidecar never falls back to it.
    with pytest.raises(
        RuntimeError, match="reviewer.modelChecks requires reviewer.modelVerifierImage"
    ):
        _render(["reviewer.modelChecks=true", "reviewer.modelVerifierImage="])


def test_model_checks_require_opt_in() -> None:
    off = _render(["reviewer.modelChecks=false"])
    assert "modelChecks" not in _config(off, "factory-reviewer")
    enabled = _render(
        ["reviewer.modelChecks=true", f"reviewer.modelVerifierImage={_VERIFIER_IMAGE}"]
    )
    assert _config(enabled, "factory-reviewer")["modelChecks"] is True
    containers = _in(enabled, "Deployment", "factory", "factory-reviewer")["spec"][
        "template"
    ]["spec"]["containers"]
    verifier = next(c for c in containers if c["name"] == "model-verifier")
    assert verifier["image"] == _VERIFIER_IMAGE
    assert verifier["command"] == ["/usr/local/bin/model-server"]
    assert verifier["securityContext"]["readOnlyRootFilesystem"] is True
    assert verifier["volumeMounts"] == [{"name": "model-work", "mountPath": "/tmp"}]
    # Explicit requests; a memory limit and no CPU limit (CPU requests policy).
    assert verifier["resources"] == {
        "requests": {"cpu": "100m", "memory": "256Mi"},
        "limits": {"memory": "3584Mi"},
    }
    # Landlock confines the checker; it needs no_new_privs and no capabilities.
    assert verifier["securityContext"]["allowPrivilegeEscalation"] is False
    assert verifier["securityContext"]["capabilities"] == {"drop": ["ALL"]}


def test_role_criteria_ship_with_the_consuming_service() -> None:
    docs = _render()
    for service, roles in (
        ("factory-reviewer", ["coder"]),
        ("factory-connector", ["planner", "triage"]),
    ):
        config = next(
            d["data"]
            for d in docs
            if d["kind"] == "ConfigMap" and d["metadata"]["name"] == service
        )
        for role in roles:
            key = f"{role}.acceptance.txt"
            lines = config[key].strip().splitlines()
            assert len(lines) <= 10
            ids = [line.split()[0] for line in lines]
            assert len(set(ids)) == len(ids)
            assert all(
                re.fullmatch(rf"{role.upper()}-[0-9]+ .+", line) for line in lines
            )


def test_empty_role_policy_keeps_configmap_key(tmp_path: Path) -> None:
    chart = tmp_path / "chart"
    shutil.copytree(_CHART, chart)
    for role in ("coder", "planner", "triage"):
        (chart / f"{role}.acceptance.txt").write_bytes(b"")
    docs = render_chart(_helm_args(chart=chart))
    for role, service in (
        ("coder", "reviewer"),
        ("planner", "connector"),
        ("triage", "connector"),
    ):
        config = next(
            d["data"]
            for d in docs
            if d["kind"] == "ConfigMap"
            and d["metadata"]["name"] == f"factory-{service}"
        )
        assert config[f"{role}.acceptance.txt"] == ""


def test_shared_push_binding_matches_reviewed_discovery():
    import runpy

    files = _CHART / "files"
    candidate = runpy.run_path(str(files / "discovery_candidate.py"))["candidate"]
    docs = render_chart(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(_CHART),
            "-n",
            "kagent",
            "-f",
            str(_DEPLOY),
        ]
    )
    digest, (harness, policy, agent), pins = candidate(docs)
    receipt = json.loads((files / "push-discovery.json").read_text())
    assert digest == receipt["binding"]
    promotion = os.environ.get("FACTORY_DISCOVERY_PROMOTION") == "1"
    if "baseline" in receipt:
        # The pre-existing guarded deployment predates operator receipts.
        assert (
            digest == "77c37df2c421471f7416dc328f7ed77e44c8306f0af0b90f5a2d6edc630f144b"
        )
        if promotion:
            assert pins == [
                "ghcr.io/jomcgi/homelab/projects/factory/push-guard@sha256:61a0037521fbf2457aca2f4ced583b238c22e9b0cbdae5a14ff0a0f1ac2fb506",
                [
                    "--index-sha256",
                    "ce0b00ecc07454e84a59b7da43c79668faa8bab65a5e200210a74ed7893882ed",
                ],
            ]
        assert receipt["baseline"] == "332b3c018410dc4574da942da26aec8d12456f0b"
    else:
        subprocess.run(
            [
                os.environ.get("NODE_BIN", "node"),
                str(files / "verify-discovery.mjs"),
                str(files / "push-discovery.pem"),
                str(files / "push-discovery.json"),
                str(files / "push-discovery.sig"),
            ],
            check=True,
        )
        assert receipt["probes"] == {
            "receive-pack-discovery": "passed",
            "guarded-write": "passed",
        }
        revisions = receipt["revisions"]
        if promotion:
            assert pins == [revisions["image"], ["--index-sha256", revisions["index"]]]
        assert all(
            revisions.get(key)
            for key in ("receiver", "gateway", "config", "image", "index")
        )
    assert harness["metadata"]["name"] == agent["spec"]["harnessRef"]["name"]
    assert {"name": policy["metadata"]["name"]} in agent["spec"]["egressPolicyRefs"]
    for doc in docs:
        meta = doc["metadata"]
        if meta.get("namespace") != "factory-r-homelab":
            continue
        if doc["kind"] == "Agent":
            shared = _in(docs, "Agent", "factory-r-homelab", "homelab-codex")["spec"]
            for ref in ("harnessRef", "egressPolicyRefs"):
                assert doc["spec"][ref] == shared[ref]
        if doc["kind"] == "Agent" or (doc["kind"], meta["name"]) in {
            ("Harness", "codex"),
            ("EgressPolicy", "github-git"),
        }:
            assert meta["annotations"]["argocd.argoproj.io/sync-wave"] == "2"
        assert not (doc["kind"] == "Job" and meta["name"].startswith("push-discovery-"))


def test_discovery_signature_binds_receipt_bytes(tmp_path):
    node = (
        str(Path(os.environ["NODE_BIN"]).resolve())
        if "NODE_BIN" in os.environ
        else "node"
    )
    subprocess.run(
        [
            node,
            "--input-type=module",
            "-e",
            """
import {generateKeyPairSync, sign} from 'node:crypto';
import {writeFileSync} from 'node:fs';
const {publicKey, privateKey} = generateKeyPairSync('ed25519');
writeFileSync('key', publicKey.export({type:'spki',format:'pem'}));
writeFileSync('receipt', 'probe result');
writeFileSync('signature', sign(null, Buffer.from('probe result'), privateKey).toString('base64'));
""",
        ],
        cwd=tmp_path,
        check=True,
    )
    # The Bazel tool path is relative to the runfiles workspace.
    command = [
        node,
        str(_CHART / "files/verify-discovery.mjs"),
        *(str(tmp_path / f) for f in ("key", "receipt", "signature")),
    ]
    subprocess.run(command, check=True)
    (tmp_path / "receipt").write_text("changed probe result")
    assert subprocess.run(command, capture_output=True).returncode != 0


_CLAUDE_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/harness/claude@sha256:" + "c" * 64
)


def test_reviewer_claude_harness_wiring() -> None:
    model = "claude-sonnet-4-6"
    overrides = [
        "broker.claude.enabled=true",
        "agents.reviewer.harness=claude",
        f"agents.reviewer.model={model}",
        "agents.reviewer.effort=high",
        f"reviewer.harnessImage={_CLAUDE_IMAGE}",
        f"broker.claude.modelAllowlist.actor/{_REVIEW_NS}/session-*={{{model}}}",
    ]
    docs = _render(overrides)
    harness = _in(docs, "Harness", _REVIEW_NS, "claude")
    assert harness["spec"]["claude"] == {}
    assert harness["spec"]["workload"] == {"image": _CLAUDE_IMAGE}
    assert {"name": "CLAUDE_CODE_EFFORT_LEVEL", "value": "high"} in harness["spec"][
        "env"
    ]
    model_cfg = _in(docs, "ModelConfig", _REVIEW_NS, "reviewer")
    assert model_cfg["spec"]["provider"] == "Anthropic"
    assert model_cfg["spec"]["model"] == model
    assert model_cfg["spec"]["anthropic"]["baseUrl"].endswith("/anthropic")
    agents = [
        d["metadata"]["name"]
        for d in docs
        if d["kind"] == "Agent" and d["metadata"].get("namespace") == _REVIEW_NS
    ]
    assert agents == ["homelab-reviewer"]
    agent = _in(docs, "Agent", _REVIEW_NS, "homelab-reviewer")
    assert agent["spec"]["harnessRef"] == {"name": "claude"}

    cfg = _config(docs, "factory-reviewer")
    assert cfg["quotaProvider"] == "claude"
    assert "pauseOnQuotaWarning" not in cfg
    (binding,) = cfg["bindings"]
    assert "interdiffAgent" not in binding
    assert binding["runtime"]["model"] == model
    assert binding["runtime"]["reasoningEffort"] == "high"

    shed_docs = _render(
        [*overrides, f"broker.claude.shedOnWarningAtespaces={{{_REVIEW_NS}}}"]
    )
    assert _config(shed_docs, "factory-reviewer")["pauseOnQuotaWarning"] is True


@pytest.mark.parametrize(
    ("overrides", "message"),
    [
        (
            [
                "broker.claude.enabled=false",
                "agents.reviewer.harness=claude",
                f"reviewer.harnessImage={_CLAUDE_IMAGE}",
            ],
            "broker.claude.enabled",
        ),
        (
            [
                "broker.claude.enabled=true",
                "agents.reviewer.harness=claude",
                "reviewer.harnessImage=",
            ],
            "needs reviewer.harnessImage",
        ),
        (
            [
                "broker.claude.enabled=true",
                "agents.reviewer.harness=claude",
                f"reviewer.harnessImage={_CLAUDE_IMAGE}",
                "agents.reviewer.model=claude-sonnet-4-6",
            ],
            "broker.claude.modelAllowlist",
        ),
        (
            [
                "agents.reviewer.effort=high",
            ],
            "requires agents.reviewer.harness claude",
        ),
        (
            [
                f"reviewer.harnessImage={_CLAUDE_IMAGE}",
            ],
            "cannot be a Claude harness image",
        ),
    ],
)
def test_reviewer_claude_validation_fails_closed(
    overrides: list[str], message: str
) -> None:
    with pytest.raises(RuntimeError, match=re.escape(message)):
        _render(overrides)


def test_factory_run_reviewer_strict_catalog_isolation() -> None:
    def render_full(extra: list[str]) -> list[dict[str, Any]]:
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
        for item in extra:
            if item.startswith("json:"):
                argv += ["--set-json", item.removeprefix("json:")]
            else:
                argv += ["--set", item]
        return render_chart(argv)

    docs = render_full(
        [
            "factoryRun.enabled=true",
            "json:factoryRun.callers={}",
            "json:factoryRun.catalog={}",
            "factoryRun.callers.reviewers={homelab}",
        ]
    )
    reviewer = next(
        d
        for d in docs
        if d["kind"] == "Agent"
        and d["metadata"]["namespace"] == _REVIEW_NS
        and d["metadata"]["name"] == "homelab-reviewer"
    )
    inline = reviewer["spec"]["template"]["inline"]
    tools = {t["mcp"]["server"]["name"]: t["mcp"]["tools"] for t in inline["tools"]}
    assert tools["factory-run"] == ["find_tools", "run", "call"]
    assert "Strongly prefer `run`" in inline["systemPrompt"]

    guidance = next(
        d
        for d in docs
        if d["kind"] == "Agent"
        and d["metadata"]["namespace"] == _REVIEW_NS
        and d["metadata"]["name"] == "tool-guidance"
    )
    guidance_servers = [
        t["mcp"]["server"]["name"]
        for t in guidance["spec"]["template"]["inline"]["tools"]
    ]
    assert "factory-run" not in guidance_servers

    catalog = yaml.safe_load(
        next(
            d
            for d in docs
            if d["kind"] == "ConfigMap"
            and d["metadata"]["name"] == "factory-run-catalog"
        )["data"]["catalog.yaml"]
    )["callers"]
    rev_policy = catalog[_REVIEW_NS]
    assert rev_policy["workers_ai"] is True
    assert [ep["name"] for ep in rev_policy["endpoints"]] == ["observe"]
    assert rev_policy["endpoints"][0]["tools_allowlist"] == [
        "metrics",
        "alerts",
        "rollout_status",
        "k8s_get",
        "logs",
    ]
    assert "ci_log" not in rev_policy["endpoints"][0]["tools_allowlist"]

    # Without repositoryReads, reviewer gets factory-db only (never memory or ci_log).
    sql_docs = render_full(
        [
            "observe.repositoryReads.homelab=false",
            "factoryRun.enabled=true",
            "json:factoryRun.callers={}",
            "json:factoryRun.catalog={}",
            "factoryRun.callers.reviewers={homelab}",
        ]
    )
    sql_catalog = yaml.safe_load(
        next(
            d
            for d in sql_docs
            if d["kind"] == "ConfigMap"
            and d["metadata"]["name"] == "factory-run-catalog"
        )["data"]["catalog.yaml"]
    )["callers"][_REVIEW_NS]
    assert [ep["name"] for ep in sql_catalog["endpoints"]] == ["factory-db"]
    assert sql_catalog["endpoints"][0]["tools_allowlist"] == [
        "factory_schema",
        "factory_sql",
    ]

    # Reviewer catalog overrides with ci_log, memory, or factory-db (under repositoryReads) fail closed.
    for bad_ep, err_match in (
        (
            {
                "name": "observe",
                "url": "http://factory-observe.example.test:8080/repository/mcp",
                "tools_allowlist": ["metrics", "ci_log"],
            },
            "must not include ci_log",
        ),
        (
            {
                "name": "memory",
                "url": "http://hindsight-api.example.test:8888/mcp/homelab/",
                "tools_allowlist": ["recall"],
            },
            "must not include memory",
        ),
        (
            {
                "name": "factory-db",
                "url": "http://factory-observe.example.test:8080/mcp",
                "tools_allowlist": ["factory_schema", "factory_sql"],
            },
            "must not include factory-db/SQL",
        ),
    ):
        override = json.dumps({"workers_ai": True, "endpoints": [bad_ep]})
        with pytest.raises(RuntimeError, match=err_match):
            render_full(
                [
                    "factoryRun.enabled=true",
                    "json:factoryRun.callers={}",
                    "json:factoryRun.catalog={}",
                    "factoryRun.callers.reviewers={homelab}",
                    f"json:factoryRun.catalog.{_REVIEW_NS}={override}",
                ]
            )


def test_queue_peer_service_exposes_only_local_snapshots() -> None:
    docs = _render(["reviewer.goalReasons.enabled=true"])
    peers = _in(docs, "Service", "factory", "factory-reviewer-queue-peers")["spec"]
    assert peers["clusterIP"] == "None"
    assert peers["ports"] == [{"name": "queue", "port": 8097, "targetPort": 8097}]
    policy = _in(
        docs, "CiliumNetworkPolicy", "factory", "factory-reviewer-queue-peers"
    )["spec"]
    for direction, key in (("ingress", "fromEndpoints"), ("egress", "toEndpoints")):
        assert policy[direction] == [
            {
                key: [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "factory",
                            **peers["selector"],
                        }
                    }
                ],
                "toPorts": [{"ports": [{"port": "8097", "protocol": "TCP"}]}],
            }
        ]
