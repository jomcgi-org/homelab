"""Pin the corpus chart: off by default, one read-only identity, listed peers."""

import os
from pathlib import Path
import subprocess

import pytest
import yaml

CHART = Path(__file__).resolve().parent
REPO = CHART.parents[3]
DIGEST = "sha256:" + "0" * 64
ON = f"enabled=true,image.digest={DIGEST}"
ROUTED = ON + ",route.enabled=true"
VAULT = "k8s-homelab"
# Secret name: 1Password item.
# The grimoire Application owns ghcr-imagepull-secret, so the chart renders
# no item for it.
ITEMS = {
    "grimoire-corpus-turnstile": "grimoire-corpus-turnstile",
    "grimoire-corpus-admission": "grimoire-corpus-admission",
}
DNS = {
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
            "rules": {"dns": [{"matchPattern": "*"}]},
        }
    ],
}


def peer(labels, port):
    return frozenset(labels.items()), port


EDGE = peer(
    {
        "k8s:io.kubernetes.pod.namespace": "edge",
        "gateway.envoyproxy.io/owning-gateway-name": "edge",
        "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
    },
    "8080",
)
DATABASE = peer(
    {"k8s:io.kubernetes.pod.namespace": "grimoire", "cnpg.io/cluster": "grimoire"},
    "5432",
)
GARAGE = peer(
    {"k8s:io.kubernetes.pod.namespace": "garage", "app.kubernetes.io/name": "garage"},
    "3900",
)
TURNSTILE = ("fqdn:challenges.cloudflare.com", "443")


def helm(*values):
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "grimoire-corpus",
        str(CHART),
        "--namespace",
        "grimoire",
    ]
    for value in values:
        command += ["--set", value]
    return subprocess.run(command, capture_output=True, text=True)


def render(*values):
    result = helm(*values)
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def by_kind(docs, kind):
    return {doc["metadata"]["name"]: doc for doc in docs if doc["kind"] == kind}


def kinds(docs):
    return sorted((doc["kind"], doc["metadata"]["name"]) for doc in docs)


def peers(rule, selectors):
    ports = [port for entry in rule["toPorts"] for port in entry["ports"]]
    assert len(ports) == 1, rule
    assert ports[0]["protocol"] == "TCP", rule
    if "toFQDNs" in rule:
        assert set(rule) == {"toFQDNs", "toPorts"}, rule
        # Exact names only: a pattern would reach other hosts.
        assert all(set(name) == {"matchName"} for name in rule["toFQDNs"]), rule
        return {
            (f"fqdn:{name['matchName']}", ports[0]["port"]) for name in rule["toFQDNs"]
        }
    assert set(rule) == {selectors, "toPorts"}, rule
    return {
        peer(selector["matchLabels"], ports[0]["port"]) for selector in rule[selectors]
    }


def egress_peers(policy):
    egress = policy["spec"]["egress"]
    assert egress.count(DNS) == 1
    reached = set()
    for rule in egress:
        if rule != DNS:
            reached |= peers(rule, "toEndpoints")
    return reached


def test_the_default_render_is_empty():
    # No workload, no route and no 1Password item: nothing at all.
    assert render() == []
    assert render(f"image.digest={DIGEST}") == []


def test_the_deployed_application_sets_neither_switch():
    application = yaml.safe_load(
        (REPO / "projects/grimoire/corpus/deploy/application.yaml").read_text()
    )
    source = application["spec"]["source"]
    assert source["chart"] == "grimoire-corpus"
    assert source["helm"] == {"releaseName": "grimoire-corpus"}
    assert application["spec"]["destination"]["namespace"] == "grimoire"
    # The grimoire Application owns the namespace object. This one must not
    # create or label it, and it must prune down to its empty off render.
    policy = application["spec"]["syncPolicy"]
    assert "managedNamespaceMetadata" not in policy
    assert "CreateNamespace=true" not in policy["syncOptions"]
    assert policy["automated"] == {"prune": True, "selfHeal": True, "allowEmpty": True}
    values = yaml.safe_load((CHART / "values.yaml").read_text())
    assert values["enabled"] is False
    assert values["route"]["enabled"] is False


def test_the_route_needs_the_workload():
    result = helm(f"route.enabled=true,image.digest={DIGEST}")
    assert result.returncode != 0
    assert "route.enabled requires enabled" in result.stderr


def test_the_first_switch_renders_the_workload_without_a_route():
    docs = render(ON)
    assert kinds(docs) == sorted(
        [
            ("CiliumNetworkPolicy", "grimoire-corpus"),
            ("Deployment", "grimoire-corpus"),
            ("Service", "grimoire-corpus"),
        ]
        + [("OnePasswordItem", name) for name in ITEMS]
    )
    service = by_kind(docs, "Service")["grimoire-corpus"]["spec"]
    assert service["selector"] == {"app.kubernetes.io/name": "grimoire-corpus"}
    assert service["ports"] == [{"name": "http", "port": 8080, "targetPort": "http"}]


def test_each_secret_item_is_declared_and_allowed_in_the_namespace():
    items = by_kind(render(ON), "OnePasswordItem")
    admission = next(
        doc
        for doc in yaml.safe_load_all(
            (
                REPO / "projects/home-cluster/platform/onepassword/admission.yaml"
            ).read_text()
        )
        if doc["kind"] == "ConfigMap"
    )
    allowed = admission["data"]["grimoire"].split()
    for name, item in ITEMS.items():
        path = f"vaults/{VAULT}/items/{item}"
        assert items[name]["metadata"]["namespace"] == "grimoire"
        assert items[name]["spec"] == {"itemPath": path}
        assert path in allowed
    assert "ghcr-imagepull-secret" not in items


def test_the_pod_is_the_api_identity_with_the_read_only_login():
    deployment = by_kind(render(ON), "Deployment")["grimoire-corpus"]
    pod = deployment["spec"]["template"]["spec"]
    # The database and Garage admit this ServiceAccount of data/resources.
    assert pod["serviceAccountName"] == "grimoire-api"
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 65532,
        "runAsGroup": 65532,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    (container,) = pod["containers"]
    assert container["image"] == (
        f"ghcr.io/jomcgi/homelab/projects/grimoire/corpus@{DIGEST}"
    )
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert "command" not in container and "args" not in container
    # Room for a few concurrent image renders of about 190 MiB each.
    assert container["resources"] == {
        "requests": {"cpu": "50m", "memory": "192Mi"},
        "limits": {"memory": "1Gi"},
    }
    env = {item["name"]: item for item in container["env"]}
    assert env["DATABASE_URL"]["value"] == (
        "postgresql+psycopg://grimoire_corpus:$(DATABASE_PASSWORD)"
        "@grimoire-rw.grimoire.svc:5432/grimoire?sslmode=require"
    )
    # Kubernetes expands $(NAME) only from an earlier entry.
    names = list(env)
    assert names.index("DATABASE_PASSWORD") < names.index("DATABASE_URL")
    references = {
        name: (
            item["valueFrom"]["secretKeyRef"]["name"],
            item["valueFrom"]["secretKeyRef"]["key"],
        )
        for name, item in env.items()
        if "valueFrom" in item
    }
    assert references == {
        "DATABASE_PASSWORD": ("grimoire-corpus-login", "password"),
        "TURNSTILE_SECRET_KEY": ("grimoire-corpus-turnstile", "secret-key"),
        "GRIMOIRE_ADMISSION_KEY": ("grimoire-corpus-admission", "cookie-key"),
    }
    assert set(env) == set(references) | {"DATABASE_URL"}
    # No read-write login and no worker bucket key reaches the pod.
    rendered = yaml.safe_dump(deployment)
    for name in ("grimoire-api-login", "grimoire-worker-login", "grimoire-worker-s3"):
        assert name not in rendered


def test_the_pod_imports_the_two_image_storage_secrets():
    deployment = by_kind(render(ON), "Deployment")["grimoire-corpus"]
    (container,) = deployment["spec"]["template"]["spec"]["containers"]
    # The read-only source key as is, and the derivatives key under its
    # prefix. Neither is optional: both Secrets are placeholders that the
    # grimoire Application creates and garage-init may update.
    assert container["envFrom"] == [
        {"secretRef": {"name": "grimoire-api-s3"}},
        {"prefix": "DERIVATIVES_", "secretRef": {"name": "grimoire-derivatives-s3"}},
    ]
    storage = [
        doc
        for doc in yaml.safe_load_all(
            (REPO / "projects/grimoire/data/resources/storage.yaml").read_text()
        )
        if doc
    ]
    secrets = by_kind(storage, "Secret")
    (role,) = [doc for doc in storage if doc["kind"] == "Role"]
    for source in container["envFrom"]:
        name = source["secretRef"]["name"]
        assert secrets[name]["metadata"]["namespace"] == "grimoire"
        assert name in role["rules"][0]["resourceNames"]


def assert_policy_selects_deployment(spec, deployment):
    assert spec["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "grimoire-corpus"}
    }
    assert spec["endpointSelector"] == deployment["selector"], (
        "deployment selector mismatch"
    )
    labels = deployment["template"]["metadata"]["labels"]
    assert spec["endpointSelector"]["matchLabels"].items() <= labels.items(), (
        "pod labels mismatch"
    )


def test_policy_check_rejects_a_deployment_outside_its_selector():
    docs = render(ON)
    deployment = by_kind(docs, "Deployment")["grimoire-corpus"]["spec"]
    policy = by_kind(docs, "CiliumNetworkPolicy")["grimoire-corpus"]["spec"]
    # Keep the Deployment internally consistent while moving its pods outside the policy.
    deployment["selector"]["matchLabels"]["app.kubernetes.io/name"] = "other"
    deployment["template"]["metadata"]["labels"]["app.kubernetes.io/name"] = "other"
    with pytest.raises(AssertionError, match="deployment selector mismatch"):
        assert_policy_selects_deployment(policy, deployment)


def test_the_policy_admits_the_edge_and_reaches_only_the_listed_peers():
    docs = render(ON)
    deployment = by_kind(docs, "Deployment")["grimoire-corpus"]["spec"]
    policy = by_kind(docs, "CiliumNetworkPolicy")["grimoire-corpus"]
    spec = policy["spec"]
    assert_policy_selects_deployment(spec, deployment)
    assert spec["enableDefaultDeny"] == {"ingress": True, "egress": True}
    (ingress,) = spec["ingress"]
    assert peers(ingress, "fromEndpoints") == {EDGE}
    assert egress_peers(policy) == {DATABASE, GARAGE, TURNSTILE}
    # No exception widens the policy.
    assert "annotations" not in policy["metadata"]
    text = yaml.safe_dump(spec)
    for word in ("world", "toCIDR", "toEntities", "0.0.0.0"):
        assert word not in text


def test_the_service_account_policy_adds_no_peer():
    # The pod runs as grimoire-api, so that identity's policy in
    # data/resources selects it too. Cilium adds the two policies together.
    shared = by_kind(
        [
            doc
            for doc in yaml.safe_load_all(
                (REPO / "projects/grimoire/data/resources/policy.yaml").read_text()
            )
            if doc
        ],
        "CiliumNetworkPolicy",
    )["grimoire-api"]
    assert shared["spec"]["endpointSelector"] == {
        "matchLabels": {"io.cilium.k8s.policy.serviceaccount": "grimoire-api"}
    }
    assert "ingress" not in shared["spec"]
    # The shared policy leaves the namespace off its same-namespace selector.
    database = peer({"cnpg.io/cluster": "grimoire"}, "5432")
    assert egress_peers(shared) == {database, GARAGE}


def test_the_second_switch_adds_only_the_route():
    docs = render(ROUTED)
    assert kinds(docs) == sorted(kinds(render(ON)) + [("HTTPRoute", "grimoire-corpus")])
    route = by_kind(docs, "HTTPRoute")["grimoire-corpus"]["spec"]
    assert route["hostnames"] == ["grimoire.jomcgi.dev"]
    assert route["parentRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "Gateway",
            "name": "edge",
            "namespace": "edge",
        }
    ]
    (rule,) = route["rules"]
    assert rule["matches"] == [
        {"path": {"type": "PathPrefix", "value": "/api/grimoire"}}
    ]
    assert rule["backendRefs"] == [
        {
            "group": "",
            "kind": "Service",
            "name": "grimoire-corpus",
            "port": 8080,
            "weight": 1,
        }
    ]
    # No filter and no policy of its own: the Gateway's sign-in applies.
    assert "filters" not in rule


@pytest.mark.parametrize("digest", ["", "latest", "sha256:abc"])
def test_an_enabled_render_needs_a_built_digest(digest):
    result = helm(f"enabled=true,image.digest={digest}")
    assert result.returncode != 0
    assert "image.digest" in result.stderr
