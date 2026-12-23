"""Tests for the NativeLink platform manifests, LRU bounds and isolation."""

import os
from pathlib import Path
import re
import subprocess

import pytest
import yaml

RESOURCES = Path(__file__).resolve().parent
DIGEST_RE = re.compile(r"@sha256:[0-9a-f]{64}$")
MAX_BYTES_RE = re.compile(r"max_bytes:\s*(\d+)")


@pytest.fixture(scope="module")
def rendered():
    output = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            str(RESOURCES),
        ],
        text=True,
    )
    return [doc for doc in yaml.safe_load_all(output) if doc]


def _by_kind_name(docs):
    return {(doc["kind"], doc["metadata"]["name"]): doc for doc in docs}


def test_kustomize_renders_expected_resources(rendered):
    objs = _by_kind_name(rendered)
    assert ("Namespace", "nativelink") in objs
    assert ("StatefulSet", "nativelink") in objs
    assert ("Deployment", "nativelink-worker") in objs
    assert ("Service", "nativelink") in objs
    assert ("Service", "nativelink-trusted") in objs
    assert ("Service", "nativelink-worker-api") in objs
    assert ("CiliumNetworkPolicy", "nativelink") in objs
    assert ("CiliumNetworkPolicy", "nativelink-worker") in objs
    assert ("ResourceQuota", "nativelink") in objs
    assert ("LimitRange", "nativelink") in objs


def test_namespace_enforces_pod_security_restricted(rendered):
    ns = _by_kind_name(rendered)["Namespace", "nativelink"]
    labels = ns["metadata"]["labels"]
    assert labels["pod-security.kubernetes.io/enforce"] == "restricted"
    assert labels["pod-security.kubernetes.io/audit"] == "restricted"
    assert labels["pod-security.kubernetes.io/warn"] == "restricted"


def test_workloads_are_digest_pinned_restricted_and_on_agent_nodes(rendered):
    objs = _by_kind_name(rendered)
    for key in [("StatefulSet", "nativelink"), ("Deployment", "nativelink-worker")]:
        pod_spec = objs[key]["spec"]["template"]["spec"]
        assert pod_spec["nodeSelector"] == {"factory.jomcgi.dev/agents": "true"}
        assert pod_spec["automountServiceAccountToken"] is False
        pod_sc = pod_spec["securityContext"]
        assert pod_sc["runAsNonRoot"] is True
        assert pod_sc["seccompProfile"]["type"] == "RuntimeDefault"
        containers = [
            *pod_spec.get("initContainers", []),
            *pod_spec["containers"],
        ]
        assert containers
        for container in containers:
            assert DIGEST_RE.search(container["image"]), container["image"]
            sc = container["securityContext"]
            assert sc["allowPrivilegeEscalation"] is False
            assert sc["readOnlyRootFilesystem"] is True
            assert sc["capabilities"]["drop"] == ["ALL"]


def test_services_never_use_nodeport(rendered):
    for doc in rendered:
        if doc["kind"] == "Service":
            assert doc["spec"].get("type", "ClusterIP") == "ClusterIP"


def test_server_and_worker_configs_enforce_disk_lru_caps(rendered):
    config_maps = [doc for doc in rendered if doc["kind"] == "ConfigMap"]
    assert len(config_maps) == 1
    data = config_maps[0]["data"]
    server_cfg = data["server.json5"]
    worker_cfg = data["worker.json5"]

    server_caps = [int(m) for m in MAX_BYTES_RE.findall(server_cfg)]
    assert server_caps == [16 * 1024**3, 1 * 1024**3]
    for prop in ("cpu_count", "OSFamily", "Arch", "container-image", "dockerNetwork"):
        assert prop in server_cfg
        assert prop in worker_cfg

    worker_caps = [int(m) for m in MAX_BYTES_RE.findall(worker_cfg)]
    assert worker_caps == [4 * 1024**3]
    # NativeLink exact platform properties require a single non-empty value;
    # a trailing empty string overrides the advertised value with empty.
    assert 'values: ["off"]' in worker_cfg
    assert 'values: ["off", ""]' not in worker_cfg
    assert "read_only: true" in server_cfg
    assert "0.0.0.0:50052" in server_cfg
    assert "grpc://nativelink-trusted:50052" in worker_cfg


def test_network_policies_keep_workers_hermetic_and_worker_api_private(rendered):
    objs = _by_kind_name(rendered)
    server_np = objs["CiliumNetworkPolicy", "nativelink"]["spec"]
    worker_np = objs["CiliumNetworkPolicy", "nativelink-worker"]["spec"]

    assert "egress" not in server_np
    port_50061_rules = [
        rule
        for rule in server_np["ingress"]
        if any(
            p["port"] == "50061"
            for tp in rule.get("toPorts", [])
            for p in tp.get("ports", [])
        )
    ]
    assert len(port_50061_rules) == 1
    assert port_50061_rules[0]["fromEndpoints"] == [
        {"matchLabels": {"app.kubernetes.io/name": "nativelink-worker"}}
    ]

    port_50051_rules = [
        rule
        for rule in server_np["ingress"]
        if any(
            p["port"] == "50051"
            for tp in rule.get("toPorts", [])
            for p in tp.get("ports", [])
        )
    ]
    assert len(port_50051_rules) == 1
    assert {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "ate-system",
            "app": "atenet-egress",
        }
    } in port_50051_rules[0]["fromEndpoints"]

    assert "ingress" not in worker_np
    assert worker_np["egress"] == [
        {
            "toEndpoints": [{"matchLabels": {"app.kubernetes.io/name": "nativelink"}}],
            "toPorts": [
                {
                    "ports": [
                        {"port": "50051", "protocol": "TCP"},
                        {"port": "50052", "protocol": "TCP"},
                        {"port": "50061", "protocol": "TCP"},
                    ]
                }
            ],
        }
    ]


def test_worker_init_container_forces_overwrite_on_restart(rendered):
    worker = _by_kind_name(rendered)["Deployment", "nativelink-worker"]
    init_containers = worker["spec"]["template"]["spec"]["initContainers"]
    copy_init = next(c for c in init_containers if c["name"] == "copy-nativelink")
    assert copy_init.get("command") == ["/bin/cp"]
    args = copy_init.get("args", [])
    assert "/bin/nativelink" in args
    assert "/opt/nativelink/nativelink" in args
    flags = "".join(a[1:] for a in args if a.startswith("-") and not a.startswith("--"))
    assert "L" in flags, "must dereference /bin/nativelink symlink"
    assert "f" in flags, "must unlink read-only binary on pod sandbox restart"


def _parse_gi(value: str) -> float:
    if value.endswith("Gi"):
        return float(value[:-2])
    if value.endswith("Mi"):
        return float(value[:-2]) / 1024.0
    raise AssertionError(f"unexpected memory/storage unit: {value}")


def _parse_cpu(value: str) -> float:
    if value.endswith("m"):
        return float(value[:-1]) / 1000.0
    return float(value)


def test_worker_scaling_spread_and_disk_quota_bounds(rendered):
    objs = _by_kind_name(rendered)
    worker = objs["Deployment", "nativelink-worker"]
    server = objs["StatefulSet", "nativelink"]
    quota = objs["ResourceQuota", "nativelink"]["spec"]["hard"]

    assert worker["spec"]["replicas"] == 4
    rolling = worker["spec"]["strategy"]["rollingUpdate"]
    assert rolling == {"maxSurge": 0, "maxUnavailable": 1}

    pod_spec = worker["spec"]["template"]["spec"]
    spread = pod_spec["topologySpreadConstraints"]
    assert len(spread) == 1
    assert spread[0]["maxSkew"] == 1
    assert spread[0]["topologyKey"] == "kubernetes.io/hostname"
    assert spread[0]["whenUnsatisfiable"] == "DoNotSchedule"

    # Do not enable shareProcessNamespace: exposing the unconfined pause pod
    # as PID 1 floods kernel logs with AppArmor ptrace DENIED lines when
    # nativelink reads /proc. Reap orphaned grandchildren in-container instead.
    assert not pod_spec.get("shareProcessNamespace")
    worker_container = pod_spec["containers"][0]
    worker_cmd = " ".join(worker_container["command"])
    assert "/var/lib/nativelink/work" in worker_cmd
    assert "/tmp/rbe-tmp" in worker_cmd
    assert "0o755" in worker_cmd
    assert "os.waitpid(-1, 0)" in worker_cmd
    assert "/opt/nativelink/nativelink" in worker_cmd
    worker_env = {e["name"]: e["value"] for e in worker_container["env"]}
    assert worker_env["TMPDIR"] == "/tmp/rbe-tmp"
    config_map = next(d for d in rendered if d["kind"] == "ConfigMap")
    assert (
        'work_directory: "/var/lib/nativelink/work/run"'
        in config_map["data"]["worker.json5"]
    )

    worker_mounts = {m["mountPath"]: m for m in worker_container["volumeMounts"]}
    assert worker_mounts["/var/tmp"] == {
        "name": "tmp",
        "mountPath": "/var/tmp",
        "subPath": "var-tmp",
    }

    vols = {v["name"]: v for v in pod_spec["volumes"]}
    assert _parse_gi(vols["work"]["emptyDir"]["sizeLimit"]) <= 10.0
    assert _parse_gi(vols["tmp"]["emptyDir"]["sizeLimit"]) <= 2.0
    assert _parse_gi(vols["nativelink-bin"]["emptyDir"]["sizeLimit"]) <= 0.125

    # Server + 4 workers + 1 rolling-update surge pod must fit inside ResourceQuota.
    server_res = server["spec"]["template"]["spec"]["containers"][0]["resources"]
    worker_res = pod_spec["containers"][0]["resources"]
    max_workers = worker["spec"]["replicas"] + rolling["maxSurge"]
    total_lim_cpu = _parse_cpu(server_res["limits"]["cpu"]) + max_workers * _parse_cpu(
        worker_res["limits"]["cpu"]
    )
    total_lim_mem = _parse_gi(server_res["limits"]["memory"]) + max_workers * _parse_gi(
        worker_res["limits"]["memory"]
    )
    assert total_lim_cpu <= _parse_cpu(quota["limits.cpu"])
    assert total_lim_mem <= _parse_gi(quota["limits.memory"])
