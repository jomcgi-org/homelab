"""Render the factory overlay to guard the status-replay repair's compatibility boundary."""

import os
import re
import subprocess
from pathlib import Path

import pytest
import yaml


@pytest.fixture(scope="module")
def resources():
    chart = Path(__file__).resolve().parent
    result = subprocess.run(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "argocd",
            str(chart),
            "--namespace",
            "argocd",
            "-f",
            str(chart / "values.yaml"),
            "-f",
            str(chart / "values-factory.yaml"),
        ],
        capture_output=True,
        text=True,
        timeout=120,
        check=True,
    )
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(result.stdout)
        if doc
    }


def test_every_argo_component_uses_fixed_vendor_image(resources):
    images = {
        c["image"]
        for doc in resources.values()
        for field in ("containers", "initContainers")
        for c in doc.get("spec", {}).get("template", {}).get("spec", {}).get(field, [])
    }
    argo = {image for image in images if "argoproj/argocd:" in image}
    assert len(argo) == 1
    version = tuple(
        map(
            int,
            re.search(
                r":v(\d+)\.(\d+)\.(\d+)(?:@sha256:[0-9a-f]{64})?$", argo.pop()
            ).groups(),
        )
    )
    # Supported 3.6 patch line (retains upstream #28201); don't fall back to
    # the chart's older appVersion or upgrade major/minor without migration review.
    assert version[:2] == (3, 6) and version[2] >= 7
    assert any(i.startswith("docker.io/library/redis:7.2.11-alpine@") for i in images)


def test_unused_components_do_not_run(resources):
    names = {name for _, name in resources}
    assert not [n for n in names if "dex" in n or "notifications" in n]
    controller = resources["Deployment", "argocd-applicationset-controller"]
    assert controller["spec"]["replicas"] == 0


def test_large_crds_use_server_side_apply(resources):
    crds = [
        doc
        for (kind, _), doc in resources.items()
        if kind == "CustomResourceDefinition"
    ]
    assert {doc["metadata"]["name"] for doc in crds} == {
        "applications.argoproj.io",
        "applicationsets.argoproj.io",
        "appprojects.argoproj.io",
    }
    for doc in crds:
        assert (
            "ServerSideApply=true"
            in doc["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
        )


CONTROLLER = "argocd-application-controller"
# Argo CD deletes each of these objects when it leaves this render. Argo CD then
# cannot restart, or cannot apply the commit that brings the object back.
NEEDED = {
    ("ClusterRole", CONTROLLER),
    ("ClusterRoleBinding", CONTROLLER),
    ("ConfigMap", "argocd-cm"),
    ("ConfigMap", "argocd-gpg-keys-cm"),
    ("ConfigMap", "argocd-redis-health-configmap"),
    ("ConfigMap", "argocd-ssh-known-hosts-cm"),
    ("Deployment", "argocd-redis"),
    ("Deployment", "argocd-repo-server"),
    ("Secret", "argocd-secret"),
    ("Service", "argocd-redis"),
    ("Service", "argocd-repo-server"),
    ("ServiceAccount", CONTROLLER),
    ("ServiceAccount", "argocd-repo-server"),
    ("StatefulSet", CONTROLLER),
}


def test_render_keeps_what_argo_cd_needs_to_apply_a_fix(resources):
    assert not NEEDED - resources.keys()
    for kind, name in NEEDED:
        if kind in ("Deployment", "StatefulSet"):
            assert resources[kind, name]["spec"]["replicas"] >= 1, name
    pod = resources["StatefulSet", CONTROLLER]["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == CONTROLLER
    assert pod["automountServiceAccountToken"] is True
    binding = resources["ClusterRoleBinding", CONTROLLER]
    assert binding["roleRef"]["name"] == CONTROLLER
    account = {"kind": "ServiceAccount", "name": CONTROLLER, "namespace": "argocd"}
    assert account in binding["subjects"]
    everything = {"apiGroups": ["*"], "resources": ["*"], "verbs": ["*"]}
    assert everything in resources["ClusterRole", CONTROLLER]["rules"]


def test_application_set_lease_permissions_do_not_expand(resources):
    rules = resources["Role", "argocd-applicationset-controller"]["rules"]
    leases = [rule for rule in rules if rule["apiGroups"] == ["coordination.k8s.io"]]
    assert leases == [
        {
            "apiGroups": ["coordination.k8s.io"],
            "resources": ["leases"],
            "verbs": ["create"],
        },
        {
            "apiGroups": ["coordination.k8s.io"],
            "resources": ["leases"],
            "resourceNames": ["58ac56fa.applicationsets.argoproj.io"],
            "verbs": ["get", "update", "create"],
        },
    ]


def test_factory_hostname_and_oidc():
    chart = Path(__file__).resolve().parent
    result = subprocess.run(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "argocd",
            str(chart),
            "--namespace",
            "argocd",
            "-f",
            str(chart / "values.yaml"),
            "-f",
            str(chart / "values-factory.yaml"),
        ],
        capture_output=True,
        text=True,
        timeout=120,
        check=True,
    )
    docs = [doc for doc in yaml.safe_load_all(result.stdout) if doc]
    route = next(doc for doc in docs if doc["kind"] == "HTTPRoute")
    assert route["spec"]["hostnames"] == ["factory-argocd.jomcgi.dev"]
    assert route["spec"]["parentRefs"][0]["namespace"] == "edge"
    cm = next(
        doc
        for doc in docs
        if doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == "argocd-cm"
    )
    assert cm["data"]["url"] == "https://factory-argocd.jomcgi.dev"
    oidc = yaml.safe_load(cm["data"]["oidc.config"])
    assert oidc["clientID"] == "factory-argocd"
    assert (
        oidc["issuer"]
        == "https://factory-auth.jomcgi.dev/application/o/factory-argocd/"
    )
    assert oidc["clientSecret"] == "$argocd-authentik-oidc:client-secret"


def test_server_mounts_factory_auth_internal_ca(resources):
    pod_spec = resources["Deployment", "argocd-server"]["spec"]["template"]["spec"]
    server = next(c for c in pod_spec["containers"] if c["name"] == "server")
    assert {
        "name": "SSL_CERT_FILE",
        "value": "/etc/ssl/factory-auth-ca/ca.crt",
    } in server["env"]
    assert {
        "name": "factory-auth-ca",
        "mountPath": "/etc/ssl/factory-auth-ca",
        "readOnly": True,
    } in server["volumeMounts"]
    assert {
        "name": "factory-auth-ca",
        "projected": {
            "sources": [
                {
                    "clusterTrustBundle": {
                        "name": "factory-auth-internal",
                        "path": "ca.crt",
                    }
                }
            ]
        },
    } in pod_spec["volumes"]


def test_redis_drops_old_entries_before_the_kernel_kills_it(resources):
    pod = resources["Deployment", "argocd-redis"]["spec"]["template"]["spec"]
    (redis,) = pod["containers"]
    options = dict(zip(redis["args"], redis["args"][1:]))
    assert options["--maxmemory-policy"] == "allkeys-lru"
    maximum = int(options["--maxmemory"].removesuffix("mb"))
    limit = int(redis["resources"]["limits"]["memory"].removesuffix("Mi"))
    # Fragmentation comes on top of the maximum.
    assert 0 < 1.5 * maximum <= limit


def test_factory_admin_groups():
    values = yaml.safe_load(Path(__file__).with_name("values-factory.yaml").read_text())
    policy = values["argo-cd"]["configs"]["rbac"]["policy.csv"]
    assert set(policy.splitlines()) == {
        "g, authentik Admins, role:admin",
        "g, factory-operators, role:admin",
    }


def test_healer_permissions(resources):
    assert (
        resources["ConfigMap", "argocd-cm"]["data"]["accounts.sync-healer"] == "apiKey"
    )
    data = resources["ConfigMap", "argocd-rbac-cm"]["data"]
    assert not data.get("policy.default")
    grants = {
        tuple(field.strip() for field in line.split(","))
        for key, policy in data.items()
        if key.startswith("policy.") and key.endswith(".csv")
        for line in policy.splitlines()
        if "sync-healer" in line
    }
    assert grants == {
        ("p", "sync-healer", "applications", verb, f"default/{name}", "allow")
        for name in ("grafana", "sync-healer-test")
        for verb in ("get", "sync")
    }


def test_healer_operation_admission_precedes_activation(resources):
    name = "argocd-sync-healer"
    policy = resources["ValidatingAdmissionPolicy", name]
    binding = resources["ValidatingAdmissionPolicyBinding", name]
    assert policy["spec"]["failurePolicy"] == "Fail"
    assert binding["spec"] == {"policyName": name, "validationActions": ["Deny"]}
    for resource in (policy, binding):
        assert (
            int(resource["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]) < 0
        )
    checks = [rule["expression"] for rule in policy["spec"]["validations"]]
    assert "request.name in ['grafana', 'sync-healer-test']" in checks[2]
    assert "oldObject.metadata.resourceVersion" in checks[0]
    assert (
        "object.operation.sync.revisions == oldObject.status.sync.revisions"
        in checks[1]
    )
    assert (
        "object.operation.sync.revision == oldObject.status.sync.revision" in checks[1]
    )


def test_healer_operation_guards(resources):
    policies = {
        k[1]: v["spec"]
        for k, v in resources.items()
        if k[0] == "ValidatingAdmissionPolicy"
    }
    sync = " ".join(
        rule["expression"] for rule in policies["argocd-sync-healer"]["validations"]
    )
    for guard in (
        "!object.operation.sync.prune",
        "!object.operation.sync.syncStrategy.apply.force",
        "syncOptions.all",
        "!has(object.operation.sync.manifests)",
    ):
        assert guard in sync
    assert (
        resources["ConfigMap", "argocd-cm"]["data"]["accounts.sync-healer.enabled"]
        == "false"
    )


def test_healer_enrollment_matches_admission(resources):
    # The account's grants are the enrollment; admission admits healer
    # operations on the same apps only.
    policy = resources["ConfigMap", "argocd-rbac-cm"]["data"]["policy.healer.csv"]
    enrolled = {
        line.split(",")[4].strip().removeprefix("default/")
        for line in policy.splitlines()
        if line.strip()
    }
    checks = " ".join(
        rule["expression"]
        for rule in resources["ValidatingAdmissionPolicy", "argocd-sync-healer"][
            "spec"
        ]["validations"]
    )
    names = re.search(r"request\.name in \[([^\]]*)\]", checks).group(1)
    assert {name.strip(" '") for name in names.split(",")} == enrolled
