"""Guard the homelab session-mesh Applications and their activation manifests."""

import base64
import importlib.util
import json
from pathlib import Path

import yaml

DEPLOY = Path(__file__).parent
NAMESPACE = "session-mesh"
POD_NAMESPACE = "k8s:io.kubernetes.pod.namespace"
COLLECTOR = "session-mesh-cgroup-collector"


def _bridge_application():
    path = DEPLOY.parent / "homelab/ate-bridge/deploy/application.yaml"
    source = path.read_text()
    # The published chart pins the image digest.
    assert "@sha256:" not in source
    assert (".svc." + "cluster.local") not in source
    return yaml.safe_load(source)


def _load_script(name):
    spec = importlib.util.spec_from_file_location(
        f"session_mesh_{name}", DEPLOY / f"resources/{name}.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_stage_3_live_applications_and_values():
    assert yaml.safe_load((DEPLOY / "kustomization.yaml").read_text()) == {
        "apiVersion": "kustomize.config.k8s.io/v1beta1",
        "kind": "Kustomization",
        "resources": [
            "application.yaml",
            "../homelab/ate-bridge/deploy",
            "../homelab/broker-meter/deploy",
        ],
    }
    source = (DEPLOY / "application.yaml").read_text()
    assert (".svc." + "cluster.local") not in source
    assert "@sha256:" not in source
    app = yaml.safe_load(source)
    assert app["kind"] == "Application"
    assert (
        app["metadata"]["annotations"]["argocd.argoproj.io/compare-options"]
        == "ServerSideDiff=true"
    )
    spec = app["spec"]
    assert spec["destination"]["namespace"] == NAMESPACE
    assert "source" not in spec
    chart_src, resources_src, onepassword_src = spec["sources"]
    assert chart_src["repoURL"] == "ghcr.io/jomcgi-org/charts"
    assert chart_src["chart"] == "ate-mesh"
    assert chart_src["targetRevision"] == "0.4.0"
    assert resources_src == {
        "repoURL": "https://github.com/jomcgi-org/homelab.git",
        "targetRevision": "HEAD",
        "path": "projects/session-mesh/deploy/resources",
    }
    assert onepassword_src == {
        "repoURL": "https://github.com/jomcgi-org/homelab.git",
        "targetRevision": "HEAD",
        "path": "projects/session-mesh/deploy/onepassword",
        "helm": {"releaseName": "session-mesh-onepassword"},
    }
    helm = chart_src["helm"]
    assert set(helm) == {"releaseName", "valuesObject"}
    values = helm["valuesObject"]
    assert values["nameOverride"] == "session-mesh"
    assert values["fullnameOverride"] == "session-mesh-session-mesh"
    assert values["replicaCount"] == 3
    assert values["terminationGracePeriodSeconds"] == 75
    # capacity-forecast reads the request from here.
    assert values["resources"] == {
        "requests": {"cpu": "100m", "memory": "256Mi"},
        "limits": {"cpu": "1", "memory": "512Mi"},
    }
    assert values["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert values["podDisruptionBudget"] == {"enabled": True, "minAvailable": 2}
    assert values["replyKeys"] == {
        "secretName": "mesh-reply-keys",
        "secretKey": "keys.json",
    }
    assert values["chargeKeys"] == {
        "secretName": "mesh-charge-keys",
        "secretKey": "keys.json",
    }
    assert values["cluster"] == {
        "dataRegion": "homelab-node1",
        "distributionTls": {
            "enabled": True,
            "trustDomain": "mesh.local",
            "secretName": "mesh-dist-tls",
            "cookieSecretName": "mesh-dist-cookie",
            "cookieSecretKey": "cookie",
        },
    }
    assert values["adapters"] == {
        "runtime": {
            "transport": "grpc",
            "endpoint": "ate-bridge.session-mesh.svc:50051",
            "tlsSecretName": "session-mesh-runtime-client-tls",
            "tlsMtls": True,
        },
        "provisioner": {
            "transport": "grpc",
            "endpoint": "ate-bridge.session-mesh.svc:50051",
            "tlsSecretName": "session-mesh-runtime-client-tls",
            "tlsMtls": True,
        },
        "meter": {
            "transport": "grpc",
            "endpoint": "broker-meter.session-mesh.svc:50052",
            "projectedTokenAudience": "session-mesh-meter",
            "tlsSecretName": "session-mesh-runtime-client-tls",
            "tlsMtls": False,
        },
        "routeStore": {
            "backend": "postgres",
            "dsnSecretName": "session-mesh-routes-db",
            "dsnSecretKey": "DATABASE_URL",
        },
        "mailboxStore": {
            "backend": "postgres",
            "dsnSecretName": "session-mesh-mailboxes-db",
            "dsnSecretKey": "DATABASE_URL",
        },
    }
    # RFC 2 section 3.2: 24 h for workers and 7 d for orchestrators.
    day = 24 * 60 * 60
    assert values["wakeZones"] == {
        "coder": {"parkedTtlS": day},
        "reviewer": {"parkedTtlS": day},
        "orchestrator": {"parkedTtlS": 7 * day},
        "factory_orchestrator": {"parkedTtlS": 7 * day},
    }
    assert values["wedges"]["ingress"] == {
        "enabled": True,
        "mode": "ext_authz",
        "authHost": "mesh-auth.jomcgi.dev",
        "sandboxDomain": "jomcgi.app",
        "launchZones": ["coder"],
        "routeIdFormat": "words",
        "namedRoutes": {
            "enabled": True,
            "claimZones": ["coder"],
        },
        "appRoutes": {
            "enabled": True,
            "managedZones": {"bosun_bridge": ["bosun_app"]},
        },
        "proxyPort": 4001,
        "callerCacheTtlMs": 5000,
        "endpointStaleWhileRevalidateMs": 23000,
        "interstitialEnabled": False,
        "meshIssuer": "homelab-session-mesh",
        "oidcAuthorizeUrl": "https://factory-auth.jomcgi.dev/application/o/authorize/",
        "oidcTokenUrl": "https://factory-auth.jomcgi.dev/application/o/token/",
        "oidcJwksUrl": "https://factory-auth.jomcgi.dev/application/o/factory-session-mesh/jwks/",
        "oidcIssuer": "https://factory-auth.jomcgi.dev/application/o/factory-session-mesh/",
        "oidcClientId": "factory-session-mesh",
        "oidcClientSecretEnv": "MESH_OIDC_CLIENT_SECRET",
        "oidcClientSecretName": "mesh-oidc-client",
        "oidcClientSecretKey": "client-secret",
        "oidcCaTrustBundleName": "factory-auth-internal",
        "upstreamTargetHeader": "ate-target-actor",
        "upstreamTls": {
            "enabled": True,
            "serverName": "atenet-router.ate-system.svc",
            "caTrustBundle": {
                "signerName": "servicedns.podcert.ate.dev/identity",
                "labelSelector": {"matchLabels": {"podcert.ate.dev/canarying": "live"}},
            },
            "clientPodCertificate": {
                "enabled": True,
                "signerName": "podidentity.podcert.ate.dev/identity",
                "keyType": "ECDSAP384",
            },
        },
        "envoySidecar": {
            "enabled": True,
            "port": 8080,
            "adminPort": 9901,
            "xffNumTrustedHops": 1,
            "dynamicModule": {
                "enabled": True,
                "fastPath": True,
                "upstreamClusterAddress": "atenet-router.ate-system.svc",
            },
            "resources": {
                "requests": {"cpu": "50m", "memory": "128Mi"},
                "limits": {"cpu": "500m", "memory": "512Mi"},
            },
        },
    }
    assert values["extensions"]["meter"] == {
        "enabled": True,
        "chargeTokenMintZones": ["llm_broker"],
        "chargeHandleAdmitZones": ["roam_ui"],
        "outbox": {"persistent": True, "size": "1Gi"},
    }
    assert values["networkPolicy"] == {"enabled": False}
    labels = spec["syncPolicy"]["managedNamespaceMetadata"]["labels"]
    assert labels["ate.dev/api-access"] == "true"
    assert labels["pod-security.kubernetes.io/enforce"] == "restricted"
    assert spec["ignoreDifferences"] == [
        {"kind": "Secret", "name": "mesh-dist-cookie", "jsonPointers": ["/data"]},
        {"kind": "Secret", "name": "mesh-reply-keys", "jsonPointers": ["/data"]},
        {"kind": "Secret", "name": "mesh-charge-keys", "jsonPointers": ["/data"]},
        {"kind": "Secret", "name": "mesh-charge-jwks", "jsonPointers": ["/data"]},
        {"kind": "Secret", "name": "broker-meter-db", "jsonPointers": ["/data"]},
        {"kind": "Secret", "name": "session-mesh-routes-db", "jsonPointers": ["/data"]},
        {
            "kind": "Secret",
            "name": "session-mesh-mailboxes-db",
            "jsonPointers": ["/data"],
        },
        {"kind": "Secret", "name": "mesh-oidc-client", "jsonPointers": ["/data"]},
    ]

    meter_app = yaml.safe_load(
        (DEPLOY.parent / "homelab/broker-meter/deploy/application.yaml").read_text()
    )
    assert meter_app["kind"] == "Application"
    assert meter_app["metadata"]["name"] == "session-mesh-broker-meter"
    assert meter_app["spec"]["source"]["chart"] == "session-mesh-broker-meter"
    assert meter_app["spec"]["source"]["helm"]["valuesObject"] == {
        "accountOnlyAtespaces": ["live-apps"],
        "metrics": {
            "infraPoolClasses": [
                "bosun-apps",
                "coder-v2",
                "coder-v2-systrap",
                "evaluator-v2",
                "intsec-v2",
                "live-apps",
                "orchestrator-v2",
                "planner-v2",
                "replay-evaluator-v2",
                "reviewer-v2-systrap",
                "t3-operator",
            ]
        },
        "tokenReview": {
            "brokerCallers": ["factory/factory-broker"],
            # This role may only emit infra usage.
            "infraCallers": ["session-mesh/ate-bridge"],
        },
    }
    assert meter_app["spec"]["destination"]["namespace"] == NAMESPACE
    assert "managedNamespaceMetadata" not in meter_app["spec"]["syncPolicy"]


def _egress_rule(host, port, header, audience):
    return {
        "http": {
            "hostnames": [host],
            "ports": {"numbers": [port]},
            "effects": {
                "replaceHeaders": [
                    {
                        "header": header,
                        "prefix": "Bearer ",
                        "actorJwt": {
                            "audiences": [audience],
                            "expirationSeconds": 900,
                        },
                    }
                ]
            },
        }
    }


def test_ate_bridge_uses_the_upstream_chart_with_the_homelab_values():
    app = _bridge_application()
    assert app["kind"] == "Application"
    assert app["metadata"]["name"] == "session-mesh-ate-bridge"
    assert app["metadata"]["annotations"] == {
        # After session-mesh (wave 5), which has the network policies.
        "argocd.argoproj.io/sync-wave": "6",
        "argocd.argoproj.io/compare-options": "ServerSideDiff=true",
    }
    assert app["spec"]["destination"]["namespace"] == NAMESPACE
    assert "managedNamespaceMetadata" not in app["spec"]["syncPolicy"]
    assert "sources" not in app["spec"]
    source = app["spec"]["source"]
    helm = source.pop("helm")
    assert source == {
        "repoURL": "ghcr.io/jomcgi-org/charts",
        "chart": "ate-mesh-substrate-adapter",
        "targetRevision": "0.4.0",
    }
    assert set(helm) == {"releaseName", "valuesObject"}
    assert helm["releaseName"] == "ate-bridge"

    values = helm["valuesObject"]
    # A Deployment cannot change its selector.
    assert values["nameOverride"] == "ate-bridge"
    assert values["fullnameOverride"] == "ate-bridge"
    assert (
        values["podAnnotations"]["factory.jomcgi.dev/priority-tier"]
        == "factory-platform"
    )
    assert "image" not in values
    # Each replica sees only a part of the compute samples.
    assert values["replicaCount"] == 1
    assert values["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert values["service"] == {"port": 50051}
    assert values["metrics"] == {
        "enabled": True,
        "port": 9090,
        "wakeDemandMetric": "factory_worker_pool_demand",
    }
    assert values["tls"] == {"serverSecretName": "ate-bridge-tls"}
    assert values["tenantId"] == "homelab"
    assert values["humanAdminZones"] == "human_operator"
    assert values["meter"] == {
        "enabled": True,
        "endpoint": "broker-meter.session-mesh.svc:50052",
        "tokenAudience": "session-mesh-meter",
        "tokenExpirationSeconds": 3600,
    }
    assert values["computeIngest"] == {
        "enabled": True,
        "port": 8443,
        "tokenAudience": "session-mesh-compute-ingest",
        "callers": [f"ate-system/{COLLECTOR}"],
    }
    assert values["ate"] == {
        "apiAddr": "dns:///api.ate-system.svc:443",
        "apiServerName": "api.ate-system.svc",
        "apiTokenAudience": "api.ate-system.svc",
        "apiTokenExpirationSeconds": 3600,
        "caTrustBundle": {
            "signerName": "servicedns.podcert.ate.dev/identity",
            "labelSelector": {"matchLabels": {"podcert.ate.dev/canarying": "live"}},
        },
        "routerBaseUrl": "https://atenet-router.ate-system.svc:443",
        "routerMode": "header",
        "jwtIssuer": "https://idp.ate-system.svc",
        "jwtAudience": "session-mesh",
        "previewAllowed": True,
    }
    assert values["zoneMap"] == {
        "factory-r-homelab": "coder",
        "factory-r-homelab-review": "reviewer",
        "factory-r-homelab-orchestrator": "orchestrator",
        "factory-r-homelab-factory-orchestrator": "factory_orchestrator",
        "factory-r-homelab-planner": "agent_operator",
        "factory-discord-operator": "agent_operator",
        "factory-discord-agent": "discord_guild",
        "discord-explorer": "discord_guild",
        "factory-intsec": "intsec",
        "live-apps": "coder",
        "bosun-apps": "bosun_app",
        "t3-operator": "t3_operator",
    }
    orchestrators = {
        "namespace": "substrate-orchestrator-v2",
        "pool": "orchestrator-v2",
    }
    assert values["poolMap"] == {
        "factory-r-homelab": {
            "namespace": "substrate-coder-v2-systrap",
            "pool": "coder-v2-systrap",
        },
        "factory-r-homelab-review": {
            "namespace": "substrate-reviewer-v2-systrap",
            "pool": "reviewer-v2-systrap",
        },
        "factory-r-homelab-orchestrator": orchestrators,
        "factory-r-homelab-factory-orchestrator": orchestrators,
        "live-apps": {"namespace": "live-apps", "pool": "live-apps"},
        "bosun-apps": {"namespace": "bosun-apps", "pool": "bosun-apps"},
    }
    assert values["serviceCallers"] == {
        "enabled": True,
        "tokenAudience": "session-mesh-service",
        "kubeTokenReviewUrl": (
            "https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews"
        ),
        "kubeTokenExpirationSeconds": 3600,
        "callers": {
            "factory/factory-broker": "llm_broker",
            "factory-discord/factory-discord-bridge": "bosun_bridge",
            "roam-broker/roam-broker": "roam_ui",
            "t3-ate/t3-ate-bridge": "t3_operator",
        },
    }
    assert values["templateMap"] == {
        "coder": {"atespace": "live-apps", "name": "live-app-r5"},
        "bosun_app": {"atespace": "bosun-apps", "name": "bosun-app-r2"},
    }
    state = _egress_rule(
        "live-app-state.live-apps.svc", 8080, "authorization", "live-app-state"
    )
    # The bridge gives each live app exactly these three destinations. An app of
    # Bosun reaches only the store of its own state.
    assert values["egressPolicyMap"] == {
        "bosun_app": {"rules": [state]},
        "coder": {
            "rules": [
                _egress_rule(
                    "session-mesh-session-mesh.session-mesh.svc",
                    4000,
                    "x-mesh-authorization",
                    "session-mesh",
                ),
                _egress_rule(
                    "roam-broker.roam-broker.svc",
                    8081,
                    "authorization",
                    "roam-broker",
                ),
                state,
            ]
        },
    }
    assert values["podSecurityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 65532,
        "runAsGroup": 65532,
        "fsGroup": 65532,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    assert values["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }


def test_homelab_grants_only_direct_coordination_edges():
    app = yaml.safe_load((DEPLOY / "application.yaml").read_text())
    policy = app["spec"]["sources"][0]["helm"]["valuesObject"]["policy"]
    assert policy["version"] == 1
    assert set(policy["tenants"]) == {"homelab"}
    tenant = policy["tenants"]["homelab"]
    assert set(tenant) == {"admin_zones", "reserved_topic_kinds", "rules"}
    assert tenant["admin_zones"] == ["human_operator"]
    assert tenant["reserved_topic_kinds"] == ["role", "service", "atespace"]

    orchestrators = {"orchestrator", "factory_orchestrator"}
    targets = {"coder", "reviewer", "agent_operator", "discord_guild"} | orchestrators
    expected = {
        "coder": {"coder", "reviewer"} | orchestrators,
        "reviewer": {"coder"} | orchestrators,
        "agent_operator": {"coder", "reviewer"},
        "orchestrator": {"factory_orchestrator", "coder", "reviewer"},
        "factory_orchestrator": {"orchestrator", "coder", "reviewer"},
        "human_operator": targets | {"bosun_app"},
        # A member of a Discord server reaches the apps of Bosun and nothing else.
        "discord_member": {"bosun_app"},
        "bosun_bridge": {"bosun_app"},
        "roam_ui": targets,
        "t3_operator": targets,
        "intsec": targets,
    }
    grants = {}
    for rule in tenant["rules"]:
        sender, target = rule["from_zone"], rule["to_zone"]
        assert target != "intsec"
        destinations = grants.setdefault(sender, set())
        assert target not in destinations, (sender, target)
        destinations.add(target)
        if sender == "human_operator" and target in ("coder", "bosun_app"):
            assert sorted(rule["capabilities"]) == [
                "ask",
                "discover",
                "notify",
                "route",
            ]
        elif sender in ("discord_member", "bosun_bridge"):
            assert sorted(rule["capabilities"]) == ["discover", "route"]
        else:
            assert sorted(rule["capabilities"]) == ["ask", "discover", "notify"]
        if sender == "intsec":
            assert rule["hidden_sender_alias"] == "security-audit"
        else:
            assert "hidden_sender_alias" not in rule
    assert grants == expected


def test_certificate_chains_isolate_distribution_from_bridge():
    documents = yaml.safe_load_all((DEPLOY / "resources/tls.yaml").read_text())
    specs = {}
    for doc in documents:
        assert doc["apiVersion"] == "cert-manager.io/v1"
        assert doc["metadata"]["namespace"] == NAMESPACE
        key = doc["kind"], doc["metadata"]["name"]
        assert key not in specs
        specs[key] = doc["spec"]

    bootstrap = "session-mesh-bootstrap"
    dist_ca = "session-mesh-dist-ca"
    bridge_ca = "session-mesh-bridge-ca"
    assert len(specs) == 9
    assert specs["Issuer", bootstrap] == {"selfSigned": {}}

    for ca in (dist_ca, bridge_ca):
        root = specs["Certificate", ca]
        assert root["isCA"] is True
        assert root["secretName"] == ca
        assert root["issuerRef"] == {
            "group": "cert-manager.io",
            "kind": "Issuer",
            "name": bootstrap,
        }
        assert specs["Issuer", ca] == {"ca": {"secretName": ca}}

    dist_leaf = specs["Certificate", "session-mesh-dist-tls"]
    assert dist_leaf["issuerRef"]["name"] == dist_ca
    assert dist_leaf.get("isCA", False) is False
    assert dist_leaf["secretName"] == "mesh-dist-tls"
    assert dist_leaf["uris"] == ["spiffe://mesh.local/region/homelab-node1/node"]
    assert sorted(dist_leaf["usages"]) == ["client auth", "server auth"]
    assert dist_leaf["privateKey"]["algorithm"] == "Ed25519"

    bridge_srv = specs["Certificate", "ate-bridge-tls"]
    assert bridge_srv["issuerRef"]["name"] == bridge_ca
    assert bridge_srv.get("isCA", False) is False
    assert bridge_srv["secretName"] == "ate-bridge-tls"
    assert bridge_srv["dnsNames"] == ["ate-bridge", "ate-bridge.session-mesh.svc"]
    assert bridge_srv["usages"] == ["server auth"]

    bridge_cli = specs["Certificate", "session-mesh-runtime-client-tls"]
    assert bridge_cli["issuerRef"]["name"] == bridge_ca
    assert bridge_cli.get("isCA", False) is False
    assert bridge_cli["secretName"] == "session-mesh-runtime-client-tls"
    assert bridge_cli["usages"] == ["client auth"]

    meter_srv = specs["Certificate", "broker-meter-tls"]
    assert meter_srv["issuerRef"]["name"] == bridge_ca
    assert meter_srv.get("isCA", False) is False
    assert meter_srv["secretName"] == "broker-meter-tls"
    assert meter_srv["dnsNames"] == ["broker-meter", "broker-meter.session-mesh.svc"]
    assert meter_srv["usages"] == ["server auth"]


def test_secrets_and_secret_init_are_scoped_and_idempotent():
    op_values = yaml.safe_load((DEPLOY / "onepassword/values.yaml").read_text())
    assert op_values == {
        "secretName": "ghcr-imagepull-secret",
        "vault": "k8s-homelab",
        "item": "ghcr-read-permissions",
    }
    admission_path = (
        DEPLOY.parents[1] / "home-cluster/platform/onepassword/admission.yaml"
    )
    admission = next(
        d
        for d in yaml.safe_load_all(admission_path.read_text())
        if d and d["kind"] == "ConfigMap"
    )
    expected_path = f"vaults/{op_values['vault']}/items/{op_values['item']}"
    assert expected_path in admission["data"][NAMESPACE].splitlines()

    docs = list(yaml.safe_load_all((DEPLOY / "resources/secrets.yaml").read_text()))
    by_key = {(d["kind"], d["metadata"]["name"]): d for d in docs}
    for name in (
        "mesh-dist-cookie",
        "mesh-reply-keys",
        "mesh-charge-keys",
        "mesh-charge-jwks",
    ):
        secret = by_key["Secret", name]
        assert (
            secret["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
            == "Delete=false"
        )
    for db_name in (
        "broker-meter-db",
        "session-mesh-routes-db",
        "session-mesh-mailboxes-db",
    ):
        db_secret = by_key["Secret", db_name]
        assert (
            db_secret["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
            == "Prune=false,Delete=false"
        )
    db_role = by_key["Role", "factory-db-setup"]
    assert db_role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [
                "broker-meter-db",
                "session-mesh-routes-db",
                "session-mesh-mailboxes-db",
            ],
            "verbs": ["get", "update"],
        }
    ]
    oidc_secret = by_key["Secret", "mesh-oidc-client"]
    assert oidc_secret["metadata"]["namespace"] == NAMESPACE
    assert (
        oidc_secret["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
        == "Prune=false,Delete=false"
    )
    assert not {"data", "stringData"} & set(oidc_secret)
    oidc_role = by_key["Role", "authentik-secret-init"]
    assert oidc_role["metadata"]["namespace"] == NAMESPACE
    assert oidc_role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["mesh-oidc-client"],
            "verbs": ["get", "update"],
        }
    ]
    oidc_binding = by_key["RoleBinding", "authentik-secret-init"]
    assert oidc_binding["metadata"]["namespace"] == NAMESPACE
    assert oidc_binding["roleRef"] == {
        "apiGroup": "rbac.authorization.k8s.io",
        "kind": "Role",
        "name": "authentik-secret-init",
    }
    assert oidc_binding["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "authentik-secret-init",
            "namespace": "authentik",
        }
    ]
    role = by_key["Role", "session-mesh-secret-init"]
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [
                "mesh-dist-cookie",
                "mesh-reply-keys",
                "mesh-charge-keys",
                "mesh-charge-jwks",
            ],
            "verbs": ["get", "update"],
        }
    ]
    job = by_key["Job", "session-mesh-secret-init"]
    assert job["metadata"]["annotations"]["argocd.argoproj.io/hook"] == "Sync"
    assert (
        job["metadata"]["annotations"]["argocd.argoproj.io/hook-delete-policy"]
        == "BeforeHookCreation"
    )
    assert job["spec"]["activeDeadlineSeconds"] == 180
    container = job["spec"]["template"]["spec"]["containers"][0]
    assert "@sha256:" in container["image"]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True

    mod = _load_script("secret_init")
    data, added = mod.ensure_keys({}, {"cookie": mod.generate_cookie})
    assert added == ["cookie"]
    cookie = base64.b64decode(data["cookie"]).decode()
    assert (
        len(cookie) >= 48 and cookie.isascii() and not any(c.isspace() for c in cookie)
    )
    # Second run keeps existing secret intact.
    again, added_again = mod.ensure_keys(data, {"cookie": mod.generate_cookie})
    assert added_again == [] and again == data

    ring_data, added_ring = mod.ensure_keys(
        {}, {"keys.json": mod.generate_reply_keys_json}
    )
    assert added_ring == ["keys.json"]
    parsed = json.loads(base64.b64decode(ring_data["keys.json"]).decode())
    assert len(parsed) == 1 and parsed[0]["kid"] == "k1"
    assert len(base64.b64decode(parsed[0]["key"])) == 32

    # RFC 8032 section 7.1 test vector 1 verifies public key derivation bit-for-bit.
    rfc_seed = bytes.fromhex(
        "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60"
    )
    rfc_pub = bytes.fromhex(
        "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"
    )
    assert mod.ed25519_public_key(rfc_seed) == rfc_pub

    charge_data, added_charge = mod.ensure_keys(
        {}, {"keys.json": mod.generate_charge_keys_json}
    )
    assert added_charge == ["keys.json"]
    charge_json = base64.b64decode(charge_data["keys.json"]).decode()
    jwks = json.loads(mod.derive_charge_jwks_json(charge_json))
    assert len(jwks["keys"]) == 1
    pub_entry = jwks["keys"][0]
    assert pub_entry["kid"] == "c1"
    assert pub_entry["kty"] == "OKP"
    assert pub_entry["crv"] == "Ed25519"
    assert pub_entry["alg"] == "EdDSA"
    assert pub_entry["use"] == "sig"
    assert "d" not in pub_entry

    rbac = list(yaml.safe_load_all((DEPLOY / "resources/rbac.yaml").read_text()))
    rbac_by_key = {(d["kind"], d["metadata"]["name"]): d for d in rbac}
    assert rbac_by_key["ClusterRole", "broker-meter-tokenreview"]["rules"] == [
        {
            "apiGroups": ["authentication.k8s.io"],
            "resources": ["tokenreviews"],
            "verbs": ["create"],
        }
    ]
    assert rbac_by_key["ClusterRoleBinding", "broker-meter-tokenreview"][
        "subjects"
    ] == [
        {
            "kind": "ServiceAccount",
            "name": "broker-meter",
            "namespace": NAMESPACE,
        }
    ]


def _peers(rules, direction):
    """Accept only one endpoint or entity selector per rule and explicit port lists."""
    peers = {}
    for rule in rules:
        if "toEntities" in rule and direction == "toEndpoints":
            assert set(rule) == {"toEntities", "toPorts"}
            (entity,) = rule["toEntities"]
            key = ("entity", entity)
        else:
            assert set(rule) == {direction, "toPorts"}
            (selector,) = rule[direction]
            assert set(selector) == {"matchLabels"}
            labels = selector["matchLabels"].copy()
            namespace = labels.pop(POD_NAMESPACE)
            assert labels
            key = (namespace, *sum(sorted(labels.items()), ()))
        assert key not in peers
        (group,) = rule["toPorts"]
        assert set(group) == {"ports"}
        ports = set()
        for port in group["ports"]:
            assert set(port) == {"port", "protocol"}
            ports.add((port["port"], port["protocol"]))
        peers[key] = ports
    return peers


def test_cilium_allows_only_internal_peers():
    policies = list(
        yaml.safe_load_all((DEPLOY / "resources/network-policy.yaml").read_text())
    )
    name = "app.kubernetes.io/name"
    mesh = (NAMESPACE, name, NAMESPACE)
    ate = (NAMESPACE, name, "ate-bridge")
    meter = (NAMESPACE, name, "broker-meter")
    collector = ("ate-system", name, COLLECTOR)
    edge = (
        "edge",
        "gateway.envoyproxy.io/owning-gateway-name",
        "edge",
        "gateway.envoyproxy.io/owning-gateway-namespace",
        "edge",
    )
    factory = ("factory", name, "factory-broker")
    cluster = {("4000", "TCP"), ("4369", "TCP"), ("9100", "TCP")}
    ingress, egress, jobs = {}, {}, {}
    for policy in policies:
        assert policy["apiVersion"] == "cilium.io/v2"
        assert policy["kind"] == "CiliumNetworkPolicy"
        assert policy["metadata"]["namespace"] == NAMESPACE
        role = policy["metadata"]["name"]
        assert "specs" not in policy
        spec = policy["spec"]
        assert set(spec) == {
            "endpointSelector",
            "enableDefaultDeny",
            "ingress",
            "egress",
        }
        assert spec["endpointSelector"] == {"matchLabels": {name: role}}
        assert spec["enableDefaultDeny"] == {"ingress": True, "egress": True}
        if role in ("session-mesh-secret-init", "session-mesh-bridge-trust-sync"):
            assert role not in jobs
            jobs[role] = spec
            continue
        assert role not in ingress
        ingress[role] = _peers(spec["ingress"], "fromEndpoints")
        egress[role] = _peers(spec["egress"], "toEndpoints")

    assert jobs == {
        job: {
            "endpointSelector": {"matchLabels": {name: job}},
            "enableDefaultDeny": {"ingress": True, "egress": True},
            "ingress": [],
            "egress": [
                {
                    "toEntities": ["kube-apiserver"],
                    "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
                }
            ],
        }
        for job in ("session-mesh-secret-init", "session-mesh-bridge-trust-sync")
    }
    assert ingress == {
        NAMESPACE: {
            mesh: cluster,
            ("ate-system", "app", "atenet-egress"): {("4000", "TCP")},
            ("prometheus", name, "prometheus"): {("4000", "TCP")},
            ("roam-broker", name, "roam-broker"): {("4000", "TCP")},
            factory: {("4000", "TCP")},
            ("t3-ate", name, "t3-ate-bridge"): {("4000", "TCP")},
            ("factory-discord", name, "factory-discord-bridge"): {
                ("4000", "TCP"),
                ("8080", "TCP"),
            },
            edge: {("8080", "TCP")},
        },
        "ate-bridge": {
            mesh: {("50051", "TCP")},
            collector: {("8443", "TCP")},
            ("prometheus", name, "prometheus"): {("9090", "TCP")},
        },
        "broker-meter": {
            mesh: {("50052", "TCP")},
            ate: {("50052", "TCP")},
            factory: {("50052", "TCP")},
            ("prometheus", name, "prometheus"): {("9090", "TCP")},
        },
    }
    assert egress == {
        NAMESPACE: {
            mesh: cluster,
            edge: {("10443", "TCP")},
            ate: {("50051", "TCP")},
            meter: {("50052", "TCP")},
            ("ate-system", "app", "atenet-router"): {("8443", "TCP")},
            ("factory-db", "cnpg.io/cluster", "factory-db"): {("5432", "TCP")},
        },
        "ate-bridge": {
            ("ate-system", "app", "ate-api-server"): {("443", "TCP")},
            ("ate-system", "app", "ate-idp-server"): {("8443", "TCP")},
            meter: {("50052", "TCP")},
            ("entity", "kube-apiserver"): {("6443", "TCP")},
        },
        "broker-meter": {
            factory: {("8080", "TCP")},
            ("factory-db", "cnpg.io/cluster", "factory-db"): {("5432", "TCP")},
            ("entity", "kube-apiserver"): {("6443", "TCP")},
        },
    }


def test_cgroup_collector_is_read_only_and_default_deny():
    resources = yaml.safe_load((DEPLOY / "resources/kustomization.yaml").read_text())
    assert "cgroup-collector.yaml" in resources["resources"]
    assert "namespace" not in resources
    # The upstream chart has the ServiceAccount and the DaemonSet. Two
    # Applications must not own them.
    (policy,) = yaml.safe_load_all(
        (DEPLOY / "resources/cgroup-collector.yaml").read_text()
    )
    assert policy["apiVersion"] == "cilium.io/v2"
    assert policy["kind"] == "CiliumNetworkPolicy"
    assert policy["metadata"] == {
        "name": COLLECTOR,
        "namespace": "ate-system",
        "annotations": {"argocd.argoproj.io/sync-wave": "-1"},
    }
    assert policy["spec"] == {
        "endpointSelector": {"matchLabels": {"app.kubernetes.io/name": COLLECTOR}},
        "enableDefaultDeny": {"ingress": True, "egress": True},
        "ingress": [],
        "egress": [
            {
                "toEndpoints": [
                    {
                        "matchLabels": {
                            POD_NAMESPACE: NAMESPACE,
                            "app.kubernetes.io/name": "ate-bridge",
                        }
                    }
                ],
                "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
            }
        ],
    }
    for path in (DEPLOY / "resources").glob("*.yaml"):
        for doc in yaml.safe_load_all(path.read_text()):
            for subject in doc.get("subjects", []):
                assert subject["name"] != COLLECTOR, path.name

    values = _bridge_application()["spec"]["source"]["helm"]["valuesObject"]
    # The full settings, so no override can weaken the read-only mount, the
    # security contexts or the ingest URL that the chart gives the DaemonSet.
    assert values["cgroupCollector"] == {
        "enabled": True,
        "name": COLLECTOR,
        "namespace": "ate-system",
        "serviceAccountAnnotations": {"argocd.argoproj.io/sync-wave": "-1"},
        "podAnnotations": {"factory.jomcgi.dev/priority-tier": "factory-platform"},
        "daemonSetAnnotations": {"argocd.argoproj.io/sync-wave": "2"},
        "nodeSelector": {"factory.jomcgi.dev/agents": "true"},
        "tolerations": [{"operator": "Exists"}],
        "ingestTrustBundleName": "session-mesh-bridge-ca",
        "ingestTokenAudience": "session-mesh-compute-ingest",
        "ingestTokenExpirationSeconds": 3600,
    }


def test_edge_routes_may_name_only_the_ingress_service():
    resources = yaml.safe_load((DEPLOY / "resources/kustomization.yaml").read_text())
    assert "reference-grant.yaml" in resources["resources"]
    grant = yaml.safe_load((DEPLOY / "resources/reference-grant.yaml").read_text())
    assert grant == {
        "apiVersion": "gateway.networking.k8s.io/v1beta1",
        "kind": "ReferenceGrant",
        "metadata": {
            "name": "edge-to-session-mesh-ingress",
            "namespace": NAMESPACE,
        },
        "spec": {
            "from": [
                {
                    "group": "gateway.networking.k8s.io",
                    "kind": "HTTPRoute",
                    "namespace": "edge",
                }
            ],
            "to": [
                {
                    "group": "",
                    "kind": "Service",
                    "name": "session-mesh-session-mesh-ingress",
                }
            ],
        },
    }


def test_ate_bridge_tokenreview_rbac_is_least_privilege():
    docs = list(yaml.safe_load_all((DEPLOY / "resources/rbac.yaml").read_text()))
    by_key = {(d["kind"], d["metadata"]["name"]): d for d in docs}
    assert set(by_key) == {
        ("ClusterRole", "broker-meter-tokenreview"),
        ("ClusterRoleBinding", "broker-meter-tokenreview"),
        ("ClusterRole", "session-mesh-ate-bridge-tokenreview"),
        ("ClusterRoleBinding", "session-mesh-ate-bridge-tokenreview"),
        ("ClusterRole", "session-mesh-bridge-trust-sync"),
        ("ClusterRoleBinding", "session-mesh-bridge-trust-sync"),
    }
    role = by_key["ClusterRole", "session-mesh-ate-bridge-tokenreview"]
    assert role["rules"] == [
        {
            "apiGroups": ["authentication.k8s.io"],
            "resources": ["tokenreviews"],
            "verbs": ["create"],
        }
    ]
    binding = by_key["ClusterRoleBinding", "session-mesh-ate-bridge-tokenreview"]
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "ate-bridge", "namespace": NAMESPACE}
    ]


def test_bridge_trust_sync_publishes_only_the_ca_certificate():
    rbac = yaml.safe_load_all((DEPLOY / "resources/rbac.yaml").read_text())
    by_key = {(d["kind"], d["metadata"]["name"]): d for d in rbac}
    name = "session-mesh-bridge-trust-sync"
    bundles = {
        "apiGroups": ["certificates.k8s.io"],
        "resources": ["clustertrustbundles"],
    }
    assert by_key["ClusterRole", name]["rules"] == [
        {**bundles, "verbs": ["create"]},
        {
            **bundles,
            "resourceNames": ["session-mesh-bridge-ca"],
            "verbs": ["get", "update"],
        },
    ]
    assert by_key["ClusterRoleBinding", name]["subjects"] == [
        {"kind": "ServiceAccount", "name": name, "namespace": NAMESPACE}
    ]
    account, job = yaml.safe_load_all(
        (DEPLOY / "resources/bridge-trust-sync.yaml").read_text()
    )
    assert (account["kind"], account["metadata"]["name"]) == ("ServiceAccount", name)
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == name
    assert "@sha256:" in pod["containers"][0]["image"]
    # The Secret also holds the private key of the meter.
    (secret,) = [v["secret"] for v in pod["volumes"] if "secret" in v]
    assert secret["secretName"] == "broker-meter-tls"
    assert secret["items"] == [{"key": "ca.crt", "path": "ca.crt"}]


def test_bridge_trust_sync_creates_and_corrects_the_bundle():
    mod = _load_script("bridge_trust_sync")
    item = "/apis/certificates.k8s.io/v1/clustertrustbundles/session-mesh-bridge-ca"
    stored, writes = {}, []

    def request(method, path, body=None):
        if method == "GET":
            assert path == item
            return (200, json.loads(json.dumps(stored))) if stored else (404, None)
        assert path == (item if method == "PUT" else item.rpartition("/")[0])
        writes.append(method)
        stored.clear()
        stored.update(body)
        return 200, body

    old, new = (
        f"-----BEGIN CERTIFICATE-----\n{x}\n-----END CERTIFICATE-----\n" for x in "ab"
    )
    assert [mod.sync(request, ca) for ca in (old, old, new, new)] == [
        "created",
        "current",
        "updated",
        "current",
    ]
    assert writes == ["POST", "PUT"]
    assert stored["metadata"] == {"name": "session-mesh-bridge-ca"}
    assert stored["spec"] == {"trustBundle": new}
    for bad in (
        "",
        "PRIVATE KEY\n",
        new + "PRIVATE KEY",
    ):
        try:
            mod.sync(request, bad)
        except SystemExit:
            continue
        raise AssertionError("published an entry that is not a certificate")
