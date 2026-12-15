"""Pins for the factory chart's connector: off and byte-for-byte absent under
main's deploy values, one kept identity with audience-bound tokens, bindings
derived from `repositories`, the itsaplan keys the bootstrap writes, and an
egress allowlist its peers admit."""

from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
from pathlib import Path
from typing import Any

import pytest
import yaml

from projects.factory.chart.render_helper import render as render_chart

_CHART_DIR = Path(__file__).resolve().parent
_DEPLOY_VALUES = Path(
    os.environ.get("DEPLOY_VALUES", _CHART_DIR.parent / "deploy" / "values.yaml")
)
_NS = "factory"
_SUBJECT = "system:serviceaccount:factory:factory-connector"
_KEEP = {
    "argocd.argoproj.io/sync-options": "Prune=false,Delete=false",
    "helm.sh/resource-policy": "keep",
}
_DB = [
    {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "factory-db",
            "cnpg.io/cluster": "factory-db",
        }
    }
]
# The deploy values with the connector on, as the follow-up enablement sets
# them.
_ENABLE_VALUES = {
    "itsaplan": {"enabled": True, "database": {"endpoints": _DB}},
    "kagent": {
        "config": {"server": {"auth": {"serviceAccount": {"authority": "factory"}}}}
    },
    "connector": {
        "enabled": True,
        "bindings": {
            "homelab": {
                "itsaplanProject": "HOME",
                "agents": ["task-agent"],
            }
        },
        "database": {"endpoints": _DB},
    },
}
_ENABLE_FILE = Path(tempfile.mkdtemp()) / "enable.yaml"
_ENABLE_FILE.write_text(yaml.safe_dump(_ENABLE_VALUES))


def _helm_args(chart: Path, args: list[str]) -> list[str]:
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(chart),
        "--namespace",
        "kagent",
        "--values",
        str(_DEPLOY_VALUES),
        "--set",
        "paused=false",
        *args,
    ]
    return argv


def _helm(chart: Path, args: list[str]) -> str:
    argv = _helm_args(chart, args)
    result = subprocess.run(argv, capture_output=True, text=True, check=False)
    if result.returncode != 0:
        raise RuntimeError(result.stderr)
    return result.stdout


def _render(
    overrides: list[str] | None = None, enable: bool = True
) -> list[dict[str, Any]]:
    args = ["--values", str(_ENABLE_FILE)] if enable else []
    # The deploy values run the scheduled planner and its Claude relay
    # (HOME-40); planner_test.py covers them, and they would hide the
    # connector checks below that turn a dependency off.
    args += [
        "--set",
        "planner.enabled=false",
        "--set",
        "agents.reviewer.harness=codex",
        "--set",
        "agents.reviewer.model=gpt-6.2-sol",
        "--set",
        "reviewer.harnessImage=",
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
        # reviewer's arbiter block (HOME-1445).
        "--set",
        "arbiter.enabled=false",
        "--set-json",
        "reviewer.arbiter={}",
        # factory-observe's ci_log key (HOME-566); chart_test.py covers it.
        "--set",
        "observe.buildbuddy.enabled=false",
        # The fallback pr-checks trigger's key (HOME-1370); ci_kick_test.py
        # covers it.
        "--set",
        "ciKick.enabled=false",
        "--set",
        "factoryRun.enabled=false",
    ]
    for override in overrides or []:
        args += ["--set", override]
    return render_chart(_helm_args(_CHART_DIR, args))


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
    assert len(found) == 1, f"expected one {kind} {ns}/{name}, found {len(found)}"
    return found[0]


def _ours(docs: list[dict[str, Any]]) -> list[dict[str, Any]]:
    return [d for d in docs if d["metadata"]["name"].startswith("factory-connector")]


def _pod(docs: list[dict[str, Any]]) -> dict[str, Any]:
    return _in(docs, "Deployment", _NS, "factory-connector")["spec"]["template"]


def _container(docs: list[dict[str, Any]]) -> dict[str, Any]:
    # The pod also runs the runbook owner sidecar (HOME-597).
    (c,) = [c for c in _pod(docs)["spec"]["containers"] if c["name"] == "connector"]
    return c


def _env(docs: list[dict[str, Any]]) -> dict[str, Any]:
    c = _container(docs)
    return {e["name"]: e.get("value", e.get("valueFrom")) for e in c["env"]}


def test_exit_reason_is_kept_in_pod_status() -> None:
    # main logs "connector stopped" last before os.Exit(1).
    assert _container(_render())["terminationMessagePolicy"] == "FallbackToLogsOnError"


def test_memory_token_is_optional() -> None:
    assert _env(_render())["FACTORY_MEMORY_KEY"]["secretKeyRef"] == {
        "name": "hindsight-connector",
        "key": "token",
        "optional": True,
    }


def test_memory_retain_url_override() -> None:
    endpoint = "http://memory.example.test:8888/ext/connector/retain"
    assert (
        _env(_render([f"connector.memoryRetainURL={endpoint}"]))["FACTORY_MEMORY_URL"]
        == endpoint
    )


def _config(docs: list[dict[str, Any]]) -> dict[str, Any]:
    cm = _in(docs, "ConfigMap", _NS, "factory-connector")
    return yaml.safe_load(cm["data"]["config.yaml"])


def _broker_subjects(docs: list[dict[str, Any]]) -> list[str]:
    cm = _in(docs, "ConfigMap", _NS, "factory-broker")
    return yaml.safe_load(cm["data"]["config.yaml"])["tokenReview"]["connectorSubjects"]


def test_deploy_values_turn_the_connector_on() -> None:
    # The factory cluster's install, with the same bindings as _ENABLE_VALUES.
    docs = _render(enable=False)
    assert _broker_subjects(docs) == [
        _SUBJECT,
        "system:serviceaccount:factory:author-apply",
    ]
    assert _config(docs) == _config(_render())
    deploy_values = yaml.safe_load(_DEPLOY_VALUES.read_text())
    schedules = _config(docs)["plannerSchedules"]
    # With the planner off the connector config leaves out cron and prompt.
    assert schedules == [
        {k: v for k, v in job.items() if k not in ("cron", "prompt")}
        for job in deploy_values["connector"]["plannerSchedules"]
        + yaml.safe_load((_CHART_DIR / "files/memory-audit.yaml").read_text())
    ]
    # The smoke job (HOME-40) files to Backlog and delegates nothing. The
    # triage job (HOME-564) only records the actions it would take. The three
    # pilots Joe approved (#7935, decision 6891325789), the delivery metrics
    # agent and the Fable job (HOME-1442) may delegate a fix.
    assert {job["name"]: job["ceiling"] for job in schedules} == {
        "triage": "delegate",
        "memory-audit": "backlog",
        "delivery-retrospective": "backlog",
        "delivery-health": "delegate",
        "trust-drift": "delegate",
        "documentation-drift": "delegate",
        "delivery-metrics": "delegate",
        "fable": "delegate",
        "state-machines": "delegate",
        "smoke": "backlog",
    }
    _in(docs, "ClusterRoleBinding", None, "kagent-kagent-invocation-auth")


def test_triage_queue_reaches_the_connector() -> None:
    # HOME-386: 0 leaves the connector default; a value overrides it.
    assert "triageQueue" not in _config(_render())
    assert _config(_render(["connector.triageQueue=-1"]))["triageQueue"] == -1
    assert _config(_render(["connector.triageQueue=20"]))["triageQueue"] == 20


def test_joe_decisions_check_the_archive() -> None:
    # HOME-386: with Joe's decision tools on, the connector mounts the archive
    # login that reads only Joe's messages, and the bridge grants it his rows.
    off = _render(["discord.requests.decisions=false"])
    assert "FACTORY_CONNECTOR_JOE_ARCHIVE_URL_FILE" not in _env(off)
    assert "ARCHIVE_JOE_ROLE" not in str(off)
    on = _render(["discord.requests.decisions=true"])
    assert (
        _env(on)["FACTORY_CONNECTOR_JOE_ARCHIVE_URL_FILE"]
        == "/var/run/secrets/joe-archive/database-url"
    )
    volumes = {v["name"]: v for v in _pod(on)["spec"]["volumes"]}
    assert volumes["joe-archive"]["secret"] == {
        "secretName": "factory-connector-archive-db",
        "optional": True,
        "items": [{"key": "DATABASE_URL", "path": "database-url"}],
    }
    mounts = {m["name"]: m for m in _container(on)["volumeMounts"]}
    assert mounts["joe-archive"]["readOnly"] is True
    bridge = _in(on, "Deployment", "factory-discord", "discord-bridge")
    benv = {
        e["name"]: e.get("value")
        for e in bridge["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    assert benv["ARCHIVE_JOE_ROLE"] == "factory_connector_archive"
    assert "DISCORD_OPERATOR_USER_FILE" in benv
    # HOME-963: the bridge posts each proposal and records Joe's ✅; only it
    # reaches bosun-requests' proposal routes.
    assert benv["DISCORD_DECISION_PROPOSALS"] == "on"
    assert "DISCORD_DECISION_PROPOSALS" not in str(off)
    policy = _in(on, "CiliumNetworkPolicy", "factory-discord", "bosun-requests")
    bridge_rules = [
        (h["method"], h["path"])
        for r in policy["spec"]["ingress"]
        if r["fromEndpoints"][0]["matchLabels"].get("app.kubernetes.io/name")
        == "factory-discord-bridge"
        for h in r["toPorts"][0]["rules"]["http"]
    ]
    assert ("GET", "^/proposals$") in bridge_rules
    assert ("POST", "^/proposals/[0-9]+/posted$") in bridge_rules
    # Cilium enforces both ends: the bridge's egress must allow the same
    # routes, or its L7 proxy answers 403 before bosun-requests sees them.
    assert _bridge_egress_to_requests(on) == sorted(bridge_rules)
    assert all("proposals" not in path for _, path in _bridge_egress_to_requests(off))


def _bridge_egress_to_requests(docs: list[dict[str, Any]]) -> list[tuple[str, str]]:
    policy = _in(docs, "CiliumNetworkPolicy", "factory-discord", "discord-bridge")
    return sorted(
        (h["method"], h["path"])
        for r in policy["spec"]["egress"]
        if r.get("toEndpoints")
        and r["toEndpoints"][0]["matchLabels"].get("app.kubernetes.io/name")
        == "bosun-requests"
        for h in r["toPorts"][0]["rules"]["http"]
    )


def test_deploy_values_link_the_itsaplan_run() -> None:
    # HOME-119: PR bodies and assessment comments link the run page. The page
    # stays behind Authentik; only the URL is public.
    links = _config(_render(enable=False))["links"]
    assert (
        links["run"]
        == "https://factory-plan.jomcgi.dev/factory/HOME/agents/queue/{run}"
    )


def test_broker_uses_its_own_accounting_login() -> None:
    docs = _render()
    broker = _in(docs, "Deployment", _NS, "factory-broker")
    env = broker["spec"]["template"]["spec"]["containers"][0]["env"]
    assert next(e for e in env if e["name"] == "BROKER_USAGE_DATABASE_URL") == {
        "name": "BROKER_USAGE_DATABASE_URL",
        "valueFrom": {
            "secretKeyRef": {
                "name": "factory-broker-accounting-db",
                "key": "DATABASE_URL",
            }
        },
    }
    egress = _in(docs, "CiliumNetworkPolicy", _NS, "factory-broker")["spec"]["egress"]
    assert {
        "toEndpoints": _DB,
        "toPorts": [{"ports": [{"port": "5432", "protocol": "TCP"}]}],
    } in egress


def test_broker_accounting_secret_is_required() -> None:
    with pytest.raises(RuntimeError, match="broker.accounting.secretName is required"):
        _render(["broker.accounting.secretName="])


def test_reviewed_planner_schedule_reaches_the_connector(tmp_path: Path) -> None:
    schedule = {
        "name": "delivery-health",
        "namespace": "homelab:factory",
        "ceiling": "backlog",
        "minInterval": "3h",
        "cooldown": "72h",
        "perRun": 2,
        "issueTitle": "Check delivery health",
        "instructions": "Verify the finding.",
    }
    baseline = _render()
    override = tmp_path / "schedules.yaml"
    override.write_text(yaml.safe_dump({"connector": {"plannerSchedules": [schedule]}}))
    configured = [
        d
        for d in yaml.safe_load_all(_helm(_CHART_DIR, ["--values", str(override)]))
        if d
    ]
    assert _config(configured)["plannerSchedules"] == [
        schedule,
        *yaml.safe_load((_CHART_DIR / "files/memory-audit.yaml").read_text()),
    ]
    assert (
        _pod(baseline)["metadata"]["annotations"]["checksum/config"]
        != _pod(configured)["metadata"]["annotations"]["checksum/config"]
    )


def test_disabled_renders_byte_for_byte_without_the_connector() -> None:
    # Off, the connector's templates render nothing at all.
    with tempfile.TemporaryDirectory() as tmp:
        bare = Path(tmp) / "chart"
        shutil.copytree(_CHART_DIR, bare)
        for f in (
            "connector.yaml",
            "connector-network-policy.yaml",
            "connector-status.yaml",
        ):
            (bare / "templates" / f).unlink()
        # The deploy values serve goal reasons, which need the connector.
        off = [
            "--set",
            "connector.enabled=false",
            "--set",
            "reviewer.goalReasons.enabled=false",
            # The planner needs the connector (HOME-40).
            "--set",
            "planner.enabled=false",
            "--set",
            "agents.reviewer.harness=codex",
            "--set",
            "agents.reviewer.model=gpt-6.2-sol",
            "--set",
            "reviewer.harnessImage=",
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
            # reviewer's arbiter block (HOME-1445).
            "--set",
            "arbiter.enabled=false",
            "--set-json",
            "reviewer.arbiter={}",
            "--set",
            "factoryRun.enabled=false",
        ]
        assert _helm(_CHART_DIR, off) == _helm(bare, off)


_TRACE_ENDPOINT = "http://otel-collector.otel-collector.svc.cluster.local:4317"


def test_connector_trace_export_uses_the_factory_gateway() -> None:
    for enable in (True, False):
        env = _env(_render(enable=enable))
        assert env["OTEL_SERVICE_NAME"] == "factory-connector"
        assert env["OTEL_EXPORTER_OTLP_ENDPOINT"] == _TRACE_ENDPOINT

    off = _env(_render(["connector.traceEndpoint="]))
    assert "OTEL_EXPORTER_OTLP_ENDPOINT" not in off
    assert "OTEL_SERVICE_NAME" not in off


def test_one_writer_by_digest_with_the_pull_secret() -> None:
    docs = _render(["connector.image.digest=sha256:" + "c" * 64])
    deploy = _in(docs, "Deployment", _NS, "factory-connector")
    assert deploy["spec"]["replicas"] == 1
    # A new pod that cannot start leaves the old writer running (HOME-1748).
    assert deploy["spec"]["strategy"] == {
        "type": "RollingUpdate",
        "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0},
    }
    pod = deploy["spec"]["template"]["spec"]
    assert [c["name"] for c in pod["containers"]] == ["runbook-owner", "connector"]
    # The sidecar holds the kagent token, the fence certificate and its own
    # API token, and no other connector credential.
    owner = pod["containers"][0]
    assert [m["name"] for m in owner["volumeMounts"]] == [
        "kagent-token",
        "ate",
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
    c = _container(docs)
    assert (
        c["image"]
        == "ghcr.io/jomcgi/homelab/projects/factory/connector@sha256:" + "c" * 64
    )
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["serviceAccountName"] == "factory-connector"
    assert pod["automountServiceAccountToken"] is False
    # Health is served before migrations; a slow first one must not trip
    # liveness.
    assert c["startupProbe"]["httpGet"] == {"path": "/healthz", "port": "metrics"}
    assert c["livenessProbe"]["httpGet"] == {"path": "/healthz", "port": "metrics"}
    # Ready means "can take over": config, migrations and startup passed.
    assert c["readinessProbe"]["httpGet"] == {"path": "/readyz", "port": "metrics"}
    assert (
        c["startupProbe"]["failureThreshold"] * c["startupProbe"]["periodSeconds"]
        >= 300
    )
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert c["securityContext"]["readOnlyRootFilesystem"] is True
    assert c["securityContext"]["capabilities"] == {"drop": ["ALL"]}


def test_identity_is_kept() -> None:
    # A kagent principal includes the ServiceAccount's UID (finding 6).
    sa = _in(_render(), "ServiceAccount", _NS, "factory-connector")
    assert _KEEP.items() <= sa["metadata"]["annotations"].items()
    assert sa["automountServiceAccountToken"] is False


def test_tokens_are_bound_to_kagent_and_the_broker() -> None:
    def audiences(docs: list[dict[str, Any]]) -> dict[str, str]:
        out = {}
        for v in _pod(docs)["spec"]["volumes"]:
            for s in v.get("projected", {}).get("sources", []):
                if "serviceAccountToken" in s:
                    out[v["name"]] = s["serviceAccountToken"].get(
                        "audience", "apiserver"
                    )
        return out

    # Without the GitHub App the broker mints nothing, so delivery is off.
    docs = _render(["broker.githubApp.enabled=false"])
    assert audiences(docs) == {
        "decision-api": "apiserver",
        "kagent-token": "kagent-invocation",
        # The runbook owner sidecar's API token (HOME-597).
        "runbook-api": "apiserver",
    }
    assert "FACTORY_CONNECTOR_BROKER_URL" not in _env(docs)
    docs = _render(["broker.githubApp.enabled=true"])
    assert audiences(docs) == {
        "decision-api": "apiserver",
        "kagent-token": "kagent-invocation",
        # The runbook owner sidecar's API token (HOME-597).
        "runbook-api": "apiserver",
        "broker-token": "factory-broker",
    }
    env = _env(docs)
    assert (
        env["FACTORY_CONNECTOR_BROKER_URL"] == "http://factory-broker.factory.svc:8081"
    )
    assert (
        env["FACTORY_CONNECTOR_BROKER_TOKEN_FILE"]
        == "/var/run/secrets/factory-broker/token"
    )
    # The broker reviews for the same audience.
    broker = yaml.safe_load(
        _in(docs, "ConfigMap", _NS, "factory-broker")["data"]["config.yaml"]
    )
    assert broker["tokenReview"]["audience"] == "factory-broker"


def test_broker_admits_the_connector_subject() -> None:
    assert _broker_subjects(_render()) == [
        _SUBJECT,
        "system:serviceaccount:factory:author-apply",
    ]
    assert _broker_subjects(_render([f"broker.connectorSubjects={{{_SUBJECT}}}"])) == [
        _SUBJECT,
        "system:serviceaccount:factory:author-apply",
    ]


def test_kagent_reviews_service_account_tokens() -> None:
    docs = _render()
    binding = _in(docs, "ClusterRoleBinding", None, "kagent-kagent-invocation-auth")
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "kagent-controller", "namespace": "kagent"}
    ]


def test_endpoints_and_secrets() -> None:
    env = _env(_render())
    assert env["FACTORY_CONNECTOR_DATABASE_URL"] == {
        "secretKeyRef": {"name": "factory-connector-db", "key": "DATABASE_URL"}
    }
    assert (
        env["FACTORY_CONNECTOR_ITSAPLAN_URL"]
        == "http://factory-itsaplan-api.factory.svc:3000"
    )
    assert (
        env["FACTORY_CONNECTOR_KAGENT_URL"]
        == "http://kagent-controller.kagent.svc:8083"
    )
    assert env["FACTORY_CONNECTOR_KAGENT_GRPC"] == "kagent-controller.kagent.svc:8083"
    assert env["FACTORY_CONNECTOR_KAGENT_TOKEN_FILE"] == "/var/run/secrets/kagent/token"
    assert env["FACTORY_CONNECTOR_KAGENT_AUTHORITY"] == "factory"
    assert env["POD_NAME"] == {"fieldRef": {"fieldPath": "metadata.name"}}


def test_caller_authority_tracks_the_controller_in_both_modes() -> None:
    for mode in ("install", "existing"):
        overrides = [
            f"kagent.mode={mode}",
            f"kagent.enabled={str(mode == 'install').lower()}",
            "kagent.controller.service.ports.port=8083",
            "kagent.config.server.auth.serviceAccount.authority=kept-controller",
        ]
        assert (
            _env(_render(overrides))["FACTORY_CONNECTOR_KAGENT_AUTHORITY"]
            == "kept-controller"
        )
        with pytest.raises(RuntimeError, match="serviceAccount.authority"):
            _render(
                [
                    f"kagent.mode={mode}",
                    f"kagent.enabled={str(mode == 'install').lower()}",
                    "kagent.controller.service.ports.port=8083",
                    "kagent.config.server.auth.serviceAccount=null",
                ]
            )


def test_itsaplan_keys_come_from_the_bootstrap_secrets() -> None:
    docs = _render()
    (keys,) = [v for v in _pod(docs)["spec"]["volumes"] if v["name"] == "itsaplan-keys"]
    bootstrap = _in(docs, "Job", _NS, "factory-itsaplan-bootstrap")
    annotations = bootstrap["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/hook"] == "Sync"
    connector = _in(docs, "Deployment", _NS, "factory-connector")
    wave = "argocd.argoproj.io/sync-wave"
    assert int(annotations[wave]) < int(connector["metadata"]["annotations"][wave])
    assert all(s["secret"]["optional"] is True for s in keys["projected"]["sources"])
    sources = {
        s["secret"]["name"]: s["secret"]["items"] for s in keys["projected"]["sources"]
    }
    assert sources == {
        "factory-itsaplan-agent-factory-coordinator": [
            {"key": "apiKey", "path": "factory-coordinator"}
        ],
        "factory-itsaplan-agent-task-agent": [{"key": "apiKey", "path": "task-agent"}],
        # A drain agent keeps its key for the runs it still holds.
        "factory-itsaplan-agent-homelab-codex": [
            {"key": "apiKey", "path": "homelab-codex"}
        ],
    }
    # The itsaplan bootstrap declares the same Secrets.
    for name in sources:
        _in(docs, "Secret", _NS, name)
    config = _config(docs)
    assert config["coordinator"] == {
        "key": "factory-coordinator",
        "apiKeyFile": "/var/run/secrets/factory-itsaplan/factory-coordinator",
    }
    assert config["agents"] == [
        {
            "key": "task-agent",
            "apiKeyFile": "/var/run/secrets/factory-itsaplan/task-agent",
            "concurrency": 30,
        },
        # Retired (HOME-898): claims nothing, keeps its key for held runs.
        {
            "key": "homelab-codex",
            "apiKeyFile": "/var/run/secrets/factory-itsaplan/homelab-codex",
            "concurrency": 1,
            "drain": True,
        },
    ]


@pytest.mark.parametrize("workers", [6, 9])
def test_connector_matches_coder_pool_after_activation(workers: int) -> None:
    docs = _render(
        [
            "connector.agents[0].username=task-agent",
            "connector.agents[0].concurrency=codexWorkers",
            f"agents.codex.concurrency={workers}",
        ]
    )
    pool = _in(docs, "WorkerPool", "factory-r-homelab", "homelab-codex")
    assert (
        _config(docs)["agents"][0]["concurrency"] == pool["spec"]["replicas"] == workers
    )


def test_trial_overlay_renders_complexity_map() -> None:
    path = _CHART_DIR / "files/coder-trial-values.yaml"
    expected = yaml.safe_load(path.read_text())["connector"]["bindings"]["homelab"]
    docs = render_chart(_helm_args(_CHART_DIR, ["--values", str(path)]))
    assert _config(docs)["bindings"][0]["complexityMap"] == expected["complexityMap"]


def test_deployed_trial_drain() -> None:
    docs = _render()
    binding = _config(docs)["bindings"][0]
    assert binding["runtime"]["arm"] == "control"
    assert "complexityMap" not in binding
    assert {a["name"]: a["weight"] for a in binding["arms"] if a["weight"]} == {
        "control": 80,
        "code-runner": 20,
    }
    overlay = yaml.safe_load((_CHART_DIR / "files/coder-trial-values.yaml").read_text())
    staged = overlay["connector"]["bindings"]["homelab"]["arms"]

    def definitions(arms):
        return sorted((a["name"], a["model"], a["reasoningEffort"]) for a in arms)

    assert definitions(staged) == definitions(binding["arms"])
    assert {a["name"]: a["weight"] for a in staged if a["weight"]} == {"control": 100}
    for arm in binding["arms"][1:]:
        name = f"{binding['kagentAgent']}-{arm['name']}"
        agent = _in(docs, "Agent", binding["kagentNamespace"], name)
        model = agent["spec"]["template"]["inline"]["modelConfig"]["name"]
        assert (
            _in(docs, "ModelConfig", binding["kagentNamespace"], model)["spec"]["model"]
            == arm["model"]
        )
        assert agent["spec"]["template"]["inline"]["systemPrompt"] == arm.get(
            "systemPrompt", binding["runtime"]["systemPrompt"]
        )


def test_bindings_derive_from_repositories() -> None:
    docs = _render(
        [
            "connector.bindings.homelab.trustedReviewers={reviewer-bot}",
            "connector.bindings.homelab.reviewerCheck.name=semgrep",
            "connector.bindings.homelab.reviewerCheck.appId=12345",
            "connector.bindings.homelab.maxRebaseRounds=5",
            "connector.bindings.homelab.stoppedPRGrace=72h",
            "connector.bindings.homelab.maxSplitRounds=2",
            "connector.intervals.poll=10s",
            "connector.intervals.quotaStall=15m",
            "connector.intervals.progressLease=25m",
            "connector.intervals.toolLease=90m",
        ],
    )
    config = _config(docs)
    assert config["bindings"] == [
        {
            "name": "homelab",
            "owner": "jomcgi-org",
            "repo": "homelab",
            "baseBranch": "main",
            "liveObserveReads": True,
            "kagentNamespace": "factory-r-homelab",
            "kagentAgent": "homelab-codex",
            "arms": [
                {
                    "name": name,
                    "model": model,
                    "reasoningEffort": effort,
                    "weight": weight,
                }
                for name, model, effort, weight in [
                    ("control", "gpt-6.2-astra", "xhigh", 80),
                    ("code-runner", "gpt-6.2-astra", "xhigh", 20),
                    ("sol-medium", "gpt-6.2-sol", "medium", 0),
                    ("sol-high", "gpt-6.2-sol", "high", 0),
                    ("astra-medium", "gpt-6.2-astra", "medium", 0),
                    ("astra-high", "gpt-6.2-astra", "high", 0),
                ]
            ],
            "runtime": {
                "model": _in(docs, "ModelConfig", "factory-r-homelab", "codex")["spec"][
                    "model"
                ],
                "reasoningEffort": "xhigh",
                "arm": "control",
                "systemPrompt": _in(
                    docs, "Agent", "factory-r-homelab", "homelab-codex"
                )["spec"]["template"]["inline"]["systemPrompt"],
            },
            "itsaplanProject": "HOME",
            "agents": ["task-agent"],
            "trustedReviewers": ["reviewer-bot"],
            "requiredChecks": [
                {"name": "pr-checks", "statusCreator": "buildbuddy-io[bot]"}
            ],
            "reviewerCheck": {"name": "semgrep", "appId": 12345},
            "maxReviewRounds": 6,
            "deferAtReviewCap": True,
            "maxRebaseRounds": 5,
            "stoppedPRGrace": "72h",
            "maxSplitRounds": 2,
        }
    ]
    # The binding's kagent Agent is the one the chart renders.
    _in(docs, "Agent", "factory-r-homelab", "homelab-codex")
    assert config["intervals"] == {
        "poll": "10s",
        "quotaStall": "15m",
        "progressLease": "25m",
        "toolLease": "90m",
        "reviewPoll": "10m",  # from deploy/values.yaml
        "workerWait": "5m",  # from deploy/values.yaml
        "forceDelete": "3m",  # from deploy/values.yaml
    }
    assert config["links"] == {
        "issue": "https://factory-plan.jomcgi.dev/issue/{issueId}",
        "run": "https://factory-plan.jomcgi.dev/factory/HOME/agents/queue/{run}",
        "session": "",
    }


def test_policy_egress_only_to_its_peers() -> None:
    def policy(docs: list[dict[str, Any]]) -> dict[str, Any]:
        return _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")["spec"]

    docs = _render(
        ["broker.githubApp.enabled=false", f"connector.traceEndpoint={_TRACE_ENDPOINT}"]
    )
    spec = policy(docs)
    assert (
        spec["endpointSelector"]["matchLabels"].items()
        <= _pod(docs)["metadata"]["labels"].items()
    )
    peers = [
        (r.get("toEndpoints"), r.get("toFQDNs"), r["toPorts"][0]["ports"][0]["port"])
        for r in spec["egress"]
        if r
        != {
            "toEntities": ["kube-apiserver"],
            "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
        }
    ]
    assert peers == [
        ([{"matchLabels": {"app.kubernetes.io/name": "factory-reaper"}}], None, "9090"),
        (
            [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "ate-idp-server",
                    }
                }
            ],
            None,
            "8443",
        ),
        # The runbook owner sidecar's fence and alert reads (HOME-597).
        (
            [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "postgres",
                    }
                }
            ],
            None,
            "5432",
        ),
        (
            [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "prometheus",
                        "app.kubernetes.io/name": "prometheus",
                    }
                }
            ],
            None,
            "9090",
        ),
        (
            [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "otel-collector",
                        "app.kubernetes.io/name": "otel-collector",
                        "app.kubernetes.io/instance": "otel-collector",
                    }
                }
            ],
            None,
            "4317",
        ),
        # The alert Discord webhook, for the triage digest (HOME-386).
        (None, [{"matchName": "discord.com"}], "443"),
        (
            [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "hindsight",
                        "app.kubernetes.io/name": "hindsight",
                    }
                }
            ],
            None,
            "8888",
        ),
        (
            [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-itsaplan",
                        "app.kubernetes.io/instance": "factory",
                        "app.kubernetes.io/component": "api",
                    }
                }
            ],
            None,
            "3000",
        ),
        (
            [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "kagent",
                        "app.kubernetes.io/name": "kagent",
                        "app.kubernetes.io/instance": "factory",
                        "app.kubernetes.io/component": "controller",
                    }
                }
            ],
            None,
            "8083",
        ),
        # BuildBuddy's GetLog API, for CI evidence (HOME-125).
        (None, [{"matchName": "jomcgi.buildbuddy.io"}], "443"),
        (_DB, None, "5432"),
    ]
    spec = policy(_render(["broker.githubApp.enabled=true"]))
    peers = [
        (r.get("toFQDNs"), r["toPorts"][0]["ports"][0]["port"])
        for r in spec["egress"]
        if r
        != {
            "toEntities": ["kube-apiserver"],
            "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
        }
    ]
    assert (None, "8081") in peers
    assert ([{"matchName": "api.github.com"}], "443") in peers


def test_peers_admit_the_connector_pod() -> None:
    # kagent, itsaplan's api and the broker admit networkPolicy.connector's
    # labels (factory-db's policy names the same); the pod must carry them.
    docs = _render()
    labels = _pod(docs)["metadata"]["labels"]
    values = yaml.safe_load((_CHART_DIR / "values.yaml").read_text())
    peer = values["networkPolicy"]["connector"]
    assert peer["namespace"] == _NS
    assert peer["matchLabels"].items() <= labels.items()
    want = {"k8s:io.kubernetes.pod.namespace": _NS, **peer["matchLabels"]}
    for ns, name in (
        ("kagent", "kagent-controller"),
        (_NS, "factory-itsaplan-api"),
        (_NS, "factory-broker"),
    ):
        spec = _in(docs, "CiliumNetworkPolicy", ns, name)["spec"]
        selectors = [
            s["matchLabels"] for r in spec["ingress"] for s in r["fromEndpoints"]
        ]
        assert want in selectors, f"{ns}/{name} does not admit the connector"


@pytest.mark.parametrize(
    ("override", "message"),
    [
        (
            "itsaplan.enabled=false,reviewer.goalReasons.enabled=false",
            r"connector\.enabled needs itsaplan\.enabled",
        ),
        ("kagent.config.server.auth.serviceAccount=null", "serviceAccount.authority"),
        ("connector.bindings=null", r"connector\.bindings\.homelab is required"),
        (
            "connector.bindings.other.itsaplanProject=X,connector.bindings.other.agents={task-agent}",
            "names no repository",
        ),
        (
            "connector.bindings.homelab.agents={nobody}",
            "agent nobody is not in connector.agents",
        ),
        (
            "connector.bindings.homelab.agents={factory-coordinator}",
            "agent factory-coordinator is not in connector.agents",
        ),
        (
            "connector.bindings.homelab.agents={task-agent,homelab-codex}",
            "agent homelab-codex drains and takes no new work",
        ),
        (
            "connector.coordinator=stranger",
            "stranger is not a writable agent in itsaplan.bootstrap.agents",
        ),
        (
            # A readOnly agent's key can never claim runs or write comments.
            "connector.coordinator=factory-storyboard",
            "factory-storyboard is not a writable agent",
        ),
        ("connector.bindings.homelab.owner=x", "owner"),
        ("connector.bindings.homelab.maxRebaseRounds=-1", "maxRebaseRounds"),
        ("connector.bindings.homelab.maxSplitRounds=-1", "maxSplitRounds"),
        (
            # The deploy values name an App; also naming a creator fails.
            "connector.bindings.homelab.reviewerCheck.statusCreator=someone",
            r"reviewerCheck",
        ),
        ("connector.intervals.poll=soon", "poll"),
        ("networkPolicy.connector.namespace=elsewhere", "must be broker.namespace"),
        (
            "networkPolicy.connector.matchLabels.app\\.kubernetes\\.io/name=other",
            "does not match the connector's pod labels",
        ),
    ],
)
def test_inconsistent_values_fail(override: str, message: str) -> None:
    with pytest.raises(RuntimeError, match=message):
        _render([override])


def test_broker_is_required() -> None:
    with pytest.raises(
        RuntimeError, match=r"(needs|requires) broker\.enabled|needs broker"
    ):
        _render(
            [
                "broker.enabled=false",
                "discord.operator.enabled=false",
                "repositories=null",
                "connector.bindings=null",
            ]
        )


def test_notify_is_off_until_configured() -> None:
    docs = _render()
    assert not any(key.startswith("FACTORY_CONNECTOR_NOTIFY_") for key in _env(docs))
    assert not any(
        v["name"] == "notify-password" for v in _pod(docs)["spec"]["volumes"]
    )
    assert not any(d["metadata"]["name"] == "factory-notify" for d in docs)


def test_notify_secret_config_and_connector_only_egress() -> None:
    docs = _render(["connector.notify.enabled=true"])
    env = _env(docs)
    assert (
        env["FACTORY_CONNECTOR_NOTIFY_URL"]
        == "http://discord-bridge.factory-discord.svc:8080/notify"
    )
    assert (
        env["FACTORY_CONNECTOR_NOTIFY_PASSWORD_FILE"]
        == "/var/run/secrets/factory-notify/app-password"
    )
    item = _in(docs, "OnePasswordItem", _NS, "factory-notify")
    assert item["spec"] == {
        "itemPath": "vaults/k8s-homelab/items/factory-bridge-notify"
    }
    pod = _pod(docs)["spec"]
    volume = next(v for v in pod["volumes"] if v["name"] == "notify-password")
    assert volume["secret"] == {
        "secretName": "factory-notify",
        "items": [{"key": "app-password", "path": "app-password"}],
    }
    assert {
        "name": "notify-password",
        "mountPath": "/var/run/secrets/factory-notify",
        "readOnly": True,
    } in _container(docs)["volumeMounts"]
    policy = _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")
    service = _in(docs, "Service", "factory-discord", "discord-bridge")
    selector = service["spec"]["selector"]
    assert selector["app.kubernetes.io/component"] == "gateway"
    assert service["spec"]["ports"] == [{"port": 8080, "targetPort": "health"}]
    assert any(
        rule.get("toEndpoints")
        == [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory-discord",
                    "app.kubernetes.io/name": "factory-discord-bridge",
                    "app.kubernetes.io/component": "gateway",
                }
            }
        ]
        for rule in policy["spec"]["egress"]
    )
    bridge = _in(docs, "Deployment", "factory-discord", "discord-bridge")
    labels = bridge["spec"]["template"]["metadata"]["labels"]
    assert all(labels[key] == value for key, value in selector.items())
    bridge_item = _in(
        docs, "OnePasswordItem", "factory-discord", "factory-notify-caller"
    )
    assert bridge_item["spec"] == item["spec"]


@pytest.mark.parametrize(
    "override",
    [
        "networkPolicy.cilium=false",
        "connector.notify.secretName=",
        "connector.notify.itemPath=",
    ],
)
def test_notify_rejects_incomplete_or_broad_configuration(override) -> None:
    with pytest.raises(RuntimeError):
        _render(["connector.notify.enabled=true", override])


def test_triage_digest_webhook_is_off_until_configured() -> None:
    docs = _render(["connector.triageDigestWebhook.enabled=false"])
    assert "FACTORY_CONNECTOR_TRIAGE_DIGEST_WEBHOOK_FILE" not in _env(docs)
    assert not any(d["metadata"]["name"] == "factory-alerts-discord" for d in docs)


def test_triage_digest_webhook_mounts_alert_item_and_allows_discord() -> None:
    docs = _render(["connector.triageDigestWebhook.enabled=true"])
    assert (
        _env(docs)["FACTORY_CONNECTOR_TRIAGE_DIGEST_WEBHOOK_FILE"]
        == "/var/run/secrets/factory-alerts-discord/webhook-url"
    )
    item = _in(docs, "OnePasswordItem", _NS, "factory-alerts-discord")
    # The item Alertmanager uses, in the vault of the image pull secret.
    pull = _in(docs, "OnePasswordItem", _NS, "ghcr-imagepull-secret")
    vault = pull["spec"]["itemPath"].rsplit("/", 1)[0]
    assert vault.count("/") == 2
    assert item["spec"] == {"itemPath": f"{vault}/factory-alerts-discord"}
    pod = _pod(docs)["spec"]
    volume = next(v for v in pod["volumes"] if v["name"] == "triage-digest-webhook")
    assert volume["secret"] == {
        "secretName": "factory-alerts-discord",
        "optional": True,
        "items": [{"key": "webhook-url", "path": "webhook-url"}],
    }
    assert {
        "name": "triage-digest-webhook",
        "mountPath": "/var/run/secrets/factory-alerts-discord",
        "readOnly": True,
    } in _container(docs)["volumeMounts"]
    policy = _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")
    assert {
        "toFQDNs": [{"matchName": "discord.com"}],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    } in policy["spec"]["egress"]


@pytest.mark.parametrize(
    "override",
    [
        "networkPolicy.cilium=false",
        "connector.triageDigestWebhook.secretName=",
        "connector.triageDigestWebhook.item=",
    ],
)
def test_triage_digest_webhook_rejects_incomplete_configuration(override) -> None:
    with pytest.raises(RuntimeError):
        _render(["connector.triageDigestWebhook.enabled=true", override])


_BUILDBUDDY = [
    "connector.buildbuddy.enabled=true",
    "connector.buildbuddy.host=example.buildbuddy.io",
    "connector.buildbuddy.itemPath=vaults/k8s-homelab/items/buildbuddy",
]


_PROMETHEUS = [
    {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "prometheus",
            "app.kubernetes.io/name": "prometheus",
        }
    }
]


def test_alert_tickets_read_prometheus_with_the_coordinator() -> None:
    # HOME-1171: the chart default files issues for long alerts. The config
    # carries no credential: the syncer uses the coordinator key.
    docs = _render()
    assert _config(docs)["alertTickets"] == {
        "prometheusURL": "http://prometheus.prometheus.svc:9090",
        "grafanaURL": "https://factory-grafana.jomcgi.dev",
        "project": "HOME",
        "label": "Alerts",
        "interval": "5m",
        "minFiring": "24h",
        "window": "168h",
        "resolveAfter": "1h",
        "maxWrites": 5,
    }
    egress = _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")["spec"][
        "egress"
    ]
    assert {
        "toEndpoints": _PROMETHEUS,
        "toPorts": [{"ports": [{"port": "9090", "protocol": "TCP"}]}],
    } in egress


def test_alert_tickets_off_removes_config_and_egress() -> None:
    docs = _render(
        [
            "connector.alertTickets.enabled=false",
            "connector.recoveryAutoAttest.enabled=false",
            "runbookRevert.enabled=false",
        ]
    )
    assert "alertTickets" not in _config(docs)
    assert "recoveryAutoAttest" not in _config(docs)
    egress = _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")["spec"][
        "egress"
    ]
    assert not any(r.get("toEndpoints") == _PROMETHEUS for r in egress)


def test_alert_tickets_reject_an_outside_prometheus() -> None:
    with pytest.raises(RuntimeError, match="prometheusURL"):
        _render(["connector.alertTickets.prometheusURL=http://prometheus.example.com"])


def test_fix_verdicts_read_one_argo_application() -> None:
    # HOME-1522: the deploy values turn fix verdicts on. The connector gets
    # get on the factory's own Application and nothing else in argocd.
    docs = _render()
    assert _config(docs)["fixVerdicts"] == {
        "chart": "projects/factory/chart",
        "argoNamespace": "argocd",
        "argoApplication": "software-factory",
    }
    role = _in(docs, "Role", "argocd", "factory-connector-fix-verdicts")
    assert role["rules"] == [
        {
            "apiGroups": ["argoproj.io"],
            "resources": ["applications"],
            "resourceNames": ["software-factory"],
            "verbs": ["get"],
        }
    ]
    binding = _in(docs, "RoleBinding", "argocd", "factory-connector-fix-verdicts")
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "namespace": _NS, "name": "factory-connector"}
    ]
    assert binding["roleRef"]["name"] == "factory-connector-fix-verdicts"


def test_rollout_readers_off_render_no_role() -> None:
    docs = _render(
        [
            "connector.fixVerdicts.enabled=false",
            "repositories[0].guardedPush=false",
            "repositories[0].harnessImage=",
        ]
    )
    assert "fixVerdicts" not in _config(docs)
    assert not [
        d for d in docs if d["metadata"]["name"] == "factory-connector-fix-verdicts"
    ]


def test_recovery_auto_attest_reads_claims_from_prometheus() -> None:
    # HOME-1557: the connector attests conclusive fencing evidence itself.
    docs = _render(
        ["connector.alertTickets.enabled=false", "runbookRevert.enabled=false"]
    )
    assert _config(docs)["recoveryAutoAttest"] == {
        "prometheusURL": "http://prometheus.prometheus.svc:9090",
        "tries": 5,
        "interval": "5m",
    }
    egress = _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")["spec"][
        "egress"
    ]
    assert {
        "toEndpoints": _PROMETHEUS,
        "toPorts": [{"ports": [{"port": "9090", "protocol": "TCP"}]}],
    } in egress
    with pytest.raises(RuntimeError, match="prometheusURL"):
        _render(
            ["connector.recoveryAutoAttest.prometheusURL=http://prometheus.example.com"]
        )


def test_session_merges_render_and_turn_off() -> None:
    # HOME-1572: the connector closes the issues of merged session PRs.
    assert _config(_render([]))["sessionMerges"] == {
        "project": "HOME",
        "interval": "10m",
        "lookback": "72h",
        "stuckAfter": "2h",
        "sessionUser": "joesessions",
        "ownerUser": "joe",
        "ownerLogin": "jomcgi",
    }
    assert "sessionMerges" not in _config(
        _render(["connector.sessionMerges.enabled=false"])
    )


def test_buildbuddy_off_renders_nothing() -> None:
    docs = _render(["connector.buildbuddy.enabled=false"])
    assert "buildbuddy" not in _config(docs)
    assert not [
        d
        for d in docs
        if d["kind"] == "OnePasswordItem" and "buildbuddy" in d["metadata"]["name"]
    ]
    assert "buildbuddy" not in yaml.safe_dump(_pod(docs))
    egress = _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")["spec"][
        "egress"
    ]
    assert not any("buildbuddy" in yaml.safe_dump(r) for r in egress)


def test_buildbuddy_key_and_host_belong_only_to_the_connector() -> None:
    docs = _render(_BUILDBUDDY)
    assert _config(docs)["buildbuddy"] == {
        "apiURL": "https://example.buildbuddy.io",
        "invocationPrefix": "https://example.buildbuddy.io/invocation/",
        "apiKeyFile": "/var/run/secrets/factory-buildbuddy/api-key",
    }
    item = _in(docs, "OnePasswordItem", _NS, "factory-connector-buildbuddy")
    assert item["spec"] == {"itemPath": "vaults/k8s-homelab/items/buildbuddy"}
    pod = _pod(docs)["spec"]
    (volume,) = [v for v in pod["volumes"] if v["name"] == "buildbuddy"]
    assert volume["secret"] == {
        "secretName": "factory-connector-buildbuddy",
        "optional": True,
        "items": [{"key": "API_KEY", "path": "api-key"}],
    }
    container = _container(docs)
    assert {
        "name": "buildbuddy",
        "mountPath": "/var/run/secrets/factory-buildbuddy",
        "readOnly": True,
    } in container["volumeMounts"]
    egress = _in(docs, "CiliumNetworkPolicy", _NS, "factory-connector")["spec"][
        "egress"
    ]
    assert {
        "toFQDNs": [{"matchName": "example.buildbuddy.io"}],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    } in egress
    # Nothing else in the chart names the key, its mount or the host.
    for doc in docs:
        if doc["metadata"]["name"] in (
            "factory-connector",
            "factory-connector-buildbuddy",
        ):
            continue
        text = yaml.safe_dump(doc)
        for needle in (
            "example.buildbuddy.io",
            "factory-connector-buildbuddy",
            "factory-buildbuddy",
        ):
            assert needle not in text, (doc["metadata"]["name"], needle)


@pytest.mark.parametrize(
    "overrides",
    [
        ["connector.buildbuddy.enabled=true", "connector.buildbuddy.host="],
        _BUILDBUDDY[:2] + ["connector.buildbuddy.itemPath="],
        [_BUILDBUDDY[0], _BUILDBUDDY[2], "connector.buildbuddy.host="],
        _BUILDBUDDY + ["connector.buildbuddy.host=https://example.buildbuddy.io"],
        _BUILDBUDDY + ["connector.buildbuddy.host=example.buildbuddy.io/x"],
        _BUILDBUDDY + ["connector.buildbuddy.itemPath=bad-path"],
        _BUILDBUDDY + ["connector.buildbuddy.key=a b"],
    ],
)
def test_invalid_buildbuddy_configuration_fails_render(overrides: list[str]) -> None:
    with pytest.raises(RuntimeError):
        _render(overrides)


def test_landing_status_access() -> None:
    docs = _render()
    connector_labels = {
        "app.kubernetes.io/name": "factory-connector",
        "app.kubernetes.io/instance": "factory",
    }
    ports = [{"ports": [{"port": "8082", "protocol": "TCP"}]}]
    status_service = _in(docs, "Service", _NS, "factory-connector-status")
    assert status_service["metadata"]["namespace"] == "factory"
    assert status_service["spec"]["selector"] == connector_labels
    assert status_service["spec"]["ports"] == [
        {"name": "status", "port": 8082, "targetPort": 8082, "protocol": "TCP"},
        {"name": "run-phases", "port": 8085, "targetPort": 8085, "protocol": "TCP"},
    ]
    status_policy = _in(docs, "CiliumNetworkPolicy", _NS, "factory-landing-status")
    assert status_policy["metadata"]["namespace"] == "factory"
    assert status_policy["spec"] == {
        "endpointSelector": {"matchLabels": connector_labels},
        "ingress": [
            {
                "fromEndpoints": [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "factory-landing",
                            "app.kubernetes.io/name": "factory-landing",
                        }
                    },
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "factory-discord",
                            "io.cilium.k8s.policy.serviceaccount": "discord-bridge",
                        }
                    },
                ],
                "toPorts": ports,
            },
            {
                "fromEndpoints": [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "factory",
                            "app.kubernetes.io/name": "factory-itsaplan",
                            "app.kubernetes.io/instance": "factory",
                            "app.kubernetes.io/component": "api",
                        }
                    }
                ],
                "toPorts": [{"ports": [{"port": "8085", "protocol": "TCP"}]}],
            },
        ],
    }
    api_policy = _in(docs, "CiliumNetworkPolicy", _NS, "factory-itsaplan-api")
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    **connector_labels,
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8085", "protocol": "TCP"}]}],
    } in api_policy["spec"]["egress"]
    for resource in (status_service, status_policy):
        options = resource["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
        assert "Prune=false" in options.split(",")


def test_reaper_uses_its_own_database_login():
    # The connector's login owns factory_connector; the reaper gets a login
    # limited to attempt lookup and worker-fence writes.
    docs = _render()
    reaper = _in(docs, "Deployment", "factory", "factory-reaper")
    refs = [
        env["valueFrom"]["secretKeyRef"]["name"]
        for c in reaper["spec"]["template"]["spec"]["containers"]
        for env in c.get("env", [])
        if "secretKeyRef" in env.get("valueFrom", {})
    ]
    assert refs == ["factory-reaper-db"]


def test_reaper_serves_metrics_for_the_demand_census():
    # Prometheus scrapes this port (home-cluster/platform/prometheus/resources
    # prometheus.yml job factory-reaper, admitted by name in its network
    # policies).
    docs = _render()
    reaper = _in(docs, "Deployment", "factory", "factory-reaper")
    ports = [
        p
        for c in reaper["spec"]["template"]["spec"]["containers"]
        for p in c.get("ports", [])
    ]
    assert ports == [{"name": "metrics", "containerPort": 9090, "protocol": "TCP"}]


def test_reaper_pod_permissions():
    docs = _render()
    namespaces = {"factory-r-homelab", "factory-r-homelab-review"}
    roles = [d for d in docs if d["metadata"]["name"] == "factory-reaper"]
    for kind in ["Role", "RoleBinding"]:
        assert {
            d["metadata"]["namespace"] for d in roles if d["kind"] == kind
        } == namespaces
    for role in (d for d in roles if d["kind"] == "Role"):
        # patch (the deletion cost) only where a pool autoscales: the coder
        # pool is enabled in the deploy values, while v1 reviewer is disabled.
        verbs = ["get", "list", "watch", "delete"]
        if role["metadata"]["namespace"] == "factory-r-homelab":
            verbs.append("patch")
        assert role["rules"] == [
            {"apiGroups": [""], "resources": ["pods"], "verbs": verbs}
        ]
    assert not any(d["kind"].startswith("ClusterRole") for d in roles)
    connector = _in(docs, "Deployment", "factory", "factory-connector")
    assert (
        connector["spec"]["template"]["spec"]["automountServiceAccountToken"] is False
    )


def test_runbook_revert_permissions():
    docs = _render(["runbookRevert.enabled=true"])
    # Resolve every rendered binding, including group and cluster grants. A
    # second binding in a different template must expand this set and fail.
    roles = {
        (doc["kind"], doc["metadata"].get("namespace"), doc["metadata"]["name"]): doc
        for doc in docs
        if doc["kind"] in ("Role", "ClusterRole")
    }

    def permissions(namespace, account):
        groups = {
            "system:authenticated",
            "system:serviceaccounts",
            f"system:serviceaccounts:{namespace}",
        }
        user = f"system:serviceaccount:{namespace}:{account}"
        grants = []
        for doc in docs:
            if doc["kind"] not in ("RoleBinding", "ClusterRoleBinding"):
                continue
            ns = doc["metadata"].get("namespace")
            if not any(
                subject["kind"] == "ServiceAccount"
                and subject.get("namespace", ns) == namespace
                and subject["name"] == account
                or subject["kind"] == "Group"
                and subject["name"] in groups
                or subject["kind"] == "User"
                and subject["name"] == user
                for subject in doc.get("subjects", [])
            ):
                continue
            ref = doc["roleRef"]
            role = roles[
                ref["kind"], ns if ref["kind"] == "Role" else None, ref["name"]
            ]
            if (ref["kind"], ref["name"]) == (
                "ClusterRole",
                "factory-connector-decide",
            ):
                # The decision API's TokenReview grant; pinned below.
                continue
            if (ref["kind"], ref["name"]) == ("Role", "factory-connector-fix-verdicts"):
                # get on one Argo CD Application (HOME-1522); pinned in
                # test_fix_verdicts_read_one_argo_application.
                continue
            for rule in role["rules"]:
                assert rule["apiGroups"] == [""]
                grants.extend(
                    (ns, resource, name, verb)
                    for resource in rule["resources"]
                    for name in rule.get("resourceNames", ["*"])
                    for verb in rule["verbs"]
                )
        return set(grants)

    assert roles["ClusterRole", None, "factory-connector-decide"]["rules"] == [
        {
            "apiGroups": ["authentication.k8s.io"],
            "resources": ["tokenreviews"],
            "verbs": ["create"],
        }
    ]
    owners = {
        "factory-connector": "factory-r-homelab",
        "factory-reviewer": "factory-r-homelab-review",
    }
    readers = {
        ("grafana", "configmaps", "runbook-revert-" + owner, "get") for owner in owners
    }
    journals = readers | {
        (ns, resource, name, "update") for ns, resource, name, _ in readers
    }
    # Delete only: the action reads no pods, so it cannot list or read
    # unrelated pods in the worker namespaces.
    workers = {(ns, "pods", "*", "delete") for ns in owners.values()}
    assert permissions("grafana", "runbooks") == set()
    assert permissions("grafana", "runbook-deadline") == readers
    assert permissions("grafana", "runbook-kagent-revert") == journals | workers
    for owner, worker_ns in owners.items():
        assert permissions("factory", owner) == {
            (worker_ns, "pods", "*", "get"),
            ("grafana", "configmaps", "runbook-revert-" + owner, "get"),
            ("grafana", "configmaps", "runbook-revert-" + owner, "update"),
        }


def test_leaderboard_uses_its_own_credentials_when_enabled():
    docs = _render(["leaderboard.enabled=true"])
    job = _in(docs, "CronJob", "factory", "factory-leaderboard")
    pod = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["serviceAccountName"] == "factory-leaderboard"
    _in(docs, "ServiceAccount", "factory", pod["serviceAccountName"])
    assert pod["initContainers"][0]["env"][0]["valueFrom"]["secretKeyRef"] == {
        "name": "factory-leaderboard-db",
        "key": "DATABASE_URL",
    }


def test_runbook_container_resources_and_probes() -> None:
    docs = [doc for doc in yaml.safe_load_all(_helm(_CHART_DIR, [])) if doc]
    for namespace, deployment, name in (
        ("grafana", "runbook-deadline", "webhook"),
        (_NS, "factory-connector", "runbook-owner"),
    ):
        pod = _in(docs, "Deployment", namespace, deployment)["spec"]["template"]["spec"]
        (container,) = [c for c in pod["containers"] if c["name"] == name]
        assert container["resources"]["requests"] == {"cpu": "10m", "memory": "32Mi"}
        assert container["resources"]["limits"]["memory"] == "128Mi"
        if name == "webhook":
            for probe in ("readinessProbe", "livenessProbe"):
                assert container[probe]["tcpSocket"]["port"] == 8443
    reviewer_docs = [
        doc
        for doc in yaml.safe_load_all(
            _helm(_CHART_DIR, ["--set", "reviewer.enabled=true"])
        )
        if doc
    ]
    pod = _in(reviewer_docs, "Deployment", _NS, "factory-reviewer-runbook")["spec"][
        "template"
    ]["spec"]
    (container,) = [c for c in pod["containers"] if c["name"] == "runbook-owner"]
    assert container["resources"]["requests"] == {"cpu": "10m", "memory": "32Mi"}
    assert container["resources"]["limits"]["memory"] == "128Mi"


@pytest.mark.parametrize("enabled", [False, True])
def test_github_state_wakeups(enabled: bool) -> None:
    # HOME-1096: the connector wakes on GitHub webhook facts only when asked.
    docs = _render([f"connector.githubStateWakeups={str(enabled).lower()}"])
    connector = _in(docs, "Deployment", "factory", "factory-connector")
    (container,) = [
        c
        for c in connector["spec"]["template"]["spec"]["containers"]
        if c["name"] == "connector"
    ]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert (env.get("FACTORY_CONNECTOR_GITHUB_WAKEUPS") == "true") == enabled


def test_guarded_probe_uses_shared_agent_and_policy_without_fix_verdicts():
    docs = _render(["connector.fixVerdicts.enabled=false"])
    pod = _in(docs, "Deployment", _NS, "factory-connector")["spec"]["template"]["spec"]
    env = {
        e["name"]: e.get("value") for c in pod["containers"] for e in c.get("env", [])
    }
    namespace = "factory-r-homelab"
    binding = next(
        b
        for b in _config(docs)["bindings"]
        if b["name"] == env["FACTORY_GUARDED_BINDING"]
    )
    _in(docs, "Agent", namespace, binding["kagentAgent"])
    policy = _in(docs, "EgressPolicy", namespace, "github-git")
    assert env["FACTORY_GUARD_ORIGIN"] in [
        d["origin"] for d in policy["spec"]["destinations"] if "authentication" in d
    ]
    role = _in(
        docs,
        "Role",
        env["FACTORY_GUARD_ARGO_NAMESPACE"],
        "factory-connector-fix-verdicts",
    )
    assert role["rules"] == [
        {
            "apiGroups": ["argoproj.io"],
            "resources": ["applications"],
            "resourceNames": [env["FACTORY_GUARD_ARGO_APPLICATION"]],
            "verbs": ["get"],
        }
    ]
