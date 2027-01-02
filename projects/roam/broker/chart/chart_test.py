"""Chart posture tests for the isolated cluster-internal roam-broker."""

import os
from pathlib import Path
import subprocess

import pytest
import yaml


def _render(*extra_args: str) -> dict[tuple[str, str], dict]:
    chart_dir = Path(__file__).parent
    cmd = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "roam-broker",
        str(chart_dir),
        "--namespace",
        "roam-broker",
        *extra_args,
    ]
    out = subprocess.check_output(cmd, text=True)
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(out)
        if doc
    }


def test_default_chart_is_staged_off_and_isolated():
    docs = _render()

    # Zero external ingress resources in the broker chart.
    forbidden = {"HTTPRoute", "Gateway", "SecurityPolicy", "ReferenceGrant", "Ingress"}
    assert not ({kind for kind, _ in docs} & forbidden)

    svc = docs["Service", "roam-broker"]["spec"]
    assert svc["type"] == "ClusterIP"
    assert [p["port"] for p in svc["ports"]] == [8080, 8081]
    assert [p["targetPort"] for p in svc["ports"]] == ["http", "actor-http"]

    deploy = docs["Deployment", "roam-broker"]
    assert deploy["spec"]["replicas"] == 0
    pod = deploy["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["enableServiceLinks"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532
    assert pod["securityContext"]["fsGroup"] == 65532
    assert pod["volumes"][0]["secret"]["defaultMode"] == 0o440
    assert pod["volumes"][1]["name"] == "session-mesh-token"
    assert pod["volumes"][1]["projected"]["defaultMode"] == 0o440
    assert (
        pod["volumes"][1]["projected"]["sources"][0]["serviceAccountToken"]["audience"]
        == "session-mesh-service"
    )

    (container,) = pod["containers"]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["capabilities"] == {"drop": ["ALL"]}

    env = {e["name"]: e["value"] for e in container["env"]}
    assert env["OPENROUTER_UPSTREAM"] == "https://openrouter.ai/api"
    assert (
        env["SESSION_MESH_MCP_URL"]
        == "http://session-mesh-session-mesh.session-mesh.svc:4000/mcp"
    )
    assert env["SESSION_MESH_TOKEN_FILE"] == "/var/run/secrets/session-mesh/token"
    assert "anthropic/claude-sonnet-5.5" in env["ALLOWED_MODELS"].split(",")

    netpol = docs["CiliumNetworkPolicy", "roam-broker"]["spec"]
    assert netpol["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "roam",
                        "app.kubernetes.io/name": "roam",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        },
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "atenet-egress",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8081", "protocol": "TCP"}]}],
        },
    ]
    assert netpol["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "kube-system",
                        "k8s:k8s-app": "kube-dns",
                    }
                }
            ],
            "toPorts": [
                {
                    "ports": [{"port": "53", "protocol": "ANY"}],
                    "rules": {"dns": [{"matchName": "openrouter.ai"}]},
                }
            ],
        },
        {
            "toFQDNs": [{"matchName": "openrouter.ai"}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "session-mesh",
                        "app.kubernetes.io/name": "session-mesh",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "4000", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "ate-idp-server",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
        },
    ]

    op_pull = docs["OnePasswordItem", "ghcr-pull-secret"]
    assert op_pull["type"] == "kubernetes.io/dockerconfigjson"
    assert op_pull["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "ghcr-read-permissions",
    ]
    op_key = docs["OnePasswordItem", "roam-openrouter"]
    assert op_key["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "factory-discord-llm",
    ]


def test_actor_listener_checks_live_app_tokens():
    pod = _render()["Deployment", "roam-broker"]["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    env = {e["name"]: e["value"] for e in container["env"]}
    assert {k: v for k, v in env.items() if k.startswith("ACTOR_")} == {
        "ACTOR_LISTEN_ADDR": ":8081",
        "ACTOR_JWT_ISSUER": "https://idp.ate-system.svc",
        "ACTOR_JWT_AUDIENCE": "roam-broker",
        "ACTOR_JWT_CA_FILE": "/run/substrate-servicedns/trust-bundle.pem",
        "ACTOR_JWT_ATESPACES": "live-apps",
    }
    ports = {p["name"]: p["containerPort"] for p in container["ports"]}
    assert ports == {"http": 8080, "actor-http": 8081, "probe": 9090}
    assert {
        "name": "substrate-servicedns",
        "mountPath": "/run/substrate-servicedns",
        "readOnly": True,
    } in container["volumeMounts"]
    (volume,) = [v for v in pod["volumes"] if v["name"] == "substrate-servicedns"]
    (source,) = volume["projected"]["sources"]
    assert source["clusterTrustBundle"] == {
        "signerName": "servicedns.podcert.ate.dev/identity",
        "labelSelector": {"matchLabels": {"podcert.ate.dev/canarying": "live"}},
        "path": "trust-bundle.pem",
    }


def _env(docs) -> dict[str, str]:
    pod = docs["Deployment", "roam-broker"]["spec"]["template"]["spec"]
    return {e["name"]: e["value"] for e in pod["containers"][0]["env"]}


def test_actor_meter_is_off_by_default_and_uses_the_mesh_credential():
    default = _env(_render())
    assert not [name for name in default if name.startswith("ACTOR_METER_")]

    env = _env(_render("--set", "actorAuth.meter.enabled=true"))
    assert {k: v for k, v in env.items() if k not in default} == {
        "ACTOR_METER_URL": "http://session-mesh-session-mesh.session-mesh.svc:4000/.mesh/meter",
        "ACTOR_METER_TOKEN_FILE": env["SESSION_MESH_TOKEN_FILE"],
    }

    # The meter belongs to the actor listener.
    env = _env(
        _render(
            "--set", "actorAuth.meter.enabled=true", "--set", "actorAuth.enabled=false"
        )
    )
    assert not [name for name in env if name.startswith("ACTOR_")]


def test_actor_meter_needs_the_session_mesh():
    with pytest.raises(subprocess.CalledProcessError):
        _render(
            "--set",
            "actorAuth.meter.enabled=true",
            "--set",
            "sessionMesh.enabled=false",
        )


def test_disabled_actor_listener_leaves_only_the_roam_path():
    docs = _render("--set", "actorAuth.enabled=false")
    pod = docs["Deployment", "roam-broker"]["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    assert not [e for e in container["env"] if e["name"].startswith("ACTOR_")]
    assert [v["name"] for v in pod["volumes"]] == [
        "openrouter-key",
        "session-mesh-token",
    ]
    ports = docs["Service", "roam-broker"]["spec"]["ports"]
    assert [p["port"] for p in ports] == [8080]
    spec = docs["CiliumNetworkPolicy", "roam-broker"]["spec"]
    assert "ate-system" not in str(spec)
    assert len(spec["ingress"]) == 1


def test_actor_listener_needs_an_atespace():
    with pytest.raises(subprocess.CalledProcessError):
        _render("--set", "actorAuth.atespaces=null")


def test_application_yaml_enforces_restricted_pod_security():
    app = yaml.safe_load(Path(os.environ["APPLICATION_YAML"]).read_text())
    labels = app["spec"]["syncPolicy"]["managedNamespaceMetadata"]["labels"]
    assert labels["pod-security.kubernetes.io/enforce"] == "restricted"
    assert app["spec"]["destination"]["namespace"] == "roam-broker"


def test_model_only_listener_is_opt_in_and_isolated():
    default = _render()
    assert "MODEL_ONLY_LISTEN_ADDR" not in _env(default)
    docs = _render("--set", "modelOnly.enabled=true")
    assert _env(docs) == {**_env(default), "MODEL_ONLY_LISTEN_ADDR": ":8082"}
    (container,) = docs["Deployment", "roam-broker"]["spec"]["template"]["spec"][
        "containers"
    ]
    assert {
        "name": "model-only",
        "containerPort": 8082,
        "protocol": "TCP",
    } in container["ports"]
    assert docs["Service", "roam-broker"]["spec"]["ports"] == [
        *default["Service", "roam-broker"]["spec"]["ports"],
        {
            "name": "model-only",
            "port": 8082,
            "targetPort": "model-only",
            "protocol": "TCP",
        },
    ]
    policy = ("CiliumNetworkPolicy", "roam-broker")
    assert docs[policy]["spec"]["ingress"] == [
        *default[policy]["spec"]["ingress"],
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "home-manager",
                        "app.kubernetes.io/name": "home-manager",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8082", "protocol": "TCP"}]}],
        },
    ]


@pytest.mark.parametrize(
    "setting",
    [
        "modelOnly.port=8080",
        "modelOnly.port=8081",
        "modelOnly.allowedPeers=null",
        "networkPolicy.cilium=false",
    ],
)
def test_model_only_needs_an_isolated_port_and_peers(setting):
    with pytest.raises(subprocess.CalledProcessError):
        _render("--set", "modelOnly.enabled=true", "--set", setting)
