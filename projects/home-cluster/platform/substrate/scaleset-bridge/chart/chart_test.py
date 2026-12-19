"""Validate the bazel-scaleset Helm chart against PLAT-1, PLAT-11, and admission policy."""

from __future__ import annotations

import os
import re
import subprocess
from pathlib import Path

import yaml

_HERE = Path(__file__).resolve().parent
_FAKE_DIGEST = "sha256:" + "a" * 64


def _render() -> list[dict]:
    out = subprocess.check_output(
        [
            os.environ["HELM_BIN"],
            "template",
            "bazel-scaleset",
            str(_HERE),
            "--namespace",
            "ate-system",
            "-f",
            os.environ["DEPLOY_VALUES"],
            "--set-string",
            f"image.digest={_FAKE_DIGEST}",
        ],
        text=True,
    )
    return [d for d in yaml.safe_load_all(out) if d]


def _one(docs: list[dict], kind: str, name: str) -> dict:
    (found,) = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    return found


def test_deployment_is_restricted_digest_pinned_and_uses_p384() -> None:
    docs = _render()
    dep = _one(docs, "Deployment", "bazel-scaleset-bridge")
    assert dep["metadata"]["namespace"] == "ate-system"
    assert dep["spec"]["replicas"] == 1
    assert dep["spec"]["strategy"] == {"type": "Recreate"}

    pod = dep["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "bazel-scaleset-bridge"
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["fsGroup"] == 65532
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]

    (container,) = pod["containers"]
    assert re.search(r"@sha256:[0-9a-f]{64}$", container["image"])
    assert "--max-runners=4" in container["args"]
    sc = container["securityContext"]
    assert sc["allowPrivilegeEscalation"] is False
    assert sc["readOnlyRootFilesystem"] is True
    assert sc["capabilities"] == {"drop": ["ALL"]}

    volumes = {v["name"]: v for v in pod["volumes"]}
    (cert_src,) = volumes["router-cert"]["projected"]["sources"]
    assert cert_src["podCertificate"]["keyType"] == "ECDSAP384"
    (token_src,) = volumes["ate-token"]["projected"]["sources"]
    assert token_src["serviceAccountToken"]["audience"] == "api.ate-system.svc"
    assert volumes["github-app"]["secret"]["secretName"] == "bazel-runners-github-app"
    assert volumes["github-app"]["secret"]["defaultMode"] == 0o440


def test_onepassword_item_is_admitted_for_ate_system() -> None:
    docs = _render()
    item = _one(docs, "OnePasswordItem", "bazel-runners-github-app")
    assert item["metadata"]["namespace"] == "ate-system"
    item_path = item["spec"]["itemPath"]

    admission_docs = [
        d
        for d in yaml.safe_load_all(
            Path(os.environ["ONEPASSWORD_ADMISSION"]).read_text()
        )
        if d
    ]
    allow_cm = _one(admission_docs, "ConfigMap", "onepassword-allowed-items")
    allowed = [
        line.strip()
        for line in allow_cm["data"]["ate-system"].splitlines()
        if line.strip()
    ]
    assert item_path in allowed


def test_network_policies_restrict_bridge_to_api_router_and_github_actions() -> None:
    docs = _render()
    bridge_np = _one(docs, "CiliumNetworkPolicy", "bazel-scaleset-bridge")["spec"]
    assert bridge_np["endpointSelector"]["matchLabels"] == {
        "app": "bazel-scaleset-bridge"
    }
    assert "ingress" not in bridge_np
    dns, api, router, github = bridge_np["egress"]
    assert dns["toPorts"][0]["rules"]["dns"] == github["toFQDNs"]
    assert api["toEndpoints"] == [{"matchLabels": {"app": "ate-api-server"}}]
    assert api["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
    assert router["toEndpoints"] == [{"matchLabels": {"app": "atenet-router"}}]
    assert router["toPorts"] == [{"ports": [{"port": "8443", "protocol": "TCP"}]}]
    assert github["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]

    api_in = _one(docs, "CiliumNetworkPolicy", "ate-api-server-bazel-scaleset-bridge")[
        "spec"
    ]
    assert api_in["endpointSelector"]["matchLabels"] == {"app": "ate-api-server"}
    (rule,) = api_in["ingress"]
    assert rule["fromEndpoints"] == [{"matchLabels": {"app": "bazel-scaleset-bridge"}}]
    assert rule["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
