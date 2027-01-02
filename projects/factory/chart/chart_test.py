"""Chart render and security-boundary tests for the Factory v2 umbrella chart."""

from __future__ import annotations

import hashlib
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
_HELM = os.environ.get("HELM_BIN", "helm")
_KEEP = {
    "argocd.argoproj.io/sync-options": "Prune=false,Delete=false",
    "argocd.argoproj.io/compare-options": "IgnoreExtraneous",
    "helm.sh/resource-policy": "keep",
}
_NAMESPACES_OF_OTHER_APPS = {
    "argocd",
    "ate-system",
    "discord-1501965852042330302",
    "discord-explorer",
    "edge",
    "external-secrets",
    "factory-credentials",
    "factory-discord",
    "factory-discord-agent",
    "factory-discord-operator",
    "grimoire",
    "kargo",
}


def _render(*overrides: str, use_deploy: bool = True) -> list[dict[str, Any]]:
    argv = [_HELM, "template", "factory", str(_CHART), "-n", "factory"]
    if use_deploy:
        argv += ["-f", str(_DEPLOY)]
    for ov in overrides:
        argv += ["--set", ov]
    return render_chart(argv)


def _render_raw(*args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [_HELM, "template", "factory", str(_CHART), "-n", "factory", *args],
        capture_output=True,
        text=True,
        check=False,
    )


def _one(
    docs: list[dict[str, Any]], kind: str, name: str, namespace: str | None = None
) -> dict[str, Any]:
    found = [
        d
        for d in docs
        if d["kind"] == kind
        and d["metadata"]["name"] == name
        and (namespace is None or d["metadata"].get("namespace") == namespace)
    ]
    assert len(found) == 1, f"expected 1 {kind}/{name}, found {len(found)}"
    return found[0]


def test_defaults_render_zero_resources() -> None:
    assert _render(use_deploy=False) == []


def test_every_namespace_with_chart_objects_has_an_owner() -> None:
    """One object in a namespace that does not exist fails each sync."""
    docs = _render()
    rendered = {d["metadata"]["name"] for d in docs if d["kind"] == "Namespace"}
    used = {d["metadata"].get("namespace") for d in docs} - {None}
    assert used - rendered == _NAMESPACES_OF_OTHER_APPS


def test_deploy_renders_zero_kagent_or_v1_runtime_resources() -> None:
    docs = _render()
    assert docs
    for doc in docs:
        api = doc.get("apiVersion", "")
        assert "kagent.dev" not in api, (
            f"unexpected kagent resource: {api} {doc['kind']}"
        )
        assert doc["metadata"].get("namespace") != "kagent", doc["metadata"]
        if doc["kind"] == "Namespace":
            assert doc["metadata"]["name"] not in {
                "kagent",
                "factory-r-homelab-planner",
            }
        assert doc["metadata"].get("namespace") != "factory-r-homelab-planner"
        if doc["kind"] == "Deployment":
            assert doc["metadata"]["name"] not in {
                "factory-connector",
                "factory-reaper",
                "factory-reviewer",
                "factory-reviewer-runbook",
                "factory-discord-bridge",
                "kagent-controller",
                "kagent-ui",
            }


def test_deploy_values_enable_the_bosun_agents() -> None:
    # HOME-2825: both scoped Bosun itsaplan agents are active in deploy values.
    names = {
        (d["kind"], d["metadata"]["name"])
        for d in _render()
        if d["metadata"]["name"].startswith(("bosun-requests", "bosun-operator"))
        and d["metadata"].get("namespace") == "factory-discord"
    }
    assert ("Secret", "bosun-requests-itsaplan") in names
    assert ("Secret", "bosun-operator-itsaplan") in names


def test_broker_runs_one_replica_with_substrate_issuer_and_kept_state() -> None:
    docs = _render()
    deploy = _one(docs, "Deployment", "factory-broker", "factory")
    assert deploy["spec"]["replicas"] == 1
    assert deploy["spec"]["strategy"]["type"] == "Recreate"
    pod = deploy["spec"]["template"]["spec"]
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]

    cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-broker", "factory")["data"]["config.yaml"]
    )
    assert cfg["actorJwt"]["issuer"] == "https://idp.ate-system.svc"
    assert cfg["actorJwt"]["audience"] == "factory-broker"
    assert "pilot-systrap" in cfg["actorJwt"]["allowedAtespaces"]
    assert "factory-r-homelab" in cfg["actorJwt"]["allowedAtespaces"]
    assert "factory-r-homelab-review" in cfg["actorJwt"]["allowedAtespaces"]
    assert (
        "system:serviceaccount:factory:author-apply"
        in cfg["tokenReview"]["connectorSubjects"]
    )
    assert (
        "system:serviceaccount:factory:review-apply"
        in cfg["tokenReview"]["reviewerSubjects"]
    )

    grant = _one(docs, "Secret", "factory-broker-grant-codex-primary", "factory")
    quota = _one(docs, "ConfigMap", "factory-broker-quota", "factory")
    assert _KEEP.items() <= grant["metadata"]["annotations"].items()
    assert _KEEP.items() <= quota["metadata"]["annotations"].items()


def test_claude_token_is_mounted_only_in_broker() -> None:
    docs = _render()
    item = _one(docs, "OnePasswordItem", "factory-claude-cvp", "factory")
    assert item["spec"]["itemPath"] == "vaults/k8s-homelab/items/factory-claude-cvp"
    deploy = _one(docs, "Deployment", "factory-broker", "factory")
    vols = {v["name"]: v for v in deploy["spec"]["template"]["spec"]["volumes"]}
    assert vols["claude-cvp"]["secret"]["secretName"] == "factory-claude-cvp"
    for doc in docs:
        if doc["kind"] == "Deployment" and doc["metadata"]["name"] != "factory-broker":
            assert "factory-claude-cvp" not in json.dumps(doc)


@pytest.mark.parametrize(
    "name",
    [
        "default",
        "factory-broker",
        "temporal-server",
        "factory-artifacts",
        "factory-artifacts-intsec",
        "factory-ci-attester",
        "author-runner",
        "reviewer-runner",
        "intsec-runner",
        "author-apply",
        "review-apply",
        "intsec-apply",
        "factory-itsaplan-bootstrap",
    ],
)
def test_operator_service_account_is_not_a_chart_pod_identity(name: str) -> None:
    res = _render_raw(
        "-f",
        str(_DEPLOY),
        "--set",
        f"broker.operatorServiceAccount={name}",
    )
    assert res.returncode != 0
    assert "ServiceAccount the chart's Pods use" in res.stderr


@pytest.mark.parametrize(
    "flag",
    ["edge.codexAdminRouteEnabled", "codexAdminRouteEnabled"],
)
def test_codex_admin_route_follows_broker_chart(flag: str) -> None:
    docs = _render(
        "edge.codexAdminRouteEnabled=false",
        "codexAdminRouteEnabled=false",
        f"{flag}=true",
    )
    route = _one(docs, "HTTPRoute", "codex-admin", "edge")
    assert route["spec"]["hostnames"] == ["factory.jomcgi.dev"]
    assert _one(docs, "SecurityPolicy", "codex-admin-authentik-oidc", "edge")
    assert _one(docs, "ReferenceGrant", "edge-factory-broker", "factory")


def test_codex_admin_route_admits_only_admins() -> None:
    policy = _one(_render(), "SecurityPolicy", "codex-admin-authentik-oidc", "edge")
    spec = policy["spec"]
    assert spec["authorization"] == {
        "defaultAction": "Deny",
        "rules": [
            {
                "name": "allow-admins",
                "action": "Allow",
                "principal": {
                    "jwt": {
                        "provider": "authentik",
                        "claims": [
                            {
                                "name": "groups",
                                "valueType": "StringArray",
                                "values": ["authentik Admins"],
                            }
                        ],
                    }
                },
            }
        ],
    }
    (provider,) = spec["jwt"]["providers"]
    assert provider["name"] == "authentik"
    assert provider["issuer"] == spec["oidc"]["provider"]["issuer"]
    assert provider["audiences"] == [spec["oidc"]["clientID"]]
    assert provider["remoteJWKS"]["uri"] == provider["issuer"] + "jwks/"
    cookie = spec["oidc"]["cookieNames"]["idToken"]
    assert provider["extractFrom"] == {"cookies": [cookie]}
    # The Gateway policy signs its own ID token cookie on factory.jomcgi.dev.
    # With one name for both, each sign-in would end the other session.
    assert cookie != "factory-edge-id-token"


def test_github_receiver_projects_only_webhook_secret_and_admits_edge() -> None:
    docs = _render()
    deploy = _one(docs, "Deployment", "factory-github-receiver", "factory")
    pod = deploy["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    env = {e["name"]: e.get("value") for e in pod["containers"][0]["env"]}
    assert env["REPOSITORY_IDS"] == "847803371"
    assert env["TEMPORAL_ADDRESS"] == "temporal-server.factory.svc:7233"
    assert _one(docs, "HorizontalPodAutoscaler", "factory-github-receiver", "factory")
    assert _one(docs, "PodDisruptionBudget", "factory-github-receiver", "factory")
    cnp = _one(docs, "CiliumNetworkPolicy", "factory-github-receiver", "factory")
    (ing,) = cnp["spec"]["ingress"]
    assert ing["fromEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "edge",
                "gateway.envoyproxy.io/owning-gateway-name": "edge",
                "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
            }
        }
    ]


def test_github_receiver_migrates_its_database_first() -> None:
    deploy = _one(_render(), "Deployment", "factory-github-receiver", "factory")
    pod = deploy["spec"]["template"]["spec"]
    (migrate,), (receiver,) = pod["initContainers"], pod["containers"]
    assert migrate["image"] == receiver["image"]
    assert migrate["args"] == ["--migrate"]
    assert migrate["securityContext"] == receiver["securityContext"]
    logins = {
        c["name"]: [e["valueFrom"] for e in c["env"] if "valueFrom" in e]
        for c in (migrate, receiver)
    }
    # Only the migrator can assume the owner role.
    assert logins == {
        "migrate": [
            {"secretKeyRef": {"name": "factory-connector-db", "key": "DATABASE_URL"}}
        ],
        "receiver": [
            {"secretKeyRef": {"name": "factory-webhook-db", "key": "DATABASE_URL"}}
        ],
    }
    assert "volumeMounts" not in migrate


def test_github_receiver_has_time_to_send_its_signals() -> None:
    deploy = _one(_render(), "Deployment", "factory-github-receiver", "factory")
    # The receiver's stopLinger, stopFinish and signalDrain take up to 260 s.
    assert deploy["spec"]["template"]["spec"]["terminationGracePeriodSeconds"] == 300


def test_github_receiver_runs_on_two_nodes() -> None:
    docs = _render()
    spec = _one(docs, "Deployment", "factory-github-receiver", "factory")["spec"]
    (spread,) = spec["template"]["spec"]["topologySpreadConstraints"]
    assert spread == {
        "maxSkew": 1,
        "minDomains": 2,
        "topologyKey": "kubernetes.io/hostname",
        "whenUnsatisfiable": "DoNotSchedule",
        "matchLabelKeys": ["pod-template-hash"],
        "nodeTaintsPolicy": "Honor",
        "labelSelector": spec["selector"],
    }
    assert spec["template"]["spec"]["priorityClassName"] == "factory-control"
    hpa = _one(docs, "HorizontalPodAutoscaler", "factory-github-receiver", "factory")
    assert hpa["spec"]["minReplicas"] == 2
    one_at_a_time = [{"type": "Pods", "value": 1, "periodSeconds": 60}]
    assert hpa["spec"]["behavior"]["scaleDown"]["policies"] == one_at_a_time


@pytest.mark.parametrize("enabled", [False, True])
@pytest.mark.parametrize("injectable", [False, True])
def test_homelab_git_token(enabled: bool, injectable: bool) -> None:
    docs = _render(
        f"homelabGitToken.enabled={str(enabled).lower()}",
        f"homelabGitToken.injectable={str(injectable).lower()}",
    )
    es = [
        d
        for d in docs
        if d["kind"] == "ExternalSecret"
        and d["metadata"]["name"] == "factory-homelab-git-token"
        and d["metadata"]["namespace"] == "factory-r-homelab"
    ]
    assert bool(es) == enabled
    if enabled:
        labels = (
            es[0]["spec"]["target"]["template"].get("metadata", {}).get("labels", {})
        )
        assert (labels.get("substrate.ate.dev/injectable") == "true") == injectable


def test_observe_has_no_kagent_rbac_and_enforces_gloves_off_isolation() -> None:
    docs = _render()
    role = _one(docs, "ClusterRole", "factory-observe")
    api_groups = {g for r in role["rules"] for g in r["apiGroups"]}
    assert "api.kagent.dev" not in api_groups
    assert "ate.dev" in api_groups

    deploy = _one(docs, "Deployment", "factory-observe", "factory-discord")
    (container,) = deploy["spec"]["template"]["spec"]["containers"]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["ACTOR_JWT_ISSUER"] == "https://idp.ate-system.svc"
    assert env["GOMEMLIMIT"] == "100MiB"
    assert container["resources"]["limits"]["memory"] == "128Mi"
    obs_ns = set(env["OBSERVE_NAMESPACES"].split(","))
    assert "kagent" not in obs_ns
    assert "discord-unsafe" not in obs_ns

    res = _render_raw(
        "-f",
        str(_DEPLOY),
        "--set",
        "observe.namespaces={factory,discord-unsafe}",
    )
    assert res.returncode != 0
    assert "gloves-off agent's namespace" in res.stderr


def test_observe_rejects_sensitive_sql_databases() -> None:
    for db in ("factory_discord_archive", "itsaplan"):
        res = _render_raw(
            "-f",
            str(_DEPLOY),
            "--set",
            f"observe.sql.databases={{{db}}}",
        )
        assert res.returncode != 0


_PROXY = "factory-mcp-proxy"
_PROXY_ON = "mcpProxy.enabled=true"
_CUTOVER = "mcpProxy.routeFactoryRun=true"
_APP = "app.kubernetes.io/name"
_NS = "k8s:io.kubernetes.pod.namespace"


def _wave(resource: dict[str, Any]) -> int:
    annotations = resource["metadata"].get("annotations", {})
    return int(annotations.get("argocd.argoproj.io/sync-wave", 0))


def _port(number: int) -> list[dict[str, Any]]:
    return [{"ports": [{"port": str(number), "protocol": "TCP"}]}]


def test_mcp_proxy_requires_observe_and_cutover_requires_proxy() -> None:
    docs = _render()
    assert docs == _render("mcpProxy.enabled=false", "mcpProxy.routeFactoryRun=false")
    assert _PROXY not in json.dumps(docs)
    for override, reason in (
        (_CUTOVER, "mcpProxy.routeFactoryRun requires mcpProxy.enabled"),
        (_PROXY_ON, "mcpProxy.enabled requires observe.enabled"),
        (
            "mcpProxy.enabled=true,observe.enabled=true,substrate.actorJwtIssuer=http://idp",
            "requires an HTTPS substrate.actorJwtIssuer",
        ),
        ("mcpProxy.unknown=true", "unknown"),
        ("mcpProxy.enabled=1", "boolean"),
    ):
        result = _render_raw("--set", override)
        assert result.returncode != 0
        assert reason in result.stderr, result.stderr


def test_mcp_proxy_stages_before_the_catalog_and_workers() -> None:
    docs = _render(_PROXY_ON)
    assert _factory_run_callers(docs) == _factory_run_callers(_render())
    assert _v2_worker_configs(docs) == _v2_worker_configs(_render())
    ns = "factory-discord"
    sa = _one(docs, "ServiceAccount", _PROXY, ns)
    service = _one(docs, "Service", _PROXY, ns)
    config = _one(docs, "ConfigMap", _PROXY, ns)
    deploy = _one(docs, "Deployment", _PROXY, ns)
    policy = _one(docs, "CiliumNetworkPolicy", _PROXY, ns)
    assert sa["automountServiceAccountToken"] is False
    assert service["spec"]["ports"] == [
        {"name": "http", "port": 8080, "targetPort": "http"}
    ]
    selector = {_APP: _PROXY}
    assert service["spec"]["selector"] == selector
    template = deploy["spec"]["template"]
    assert template["metadata"]["labels"] == selector
    pod = template["spec"]
    (container,) = pod["containers"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["serviceAccountName"] == _PROXY
    observe = _one(docs, "Deployment", "factory-observe", ns)["spec"]["template"]["spec"]
    assert pod["securityContext"] == observe["securityContext"]
    assert container["securityContext"] == observe["containers"][0]["securityContext"]
    assert container["readinessProbe"]["httpGet"] == {
        "path": "/healthz/ready",
        "port": 15021,
    }
    raw = config["data"]["config.yaml"]
    assert template["metadata"]["annotations"]["checksum/config"] == hashlib.sha256(
        raw.encode()
    ).hexdigest()
    for resource in (sa, config, service, policy):
        assert _wave(resource) < _wave(deploy)
    for name in (
        "factory-run-catalog",
        "author-runner-config",
        "reviewer-runner-config",
    ):
        assert _wave(deploy) < _wave(_one(docs, "ConfigMap", name, "factory"))

    gateway = {"matchLabels": {_NS: "ate-system", "app": "atenet-egress"}}
    runner = {"matchLabels": {_NS: "factory", _APP: "factory-run"}}
    assert policy["spec"] == {
        "endpointSelector": {"matchLabels": selector},
        "ingress": [{"fromEndpoints": [gateway, runner], "toPorts": _port(8080)}],
        "egress": [
            {
                "toEndpoints": [{"matchLabels": {_NS: ns, _APP: "factory-observe"}}],
                "toPorts": _port(8080),
            },
            {
                "toEndpoints": [
                    {"matchLabels": {_NS: "ate-system", "app": "ate-idp-server"}}
                ],
                "toPorts": _port(8443),
            },
        ],
    }
    observe_policy = _one(docs, "CiliumNetworkPolicy", "factory-observe", ns)
    assert _wave(observe_policy) < _wave(deploy)
    (ingress,) = observe_policy["spec"]["ingress"]
    assert ingress["fromEndpoints"] == [
        gateway,
        {"matchLabels": {_NS: ns, _APP: _PROXY}},
        runner,
    ]


def test_mcp_proxy_uses_observe_grants_and_enabled_tools() -> None:
    docs = _render(
        _PROXY_ON,
        "v2.factoryRun.enabled=false",
        "observe.repositoryReads.homelab=false",
        "observe.traces.enabled=true",
    )
    ns = "factory-discord"
    pod = _one(docs, "Deployment", "factory-observe", ns)["spec"]["template"]["spec"]
    env = {e["name"]: e.get("value") for e in pod["containers"][0]["env"]}
    config = _one(docs, "ConfigMap", _PROXY, ns)["data"]["config.yaml"]
    (bind,) = yaml.safe_load(config)["binds"]
    (listener,) = bind["listeners"]
    repo, general = listener["routes"]
    for route, path, audience in (
        (repo, "/repository/mcp", "factory-observe-repository"),
        (general, "/mcp", "factory-observe"),
    ):
        assert route["matches"] == [{"path": {"exact": path}}]
        jwt = route["policies"]["jwtAuth"]
        assert jwt["mode"] == "strict"
        assert jwt["issuer"] == env["ACTOR_JWT_ISSUER"]
        assert jwt["audiences"] == [audience]
        (backend,) = route["backends"]
        assert backend["mcp"]["statefulMode"] == "stateless"
        (target,) = backend["mcp"]["targets"]
        assert target["mcp"]["path"] == path
    assert "OBSERVE_READ_ATESPACES" not in env
    assert "factory-r-homelab" not in json.dumps(repo)
    discord, factory, ci = general["policies"]["mcpAuthorization"]["rules"]
    for rule, name in (
        (discord, "ACTOR_JWT_ATESPACES"),
        (factory, "FACTORY_AGENT_ATESPACES"),
        (ci, "CI_LOG_ATESPACES"),
    ):
        assert set(rule) == {"allow"}
        assert json.dumps(env[name].split(","), separators=(",", ":")) in rule["allow"]
    for tool in ("traces", "trace", "k8s_audit"):
        assert f'"{tool}"' in discord["allow"]
    assert ci["allow"].endswith('mcp.tool.name in ["ci_log"]')


@pytest.mark.parametrize("repository_reads", [True, False])
def test_mcp_proxy_cutover_changes_only_observe_hosts(repository_reads: bool) -> None:
    settings = ["clusterDomain=homelab.local"]
    if not repository_reads:
        settings += [
            "observe.repositoryReads.homelab=false",
            "v2.factoryRun.enabled=false",
        ]
    before = _render(*settings)
    after = _render(*settings, _PROXY_ON, _CUTOVER)
    ns = "factory-discord"
    old = f"factory-observe.{ns}.svc.homelab.local"
    new = f"{_PROXY}.{ns}.svc.homelab.local"
    callers = _factory_run_callers(before)
    paths = set()
    for caller in callers.values():
        for endpoint in caller["endpoints"]:
            if endpoint["url"].startswith(f"http://{old}:8080/"):
                paths.add(endpoint["url"].split(":8080", 1)[1])
                endpoint["url"] = endpoint["url"].replace(old, new, 1)
    assert paths == ({"/repository/mcp", "/mcp"} if repository_reads else {"/mcp"})
    assert _factory_run_callers(after) == callers
    configs = _v2_worker_configs(before)
    if repository_reads:
        for role in ("author-runner", "reviewer-runner"):
            assert configs[role]["factoryObserveActorHost"] == old
            configs[role]["factoryObserveActorHost"] = new
    assert _v2_worker_configs(after) == configs
    policy = _one(after, "CiliumNetworkPolicy", "factory-run", "factory")
    assert {
        "toEndpoints": [{"matchLabels": {_NS: ns, _APP: _PROXY}}],
        "toPorts": _port(8080),
    } in policy["spec"]["egress"]
    assert "factory-observe" not in json.dumps(policy)
    observe = _one(after, "CiliumNetworkPolicy", "factory-observe", ns)
    (ingress,) = observe["spec"]["ingress"]
    assert ingress["fromEndpoints"] == [
        {"matchLabels": {_NS: "ate-system", "app": "atenet-egress"}},
        {"matchLabels": {_NS: ns, _APP: _PROXY}},
    ]


def test_factory_run_isolation_and_security() -> None:
    docs = _render()
    deploy = _one(docs, "Deployment", "factory-run", "factory")
    pod = deploy["spec"]["template"]["spec"]
    env = {e["name"]: e.get("value") for e in pod["containers"][0]["env"]}
    assert env["ACTOR_JWT_ISSUER"] == "https://idp.ate-system.svc"
    catalog = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-run-catalog", "factory")["data"][
            "catalog.yaml"
        ]
    )
    assert "factory-discord-agent" not in catalog["callers"]
    assert "factory-r-homelab" in catalog["callers"]
    for z in (
        "discord-explorer",
        "factory-discord-operator",
        "factory-memory-audit",
        "factory-intsec",
        "factory-fable",
        "factory-arbiter",
    ):
        assert catalog["callers"][z] == {"endpoints": [], "workers_ai": True}

    res = _render_raw(
        "-f",
        str(_DEPLOY),
        "--set-json",
        'factoryRun.catalog={"factory-discord-agent":{"workers_ai":true,"endpoints":[]}}',
    )
    assert res.returncode != 0
    assert "legacy bosun" in res.stderr


_DOCS_FLAVOR = {
    "description": "Public documentation search",
    "workers_ai": True,
    "endpoints": [
        {
            "name": "docs",
            "url": "https://docs.example.com/mcp",
            "tools_allowlist": ["search_docs"],
        }
    ],
}
_DOCS_ENDPOINT = {**_DOCS_FLAVOR["endpoints"][0], "tools": [{"name": "search_docs"}]}


def _render_flavors(
    flavors: dict[str, Any], caller_flavors: dict[str, list[str]], *args: str
) -> subprocess.CompletedProcess[str]:
    return _render_raw(
        "-f",
        str(_DEPLOY),
        "--set-json",
        f"factoryRun.flavors={json.dumps(flavors)}",
        "--set-json",
        f"factoryRun.callerFlavors={json.dumps(caller_flavors)}",
        *args,
    )


def _factory_run_callers(docs: list[dict[str, Any]]) -> dict[str, Any]:
    config = _one(docs, "ConfigMap", "factory-run-catalog", "factory")
    catalog = yaml.safe_load(config["data"]["catalog.yaml"])
    assert set(catalog) == {"callers"}
    return catalog["callers"]


def test_factory_run_flavors_attach_endpoints_to_callers() -> None:
    before = _factory_run_callers(_render())
    res = _render_flavors(
        {"docs": _DOCS_FLAVOR},
        {
            "discord-homelab": ["docs"],
            "factory-r-homelab": ["docs"],
            "factory-unused": [],
        },
        # A v2 coder has no egress rule for the endpoint of this flavour.
        "--set",
        "v2.factoryRun.enabled=false",
    )
    assert res.returncode == 0, res.stderr
    docs = [d for d in yaml.safe_load_all(res.stdout) if d]
    callers = _factory_run_callers(docs)

    assert callers.pop("discord-homelab") == {
        "workers_ai": True,
        "endpoints": [_DOCS_ENDPOINT],
    }
    coder = callers.pop("factory-r-homelab")
    coder_before = before.pop("factory-r-homelab")
    assert coder_before["endpoints"]
    assert coder == {
        "workers_ai": True,
        "endpoints": [_DOCS_ENDPOINT, *coder_before["endpoints"]],
    }
    # Every other caller stays the same, and an empty list admits nobody.
    assert callers == before

    pod = _one(docs, "Deployment", "factory-run", "factory")["spec"]["template"]["spec"]
    env = {e["name"]: e.get("value") for e in pod["containers"][0]["env"]}
    atespaces = env["ACTOR_JWT_ATESPACES"].split(",")
    assert "discord-homelab" in atespaces
    assert "factory-unused" not in atespaces


def test_factory_run_unattached_flavor_changes_no_manifest() -> None:
    res = _render_flavors({"docs": _DOCS_FLAVOR}, {})
    assert res.returncode == 0, res.stderr
    assert res.stdout == _render_raw("-f", str(_DEPLOY)).stdout


def test_factory_run_flavor_without_endpoints_can_join_a_zero_mcp_caller() -> None:
    res = _render_flavors({"ai": {"workers_ai": True}}, {"factory-fable": ["ai"]})
    assert res.returncode == 0, res.stderr
    callers = _factory_run_callers([d for d in yaml.safe_load_all(res.stdout) if d])
    assert callers["factory-fable"] == {"workers_ai": True, "endpoints": []}


def _endpoint(name: str, tool: str, url: str = "http://mcp.example.svc/mcp") -> Any:
    return {"name": name, "url": url, "tools_allowlist": [tool]}


_REVIEW = "factory-r-homelab-review"
_REVIEWER_OFF = (
    "--set",
    "factoryRun.callers.reviewers=null",
    "--set",
    "v2.factoryRun.allowedAtespaces={factory-r-homelab}",
)


# With _REVIEWER_OFF the flavour itself admits the reviewer atespace.
@pytest.mark.parametrize("args", [(), _REVIEWER_OFF])
@pytest.mark.parametrize(
    ("endpoint", "message"),
    [
        (_endpoint("memory", "recall"), "must not include memory"),
        (
            _endpoint("notes", "recall", "http://hindsight-api.hindsight.svc:8888/mcp"),
            "must not include memory",
        ),
        (_endpoint("ci", "ci_log"), "must not include ci_log"),
        (_endpoint("factory-db", "x"), "must not include factory-db/SQL"),
        (_endpoint("db", "factory_sql"), "must not include factory-db/SQL"),
        (_endpoint("db", "factory_schema"), "must not include factory-db/SQL"),
    ],
)
def test_factory_run_flavor_keeps_reviewer_isolation(
    endpoint: dict[str, Any], message: str, args: tuple[str, ...]
) -> None:
    res = _render_flavors({"f": {"endpoints": [endpoint]}}, {_REVIEW: ["f"]}, *args)
    assert res.returncode != 0
    assert message in res.stderr, res.stderr


@pytest.mark.parametrize(
    ("atespace", "endpoint", "message"),
    [
        ("factory-discord-agent", _endpoint("docs", "x"), "legacy bosun"),
        ("discord-unsafe", _endpoint("requests", "x"), "HOME-938"),
        ("discord-unsafe", _endpoint("discord-memory", "x"), "HOME-938"),
        (
            "discord-unsafe",
            _endpoint("r", "x", "http://bosun-requests.factory-discord.svc/mcp"),
            "HOME-938",
        ),
        (
            "discord-unsafe",
            _endpoint("m", "x", "http://hindsight-api.hindsight-discord.svc:8888/mcp"),
            "HOME-938",
        ),
        ("factory-fable", _endpoint("docs", "x"), "must keep endpoints empty"),
        ("factory-r-homelab", _endpoint("observe", "x"), "duplicate endpoint name"),
        ("factory-r-homelab", _endpoint("docs", "metrics"), "duplicate tool name"),
        (
            "discord-homelab",
            {"name": "docs", "url": "https://docs.example.com/mcp"},
            "needs a tools_allowlist",
        ),
    ],
)
def test_factory_run_flavor_guards_fail_the_render(
    atespace: str, endpoint: dict[str, Any], message: str
) -> None:
    res = _render_flavors({"f": {"endpoints": [endpoint]}}, {atespace: ["f"]})
    assert res.returncode != 0
    assert message in res.stderr, res.stderr


def test_factory_run_rejects_unknown_and_overlapping_flavors() -> None:
    res = _render_flavors({"docs": _DOCS_FLAVOR}, {"discord-homelab": ["dosc"]})
    assert res.returncode != 0
    assert 'unknown flavor "dosc"' in res.stderr

    flavors = {"docs": _DOCS_FLAVOR, "more": {"endpoints": [_endpoint("docs", "x")]}}
    res = _render_flavors(flavors, {"discord-homelab": ["docs", "more"]})
    assert res.returncode != 0
    assert "duplicate endpoint name" in res.stderr


def _v2_worker_configs(docs: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    return {
        role: yaml.safe_load(
            _one(docs, "ConfigMap", f"{role}-config", "factory")["data"]["config.yaml"]
        )
        for role in (
            "author-runner",
            "reviewer-runner",
            "intsec-runner",
            "author-apply",
            "review-apply",
            "intsec-apply",
        )
    }


def _factory_run_route(config: dict[str, Any]) -> dict[str, Any]:
    return {
        k: v
        for k, v in config.items()
        if k.startswith(("factoryRun", "factoryObserve"))
    }


def test_v2_factory_run_route_is_off_by_chart_default() -> None:
    docs = _render("v2.enabled=true", "broker.enabled=true", use_deploy=False)
    for role, config in _v2_worker_configs(docs).items():
        assert _factory_run_route(config) == {}, role


def test_only_coders_and_reviewers_get_the_v2_factory_run_route() -> None:
    docs = _render("clusterDomain=homelab.local")
    server = _one(docs, "Deployment", "factory-run", "factory")
    env = {
        e["name"]: e.get("value")
        for e in server["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    callers = ["factory-r-homelab", _REVIEW]
    route = {
        "factoryRunActorHost": "factory-run.factory.svc.homelab.local",
        "factoryRunAudience": env["ACTOR_JWT_AUDIENCE"],
        "factoryRunAtespaces": callers,
        "factoryObserveActorHost": "factory-observe.factory-discord.svc.homelab.local",
        "factoryObserveAudience": "factory-observe-repository",
        "factoryObserveAtespaces": callers,
    }
    assert set(callers) <= set(env["ACTOR_JWT_ATESPACES"].split(","))
    for role, config in _v2_worker_configs(docs).items():
        want = route if role in ("author-runner", "reviewer-runner") else {}
        assert _factory_run_route(config) == want, role
        for key in ("factoryRunAtespaces", "factoryObserveAtespaces"):
            assert not {
                "factory-intsec",
                "factory-r-homelab-evaluator",
                "factory-r-homelab-replay-evaluator",
            } & set(config.get(key, [])), role


def test_a_v2_reviewer_gets_only_the_repository_reads() -> None:
    docs = _render("clusterDomain=homelab.local")
    reads = ["metrics", "alerts", "rollout_status", "k8s_get", "logs"]
    # The whole entry: no ci_log, memory, factory_sql or factory_schema.
    assert _factory_run_callers(docs)[_REVIEW] == {
        "workers_ai": True,
        "endpoints": [
            {
                "name": "observe",
                "url": "http://factory-observe.factory-discord.svc.homelab.local:8080/repository/mcp",
                "tools_allowlist": reads,
                "auth": "forward_bearer",
                "tools": [{"name": tool} for tool in reads],
            }
        ],
    }

    server = _one(docs, "Deployment", "factory-observe", "factory-discord")
    env = {
        e["name"]: e.get("value", "")
        for e in server["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    # factory-observe gives the reviewer the repository reads, and no list with
    # more tools names it.
    assert [
        name
        for name, value in env.items()
        if name.endswith("_ATESPACES") and _REVIEW in value.split(",")
    ] == ["OBSERVE_READ_ATESPACES"]
    assert env["REPOSITORY_CI_LOG_ATESPACES"] == "factory-r-homelab"


@pytest.mark.parametrize(
    ("atespace", "runner"),
    [("factory-r-homelab", "author-runner"), (_REVIEW, "reviewer-runner")],
)
def test_a_v2_caller_has_an_egress_rule_for_each_factory_run_endpoint(
    atespace: str, runner: str
) -> None:
    docs = _render()
    (endpoint,) = _factory_run_callers(docs)[atespace]["endpoints"]
    config = _v2_worker_configs(docs)[runner]
    host = config["factoryObserveActorHost"]
    assert endpoint["url"] == f"http://{host}:8080/repository/mcp"

    server = _one(docs, "Deployment", "factory-observe", "factory-discord")
    env = {
        e["name"]: e.get("value")
        for e in server["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    assert atespace in env["OBSERVE_READ_ATESPACES"].split(",")
    policy = _one(docs, "CiliumNetworkPolicy", "factory-observe", "factory-discord")
    (ingress,) = policy["spec"]["ingress"]
    assert {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "ate-system",
            "app": "atenet-egress",
        }
    } in ingress["fromEndpoints"]
    assert ingress["toPorts"] == [{"ports": [{"port": "8080", "protocol": "TCP"}]}]


def test_v2_callers_without_repository_reads_get_only_factory_run() -> None:
    docs = _render("observe.enabled=false", "clusterDomain=homelab.local")
    config = _v2_worker_configs(docs)["author-runner"]
    assert _factory_run_route(config) == {
        "factoryRunActorHost": "factory-run.factory.svc.homelab.local",
        "factoryRunAudience": "factory-run",
        "factoryRunAtespaces": ["factory-r-homelab", _REVIEW],
    }


@pytest.mark.parametrize(
    ("url", "overrides", "message"),
    [
        (
            "http://factory-observe.factory-discord.svc.homelab.local:8080/repository/mcp",
            ["observe.enabled=false"],
            "needs observe.enabled",
        ),
        (
            "http://factory-observe.factory-discord.svc.homelab.local:8080/mcp",
            ["observe.enabled=false"],
            "no egress rule for the factory-run endpoint",
        ),
        ("https://docs.example.com/mcp", [], "no egress rule for the factory-run"),
    ],
)
def test_a_v2_caller_with_an_unreachable_endpoint_fails_the_render(
    url: str, overrides: list[str], message: str
) -> None:
    res = _render_flavors(
        {"f": {"endpoints": [_endpoint("extra", "x", url)]}},
        {"factory-r-homelab": ["f"]},
        "--set",
        "clusterDomain=homelab.local",
        *(arg for override in overrides for arg in ("--set", override)),
    )
    assert res.returncode != 0
    assert message in res.stderr, res.stderr


@pytest.mark.parametrize(
    ("namespace", "name"),
    [
        ("factory", "factory-run"),
        ("factory-discord", "factory-observe"),
        ("factory-discord", _PROXY),
    ],
)
def test_the_egress_gateway_reaches_the_code_mode_servers(
    namespace: str, name: str
) -> None:
    policies = yaml.safe_load_all(
        Path(
            os.environ.get(
                "SUBSTRATE_NETWORK_POLICY",
                _CHART.parents[1]
                / "home-cluster/platform/substrate/resources/network-policy.yaml",
            )
        ).read_text()
    )
    (gateway,) = [
        p
        for p in policies
        if p and p["metadata"]["name"] == "atenet-egress" and "egress" in p["spec"]
    ]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": namespace,
                    "app.kubernetes.io/name": name,
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    } in gateway["spec"]["egress"]


@pytest.mark.parametrize(
    ("override", "message"),
    [
        ("factoryRun.enabled=false", "v2.factoryRun.enabled requires"),
        ("v2.factoryRun.allowedAtespaces=null", "allowedAtespaces is empty"),
        ("factoryRun.callers.reviewers=null", "no entry in the factory-run catalog"),
        # The catalog has an entry for factory-intsec, and its turns get no route.
        (
            "v2.factoryRun.allowedAtespaces={factory-intsec}",
            'must not include "factory-intsec"',
        ),
        (
            "v2.factoryRun.allowedAtespaces={factory-r-homelab-evaluator}",
            'must not include "factory-r-homelab-evaluator"',
        ),
        (
            "v2.factoryRun.allowedAtespaces={factory-r-homelab-replay-evaluator}",
            'must not include "factory-r-homelab-replay-evaluator"',
        ),
    ],
)
def test_wrong_values_of_the_v2_factory_run_route_fail_the_render(
    override: str, message: str
) -> None:
    res = _render_raw("-f", str(_DEPLOY), "--set", override)
    assert res.returncode != 0
    assert message in res.stderr


def _factory_run_eval(docs: list[dict[str, Any]]) -> dict[str, Any]:
    """Each place where a render turns on POST /eval of factory-run."""
    pod = _one(docs, "Deployment", "factory-run", "factory")["spec"]["template"]["spec"]
    account = _one(docs, "ServiceAccount", "factory-run", "factory")
    policy = _one(docs, "CiliumNetworkPolicy", "factory-run", "factory")["spec"]
    return {
        "mounts": [
            account["automountServiceAccountToken"],
            pod["automountServiceAccountToken"],
        ],
        "args": [a for a in pod["containers"][0]["args"] if a.startswith("--eval")],
        "rbac": [
            (d["kind"], d.get("rules") or [d["roleRef"]["name"], d["subjects"]])
            for d in docs
            if d["metadata"]["name"] == "factory-run-tokenreview"
        ],
        # The gateway and Prometheus are the other two peers.
        "ingress": policy["ingress"][2:],
        "egress": [r for r in policy["egress"] if "toEntities" in r],
    }


_EVAL_OFF = {
    "mounts": [False, False],
    "args": [],
    "rbac": [],
    "ingress": [],
    "egress": [],
}


def test_factory_run_eval_is_off_by_chart_default() -> None:
    docs = _render(
        "broker.enabled=true",
        "factoryRun.enabled=true",
        "factoryRun.callers.zeroMCPAtespaces={factory-fable}",
        "networkPolicy.cilium=true",
        use_deploy=False,
    )
    assert _factory_run_eval(docs) == _EVAL_OFF
    assert _factory_run_eval(_render("factoryRun.eval.enabled=false")) == _EVAL_OFF


# invariant: HOME-928-2
def test_only_the_discord_bridge_reaches_factory_run_eval() -> None:
    docs = _render()
    assert _factory_run_eval(docs) == {
        "mounts": [True, True],
        "args": [
            "--eval-enabled",
            "--eval-audience=factory-run-eval",
            "--eval-allowed-subjects=system:serviceaccount:factory-discord:factory-discord-bridge",
            "--eval-max-concurrent=2",
            "--eval-timeout=20s",
        ],
        "rbac": [
            (
                "ClusterRole",
                [
                    {
                        "apiGroups": ["authentication.k8s.io"],
                        "resources": ["tokenreviews"],
                        "verbs": ["create"],
                    }
                ],
            ),
            (
                "ClusterRoleBinding",
                [
                    "factory-run-tokenreview",
                    [
                        {
                            "kind": "ServiceAccount",
                            "name": "factory-run",
                            "namespace": "factory",
                        }
                    ],
                ],
            ),
        ],
        "ingress": [
            {
                "fromEndpoints": [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "factory-discord",
                            "io.cilium.k8s.policy.serviceaccount": "factory-discord-bridge",
                        }
                    }
                ],
                "toPorts": [
                    {
                        "ports": [{"port": "8080", "protocol": "TCP"}],
                        "rules": {"http": [{"method": "POST", "path": "^/eval$"}]},
                    }
                ],
            }
        ],
        "egress": [
            {
                "toEntities": ["kube-apiserver"],
                "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
            }
        ],
    }
    ingress = _one(docs, "CiliumNetworkPolicy", "factory-run", "factory")["spec"][
        "ingress"
    ]
    assert [
        r["fromEndpoints"][0]["matchLabels"]["k8s:io.kubernetes.pod.namespace"]
        for r in ingress
    ] == ["ate-system", "prometheus", "factory-discord"]
    # The gateway reaches /mcp only, and the bridge reaches /eval only.
    assert ingress[0]["toPorts"] == [
        {
            "ports": [{"port": "8080", "protocol": "TCP"}],
            "rules": {"http": [{"method": "POST", "path": "^/mcp$"}]},
        }
    ]
    assert ingress[2]["toPorts"] == [
        {
            "ports": [{"port": "8080", "protocol": "TCP"}],
            "rules": {"http": [{"method": "POST", "path": "^/eval$"}]},
        }
    ]


def test_wrong_values_of_factory_run_eval_fail_the_render() -> None:
    for arg, message in (
        ("factoryRun.eval.audience=", "factoryRun.eval.audience is empty"),
        ("factoryRun.eval.allowedCallers=null", "eval.allowedCallers is empty"),
        (
            "factoryRun.eval.allowedCallers[0].namespace=",
            "each caller needs namespace and serviceAccount",
        ),
        (
            "factoryRun.eval.allowedCallers[0].serviceAccount=",
            "each caller needs namespace and serviceAccount",
        ),
    ):
        res = _render_raw("-f", str(_DEPLOY), "--set", arg)
        assert res.returncode != 0, arg
        assert message in res.stderr, res.stderr


def test_push_guard_admits_only_author_apply() -> None:
    docs = _render()
    deploy = _one(docs, "Deployment", "factory-push-guard", "factory-r-homelab")
    env = {
        e["name"]: e["value"]
        for e in deploy["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    assert env["PUSH_GUARD_ALLOWED_SPIFFE_IDS"] == (
        "spiffe://cluster.local/ns/factory/sa/author-apply"
    )
    cnp = _one(docs, "CiliumNetworkPolicy", "factory-push-guard", "factory-r-homelab")
    (ing,) = cnp["spec"]["ingress"]
    assert ing["fromEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "factory",
                "app.kubernetes.io/name": "factory-v2-worker",
                "factory.jomcgi.dev/v2-role": "author-apply",
            }
        }
    ]
