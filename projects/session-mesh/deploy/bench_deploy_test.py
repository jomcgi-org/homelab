"""Render the exact benchmark package with CI-built image digests."""

import os
from pathlib import Path
import re
import subprocess

import yaml

HERE = Path(__file__).parent
APP = yaml.safe_load((HERE / "bench/deploy/application.yaml").read_text())["spec"]
NS = "session-mesh-bench"


def render(**options):
    helm = APP["source"]["helm"]
    output = subprocess.check_output(
        [
            os.environ["HELM"],
            "template",
            helm["releaseName"],
            os.environ["PACKAGE"],
            "-n",
            NS,
            "-f",
            "-",
        ],
        input=yaml.safe_dump(helm["valuesObject"] | {"enabled": True} | options),
        text=True,
    )
    return {
        (d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(output) if d
    }


def test_bench_is_internal():
    assert APP["destination"]["namespace"] == NS
    docs = render()
    assert (
        docs["Namespace", NS]["metadata"]["labels"][
            "pod-security.kubernetes.io/enforce"
        ]
        == "restricted"
    )
    item = docs["OnePasswordItem", "ghcr-imagepull-secret"]["spec"]["itemPath"]
    admission = HERE.parents[1] / "home-cluster/platform/onepassword/admission.yaml"
    inventory = next(
        d["data"]
        for d in yaml.safe_load_all(admission.read_text())
        if d["kind"] == "ConfigMap"
    )
    if APP["source"]["helm"]["valuesObject"]["enabled"]:
        assert inventory[NS] == item
    assert ("Certificate", "run-session-mesh-bench-dist-tls") in docs
    assert ("Secret", "run-session-mesh-bench-dist-cookie") in docs
    sts = docs["StatefulSet", "run-session-mesh-bench"]["spec"]
    assert sts["replicas"] == 3
    assert sts["volumeClaimTemplates"][0]["metadata"]["name"] == "outbox"
    affinity = sts["template"]["spec"]["affinity"]["podAntiAffinity"]
    assert (
        affinity["requiredDuringSchedulingIgnoredDuringExecution"][0]["topologyKey"]
        == "kubernetes.io/hostname"
    )
    for (kind, _), doc in docs.items():
        assert kind not in (
            "Ingress",
            "HTTPRoute",
            "Gateway",
            "ReferenceGrant",
            "ClusterRole",
        )
        if kind == "Service":
            assert doc["spec"].get("type", "ClusterIP") == "ClusterIP"
        if kind not in ("StatefulSet", "Deployment", "Job"):
            continue
        pod = doc["spec"]["template"]["spec"]
        assert pod["automountServiceAccountToken"] is False
        assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
        assert pod["securityContext"]["runAsNonRoot"]
        assert pod["securityContext"]["seccompProfile"]["type"] == "RuntimeDefault"
        for container in pod["containers"] + pod.get("initContainers", []):
            assert re.search(r"@sha256:[0-9a-f]{64}$", container["image"])
            sc = container["securityContext"]
            assert sc["readOnlyRootFilesystem"] and not sc["allowPrivilegeEscalation"]
            assert sc["capabilities"]["drop"] == ["ALL"]
    policies = docs["CiliumNetworkPolicy", "bench"]["specs"]
    assert policies[0]["enableDefaultDeny"] == {"ingress": True, "egress": True}
    for policy in policies:
        for rule in policy.get("egress", []):
            assert set(rule) == {"toEndpoints", "toPorts"}
            for dest in rule["toEndpoints"]:
                if "k8s:io.kubernetes.pod.namespace" in dest["matchLabels"]:
                    assert dest["matchLabels"] == {
                        "k8s:io.kubernetes.pod.namespace": "kube-system",
                        "k8s:k8s-app": "kube-dns",
                    }
                    assert rule["toPorts"][0]["ports"][0]["port"] == "53"


def test_upstream_needs_no_dns():
    pod = render()["Deployment", "fixture"]["spec"]["template"]["spec"]
    env = pod["containers"][0]["env"]
    # Kubernetes expands only a variable that an earlier entry defines.
    assert env == [
        {"name": "POD_IP", "valueFrom": {"fieldRef": {"fieldPath": "status.podIP"}}},
        {"name": "UPSTREAM_URL", "value": "http://$(POD_IP):8081"},
    ]


def test_static_envoy_is_a_fair_baseline():
    docs = render()
    pod = docs["StatefulSet", "run-session-mesh-bench"]["spec"]["template"]["spec"]
    by_name = {c["name"]: c for c in pod["containers"]}
    assert by_name["baseline"]["resources"] == by_name["envoy"]["resources"]
    assert by_name["envoy"]["resources"]["requests"]["cpu"] == "500m"
    config = yaml.safe_load(docs["ConfigMap", "observer"]["data"]["baseline.yaml"])
    (cluster,) = config["static_resources"]["clusters"]
    # An empty DNS answer removes the host of a STRICT_DNS cluster.
    assert cluster["type"] == "LOGICAL_DNS"
    assert cluster["dns_lookup_family"] == "V4_ONLY"
    ((_, options),) = cluster["typed_extension_protocol_options"].items()
    assert options["common_http_protocol_options"] == {"idle_timeout": "30s"}
    # A retry would hide a failed request of the baseline.
    assert "retry_policy" not in str(config)


def test_opt_in_and_teardown():
    for mode, duration in [("bench", "60"), ("soak", "86400")]:
        docs = render(run=mode)
        jobs = [doc["spec"] for (k, _), doc in docs.items() if k == "Job"]
        assert len(jobs) == 1 and jobs[0]["backoffLimit"] == 0
        runner = jobs[0]["template"]["spec"]["containers"][0]
        assert runner["args"] == [mode]
        env = {e["name"]: e.get("value") for e in runner["env"]}
        assert env["STREAMS"] == "2000" and env["DURATION_S"] == duration
        assert len(set(env["PEERS"].split(","))) == 3
    old = render(run="soak", controlDigest="sha256:" + "b" * 64)
    new = render(run="soak")
    job = "soak-" + APP["source"]["helm"]["valuesObject"]["runID"]
    assert old["Job", job] == new["Job", job]
    sts = old["StatefulSet", "run-session-mesh-bench"]
    assert sts["spec"]["template"]["spec"]["containers"][0]["image"].endswith("b" * 64)
    assert not render(enabled=False)
