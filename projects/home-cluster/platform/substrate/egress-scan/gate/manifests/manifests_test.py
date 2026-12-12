"""Validate the engine-gate manifests: they render with one replica, give the
gate the identity it needs and the scanner none, and open only the flows that
the design names."""

from __future__ import annotations

import os
import re
import subprocess
from pathlib import Path

import yaml

_HERE = Path(__file__).resolve().parent
_IMAGE = "ghcr.io/jomcgi/homelab/projects/platform-factory/substrate/egress-scan/gate"


def _docs() -> list[dict]:
    out = subprocess.run(
        [os.environ["KUSTOMIZE_BIN"], "build", str(_HERE)],
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    return [d for d in yaml.safe_load_all(out) if d]


def _one(kind: str, name: str) -> dict:
    (found,) = [
        d for d in _docs() if d["kind"] == kind and d["metadata"]["name"] == name
    ]
    return found


def _pod() -> dict:
    return _one("StatefulSet", "engine-gate")["spec"]["template"]["spec"]


def test_statefulset_runs_one_replica() -> None:
    sts = _one("StatefulSet", "engine-gate")
    assert sts["spec"]["replicas"] == 1
    assert sts["spec"]["serviceName"] == "engine-gate"
    assert sts["metadata"]["namespace"] == "ate-system"


def test_image_is_ours_and_pinned_by_digest() -> None:
    # resources_test.py compares the digest with the Bazel image digest.
    image = _pod()["containers"][0]["image"]
    assert re.fullmatch(rf"{re.escape(_IMAGE)}@sha256:[0-9a-f]{{64}}", image), image


def test_pod_is_locked_down() -> None:
    pod = _pod()
    assert pod["automountServiceAccountToken"] is False
    assert pod["serviceAccountName"] == "engine-gate"
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532
    assert pod["securityContext"]["fsGroup"] == 65532
    # The stop takes DrainDelay (5 s) + ShutdownGrace (10 s) + the cleanup. A
    # shorter grace period would kill the gate before it deletes its children.
    assert pod["terminationGracePeriodSeconds"] >= 30
    # The same read login as the live egress-scan Deployment.
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["securityContext"]["seccompProfile"]["type"] == "RuntimeDefault"
    (c,) = pod["containers"]
    sc = c["securityContext"]
    assert sc["allowPrivilegeEscalation"] is False
    assert sc["readOnlyRootFilesystem"] is True
    assert sc["capabilities"]["drop"] == ["ALL"]
    assert not pod.get("hostNetwork") and not pod.get("hostPID")
    assert c["resources"]["requests"] == {"cpu": "50m", "memory": "32Mi"}
    assert "memory" in c["resources"]["limits"]


def test_no_secret_in_the_environment() -> None:
    (c,) = _pod()["containers"]
    assert [e["name"] for e in c["env"]] == ["POD_NAME"]
    assert "envFrom" not in c
    for v in _pod()["volumes"]:
        assert "secret" not in v and "configMap" not in v
    for arg in c["args"]:
        lowered = arg.lower()
        assert not any(w in lowered for w in ("token=", "secret", "password", "key="))


def test_identity_comes_from_projected_volumes() -> None:
    volumes = {v["name"]: v["projected"]["sources"][0] for v in _pod()["volumes"]}
    token = volumes["ate-token"]["serviceAccountToken"]
    assert token["audience"] == "api.ate-system.svc"
    assert token["expirationSeconds"] == 3600
    cert = volumes["router"]["podCertificate"]
    assert cert["signerName"] == "podidentity.podcert.ate.dev/identity"
    ca = volumes["router-ca"]["clusterTrustBundle"]
    assert ca["signerName"] == "servicedns.podcert.ate.dev/identity"
    mounts = {
        m["name"]: m["mountPath"] for m in _pod()["containers"][0]["volumeMounts"]
    }
    assert mounts == {
        "ate-token": "/var/run/ate",
        "router": "/var/run/router",
        "router-ca": "/var/run/router-ca",
    }
    assert all(m.get("readOnly") for m in _pod()["containers"][0]["volumeMounts"])


def test_service_exposes_only_the_scan_port() -> None:
    svc = _one("Service", "engine-gate")
    assert [(p["name"], p["port"]) for p in svc["spec"]["ports"]] == [("scan", 8080)]
    assert svc["spec"]["selector"] == {"app": "engine-gate"}


def test_scan_port_is_open_to_the_scanner_only() -> None:
    policy = _one("CiliumNetworkPolicy", "engine-gate")["spec"]
    assert policy["endpointSelector"]["matchLabels"] == {"app": "engine-gate"}
    (rule,) = policy["ingress"]
    assert rule["fromEndpoints"] == [{"matchLabels": {"app": "egress-scan"}}]
    assert rule["toPorts"] == [{"ports": [{"port": "8080", "protocol": "TCP"}]}]


def test_gate_egress_is_the_api_and_the_router_only() -> None:
    policy = _one("CiliumNetworkPolicy", "engine-gate")["spec"]
    reached = sorted(
        (r["toEndpoints"][0]["matchLabels"]["app"], p["port"])
        for r in policy["egress"]
        for p in r["toPorts"][0]["ports"]
    )
    # DNS is open to every pod by the cluster-wide default-deny.
    assert reached == [("ate-api-server", "443"), ("atenet-router", "8443")]
    for rule in policy["egress"]:
        assert len(rule) == 2  # no toEntities, toCIDR or toFQDNs
        assert len(rule["toEndpoints"]) == 1


def test_api_server_admits_the_gate_on_443() -> None:
    policy = _one("CiliumNetworkPolicy", "ate-api-server-engine-gate")["spec"]
    assert policy["endpointSelector"]["matchLabels"] == {"app": "ate-api-server"}
    (rule,) = policy["ingress"]
    assert rule["fromEndpoints"] == [{"matchLabels": {"app": "engine-gate"}}]
    assert rule["toPorts"][0]["ports"] == [{"port": "443", "protocol": "TCP"}]


def test_scanner_gets_one_egress_rule_and_no_grant() -> None:
    docs = _docs()
    policy = _one("CiliumNetworkPolicy", "egress-scan-to-engine-gate")["spec"]
    (rule,) = policy["egress"]
    assert rule["toEndpoints"] == [{"matchLabels": {"app": "engine-gate"}}]
    assert rule["toPorts"][0]["ports"] == [{"port": "8080", "protocol": "TCP"}]
    # The scanner gets no ServiceAccount, no binding and no router rule here.
    assert not [
        d
        for d in docs
        if d["kind"] in ("ServiceAccount", "Role", "RoleBinding", "ClusterRoleBinding")
        and "egress-scan" in d["metadata"]["name"]
    ]


def test_prometheus_reaches_only_the_admin_port() -> None:
    policy = _one("CiliumClusterwideNetworkPolicy", "prometheus-scrape-engine-gate")[
        "spec"
    ]
    (rule,) = policy["ingress"]
    assert rule["toPorts"][0]["ports"] == [{"port": "9090", "protocol": "TCP"}]


def test_ports_are_named_as_the_policies_assume() -> None:
    # Cilium matches a port number. A rename of "admin" or "scan", or a change
    # of a number, must not open a port to a source that was not meant to have
    # it: the scan port belongs to the scanner and the admin port to Prometheus.
    (c,) = _pod()["containers"]
    ports = {p["name"]: p["containerPort"] for p in c["ports"]}
    assert ports == {"scan": 8080, "admin": 9090}
    assert c["readinessProbe"]["httpGet"]["port"] == "admin"
    assert c["livenessProbe"]["httpGet"]["port"] == "admin"
    scan_policy = _one("CiliumNetworkPolicy", "engine-gate")["spec"]["ingress"]
    scrape = _one("CiliumClusterwideNetworkPolicy", "prometheus-scrape-engine-gate")[
        "spec"
    ]["ingress"]
    allowed: dict[str, list[str]] = {}
    for rule in scan_policy + scrape:
        sources = [
            m["matchLabels"].get("app") or m["matchLabels"]["app.kubernetes.io/name"]
            for m in rule["fromEndpoints"]
        ]
        for p in rule["toPorts"][0]["ports"]:
            allowed.setdefault(p["port"], []).extend(sources)
    assert allowed == {"8080": ["egress-scan"], "9090": ["prometheus"]}
    # The Service reaches the scan port by name and exposes nothing else.
    (sp,) = _one("Service", "engine-gate")["spec"]["ports"]
    assert sp["targetPort"] == "scan" and ports["scan"] == int(sp["port"])


_SA = "object.spec.?serviceAccountName.orValue('')"
_ALIAS = "object.spec.?serviceAccount.orValue('')"
_TPL_SA = "object.spec.template.spec.?serviceAccountName.orValue('')"
_TPL_ALIAS = "object.spec.template.spec.?serviceAccount.orValue('')"


def _clauses_hold(expression: str, fields: list[str]) -> bool:
    """True when the expression is exactly `field != 'engine-gate'` for each
    field, joined by `&&`: a deny of every spelling of the ServiceAccount."""
    clauses = [c.strip() for c in " ".join(expression.split()).split("&&")]
    return clauses == [f"{f} != 'engine-gate'" for f in fields]


def test_clause_check_rejects_a_weakened_expression() -> None:
    # Mutations of the pods expression: each must fail the check, so that the
    # test below cannot pass on a policy that lets a spelling through.
    good = f"{_SA} != 'engine-gate' && {_ALIAS} != 'engine-gate'"
    assert _clauses_hold(good, [_SA, _ALIAS])
    for bad in (
        f"{_SA} != 'engine-gate'",  # the alias clause is gone
        f"{_ALIAS} != 'engine-gate'",  # the name clause is gone
        f"{_SA} == 'engine-gate' && {_ALIAS} != 'engine-gate'",  # direction
        f"{_SA} != 'engine-gate' || {_ALIAS} != 'engine-gate'",  # or
        f"{_SA} != 'engine-gate' && {_ALIAS} != 'engine-gate' && true",
        f"{_SA} != 'other' && {_ALIAS} != 'engine-gate'",
    ):
        assert not _clauses_hold(bad, [_SA, _ALIAS]), bad


def test_only_argocd_may_run_a_pod_as_the_gate() -> None:
    argocd = "system:serviceaccount:argocd:argocd-application-controller"
    sts = "system:serviceaccount:kube-system:statefulset-controller"
    gc = "system:serviceaccount:kube-system:generic-garbage-collector"
    # name: (resources, exempt identities, fields the expression must deny)
    shapes = {
        # No controller creates a ServiceAccount for ArgoCD.
        "engine-gate-serviceaccount": (
            {"serviceaccounts"},
            {argocd},
            ["object.metadata.name"],
        ),
        "engine-gate-pods": ({"pods"}, {argocd, sts, gc}, [_SA, _ALIAS]),
        "engine-gate-workloads": (
            {"statefulsets", "deployments", "replicasets", "daemonsets", "jobs"},
            {argocd, sts, gc},
            [_TPL_SA, _TPL_ALIAS],
        ),
    }
    for name, (resources, exempt, fields) in shapes.items():
        policy = _one("ValidatingAdmissionPolicy", name)["spec"]
        binding = _one("ValidatingAdmissionPolicyBinding", name)["spec"]
        assert policy["failurePolicy"] == "Fail"
        assert binding["policyName"] == name
        assert binding["validationActions"] == ["Deny"]
        selector = policy["matchConstraints"]["namespaceSelector"]["matchLabels"]
        assert selector == {"kubernetes.io/metadata.name": "ate-system"}
        rules = policy["matchConstraints"]["resourceRules"]
        assert {r for rule in rules for r in rule["resources"]} == resources
        for rule in rules:
            assert set(rule["operations"]) == {"CREATE", "UPDATE"}
        (cond,) = policy["matchConditions"]
        assert (
            set(re.findall(r"'(system:serviceaccount:[^']+)'", cond["expression"]))
            == exempt
        )
        assert " ".join(cond["expression"].split()).startswith(
            "!(request.userInfo.username in ["
        )
        (check,) = policy["validations"]
        assert _clauses_hold(check["expression"], fields), check["expression"]


def test_nothing_is_cluster_scoped_except_the_scrape_rule_and_the_guards() -> None:
    kinds = {
        (d["kind"], d["metadata"]["name"])
        for d in _docs()
        if "namespace" not in d["metadata"]
    }
    assert kinds == {
        ("CiliumClusterwideNetworkPolicy", "prometheus-scrape-engine-gate"),
        *{
            (kind, f"engine-gate-{shape}")
            for kind in (
                "ValidatingAdmissionPolicy",
                "ValidatingAdmissionPolicyBinding",
            )
            for shape in ("serviceaccount", "pods", "workloads")
        },
    }


def test_scrape_requires_both_the_prometheus_namespace_and_pod_label() -> None:
    spec = _one("CiliumClusterwideNetworkPolicy", "prometheus-scrape-engine-gate")[
        "spec"
    ]
    namespace = "k8s:io.kubernetes.pod.namespace"
    name = "app.kubernetes.io/name"
    (rule,) = spec["ingress"]
    assert set(rule) == {"fromEndpoints", "toPorts"}
    for labels, allowed in [
        ({namespace: "prometheus", name: "prometheus", "app": "other"}, True),
        ({name: "prometheus"}, False),
        ({namespace: "ate-system", name: "prometheus"}, False),
        ({namespace: "prometheus", "app": "prometheus", name: "other"}, False),
    ]:
        assert (
            any(
                peer["matchLabels"].items() <= labels.items()
                for peer in rule["fromEndpoints"]
            )
            == allowed
        )
    assert rule["toPorts"] == [{"ports": [{"port": "9090", "protocol": "TCP"}]}]
