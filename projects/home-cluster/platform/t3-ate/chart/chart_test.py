"""Render-test the t3-ate v2 Helm chart security posture, network policy, and wiring."""

from __future__ import annotations

import hashlib
import json
import os
import shutil
import subprocess
from pathlib import Path
from typing import Any

import pytest
import yaml

_CHART_DIR = Path(__file__).resolve().parent
_DEPLOY_VALUES = Path(
    os.environ.get("DEPLOY_VALUES", _CHART_DIR.parent / "deploy" / "values.yaml")
)
_GVISOR_FORK = _CHART_DIR.parents[1] / "substrate" / "gvisor-fork"


def _render(
    *sets: str, use_deploy_values: bool = False, chart: Path = _CHART_DIR
) -> list[dict[str, Any]]:
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "t3-ate",
        str(chart),
        "--namespace",
        "t3-ate",
    ]
    if use_deploy_values:
        argv += ["--values", str(_DEPLOY_VALUES)]
    for item in sets:
        argv += ["--set", item]
    result = subprocess.run(argv, capture_output=True, text=True, check=False)
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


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
    assert len(found) == 1, (
        f"expected one {kind}/{namespace}/{name}, found {len(found)}"
    )
    return found[0]


def test_zero_kagent_or_cluster_local_or_kube_rbac() -> None:
    docs = _render(use_deploy_values=True)
    rendered = yaml.safe_dump_all(docs).lower()
    assert "kagent" not in rendered
    assert (".svc." + "cluster.local") not in rendered
    assert not [
        d
        for d in docs
        if d["kind"] in ("Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding")
    ]


def test_service_account_is_pinned_and_disables_default_token_mount() -> None:
    docs = _render()
    sa = _one(docs, "ServiceAccount", "t3-ate-bridge", namespace="t3-ate")
    assert sa["automountServiceAccountToken"] is False
    annotations = sa["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/sync-options"] == "Prune=false,Delete=false"
    assert annotations["helm.sh/resource-policy"] == "keep"


def test_deployment_security_posture_podidentity_artifacts_temporal_and_socket() -> (
    None
):
    docs = _render()
    deploy = _one(docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")
    assert deploy["spec"]["strategy"] == {"type": "Recreate"}

    pod = deploy["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "t3-ate-bridge"
    assert pod["automountServiceAccountToken"] is False
    assert pod["priorityClassName"] == "factory-platform"
    assert pod["securityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 65532,
        "runAsGroup": 65532,
        "seccompProfile": {"type": "RuntimeDefault"},
    }

    (container,) = pod["containers"]
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert "ports" not in container
    assert container["livenessProbe"]["exec"] == {
        "command": [
            "/usr/local/bin/t3-ate-bridge",
            "--unix-socket=/run/t3-ate-bridge/bridge.sock",
            "--probe=/healthz",
        ]
    }
    assert container["readinessProbe"]["exec"] == {
        "command": [
            "/usr/local/bin/t3-ate-bridge",
            "--unix-socket=/run/t3-ate-bridge/bridge.sock",
            "--probe=/readyz",
        ]
    }

    args = container["args"]
    for expected in (
        "--config=/etc/t3-ate/config.json",
        "--artifacts-url=http://factory-artifacts.factory.svc:8080",
        "--artifacts-token-file=/var/run/secrets/artifacts/token",
        "--temporal-address=temporal-server.factory.svc:7233",
        "--temporal-namespace=factory",
        "--temporal-server-name=temporal-server.factory.svc",
        "--temporal-tls-cert=/run/podidentity.podcert.ate.dev/credential-bundle.pem",
        "--temporal-tls-key=/run/podidentity.podcert.ate.dev/credential-bundle.pem",
        "--temporal-tls-ca=/run/servicedns.podcert.ate.dev/trust-bundle.pem",
        "--ate-endpoint=dns:///api.ate-system.svc:443",
        "--ate-server-name=api.ate-system.svc",
        "--ate-ca-file=/var/run/secrets/ate-ca/trust-bundle.pem",
        "--ate-token-file=/var/run/secrets/ate/token",
        "--unix-socket=/run/t3-ate-bridge/bridge.sock",
        "--api-unix-only=true",
        "--listen=",
    ):
        assert expected in args

    volumes = {v["name"]: v for v in pod["volumes"]}
    assert set(volumes) == {
        "config",
        "artifacts-token",
        "podidentity",
        "servicedns",
        "ate-token",
        "ate-ca",
        "socket-directory",
    }
    assert volumes["artifacts-token"]["projected"]["sources"] == [
        {
            "serviceAccountToken": {
                "audience": "factory-artifacts",
                "expirationSeconds": 3600,
                "path": "token",
            }
        }
    ]
    assert volumes["podidentity"]["projected"]["sources"] == [
        {
            "podCertificate": {
                "signerName": "podidentity.podcert.ate.dev/identity",
                "keyType": "ECDSAP384",
                "credentialBundlePath": "credential-bundle.pem",
            }
        }
    ]
    assert volumes["servicedns"]["projected"]["sources"] == [
        {
            "clusterTrustBundle": {
                "signerName": "servicedns.podcert.ate.dev/identity",
                "labelSelector": {"matchLabels": {"podcert.ate.dev/canarying": "live"}},
                "path": "trust-bundle.pem",
            }
        }
    ]
    assert volumes["ate-token"]["projected"]["sources"] == [
        {
            "serviceAccountToken": {
                "audience": "api.ate-system.svc",
                "expirationSeconds": 3600,
                "path": "token",
            }
        }
    ]
    assert volumes["socket-directory"] == {
        "name": "socket-directory",
        "hostPath": {"path": "/run/t3-ate-bridge", "type": "Directory"},
    }


def test_the_bridge_runs_only_on_the_node_with_its_socket_directory() -> None:
    """On another node the pod waits for ever, because the hostPath must exist."""
    docs = _render(use_deploy_values=True)
    deploy = _one(docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")
    pod = deploy["spec"]["template"]["spec"]
    (socket,) = [v["hostPath"] for v in pod["volumes"] if "hostPath" in v]
    assert socket == {"path": "/run/t3-ate-bridge", "type": "Directory"}

    required = "requiredDuringSchedulingIgnoredDuringExecution"
    (term,) = pod["affinity"]["nodeAffinity"][required]["nodeSelectorTerms"]
    rules = {(rule["key"], rule["operator"]) for rule in term["matchExpressions"]}
    assert {operator for _, operator in rules} <= {"Exists", "DoesNotExist"}
    server = "node-role.kubernetes.io/control-plane"
    agents = "factory.jomcgi.dev/agents"
    nodes = {
        "workstation": {server},
        "server with agents": {server, agents},
        "agent": {agents, "factory.jomcgi.dev/bazel-rbe"},
        "storage": {"factory.jomcgi.dev/storage"},
    }
    assert [
        name
        for name, labels in nodes.items()
        if all((key in labels) == (operator == "Exists") for key, operator in rules)
    ] == ["workstation"]


def test_a_publish_rolls_the_bridge_only_for_a_new_image(tmp_path: Path) -> None:
    def pod_template(version: str, digest: str) -> dict[str, Any]:
        """The pod template of a chart that a publish stamped."""
        chart = tmp_path / version
        shutil.copytree(_CHART_DIR, chart)
        meta = yaml.safe_load((chart / "Chart.yaml").read_text())
        meta |= {"version": version, "appVersion": version}
        (chart / "Chart.yaml").unlink()
        (chart / "Chart.yaml").write_text(yaml.safe_dump(meta))
        docs = _render(f"image.tag={version}", f"image.digest={digest}", chart=chart)
        deploy = _one(docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")
        return deploy["spec"]["template"]

    before = pod_template("1.0.0", "sha256:" + "a" * 64)
    assert pod_template("1.0.1", "sha256:" + "a" * 64) == before
    assert pod_template("1.0.2", "sha256:" + "b" * 64) != before


def test_the_checksum_covers_the_whole_config() -> None:
    docs = _render(use_deploy_values=True)
    data = _one(docs, "ConfigMap", "t3-ate-bridge", namespace="t3-ate")["data"]
    assert list(data) == ["config.json"]
    deploy = _one(docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")
    config = data["config.json"].removesuffix("\n")
    assert deploy["spec"]["template"]["metadata"]["annotations"] == {
        "checksum/config": hashlib.sha256(config.encode()).hexdigest()
    }


def test_bridge_waits_for_disk_pressure_to_end() -> None:
    docs = _render(use_deploy_values=True)
    deploy = _one(docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")
    assert "tolerations" not in deploy["spec"]["template"]["spec"]


def test_network_policy_denies_all_ingress_and_allows_temporal_artifacts_ate() -> None:
    docs = _render()
    cnp = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge", namespace="t3-ate")["spec"]
    assert cnp["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "t3-ate-bridge"}
    }
    assert cnp["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert cnp["ingressDeny"] == [{"fromEntities": ["all"]}]
    assert "ingress" not in cnp
    assert cnp["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "temporal-server",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "7233", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-artifacts",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "ate-api-server",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        },
    ]

    no_ate = _render("ate.enabled=false")
    cnp_no_ate = _one(
        no_ate, "CiliumNetworkPolicy", "t3-ate-bridge", namespace="t3-ate"
    )["spec"]
    assert len(cnp_no_ate["egress"]) == 2
    assert "ate-api-server" not in yaml.safe_dump(cnp_no_ate)


def test_configmap_and_operator_pool_default_to_systrap_t3_operator() -> None:
    docs = _render(use_deploy_values=True)
    cm = _one(docs, "ConfigMap", "t3-ate-bridge", namespace="t3-ate")
    cfg = json.loads(cm["data"]["config.json"])
    assert cfg["defaultAgentId"] == "t3-operator/t3-operator"
    assert cfg["temporalNamespace"] == "factory"
    assert cfg["agents"][0]["id"] == "t3-operator/t3-operator"
    assert cfg["agents"][0]["poolClass"] == "systrap"
    assert "discoverAllAgents" not in cfg
    assert "delegatedIdentities" not in cfg

    agent_ids = [a["id"] for a in cfg["agents"]]
    assert "factory-r-homelab/coder-v2" in agent_ids
    reviewer = cfg["agents"][agent_ids.index("factory-r-homelab-review/reviewer-v2")]
    assert reviewer["poolClass"] == "systrap"
    assert reviewer["pool"] == "reviewer-v2-systrap"
    assert reviewer["actorTemplate"] == "reviewer-v2-systrap-claude-r4"
    for agent in cfg["agents"]:
        assert agent["id"] == f"{agent['namespace']}/{agent['name']}"
        assert agent["atespace"] == agent["namespace"]
        assert agent["displayName"]

    # Scale-to-zero Systrap t3-operator pool renders when enabled in deploy values.
    wp = _one(docs, "WorkerPool", "t3-operator", namespace="t3-operator")
    assert wp["apiVersion"] == "ate.dev/v1"
    assert wp["spec"]["template"]["priorityClassName"] == "workload-standard"
    assert wp["spec"]["sandboxClasses"] == [
        {"name": "gvisor", "configRef": {"name": "gvisor-default"}}
    ]
    hpa = _one(docs, "HorizontalPodAutoscaler", "t3-operator", namespace="t3-operator")
    assert hpa["spec"]["minReplicas"] == 0
    assert hpa["spec"]["metrics"][0]["external"]["metric"]["name"] == (
        "factory_worker_pool_workers_wanted"
    )
    assert hpa["spec"]["behavior"]["scaleDown"]["stabilizationWindowSeconds"] == 600


@pytest.mark.parametrize("use_deploy_values", [False, True])
def test_each_agent_agrees_with_its_actor_template(use_deploy_values: bool) -> None:
    """The provision Job deletes the old template when it renames one."""
    provision = _GVISOR_FORK / "factory-v2-provision"
    templates = {
        (template["metadata"]["atespace"], template["metadata"]["name"]): template
        for template in map(json.loads, map(Path.read_text, provision.glob("*.json")))
    }
    pools = {}
    for path in _GVISOR_FORK.glob("*-v2*-pool.yaml"):
        for doc in yaml.safe_load_all(path.read_text()):
            if doc and doc["kind"] == "WorkerPool":
                meta = doc["metadata"]
                pools[meta["labels"]["workload"]] = (meta["namespace"], meta["name"])

    docs = _render(use_deploy_values=use_deploy_values)
    config = _one(docs, "ConfigMap", "t3-ate-bridge", namespace="t3-ate")
    for agent in json.loads(config["data"]["config.json"])["agents"]:
        template = templates[agent["atespace"], agent["actorTemplate"]]
        (container,) = template["containers"]
        env = {item["name"]: item.get("value") for item in container["env"]}
        assert agent["harness"] == env["TURN_AGENT_CLI"], agent["id"]
        model_family = {"claude": "claude-", "codex": "gpt-"}[agent["harness"]]
        assert agent["model"].startswith(model_family), agent["id"]

        selector = template["workerSelector"]["matchLabels"]
        if "workload" in selector:
            pool = pools[selector["workload"]]
        else:
            pool = (
                selector["ate.dev/worker-pool-namespace"],
                selector["ate.dev/worker-pool-name"],
            )
        assert pool == (
            agent.get("poolNamespace", agent["atespace"]),
            agent["pool"],
        ), agent["id"]


def test_ghcr_pull_secret_and_admission_allowlist() -> None:
    docs = _render()
    deploy = _one(docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")
    pod = deploy["spec"]["template"]["spec"]
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]

    item = _one(docs, "OnePasswordItem", "ghcr-imagepull-secret", namespace="t3-ate")
    assert item["type"] == "kubernetes.io/dockerconfigjson"
    assert item["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] == "-2"
    vault = "k8s-homelab"
    item_path = item["spec"]["itemPath"]
    assert item_path == f"vaults/{vault}/items/ghcr-read-permissions"

    admission_path = Path(
        os.environ.get(
            "ONEPASSWORD_ADMISSION",
            _CHART_DIR.parents[1] / "onepassword" / "admission.yaml",
        )
    )
    admission_docs = [
        d for d in yaml.safe_load_all(admission_path.read_text()) if d is not None
    ]
    allow_cm = _one(admission_docs, "ConfigMap", "onepassword-allowed-items")
    allowed = allow_cm["data"]["t3-ate"].splitlines()
    assert item_path in allowed


def test_session_mesh_flags_opt_in_and_enabled_in_deploy_values() -> None:
    off_docs = _render(use_deploy_values=False)
    off_args = _one(off_docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")[
        "spec"
    ]["template"]["spec"]["containers"][0]["args"]
    assert not any(a.startswith("--session-mesh-") for a in off_args)

    on_docs = _render(use_deploy_values=True)
    on_args = _one(on_docs, "Deployment", "t3-ate-bridge", namespace="t3-ate")["spec"][
        "template"
    ]["spec"]["containers"][0]["args"]
    assert (
        "--session-mesh-actor-host=session-mesh-session-mesh.session-mesh.svc"
        in on_args
    )
    assert (
        "--session-mesh-atespaces=factory-r-homelab,factory-r-homelab-review,factory-r-homelab-planner,"
        "factory-r-homelab-orchestrator,factory-r-homelab-factory-orchestrator,t3-operator"
        in on_args
    )


def test_remote_exec_flags_opt_in_and_enabled_in_deploy_values() -> None:
    def render(*sets: str, deploy: bool) -> tuple[list[str], dict[str, Any]]:
        docs = _render(*sets, use_deploy_values=deploy)
        pod = _one(docs, "Deployment", "t3-ate-bridge")["spec"]["template"]["spec"]
        args = pod["containers"][0]["args"]
        policy = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
        return [a for a in args if a.startswith("--remote-exec-")], policy

    assert render(deploy=False)[0] == []

    flags, policy = render(deploy=True)
    assert flags == [
        "--remote-exec-actor-host=factory-bazel-remote-ate-ci-runner.ate-system.svc",
        "--remote-exec-port=8080",
        "--remote-exec-audience=factory-bazel-remote",
        "--remote-exec-atespaces=factory-r-homelab,factory-r-homelab-review,"
        "factory-r-homelab-orchestrator,factory-r-homelab-factory-orchestrator",
    ]
    # Only actors call the session server, so the bridge gets no egress to it.
    assert policy == render("remoteExec.enabled=false", deploy=True)[1]


@pytest.mark.parametrize(
    "atespace",
    [
        "factory-intsec",
        "factory-r-homelab-evaluator",
        "factory-r-homelab-replay-evaluator",
    ],
)
def test_remote_exec_forbids_atespace(atespace: str) -> None:
    with pytest.raises(
        AssertionError, match=f"remoteExec.allowedAtespaces forbids {atespace}"
    ):
        _render(
            "remoteExec.enabled=true",
            f"remoteExec.allowedAtespaces={{factory-r-homelab,{atespace}}}",
        )


def test_t3_mcp_atespaces_reach_the_bridge_without_new_egress() -> None:
    def args(*sets: str, deploy: bool = True) -> list[str]:
        docs = _render(*sets, use_deploy_values=deploy)
        pod = _one(docs, "Deployment", "t3-ate-bridge")["spec"]["template"]["spec"]
        return pod["containers"][0]["args"]

    # The chart gives no atespace the tools. The homelab opts in.
    assert "--t3-mcp-atespaces=" in args(deploy=False)
    assert "--t3-mcp-atespaces=t3-operator" in args(deploy=True)
    assert "--t3-mcp-atespaces=t3-operator,other" in args(
        "t3Mcp.allowedAtespaces={t3-operator,other}"
    )
    assert "--t3-mcp-atespaces=" in args("t3Mcp.allowedAtespaces=null")
    with pytest.raises(AssertionError, match="forbids factory-intsec"):
        _render("t3Mcp.allowedAtespaces={t3-operator,factory-intsec}")

    # The relay uses the turn stream, so the network policy stays the same.
    policies = [
        [d for d in docs if d["kind"] == "CiliumNetworkPolicy"]
        for docs in (_render("t3Mcp.allowedAtespaces={t3-operator}"), _render())
    ]
    assert policies[0] == policies[1]


def test_operator_mesh_is_opt_in_and_uses_a_separate_credential() -> None:
    docs = _render("sessionMesh.operatorSecret=operator", use_deploy_values=True)
    cfg = json.loads(_one(docs, "ConfigMap", "t3-ate-bridge")["data"]["config.json"])
    assert {
        "factory-r-homelab-orchestrator",
        "factory-r-homelab-factory-orchestrator",
    } <= set(cfg["monitorAtespaces"])
    pod = _one(docs, "Deployment", "t3-ate-bridge")["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    volumes = {v["name"]: v for v in pod["volumes"]}
    (source,) = volumes["mesh-operator"]["projected"]["sources"]
    assert source["secret"]["name"] == "operator"
    assert {i["path"] for i in source["secret"]["items"]} == {"token", "ca.crt"}
    args = pod["containers"][0]["args"]
    assert "--mesh-token-file=/var/run/secrets/mesh/token" in args
    assert "--mesh-ca-file=/var/run/secrets/mesh/ca.crt" in args
    assert (
        "--mesh-url=https://session-mesh-session-mesh.session-mesh.svc:443/mcp" in args
    )
    policy = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
    assert policy["ingressDeny"] == [{"fromEntities": ["all"]}]
    assert policy["egress"][0] == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "session-mesh",
                    "app.kubernetes.io/name": "session-mesh",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    }


@pytest.mark.parametrize(
    "setting", ["sessionMesh.enabled=true", "sessionMesh.serviceCaller.enabled=true"]
)
def test_mesh_caller_requires_both_flags(setting: str) -> None:
    docs = _render(setting)
    pod = _one(docs, "Deployment", "t3-ate-bridge")["spec"]["template"]["spec"]
    assert not any(a.startswith("--mesh-") for a in pod["containers"][0]["args"])
    assert "mesh-operator" not in {v["name"] for v in pod["volumes"]}
    policy = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
    assert "session-mesh" not in yaml.safe_dump(policy)


def test_deploy_mesh_service_caller() -> None:
    docs = _render(use_deploy_values=True)
    pod = _one(docs, "Deployment", "t3-ate-bridge")["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    container = pod["containers"][0]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert [a for a in container["args"] if a.startswith("--mesh-")] == [
        "--mesh-url=http://session-mesh-session-mesh.session-mesh.svc:4000/mcp",
        "--mesh-token-file=/var/run/secrets/mesh/token",
    ]
    assert {
        "name": "mesh-operator",
        "mountPath": "/var/run/secrets/mesh",
        "readOnly": True,
    } in container["volumeMounts"]
    volumes = {v["name"]: v for v in pod["volumes"]}
    assert volumes["mesh-operator"]["projected"]["sources"] == [
        {
            "serviceAccountToken": {
                "audience": "session-mesh-service",
                "expirationSeconds": 3600,
                "path": "token",
            }
        }
    ]
    policy = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
    assert policy["ingressDeny"] == [{"fromEntities": ["all"]}]
    assert policy["egress"][0] == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "session-mesh",
                    "app.kubernetes.io/name": "session-mesh",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "4000", "protocol": "TCP"}]}],
    }
