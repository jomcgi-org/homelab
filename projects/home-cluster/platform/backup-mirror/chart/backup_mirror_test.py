"""Check the off-cluster R2 backup mirror chart, Garage grants, and policy."""

import importlib.util
import os
import re
import subprocess
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent
PLATFORM = CHART.parents[1]
NS = "k8s:io.kubernetes.pod.namespace"


def render(*extra_args):
    helm = (
        str(Path(os.environ["HELM_BIN"]).resolve())
        if "HELM_BIN" in os.environ
        else "helm"
    )
    return subprocess.run(
        [
            helm,
            "template",
            "backup-mirror",
            str(CHART),
            "-n",
            "backup-mirror",
            "-f",
            str(CHART / "values.yaml"),
            *extra_args,
        ],
        capture_output=True,
        text=True,
    )


def render_docs(*extra_args):
    result = render(*extra_args)
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def load_values():
    return yaml.safe_load((CHART / "values.yaml").read_text())


def load_garage_init():
    spec = importlib.util.spec_from_file_location(
        "garage_init", PLATFORM / "garage/resources/garage_init.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_default_render_is_staged_off_restricted_and_copy_only():
    docs = render_docs()
    values = load_values()
    assert not any(doc["kind"] == "OnePasswordItem" for doc in docs)

    (cronjob,) = [doc for doc in docs if doc["kind"] == "CronJob"]
    assert cronjob["spec"]["suspend"] is True
    assert cronjob["spec"]["concurrencyPolicy"] == "Forbid"

    pod = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}

    (container,) = pod["containers"]
    assert "@sha256:" in container["image"]
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }

    script = container["command"][-1]
    assert 'case "$RCLONE_CONFIG_R2_ENDPOINT" in' in script
    assert "rclone --config /dev/null --s3-no-check-bucket copy" in script
    # Copy-only invariant: never sync, delete, or purge R2 objects.
    assert not re.search(r"\b(sync|delete|deletefile|purge|moveto|move)\b", script)
    for source in values["sources"]:
        assert f"R2:$R2_BUCKET/{source['prefix']}" in script


def test_unsuspended_without_onepassword_fails_closed():
    result = render("--set", "suspend=false")
    assert result.returncode != 0
    assert "onepassword.enabled must be true" in result.stderr


def test_active_render_uses_admitted_onepassword_item():
    docs = render_docs("--set", "suspend=false", "--set", "onepassword.enabled=true")
    values = load_values()
    (item,) = [doc for doc in docs if doc["kind"] == "OnePasswordItem"]
    assert item["metadata"]["name"] == values["r2"]["secretName"]
    assert item["metadata"]["namespace"] == "backup-mirror"
    expected_path = "/".join(
        [
            "vaults",
            values["onepassword"]["vault"],
            "items",
            values["onepassword"]["item"],
        ]
    )
    assert item["spec"]["itemPath"] == expected_path

    admission_docs = list(
        yaml.safe_load_all((PLATFORM / "onepassword/admission.yaml").read_text())
    )
    allow_cm = next(
        doc
        for doc in admission_docs
        if doc
        and doc["kind"] == "ConfigMap"
        and doc["metadata"]["name"] == "onepassword-allowed-items"
    )
    allowed = allow_cm["data"]["backup-mirror"].splitlines()
    assert expected_path in allowed


def test_garage_readonly_grants_and_secrets_match():
    docs = render_docs()
    values = load_values()
    garage = load_garage_init()
    app = yaml.safe_load((CHART.parent / "application.yaml").read_text())["spec"]

    expected_secrets = [source["secretName"] for source in values["sources"]]
    secrets = [doc for doc in docs if doc["kind"] == "Secret"]
    assert [s["metadata"]["name"] for s in secrets] == expected_secrets
    for secret in secrets:
        assert (
            secret["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
            == "Prune=false,Delete=false"
        )
        assert "data" not in secret and "stringData" not in secret

    (role,) = [doc for doc in docs if doc["kind"] == "Role"]
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": expected_secrets,
            "verbs": ["get", "update"],
        }
    ]
    (binding,) = [doc for doc in docs if doc["kind"] == "RoleBinding"]
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "garage-init", "namespace": "garage"}
    ]

    expected_grants = [
        (source["bucket"], "backup-mirror", source["secretName"], "read")
        for source in values["sources"]
    ]
    actual_grants = [g for g in garage.GRANTS if g[1] == "backup-mirror"]
    assert actual_grants == expected_grants
    for source in values["sources"]:
        assert source["bucket"] in garage.BUCKETS
        assert {
            "kind": "Secret",
            "namespace": "backup-mirror",
            "name": source["secretName"],
            "jsonPointers": ["/data"],
        } in app["ignoreDifferences"]


def test_network_policies_allow_only_garage_r2_and_dns():
    docs = render_docs()
    values = load_values()
    (policy,) = [doc for doc in docs if doc["kind"] == "CiliumNetworkPolicy"]
    spec = policy["spec"]
    assert spec["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert "ingress" not in spec
    assert len(spec["egress"]) == 3

    dns_rule, garage_rule, r2_rule = spec["egress"]
    garage_fqdn = ".".join(["garage", "garage", "svc", "cluster.local"])
    assert dns_rule["toPorts"] == [
        {
            "ports": [{"port": "53", "protocol": "ANY"}],
            "rules": {
                "dns": [
                    {"matchName": values["r2"]["host"]},
                    {"matchName": garage_fqdn},
                ]
            },
        }
    ]
    assert garage_rule == {
        "toEndpoints": [
            {
                "matchLabels": {
                    NS: "garage",
                    "app.kubernetes.io/name": "garage",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "3900", "protocol": "TCP"}]}],
    }
    assert r2_rule == {
        "toFQDNs": [{"matchName": values["r2"]["host"]}],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    }

    garage_policies = list(
        yaml.safe_load_all(
            (PLATFORM / "garage/resources/network-policy.yaml").read_text()
        )
    )
    garage_policy = next(
        doc for doc in garage_policies if doc["metadata"]["name"] == "garage"
    )
    s3_rule = next(
        rule
        for rule in garage_policy["spec"]["ingress"]
        if {"port": "3900", "protocol": "TCP"} in rule["toPorts"][0]["ports"]
        and any(
            ep.get("matchLabels", {}).get(NS) == "backup-mirror"
            for ep in rule["fromEndpoints"]
        )
    )
    assert {
        "matchLabels": {
            NS: "backup-mirror",
            "app.kubernetes.io/name": "backup-mirror",
        }
    } in s3_rule["fromEndpoints"]
