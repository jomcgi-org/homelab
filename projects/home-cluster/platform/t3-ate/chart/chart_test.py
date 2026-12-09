"""Render-test the t3-ate Helm chart security posture, network policy, and wiring."""

from __future__ import annotations

import json
import os
import subprocess
from pathlib import Path
from typing import Any

import yaml

_CHART_DIR = Path(__file__).resolve().parent
_DEPLOY_VALUES = Path(
    os.environ.get("DEPLOY_VALUES", _CHART_DIR.parent / "deploy" / "values.yaml")
)


def _render(*sets: str, use_deploy_values: bool = False) -> list[dict[str, Any]]:
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "t3-ate",
        str(_CHART_DIR),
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


def _one(docs: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    found = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    assert len(found) == 1, f"expected one {kind}/{name}, found {len(found)}"
    return found[0]


def test_service_account_is_pinned_and_disables_default_token_mount() -> None:
    docs = _render()
    sa = _one(docs, "ServiceAccount", "t3-ate-bridge")
    assert sa["metadata"]["namespace"] == "t3-ate"
    assert sa["automountServiceAccountToken"] is False
    annotations = sa["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/sync-options"] == "Prune=false,Delete=false"
    assert annotations["helm.sh/resource-policy"] == "keep"


def test_deployment_security_posture_volumes_and_probes() -> None:
    docs = _render()
    deploy = _one(docs, "Deployment", "t3-ate-bridge")
    assert deploy["spec"]["strategy"] == {"type": "Recreate"}

    pod = deploy["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "t3-ate-bridge"
    assert pod["automountServiceAccountToken"] is False
    assert pod["priorityClassName"] == "factory-platform"
    assert pod["affinity"] == {
        "nodeAffinity": {
            "requiredDuringSchedulingIgnoredDuringExecution": {
                "nodeSelectorTerms": [
                    {
                        "matchExpressions": [
                            {
                                "key": "factory.jomcgi.dev/agents",
                                "operator": "DoesNotExist",
                            }
                        ]
                    }
                ]
            }
        }
    }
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
        "--kagent-url=http://kagent-controller.kagent.svc:8083",
        "--kagent-grpc=kagent-controller.kagent.svc:8083",
        "--kagent-token-file=/var/run/secrets/kagent/token",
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
        "kagent-token",
        "ate-token",
        "ate-ca",
        "socket-directory",
    }
    assert volumes["kagent-token"]["projected"]["sources"] == [
        {
            "serviceAccountToken": {
                "audience": "kagent-invocation",
                "expirationSeconds": 3600,
                "path": "token",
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
    (ca_source,) = volumes["ate-ca"]["projected"]["sources"]
    assert ca_source["clusterTrustBundle"]["signerName"] == (
        "servicedns.podcert.ate.dev/identity"
    )
    assert ca_source["clusterTrustBundle"]["optional"] is True
    assert volumes["socket-directory"] == {
        "name": "socket-directory",
        "hostPath": {"path": "/run/t3-ate-bridge", "type": "Directory"},
    }


def test_network_policy_denies_all_ingress_and_restricts_egress() -> None:
    docs = _render()
    cnp = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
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
                        "k8s:io.kubernetes.pod.namespace": "kube-system",
                        "k8s:k8s-app": "kube-dns",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "53", "protocol": "ANY"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "kagent",
                        "app.kubernetes.io/name": "kagent",
                        "app.kubernetes.io/component": "controller",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8083", "protocol": "TCP"}]}],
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

    # Disabling ate drops the ate-api-server egress rule, volumes, and flags.
    no_ate = _render("ate.enabled=false")
    cnp_no_ate = _one(no_ate, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
    assert len(cnp_no_ate["egress"]) == 2
    assert "ate-api-server" not in yaml.safe_dump(cnp_no_ate)
    deploy_no_ate = _one(no_ate, "Deployment", "t3-ate-bridge")
    vol_names = {
        v["name"] for v in deploy_no_ate["spec"]["template"]["spec"]["volumes"]
    }
    assert "ate-token" not in vol_names
    assert "ate-ca" not in vol_names


def test_configmap_renders_deploy_agent_allowlist() -> None:
    docs = _render(use_deploy_values=True)
    cm = _one(docs, "ConfigMap", "t3-ate-bridge")
    cfg = json.loads(cm["data"]["config.json"])
    assert cfg["defaultAgentId"]
    agent_ids = [a["id"] for a in cfg["agents"]]
    assert cfg["defaultAgentId"] in agent_ids
    assert "discord-explorer/explorer" in agent_ids
    assert "factory-discord-operator/bosun-operator" in agent_ids
    assert "factory-r-homelab/homelab-codex" in agent_ids
    for agent in cfg["agents"]:
        assert agent["id"] == f"{agent['namespace']}/{agent['name']}"
        assert agent["atespace"] == agent["namespace"]
        assert agent["displayName"]
    codex = next(
        a for a in cfg["agents"] if a["id"] == "factory-r-homelab/homelab-codex"
    )
    assert "github.com/jomcgi-org/homelab" in codex["repoPatterns"]
    assert cfg["monitorAtespaces"] == []

    extra = _render("monitorAtespaces[0]=factory-extra")
    extra_cfg = json.loads(
        _one(extra, "ConfigMap", "t3-ate-bridge")["data"]["config.json"]
    )
    assert extra_cfg["monitorAtespaces"] == ["factory-extra"]


def test_ghcr_pull_secret_and_admission_allowlist() -> None:
    docs = _render()
    deploy = _one(docs, "Deployment", "t3-ate-bridge")
    pod = deploy["spec"]["template"]["spec"]
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]

    item = _one(docs, "OnePasswordItem", "ghcr-imagepull-secret")
    assert item["metadata"]["namespace"] == "t3-ate"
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


def test_delegated_identities_rbac_netpol_and_projected_kube_api_volume() -> None:
    # Default render (empty delegatedIdentities, discoverAllAgents=false) emits
    # no RBAC or kube-apiserver egress.
    default_docs = _render()
    assert not [
        d
        for d in default_docs
        if d["kind"] in ("Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding")
    ]

    # Deploy values enable cluster-wide read-only Agent discovery plus strictly
    # namespaced TokenRequest RBAC for the 5 factory callers.
    docs = _render(use_deploy_values=True)

    cluster_role = _one(docs, "ClusterRole", "t3-ate-bridge-agent-reader")
    assert cluster_role["rules"] == [
        {
            "apiGroups": ["api.kagent.dev"],
            "resources": ["agents"],
            "verbs": ["get", "list"],
        }
    ]
    cluster_binding = _one(docs, "ClusterRoleBinding", "t3-ate-bridge-agent-reader")
    assert cluster_binding["roleRef"] == {
        "apiGroup": "rbac.authorization.k8s.io",
        "kind": "ClusterRole",
        "name": "t3-ate-bridge-agent-reader",
    }
    assert cluster_binding["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "t3-ate-bridge",
            "namespace": "t3-ate",
        }
    ]

    roles = {d["metadata"]["namespace"]: d for d in docs if d["kind"] == "Role"}
    assert set(roles) == {"factory", "factory-discord"}
    assert roles["factory"]["metadata"]["name"] == "t3-ate-bridge-token-minter"
    assert roles["factory"]["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["serviceaccounts/token"],
            "verbs": ["create"],
            "resourceNames": [
                "factory-connector",
                "factory-intsec-audit",
                "factory-intsec-triage",
                "factory-reviewer",
            ],
        }
    ]
    assert roles["factory-discord"]["metadata"]["name"] == "t3-ate-bridge-token-minter"
    assert roles["factory-discord"]["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["serviceaccounts/token"],
            "verbs": ["create"],
            "resourceNames": ["discord-bridge"],
        }
    ]

    bindings = {
        d["metadata"]["namespace"]: d for d in docs if d["kind"] == "RoleBinding"
    }
    assert set(bindings) == {"factory", "factory-discord"}
    for ns, rb in bindings.items():
        assert rb["metadata"]["name"] == "t3-ate-bridge-token-minter"
        assert rb["roleRef"] == {
            "apiGroup": "rbac.authorization.k8s.io",
            "kind": "Role",
            "name": "t3-ate-bridge-token-minter",
        }
        assert rb["subjects"] == [
            {
                "kind": "ServiceAccount",
                "name": "t3-ate-bridge",
                "namespace": "t3-ate",
            }
        ]

    deploy = _one(docs, "Deployment", "t3-ate-bridge")
    pod = deploy["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    (container,) = pod["containers"]
    for expected in (
        "--kagent-token-audience=kagent-invocation",
        "--kube-api-url=https://kubernetes.default.svc:443",
        "--kube-token-file=/var/run/secrets/kube-api/token",
        "--kube-ca-file=/var/run/secrets/kube-api/ca.crt",
    ):
        assert expected in container["args"]

    volumes = {v["name"]: v for v in pod["volumes"]}
    assert "kube-api-access" in volumes
    assert volumes["kube-api-access"]["projected"]["sources"] == [
        {"serviceAccountToken": {"expirationSeconds": 3600, "path": "token"}},
        {
            "configMap": {
                "name": "kube-root-ca.crt",
                "items": [{"key": "ca.crt", "path": "ca.crt"}],
            }
        },
    ]

    cnp = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
    assert {"toEntities": ["kube-apiserver"]} in cnp["egress"]

    cm = _one(docs, "ConfigMap", "t3-ate-bridge")
    cfg = json.loads(cm["data"]["config.json"])
    assert cfg["discoverAllAgents"] is True
    assert len(cfg["delegatedIdentities"]) == 5
    for ident in cfg["delegatedIdentities"]:
        assert ident["agentIds"] == ["*"]


def test_discover_all_agents_standalone_enables_kube_api_without_token_minter() -> None:
    docs = _render(
        "discoverAllAgents=true",
        "excludeNamespaces[0]=kube-system",
        "excludeAgents[0]=discord-unsafe/unsafe",
    )
    assert not [d for d in docs if d["kind"] in ("Role", "RoleBinding")]
    _one(docs, "ClusterRole", "t3-ate-bridge-agent-reader")
    _one(docs, "ClusterRoleBinding", "t3-ate-bridge-agent-reader")

    deploy = _one(docs, "Deployment", "t3-ate-bridge")
    pod = deploy["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    assert "--kube-api-url=https://kubernetes.default.svc:443" in container["args"]
    assert "--kube-token-file=/var/run/secrets/kube-api/token" in container["args"]
    assert "--kube-ca-file=/var/run/secrets/kube-api/ca.crt" in container["args"]
    assert not any(a.startswith("--kagent-token-audience=") for a in container["args"])
    assert "kube-api-access" in {v["name"] for v in pod["volumes"]}

    cnp = _one(docs, "CiliumNetworkPolicy", "t3-ate-bridge")["spec"]
    assert {"toEntities": ["kube-apiserver"]} in cnp["egress"]

    cm = _one(docs, "ConfigMap", "t3-ate-bridge")
    cfg = json.loads(cm["data"]["config.json"])
    assert cfg["discoverAllAgents"] is True
    assert cfg["excludeNamespaces"] == ["kube-system"]
    assert cfg["excludeAgents"] == ["discord-unsafe/unsafe"]
