"""Tests for the NativeLink platform manifests, LRU bounds and trust isolation."""

import math
import os
import re
import subprocess
from pathlib import Path

import pytest
import yaml

RESOURCES = Path(__file__).resolve().parent
DIGEST_RE = re.compile(r"@sha256:[0-9a-f]{64}$")


def _config(text):
    # These JSON5 files use YAML flow syntax with full-line // comments.
    return yaml.safe_load(re.sub(r"(?m)^ *//.*", "", text))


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
    assert ("PersistentVolumeClaim", "nativelink-cache-v2") in objs
    assert ("Secret", "nativelink-cas-s3") in objs
    assert ("Secret", "go-mod-cache-s3") in objs
    assert ("Role", "garage-init") in objs
    assert ("RoleBinding", "garage-init") in objs
    assert ("Deployment", "nativelink") in objs
    assert ("Deployment", "nativelink-worker") in objs
    assert ("Deployment", "nativelink-worker-trusted") in objs
    assert ("Deployment", "bb-remote-asset") in objs
    assert ("Deployment", "oci-mirror") in objs
    assert ("Deployment", "athens") in objs
    assert ("Service", "nativelink") in objs
    assert ("Service", "nativelink-trusted") in objs
    assert ("Service", "nativelink-asset") in objs
    assert ("Service", "nativelink-worker-api") in objs
    assert ("Service", "nativelink-pr-worker-api") in objs
    assert ("Service", "bb-remote-asset") in objs
    assert ("Service", "oci-mirror") in objs
    assert ("Service", "athens") in objs
    assert ("CiliumNetworkPolicy", "nativelink") in objs
    assert ("CiliumNetworkPolicy", "nativelink-worker") in objs
    assert ("CiliumNetworkPolicy", "nativelink-worker-trusted") in objs
    assert ("CiliumNetworkPolicy", "bb-remote-asset") in objs
    assert ("CiliumNetworkPolicy", "oci-mirror") in objs
    assert ("CiliumNetworkPolicy", "athens") in objs
    assert ("ResourceQuota", "nativelink") in objs
    assert ("LimitRange", "nativelink") in objs


def test_namespace_enforces_pod_security_restricted(rendered):
    ns = _by_kind_name(rendered)["Namespace", "nativelink"]
    labels = ns["metadata"]["labels"]
    assert labels["pod-security.kubernetes.io/enforce"] == "restricted"
    assert labels["pod-security.kubernetes.io/audit"] == "restricted"
    assert labels["pod-security.kubernetes.io/warn"] == "restricted"


def test_workloads_are_digest_pinned_and_restricted(rendered):
    objs = _by_kind_name(rendered)
    for key in (
        ("Deployment", "nativelink"),
        ("Deployment", "nativelink-worker"),
        ("Deployment", "nativelink-worker-trusted"),
        ("Deployment", "bb-remote-asset"),
        ("Deployment", "oci-mirror"),
        ("Deployment", "athens"),
    ):
        pod_spec = objs[key]["spec"]["template"]["spec"]
        selector = {"factory.jomcgi.dev/agents": "true"}
        if key[1] == "nativelink":
            selector["factory.jomcgi.dev/bazel-rbe"] = "true"
        else:
            affinity = pod_spec["affinity"]
            preferred = "preferredDuringSchedulingIgnoredDuringExecution"
            term = {
                "matchExpressions": [
                    {"key": "factory.jomcgi.dev/bazel-rbe", "operator": "DoesNotExist"}
                ]
            }
            if key[1] in ("nativelink-worker", "nativelink-worker-trusted"):
                required = "requiredDuringSchedulingIgnoredDuringExecution"
                assert affinity["nodeAffinity"][required] == {
                    "nodeSelectorTerms": [term]
                }
            else:
                assert affinity["nodeAffinity"][preferred] == [
                    {"weight": 50, "preference": term}
                ]
            if key[1] != "athens":
                assert affinity["podAntiAffinity"][preferred] == [
                    {
                        "weight": 100,
                        "podAffinityTerm": {
                            "topologyKey": "kubernetes.io/hostname",
                            "labelSelector": objs[key]["spec"]["selector"],
                        },
                    }
                ]
            scratch = [v["emptyDir"] for v in pod_spec["volumes"] if "emptyDir" in v]
            assert scratch and all(v["medium"] == "Memory" for v in scratch)
        assert pod_spec["nodeSelector"] == selector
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


def test_server_and_worker_configs_enforce_lru_caps_cas_verify_and_pool_split(
    rendered,
):
    config_maps = {
        doc["metadata"]["name"].rsplit("-", 1)[0]: doc
        for doc in rendered
        if doc["kind"] == "ConfigMap"
    }
    assert set(config_maps) == {
        "nativelink-config",
        "bb-remote-asset-config",
        "oci-mirror-config",
    }
    data = config_maps["nativelink-config"]["data"]
    server_cfg = data["server.json5"]
    pr_worker_cfg = data["worker.json5"]
    trusted_worker_cfg = data["worker-trusted.json5"]

    server = _config(server_cfg)
    stores = {store["name"]: store for store in server["stores"]}
    verify = stores["CAS_MAIN_STORE"]["verify"]
    assert verify["verify_size"] and verify["verify_hash"]
    partition = verify["backend"]["size_partitioning"]
    assert partition["size"] == 4 * 1024**2
    small = partition["lower_store"]["fast_slow"]
    # The durable split stays at 256 KiB, so blobs keep their PVC path and S3 key.
    durable = small["slow"]["size_partitioning"]
    assert durable["size"] == 256 * 1024
    assert partition["upper_store"] == durable["upper_store"]
    large = stores[durable["upper_store"]["ref_store"]["name"]]["fast_slow"]
    ac = stores["AC_MAIN_STORE"]["fast_slow"]
    asset = stores["AC_ASSET_STORE"]["fast_slow"]
    assert small["fast"]["memory"]["eviction_policy"]["max_bytes"] == 5 * 1024**3
    assert ac["fast"]["memory"]["eviction_policy"]["max_bytes"] == 512 * 1024**2
    pvc_caps = [
        tier["filesystem"]["eviction_policy"]["max_bytes"]
        for tier in (
            durable["lower_store"]["compression"]["backend"],
            large["fast"]["compression"]["backend"],
            ac["slow"],
            asset["fast"],
        )
    ]
    assert pvc_caps == [4 * 1024**3, 12 * 1024**3, 1024**3, 256 * 1024**2]
    assert sum(pvc_caps) < 18 * 1024**3
    assert {
        scheduler["name"]: scheduler["simple"]["allocation_strategy"]
        for scheduler in server["schedulers"]
    } == {"TRUSTED_SCHEDULER": "least_loaded", "PR_SCHEDULER": "least_loaded"}
    assert "read_only: true" in server_cfg
    assert "0.0.0.0:50052" in server_cfg
    assert "0.0.0.0:50053" in server_cfg
    assert "0.0.0.0:50061" in server_cfg
    assert "0.0.0.0:50062" in server_cfg
    # Garage S3 fast_slow tiering for large CAS_MAIN_STORE blobs and AC_ASSET_STORE.
    assert "experimental_cloud_object_store" in server_cfg
    assert 'provider: "aws"' in server_cfg
    assert "force_path_style: true" in server_cfg
    assert "insecure_allow_http: true" in server_cfg
    assert 'endpoint: "${AWS_ENDPOINT_URL}"' in server_cfg
    assert 'key_prefix: "cas/v2/"' in server_cfg
    assert 'key_prefix: "asset-ac/"' in server_cfg
    assert "consider_expired_after_s: 2160000" in server_cfg
    for store in (large, asset):
        s3 = store["slow"]["experimental_cloud_object_store"]
        assert s3["max_concurrent_requests"] == 32
        assert s3["max_concurrent_reads"] == 24
    assert (
        large["slow"]["experimental_cloud_object_store"][
            "multipart_max_concurrent_uploads"
        ]
        == 8
    )

    asset_cfg = config_maps["bb-remote-asset-config"]["data"]["remote-asset.jsonnet"]
    assert "nativelink-asset.nativelink.svc:50053" in asset_cfg
    assert "completenessChecking" in asset_cfg
    assert "pushAuthorizer: { allow: {} }" in asset_cfg
    assert "fetchAuthorizer: { allow: {} }" in asset_cfg

    import json

    mirror_cfg = json.loads(config_maps["oci-mirror-config"]["data"]["config.json"])
    assert mirror_cfg["http"]["port"] == "5000"
    assert "docker2s2" in mirror_cfg["http"]["compat"]
    assert mirror_cfg["storage"]["gc"] is True
    sync_regs = mirror_cfg["extensions"]["sync"]["registries"]
    assert mirror_cfg["extensions"]["sync"]["enable"] is True
    assert {r["urls"][0]: r["content"][0]["destination"] for r in sync_regs} == {
        "https://registry-1.docker.io": "/dockerhub",
        "https://ghcr.io": "/ghcr",
    }
    assert all(r["onDemand"] is True and r["tlsVerify"] is True for r in sync_regs)

    for cfg, cas_limit in (
        (pr_worker_cfg, 4 * 1024**3),
        (trusted_worker_cfg, 3 * 1024**3),
    ):
        for prop in (
            "cpu_count",
            "OSFamily",
            "Arch",
            "container-image",
            "dockerNetwork",
        ):
            assert prop in server_cfg
            assert prop in cfg
        worker = _config(cfg)
        local = worker["workers"][0]["local"]
        assert local["max_inflight_tasks"] == 8
        assert local["max_concurrent_input_downloads"] == 128
        stores = {store["name"]: store for store in worker["stores"]}
        fast = stores[local["cas_fast_slow_store"]]["fast_slow"]["fast"]
        assert fast["filesystem"]["eviction_policy"]["max_bytes"] == cas_limit
        assert 'values: ["off"]' in cfg
        assert 'values: ["off", ""]' not in cfg

    # PR workers must never point at :50052, :50061, or upload ActionResults.
    pr_worker_code = "\n".join(
        line
        for line in pr_worker_cfg.splitlines()
        if not line.lstrip().startswith("//")
    )
    assert "grpc://nativelink:50051" in pr_worker_code
    assert "grpc://nativelink-pr-worker-api:50062" in pr_worker_code
    assert "50052" not in pr_worker_code
    assert "50061" not in pr_worker_code
    assert 'upload_ac_results_strategy: "never"' in pr_worker_code
    assert "ac_store" not in pr_worker_code

    # Trusted workers serve TRUSTED_SCHEDULER (:50061) and write AC (:50052).
    assert "grpc://nativelink-trusted:50052" in trusted_worker_cfg
    assert "grpc://nativelink-worker-api:50061" in trusted_worker_cfg
    assert 'ac_store: "GRPC_AC_STORE"' in trusted_worker_cfg


def test_network_policies_isolate_pr_workers_from_trusted_ac_and_scheduler(rendered):
    objs = _by_kind_name(rendered)
    server_np = objs["CiliumNetworkPolicy", "nativelink"]["spec"]
    pr_worker_np = objs["CiliumNetworkPolicy", "nativelink-worker"]["spec"]
    trusted_worker_np = objs["CiliumNetworkPolicy", "nativelink-worker-trusted"]["spec"]

    assert server_np["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "garage",
                        "app.kubernetes.io/name": "garage",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "3900", "protocol": "TCP"}]}],
        }
    ]

    def _ingress_rules_for_port(port: str):
        return [
            rule
            for rule in server_np["ingress"]
            if any(
                p["port"] == port
                for tp in rule.get("toPorts", [])
                for p in tp.get("ports", [])
            )
        ]

    # :50052 (writable AC + TRUSTED_SCHEDULER) must admit only trusted workers
    # and atenet-egress (never PR workers or generic nativelink-client pods).
    port_50052 = _ingress_rules_for_port("50052")
    assert len(port_50052) == 1
    assert port_50052[0]["fromEndpoints"] == [
        {"matchLabels": {"app.kubernetes.io/name": "nativelink-worker-trusted"}},
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "ate-system",
                "app": "atenet-egress",
            }
        },
    ]

    # :50061 (TRUSTED_SCHEDULER WorkerApi) admits trusted workers only.
    port_50061 = _ingress_rules_for_port("50061")
    assert len(port_50061) == 1
    assert port_50061[0]["fromEndpoints"] == [
        {"matchLabels": {"app.kubernetes.io/name": "nativelink-worker-trusted"}}
    ]

    # :50062 (PR_SCHEDULER WorkerApi) admits PR workers only.
    port_50062 = _ingress_rules_for_port("50062")
    assert len(port_50062) == 1
    assert port_50062[0]["fromEndpoints"] == [
        {"matchLabels": {"app.kubernetes.io/name": "nativelink-worker"}}
    ]

    # :50053 (internal Remote Asset CAS + AC_ASSET_STORE) admits bb-remote-asset only.
    port_50053 = _ingress_rules_for_port("50053")
    assert len(port_50053) == 1
    assert port_50053[0]["fromEndpoints"] == [
        {"matchLabels": {"app.kubernetes.io/name": "bb-remote-asset"}}
    ]

    # :50051 (public read-only AC + PR_SCHEDULER) admits PR workers and egress.
    port_50051 = _ingress_rules_for_port("50051")
    assert len(port_50051) == 1
    assert {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "ate-system",
            "app": "atenet-egress",
        }
    } in port_50051[0]["fromEndpoints"]

    # PR worker egress is strictly :50051 + :50062 (no :50052, no :50061).
    assert "ingress" not in pr_worker_np
    assert pr_worker_np["egress"] == [
        {
            "toEndpoints": [{"matchLabels": {"app.kubernetes.io/name": "nativelink"}}],
            "toPorts": [
                {
                    "ports": [
                        {"port": "50051", "protocol": "TCP"},
                        {"port": "50062", "protocol": "TCP"},
                    ]
                }
            ],
        }
    ]

    # Trusted worker egress is strictly :50052 + :50061.
    assert "ingress" not in trusted_worker_np
    assert trusted_worker_np["egress"] == [
        {
            "toEndpoints": [{"matchLabels": {"app.kubernetes.io/name": "nativelink"}}],
            "toPorts": [
                {
                    "ports": [
                        {"port": "50052", "protocol": "TCP"},
                        {"port": "50061", "protocol": "TCP"},
                    ]
                }
            ],
        }
    ]


def test_server_uses_recreate_and_dedicated_retained_cache_pvc(rendered):
    objs = _by_kind_name(rendered)
    server = objs["Deployment", "nativelink"]
    assert server["spec"]["replicas"] == 1
    assert server["spec"]["strategy"] == {"type": "Recreate"}
    pvc = objs["PersistentVolumeClaim", "nativelink-cache-v2"]
    assert (
        pvc["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
        == "Prune=false,Delete=false"
    )
    vols = {v["name"]: v for v in server["spec"]["template"]["spec"]["volumes"]}
    assert vols["data"]["persistentVolumeClaim"]["claimName"] == "nativelink-cache-v2"


def test_worker_init_container_forces_overwrite_on_restart(rendered):
    objs = _by_kind_name(rendered)
    for name in ("nativelink-worker", "nativelink-worker-trusted"):
        worker = objs["Deployment", name]
        init_containers = worker["spec"]["template"]["spec"]["initContainers"]
        copy_init = next(c for c in init_containers if c["name"] == "copy-nativelink")
        assert copy_init.get("command") == ["/bin/cp"]
        args = copy_init.get("args", [])
        assert "/bin/nativelink" in args
        assert "/opt/nativelink/nativelink" in args
        flags = "".join(
            a[1:] for a in args if a.startswith("-") and not a.startswith("--")
        )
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


@pytest.mark.parametrize(
    "name, minimum, maximum, up, down, window",
    [
        ("nativelink-worker", 2, 4, 2, 1, 600),
        ("nativelink-worker-trusted", 1, 2, 1, 1, 300),
    ],
)
def test_worker_autoscaling(rendered, name, minimum, maximum, up, down, window):
    objs = _by_kind_name(rendered)
    deployment = objs["Deployment", name]
    hpa = objs["HorizontalPodAutoscaler", name]
    assert hpa["apiVersion"] == "autoscaling/v2"
    assert (
        hpa["metadata"]["namespace"]
        == deployment["metadata"]["namespace"]
        == "nativelink"
    )
    spec = hpa["spec"]
    assert spec["scaleTargetRef"] == {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "name": name,
    }
    assert deployment["spec"]["replicas"] == spec["minReplicas"] == minimum
    assert spec["maxReplicas"] == maximum
    assert spec["metrics"] == [
        {
            "type": "Resource",
            "resource": {
                "name": "cpu",
                "target": {"type": "Utilization", "averageUtilization": 150},
            },
        }
    ]
    assert spec["behavior"]["scaleUp"] == {
        "stabilizationWindowSeconds": 0,
        "policies": [{"type": "Pods", "value": up, "periodSeconds": 15}],
    }
    assert spec["behavior"]["scaleDown"] == {
        "stabilizationWindowSeconds": window,
        "policies": [{"type": "Pods", "value": down, "periodSeconds": 60}],
    }


def test_worker_spread_and_memory_volumes(rendered):
    objs = _by_kind_name(rendered)
    pr_worker = objs["Deployment", "nativelink-worker"]
    trusted_worker = objs["Deployment", "nativelink-worker-trusted"]
    config_map = next(
        d
        for d in rendered
        if d["kind"] == "ConfigMap"
        and d["metadata"]["name"].startswith("nativelink-config-")
    )
    for worker, cfg, request, limit, work_gi in (
        (pr_worker, "worker.json5", "6Gi", "18Gi", 14),
        (trusted_worker, "worker-trusted.json5", "5Gi", "16Gi", 12),
    ):
        rolling = worker["spec"]["strategy"]["rollingUpdate"]
        assert rolling == {"maxSurge": 1, "maxUnavailable": 0}

        pod_spec = worker["spec"]["template"]["spec"]
        assert pod_spec["terminationGracePeriodSeconds"] == 300
        spread = pod_spec["topologySpreadConstraints"]
        assert len(spread) == 1
        assert spread[0]["maxSkew"] == 1
        assert spread[0]["topologyKey"] == "kubernetes.io/hostname"
        assert spread[0]["whenUnsatisfiable"] == "DoNotSchedule"
        assert spread[0]["labelSelector"] == worker["spec"]["selector"]

        assert not pod_spec.get("shareProcessNamespace")
        worker_container = pod_spec["containers"][0]
        assert worker_container["resources"] == {
            "requests": {"cpu": "1", "memory": request},
            "limits": {"cpu": "10", "memory": limit},
        }
        worker_cmd = " ".join(worker_container["command"])
        assert "/var/lib/nativelink/work" in worker_cmd
        assert "/tmp/rbe-tmp" in worker_cmd
        assert "0o755" in worker_cmd
        assert "os.waitpid(-1, 0)" in worker_cmd
        assert "/opt/nativelink/nativelink" in worker_cmd
        worker_env = {e["name"]: e["value"] for e in worker_container["env"]}
        assert worker_env["TMPDIR"] == "/tmp/rbe-tmp"

        worker_mounts = {m["mountPath"]: m for m in worker_container["volumeMounts"]}
        assert worker_mounts["/var/tmp"] == {
            "name": "tmp",
            "mountPath": "/var/tmp",
            "subPath": "var-tmp",
        }

        vols = {v["name"]: v for v in pod_spec["volumes"]}
        assert _parse_gi(vols["work"]["emptyDir"]["sizeLimit"]) == work_gi
        # content.exec can double the CAS outside max_bytes. Leave at least
        # 6 GiB of the volume and 1 GiB of memory per action beyond it.
        config = _config(config_map["data"][cfg])
        fast = config["stores"][-1]["fast_slow"]["fast"]["filesystem"]
        cas_gi = 2 * fast["eviction_policy"]["max_bytes"] / 1024**3
        tasks = config["workers"][0]["local"]["max_inflight_tasks"]
        assert work_gi - cas_gi >= 6
        assert _parse_gi(limit) - cas_gi >= tasks
        assert _parse_gi(vols["tmp"]["emptyDir"]["sizeLimit"]) <= 2.0
        assert vols["tmp"]["emptyDir"]["medium"] == "Memory"
        assert _parse_gi(vols["nativelink-bin"]["emptyDir"]["sizeLimit"]) <= 0.125
        assert vols["nativelink-bin"]["emptyDir"]["medium"] == "Memory"

    assert (
        'work_directory: "/var/lib/nativelink/work/run"'
        in config_map["data"]["worker.json5"]
    )
    assert (
        'work_directory: "/var/lib/nativelink/work/run"'
        in config_map["data"]["worker-trusted.json5"]
    )


def test_deployments_fit_namespace_quota_during_rollout(rendered):
    objs = _by_kind_name(rendered)
    quota = objs["ResourceQuota", "nativelink"]["spec"]["hard"]
    maxima = {
        doc["spec"]["scaleTargetRef"]["name"]: doc["spec"]["maxReplicas"]
        for doc in rendered
        if doc["kind"] == "HorizontalPodAutoscaler"
        and doc["spec"]["scaleTargetRef"]["kind"] == "Deployment"
    }
    totals = {"pods": 0}
    for doc in rendered:
        if doc["kind"] != "Deployment":
            continue
        spec = doc["spec"]
        name = doc["metadata"]["name"]
        replicas = maxima.get(name, spec["replicas"])
        strategy = spec.get("strategy", {})
        if strategy.get("type", "RollingUpdate") == "RollingUpdate":
            surge = strategy.get("rollingUpdate", {}).get("maxSurge", "25%")
            if isinstance(surge, str):
                surge = math.ceil(replicas * int(surge.removesuffix("%")) / 100)
            replicas += surge
        if name in maxima:
            # Terminating pods still count against quota outside maxSurge.
            # Reserve space for two workers per pool to finish active actions.
            replicas += 2
        totals["pods"] += replicas
        pod = spec["template"]["spec"]
        for group in ("requests", "limits"):
            for resource, parse in (("cpu", _parse_cpu), ("memory", _parse_gi)):
                key = f"{group}.{resource}"
                running = sum(
                    parse(c["resources"][group][resource]) for c in pod["containers"]
                )
                init = max(
                    (
                        parse(c["resources"][group][resource])
                        for c in pod.get("initContainers", [])
                    ),
                    default=0,
                )
                totals[key] = totals.get(key, 0) + replicas * max(running, init)
    assert totals["pods"] <= int(quota["pods"])
    for group in ("requests", "limits"):
        assert totals[f"{group}.cpu"] <= _parse_cpu(quota[f"{group}.cpu"])
        assert totals[f"{group}.memory"] <= _parse_gi(quota[f"{group}.memory"])


def test_pull_through_caches_and_garage_secrets_wiring(rendered):
    objs = _by_kind_name(rendered)

    for name in ("bb-remote-asset", "oci-mirror"):
        assert objs["Deployment", name]["spec"]["replicas"] == 2

    # Garage Secrets are retained across prunes and writable only by garage/garage-init.
    for secret_name in ("nativelink-cas-s3", "go-mod-cache-s3"):
        secret = objs["Secret", secret_name]
        assert (
            secret["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
            == "Prune=false,Delete=false"
        )
    role = objs["Role", "garage-init"]
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["nativelink-cas-s3", "go-mod-cache-s3"],
            "verbs": ["get", "update"],
        }
    ]
    binding = objs["RoleBinding", "garage-init"]
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "garage-init", "namespace": "garage"}
    ]

    # NativeLink mounts CA roots for its S3 TlsClient and loads nativelink-cas-s3
    # via explicit secretKeyRef so startup waits until garage-bootstrap fills keys.
    server_spec = objs["Deployment", "nativelink"]["spec"]["template"]["spec"]
    assert any(c["name"] == "copy-ca-certs" for c in server_spec["initContainers"])
    server_c = server_spec["containers"][0]
    assert server_c["startupProbe"]["tcpSocket"]["port"] == "grpc"
    assert server_c["startupProbe"]["failureThreshold"] == 60
    assert "envFrom" not in server_c
    server_env = {e["name"]: e for e in server_c["env"]}
    assert server_env["SSL_CERT_FILE"]["value"] == "/etc/ssl/certs/ca-certificates.crt"
    assert server_env["AWS_REQUEST_CHECKSUM_CALCULATION"]["value"] == "when_required"
    assert server_env["AWS_RESPONSE_CHECKSUM_VALIDATION"]["value"] == "when_required"
    for key in (
        "AWS_ACCESS_KEY_ID",
        "AWS_SECRET_ACCESS_KEY",
        "AWS_ENDPOINT_URL",
        "AWS_REGION",
        "BUCKET",
    ):
        assert server_env[key]["valueFrom"] == {
            "secretKeyRef": {"name": "nativelink-cas-s3", "key": key}
        }

    # Athens wires Garage S3 credentials (mapping AWS_ENDPOINT_URL -> AWS_ENDPOINT).
    athens_c = objs["Deployment", "athens"]["spec"]["template"]["spec"]["containers"][0]
    athens_env = {e["name"]: e for e in athens_c["env"]}
    assert athens_env["ATHENS_GOGET_WORKERS"]["value"] == "24"
    assert athens_env["ATHENS_PROTOCOL_WORKERS"]["value"] == "60"
    assert athens_env["ATHENS_STORAGE_TYPE"]["value"] == "s3"
    assert athens_env["AWS_FORCE_PATH_STYLE"]["value"] == "true"
    assert athens_env["ATHENS_DOWNLOAD_MODE"]["value"] == "sync"
    assert athens_env["ATHENS_GOGET_DIR"]["value"] == "/tmp"
    assert athens_env["AWS_REQUEST_CHECKSUM_CALCULATION"]["value"] == "when_required"
    assert athens_env["AWS_RESPONSE_CHECKSUM_VALIDATION"]["value"] == "when_required"
    assert athens_env["AWS_ENDPOINT"]["valueFrom"] == {
        "secretKeyRef": {"name": "go-mod-cache-s3", "key": "AWS_ENDPOINT_URL"}
    }
    assert athens_env["ATHENS_S3_BUCKET_NAME"]["valueFrom"] == {
        "secretKeyRef": {"name": "go-mod-cache-s3", "key": "BUCKET"}
    }
    assert athens_c["readinessProbe"]["httpGet"]["path"] == "/readyz"
    assert athens_c["livenessProbe"]["httpGet"]["path"] == "/healthz"


def test_pull_through_cache_network_policies_are_strict_and_dns_matched(rendered):
    objs = _by_kind_name(rendered)

    for name, expected_port in (("bb-remote-asset", "8981"), ("athens", "3000")):
        np = objs["CiliumNetworkPolicy", name]["spec"]
        assert np["ingress"] == [
            {
                "fromEndpoints": [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "ate-system",
                            "app": "atenet-egress",
                        }
                    }
                ],
                "toPorts": [{"ports": [{"port": expected_port, "protocol": "TCP"}]}],
            }
        ]
        # No unrestricted world or kube-apiserver egress.
        assert not any("toEntities" in rule for rule in np["egress"])
        declared_fqdns = [
            fqdn for rule in np["egress"] for fqdn in rule.get("toFQDNs", [])
        ]
        dns_entries = [
            entry
            for rule in np["egress"]
            for port in rule.get("toPorts", [])
            for entry in port.get("rules", {}).get("dns", [])
        ]
        assert declared_fqdns
        assert dns_entries == declared_fqdns
        fqdn_rules = [rule for rule in np["egress"] if "toFQDNs" in rule]
        assert all(
            rule["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
            for rule in fqdn_rules
        )

    # bb-remote-asset reaches only nativelink:50053 and oci-mirror:5000
    # internally (never :50052 or garage).
    asset_np = objs["CiliumNetworkPolicy", "bb-remote-asset"]["spec"]
    internal_asset = [
        rule
        for rule in asset_np["egress"]
        if "toEndpoints" in rule
        and rule["toEndpoints"][0]["matchLabels"].get("k8s:k8s-app") != "kube-dns"
    ]
    assert internal_asset == [
        {
            "toEndpoints": [{"matchLabels": {"app.kubernetes.io/name": "nativelink"}}],
            "toPorts": [{"ports": [{"port": "50053", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [{"matchLabels": {"app.kubernetes.io/name": "oci-mirror"}}],
            "toPorts": [{"ports": [{"port": "5000", "protocol": "TCP"}]}],
        },
    ]

    # oci-mirror accepts HTTP only from bb-remote-asset and atenet-egress and
    # fetches misses strictly from public Docker Hub and GHCR origins over 443.
    mirror_np = objs["CiliumNetworkPolicy", "oci-mirror"]["spec"]
    assert mirror_np["ingress"] == [
        {
            "fromEndpoints": [
                {"matchLabels": {"app.kubernetes.io/name": "bb-remote-asset"}},
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "atenet-egress",
                    }
                },
            ],
            "toPorts": [{"ports": [{"port": "5000", "protocol": "TCP"}]}],
        }
    ]
    assert not any("toEntities" in rule for rule in mirror_np["egress"])
    mirror_fqdns = [
        fqdn for rule in mirror_np["egress"] for fqdn in rule.get("toFQDNs", [])
    ]
    mirror_dns = [
        entry
        for rule in mirror_np["egress"]
        for port in rule.get("toPorts", [])
        for entry in port.get("rules", {}).get("dns", [])
    ]
    assert mirror_fqdns and mirror_dns == mirror_fqdns
    assert {f["matchName"] for f in mirror_fqdns} >= {
        "ghcr.io",
        "registry-1.docker.io",
        "auth.docker.io",
    }

    # athens reaches only garage/garage:3900 internally and only Go proxy/sumdb externally.
    athens_np = objs["CiliumNetworkPolicy", "athens"]["spec"]
    internal_athens = [
        rule
        for rule in athens_np["egress"]
        if "toEndpoints" in rule
        and rule["toEndpoints"][0]["matchLabels"].get("k8s:k8s-app") != "kube-dns"
    ]
    assert internal_athens == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "garage",
                        "app.kubernetes.io/name": "garage",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "3900", "protocol": "TCP"}]}],
        }
    ]
    athens_fqdns = {
        fqdn["matchName"]
        for rule in athens_np["egress"]
        for fqdn in rule.get("toFQDNs", [])
    }
    assert athens_fqdns == {
        "proxy.golang.org",
        "sum.golang.org",
        "storage.googleapis.com",
    }
