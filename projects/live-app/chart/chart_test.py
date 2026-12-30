"""Render-test the live-app chart and its Argo CD Applications."""

from __future__ import annotations

import hashlib
import os
import re
import subprocess
from pathlib import Path
from typing import Any

import pytest
import yaml

_CHART_DIR = Path(__file__).resolve().parent
_APPLICATION_YAML = Path(
    os.environ.get(
        "APPLICATION_YAML", _CHART_DIR.parent / "deploy" / "application.yaml"
    )
)
_BOSUN_APPS_YAML = Path(
    os.environ.get("BOSUN_APPS_YAML", _CHART_DIR.parent / "deploy" / "bosun-apps.yaml")
)
_POOL = "live-apps"
_NAMESPACE = "live-apps"
_DIGEST = "sha256:" + "a" * 64
_STATE_ON = ("stateProxy.enabled=true", f"stateProxy.image.digest={_DIGEST}")
_STATE_SECRET = "live-app-state-s3"


def _render(*sets: str, values: dict[str, Any] | None = None) -> list[dict[str, Any]]:
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "live-app",
        str(_CHART_DIR),
        "--namespace",
        _NAMESPACE,
    ]
    for item in sets:
        argv += ["--set", item]
    if values is not None:
        argv += ["--values", "-"]
    out = subprocess.run(
        argv,
        capture_output=True,
        text=True,
        check=True,
        input=yaml.safe_dump(values or {}),
    ).stdout
    return [doc for doc in yaml.safe_load_all(out) if doc]


@pytest.fixture(scope="module")
def docs() -> dict[str, dict[str, Any]]:
    rendered = _render()
    by_kind = {doc["kind"]: doc for doc in rendered}
    assert len(by_kind) == len(rendered)
    return by_kind


def test_chart_renders_only_the_pool_objects(docs) -> None:
    assert {
        (kind, doc["metadata"].get("namespace"), doc["metadata"]["name"])
        for kind, doc in docs.items()
    } == {
        ("Namespace", None, _NAMESPACE),
        ("ServiceAccount", _NAMESPACE, "live-apps-worker"),
        ("WorkerPool", _NAMESPACE, _POOL),
        ("HorizontalPodAutoscaler", _NAMESPACE, _POOL),
        ("CiliumNetworkPolicy", _NAMESPACE, "substrate-workers"),
    }
    # The state proxy is off by default.
    assert _render("pool.enabled=false") == []


@pytest.fixture(scope="module")
def state() -> dict[str, dict[str, Any]]:
    rendered = _render("pool.enabled=false", *_STATE_ON)
    by_kind = {doc["kind"]: doc for doc in rendered}
    assert len(by_kind) == len(rendered)
    return by_kind


def test_state_proxy_adds_only_its_own_objects(docs, state) -> None:
    claim = hashlib.sha256(f"{_NAMESPACE}/{_STATE_SECRET}".encode()).hexdigest()
    assert {
        (kind, doc["metadata"]["namespace"], doc["metadata"]["name"])
        for kind, doc in state.items()
    } == {
        ("OnePasswordItem", _NAMESPACE, "ghcr-imagepull-secret"),
        ("StatefulSet", _NAMESPACE, "live-app-state"),
        ("Service", _NAMESPACE, "live-app-state"),
        ("CiliumNetworkPolicy", _NAMESPACE, "live-app-state"),
        ("ConfigMap", "garage", f"garage-claim-{claim}"),
        ("Secret", _NAMESPACE, _STATE_SECRET),
        ("Role", _NAMESPACE, _STATE_SECRET),
        ("RoleBinding", _NAMESPACE, _STATE_SECRET),
    }
    both = _render(*_STATE_ON)
    assert len(both) == len(docs) + len(state)
    assert all(doc in both for doc in [*docs.values(), *state.values()])


def test_state_proxy_pod_is_restricted_and_single(state) -> None:
    sts = state["StatefulSet"]["spec"]
    # Two pods would each have their own lock for an actor; StatefulSet keeps
    # at most one -0 pod across upgrades, deletions and node failures.
    assert sts["serviceName"] == "live-app-state"
    assert sts["replicas"] == 1
    assert sts["podManagementPolicy"] == "OrderedReady"
    assert sts["updateStrategy"] == {"type": "RollingUpdate"}
    labels = sts["template"]["metadata"]["labels"]
    assert sts["selector"]["matchLabels"].items() <= labels.items()
    assert labels["app.kubernetes.io/name"] == "live-app-state"
    assert labels["factory.jomcgi.dev/garage-client"] == "true"

    pod = sts["template"]["spec"]
    assert pod["terminationGracePeriodSeconds"] == 30
    assert pod["automountServiceAccountToken"] is False
    assert pod["enableServiceLinks"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["securityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 65532,
        "runAsGroup": 65532,
        "fsGroup": 65532,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    (container,) = pod["containers"]
    assert container["image"] == (
        f"ghcr.io/jomcgi/homelab/projects/live-app-state@{_DIGEST}"
    )
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    env_values = {
        item["name"]: item["value"] for item in container["env"] if "value" in item
    }
    assert env_values == {
        "LISTEN_ADDR": ":8080",
        "ACTOR_JWT_ISSUER": "https://idp.ate-system.svc",
        "ACTOR_JWT_AUDIENCE": "live-app-state",
        "ACTOR_JWT_ATESPACES": "live-apps,bosun-apps",
        "ACTOR_JWT_CA_FILE": "/run/substrate-servicedns/trust-bundle.pem",
    }
    env_secrets = {
        item["name"]: item["valueFrom"]["secretKeyRef"]
        for item in container["env"]
        if "valueFrom" in item
    }
    assert env_secrets == {
        key: {"name": _STATE_SECRET, "key": key}
        for key in (
            "AWS_ENDPOINT_URL",
            "AWS_REGION",
            "AWS_ACCESS_KEY_ID",
            "AWS_SECRET_ACCESS_KEY",
            "BUCKET",
        )
    }
    assert "envFrom" not in container
    assert container["readinessProbe"]["httpGet"] == {"path": "/readyz", "port": "http"}
    assert container["livenessProbe"]["httpGet"] == {"path": "/healthz", "port": "http"}
    assert container["volumeMounts"] == [
        {
            "name": "substrate-servicedns",
            "mountPath": "/run/substrate-servicedns",
            "readOnly": True,
        }
    ]
    (volume,) = pod["volumes"]
    assert volume["projected"]["sources"] == [
        {
            "clusterTrustBundle": {
                "signerName": "servicedns.podcert.ate.dev/identity",
                "labelSelector": {"matchLabels": {"podcert.ate.dev/canarying": "live"}},
                "path": "trust-bundle.pem",
            }
        }
    ]


def test_state_proxy_talks_only_to_the_gateway_garage_and_the_issuer(state) -> None:
    def flow(side: str, namespace: str, label: dict[str, str], port: str):
        peer = {"k8s:io.kubernetes.pod.namespace": namespace, **label}
        return {
            side: [{"matchLabels": peer}],
            "toPorts": [{"ports": [{"port": port, "protocol": "TCP"}]}],
        }

    pod = state["StatefulSet"]["spec"]["selector"]["matchLabels"]
    garage = {"app.kubernetes.io/name": "garage"}
    assert state["CiliumNetworkPolicy"]["spec"] == {
        "endpointSelector": {"matchLabels": pod},
        "ingress": [
            flow("fromEndpoints", "ate-system", {"app": "atenet-egress"}, "8080")
        ],
        "egress": [
            flow("toEndpoints", "garage", garage, "3900"),
            flow("toEndpoints", "ate-system", {"app": "ate-idp-server"}, "8443"),
        ],
    }
    service = state["Service"]["spec"]
    assert service["type"] == "ClusterIP"
    assert service["selector"] == pod
    assert [port["port"] for port in service["ports"]] == [8080]


def test_state_proxy_claims_its_bucket(state) -> None:
    claim = state["ConfigMap"]
    assert claim["metadata"]["labels"] == {"factory.jomcgi.dev/garage-claim": "true"}
    assert claim["data"] == {
        "namespace": _NAMESPACE,
        "secretName": _STATE_SECRET,
        "bucket": "live-app-state",
        "access": "readwrite",
    }
    secret = state["Secret"]
    assert "data" not in secret and "stringData" not in secret
    annotations = secret["metadata"]["annotations"]
    assert annotations["helm.sh/resource-policy"] == "keep"
    assert annotations["argocd.argoproj.io/sync-options"] == "Prune=false,Delete=false"
    assert state["Role"]["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [_STATE_SECRET],
            "verbs": ["get", "update"],
        }
    ]
    assert state["RoleBinding"]["roleRef"]["name"] == _STATE_SECRET
    assert state["RoleBinding"]["subjects"] == [
        {"kind": "ServiceAccount", "name": "garage-init", "namespace": "garage"}
    ]


@pytest.mark.parametrize(
    ("sets", "message"),
    [
        (["stateProxy.replicas=2"], "stateProxy.replicas must be 0 or 1"),
        (["stateProxy.image.digest="], "stateProxy.image.digest is required"),
        (["stateProxy.actorAuth.atespaces=null"], "atespaces must not be empty"),
    ],
)
def test_state_proxy_refuses_unsafe_values(sets, message) -> None:
    with pytest.raises(subprocess.CalledProcessError) as error:
        _render(*_STATE_ON, *sets)
    assert message in error.value.stderr


def test_namespace_admits_workers_and_survives_prune(docs) -> None:
    metadata = docs["Namespace"]["metadata"]
    assert metadata["labels"]["factory.jomcgi.dev/substrate-workers"] == "true"
    assert metadata["labels"]["pod-security.kubernetes.io/enforce"] == "privileged"
    assert metadata["annotations"] == {
        "argocd.argoproj.io/sync-wave": "-2",
        "argocd.argoproj.io/sync-options": "Prune=false,Delete=false",
        "helm.sh/resource-policy": "keep",
    }


def test_worker_pool_is_systrap_on_agent_nodes_without_an_api_token(docs) -> None:
    account = docs["ServiceAccount"]
    assert account["automountServiceAccountToken"] is False

    pool = docs["WorkerPool"]
    assert pool["apiVersion"] == "ate.dev/v1"
    # The workerSelector of live-app-r2 matches these two labels.
    labels = pool["metadata"]["labels"]
    assert labels["ate.dev/worker-pool-name"] == _POOL
    assert labels["ate.dev/worker-pool-namespace"] == _NAMESPACE
    spec = pool["spec"]
    # An HPA treats a pool that starts at 0 as paused.
    assert spec["replicas"] == 1
    assert re.fullmatch(
        r"ghcr\.io/agent-substrate/substrate/ateworker-gvisor:v[\d.]+@sha256:[0-9a-f]{64}",
        spec["workerImage"],
    )
    assert spec["sandboxClasses"] == [
        {"name": "gvisor", "configRef": {"name": "gvisor-default"}}
    ]
    template = spec["template"]
    assert template["serviceAccountName"] == account["metadata"]["name"]
    assert template["nodeAffinity"] == {
        "requiredDuringSchedulingIgnoredDuringExecution": {
            "nodeSelectorTerms": [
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
        }
    }
    assert template["resources"] == {
        "requests": {"cpu": "100m", "memory": "512Mi"},
        "limits": {"cpu": "2", "memory": "2Gi"},
    }


def test_hpa_scales_the_pool_from_zero_to_two_on_its_own_demand(docs) -> None:
    spec = docs["HorizontalPodAutoscaler"]["spec"]
    assert spec["scaleTargetRef"] == {
        "apiVersion": "ate.dev/v1",
        "kind": "WorkerPool",
        "name": _POOL,
    }
    assert (spec["minReplicas"], spec["maxReplicas"]) == (0, 2)
    assert spec["metrics"] == [
        {
            "type": "External",
            "external": {
                "metric": {
                    "name": "factory_worker_pool_workers_wanted",
                    "selector": {
                        "matchLabels": {"pool_namespace": _NAMESPACE, "pool": _POOL}
                    },
                },
                "target": {"type": "AverageValue", "averageValue": "1"},
            },
        }
    ]
    up, down = spec["behavior"]["scaleUp"], spec["behavior"]["scaleDown"]
    assert up["stabilizationWindowSeconds"] == 0
    assert down["stabilizationWindowSeconds"] == 600
    assert down["policies"] == [{"type": "Pods", "value": 1, "periodSeconds": 300}]
    # The default tolerance of 10% would ignore a worker.
    assert up["tolerance"] == down["tolerance"] == "0"


def test_workers_talk_only_to_the_router_and_the_egress_gateway(docs) -> None:
    def peer(app: str) -> list[dict[str, Any]]:
        return [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "ate-system",
                    "app": app,
                }
            }
        ]

    ports = [{"ports": [{"port": "8443", "protocol": "TCP"}]}]
    assert docs["CiliumNetworkPolicy"]["spec"] == {
        "endpointSelector": {
            "matchExpressions": [{"key": "ate.dev/worker-pool", "operator": "Exists"}]
        },
        "ingress": [{"fromEndpoints": peer("atenet-router"), "toPorts": ports}],
        "egress": [{"toEndpoints": peer("atenet-egress"), "toPorts": ports}],
    }


def test_application_leaves_the_replica_count_to_the_hpa(docs) -> None:
    app = yaml.safe_load(_APPLICATION_YAML.read_text())
    assert app["metadata"]["annotations"]["argocd.argoproj.io/compare-options"] == (
        "ServerSideDiff=true"
    )
    spec = app["spec"]
    assert spec["source"]["chart"] == "live-app"
    assert spec["destination"]["namespace"] == _NAMESPACE
    pool = docs["WorkerPool"]
    assert spec["ignoreDifferences"] == [
        {
            "group": "ate.dev",
            "kind": pool["kind"],
            "namespace": pool["metadata"]["namespace"],
            "name": pool["metadata"]["name"],
            "jsonPointers": ["/spec/replicas"],
        },
        # garage-init fills the Secret.
        {
            "kind": "Secret",
            "namespace": _NAMESPACE,
            "name": _STATE_SECRET,
            "jsonPointers": ["/data"],
        },
    ]
    options = spec["syncPolicy"]["syncOptions"]
    assert "RespectIgnoreDifferences=true" in options
    # The chart owns the Namespace and its labels.
    assert "CreateNamespace=true" not in options
    assert "managedNamespaceMetadata" not in spec["syncPolicy"]


def test_application_scales_to_zero_and_runs_the_state_proxy(docs, state) -> None:
    # ate-bridge exports pending wake demand, so the pool scales down to zero.
    app = yaml.safe_load(_APPLICATION_YAML.read_text())
    values = app["spec"]["source"]["helm"].get("valuesObject", {})
    assert values == {
        "pool": {"minReplicas": 0},
        "stateProxy": {"enabled": True, "replicas": 1},
    }
    assert docs["HorizontalPodAutoscaler"]["spec"]["minReplicas"] == 0
    rendered = _render(f"stateProxy.image.digest={_DIGEST}", values=values)
    assert len(rendered) == len(docs) + len(state)
    assert all(doc in rendered for doc in [*docs.values(), *state.values()])


def test_bosun_apps_application_is_the_same_pool_in_its_own_namespace(docs) -> None:
    live, bosun = (
        yaml.safe_load(path.read_text())
        for path in (_APPLICATION_YAML, _BOSUN_APPS_YAML)
    )
    values = bosun["spec"]["source"]["helm"]["valuesObject"]
    assert values == {
        "pool": {
            "namespace": "bosun-apps",
            "name": "bosun-apps",
            "minReplicas": 0,
            "maxReplicas": 2,
        }
    }
    assert bosun["metadata"]["name"] == "bosun-apps"
    assert bosun["spec"]["source"]["helm"]["releaseName"] == "bosun-apps"
    # The state proxy of live-apps serves both, so only live-app has its Secret.
    assert live["spec"]["ignoreDifferences"].pop()["name"] == _STATE_SECRET
    # The two Applications differ only in the names, the values and the version.
    for app in (live, bosun):
        assert app["spec"]["source"].pop("targetRevision")
        del app["spec"]["source"]["helm"]
        del app["metadata"]["name"]
    assert bosun == yaml.safe_load(
        yaml.safe_dump(live).replace("live-apps", "bosun-apps")
    )

    rendered = _render(values=values)
    # The chart names each object after the pool, so none belongs to live-apps.
    names = {(doc["kind"], doc["metadata"]["name"]) for doc in rendered}
    assert names == {
        ("Namespace", "bosun-apps"),
        ("ServiceAccount", "bosun-apps-worker"),
        ("WorkerPool", "bosun-apps"),
        ("HorizontalPodAutoscaler", "bosun-apps"),
        ("CiliumNetworkPolicy", "substrate-workers"),
    }
    namespaces = {doc["metadata"].get("namespace") for doc in rendered}
    assert namespaces == {None, "bosun-apps"}
    by_kind = {doc["kind"]: doc for doc in rendered}
    labels = by_kind["WorkerPool"]["metadata"]["labels"]
    assert labels["ate.dev/worker-pool-name"] == "bosun-apps"
    assert labels["ate.dev/worker-pool-namespace"] == "bosun-apps"
    hpa = by_kind["HorizontalPodAutoscaler"]["spec"]
    assert (hpa["minReplicas"], hpa["maxReplicas"]) == (0, 2)
    assert hpa["metrics"][0]["external"]["metric"]["selector"] == {
        "matchLabels": {"pool_namespace": "bosun-apps", "pool": "bosun-apps"}
    }
    assert by_kind["CiliumNetworkPolicy"]["spec"] == docs["CiliumNetworkPolicy"]["spec"]
