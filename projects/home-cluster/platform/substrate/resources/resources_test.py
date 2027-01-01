"""Validate the Substrate resources rendered for ArgoCD: the atelet's ghcr.io
pull path, the egress scanner pilot and the microVM sandbox class."""

from __future__ import annotations

import copy
import functools
import hashlib
import json
import os
import re
import subprocess
from pathlib import Path

import pytest
import yaml

_HERE = Path(__file__).resolve().parent
_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/platform-factory/substrate/credential-provider"
)
_SCANNER_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/platform-factory/substrate/egress-scan"
)


_ASSETS = json.loads((_HERE / "microvm-assets" / "assets.json").read_text())
# The amd64 values in manifests/ate-install/sandboxconfig-microvm.yaml.tmpl of
# Substrate 1.0.1. 1.1.0 names a v3 whose assets are not staged yet.
_UPSTREAM_AMD64 = {
    "cloud-hypervisor": "448af3d4e59b22c2987f7df94c213ad40fb53a10d437e42b5ee6c4fce7c29ecc",
    "virtiofsd": "15b2e72a78cc08a9bd8a6943e89fb69c88cb3cbeb63069efceade835342ac7d4",
    "kata-kernel": "f87d8359035cb7557b16a319e6431ea09b183e62268aef436bf8dc6530d786b6",
    "kata-image": "6770db2cca5710593f27c9ac5e1d9d7aab836422695a5e5c4807496a92a0f24d",
}
_SPIKE_NS = "substrate-microvm-spike"


@functools.cache
def _docs_cached() -> tuple[dict, ...]:
    out = subprocess.run(
        [os.environ["KUSTOMIZE_BIN"], "build", str(_HERE)],
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    return tuple(d for d in yaml.safe_load_all(out) if d)


def _docs() -> list[dict]:
    return copy.deepcopy(list(_docs_cached()))


def _scanner() -> dict:
    manifest = Path(os.environ["SCANNER_MANIFEST"]).read_text()
    return _one(
        [doc for doc in yaml.safe_load_all(manifest) if doc],
        "Deployment",
        "egress-scan",
    )


def _one(docs: list[dict], kind: str, name: str) -> dict:
    (found,) = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    return found


def _wave(doc: dict) -> int:
    annotations = doc["metadata"].get("annotations", {})
    return int(annotations.get("argocd.argoproj.io/sync-wave", "0"))


def _atelet(docs: list[dict]) -> dict:
    return _one(docs, "DaemonSet", "atelet")["spec"]["template"]["spec"]


def test_atelet_checkpoint_delays() -> None:
    (atelet,) = [c for c in _atelet(_docs())["containers"] if c["name"] == "atelet"]
    for flag, delay in [
        ("snapshot-upload-delay", "1m"),
        ("snapshot-detach-delay", "5m"),
        ("snapshot-cache-max-bytes", "25769803776"),
        ("sandbox-asset-cache-max-bytes", "8589934592"),
    ]:
        assert [arg for arg in atelet["args"] if arg.startswith(f"--{flag}=")] == [
            f"--{flag}={delay}"
        ]


def test_atelet_ensures_ate_base_dir_is_traversable() -> None:
    pod = _atelet(_docs())
    (chmod,) = [c for c in pod["initContainers"] if c["name"] == "ensure-ate-base-mode"]
    assert chmod["command"] == ["chmod", "0755", "/var/lib/ate"]
    assert "@sha256:" in chmod["image"]
    assert chmod["volumeMounts"] == [{"name": "ate-base", "mountPath": "/var/lib/ate"}]


# Agent nodes (Joe, 2026-12-03, projects/home-cluster/README.md).
_AGENT_NODES = {
    "requiredDuringSchedulingIgnoredDuringExecution": {
        "nodeSelectorTerms": [
            {
                "matchExpressions": [
                    {
                        "key": "factory.jomcgi.dev/agents",
                        "operator": "In",
                        "values": ["true"],
                    }
                ]
            }
        ]
    }
}

# Bazel RBE sandboxes carry multi-GiB DurableDirs and checkpoints, so they
# run only on agent nodes dedicated with factory.jomcgi.dev/bazel-rbe=true
# (HOME-2537).
_BAZEL_RBE_NODES = {
    "requiredDuringSchedulingIgnoredDuringExecution": {
        "nodeSelectorTerms": [
            {
                "matchExpressions": [
                    {
                        "key": "factory.jomcgi.dev/agents",
                        "operator": "In",
                        "values": ["true"],
                    },
                    {
                        "key": "factory.jomcgi.dev/bazel-rbe",
                        "operator": "In",
                        "values": ["true"],
                    },
                ]
            }
        ]
    }
}

# Benchmarks of the evaluator stay away from the Bazel actions (HOME-2806).
_EVALUATOR_NODES = {
    "requiredDuringSchedulingIgnoredDuringExecution": {
        "nodeSelectorTerms": [
            {
                "matchExpressions": [
                    {
                        "key": "factory.jomcgi.dev/agents",
                        "operator": "In",
                        "values": ["true"],
                    },
                    {
                        "key": "factory.jomcgi.dev/bazel-rbe",
                        "operator": "DoesNotExist",
                    },
                ]
            }
        ]
    }
}


def test_every_worker_pool_runs_only_on_agent_nodes() -> None:
    docs = _docs()
    pools = [d for d in docs if d["kind"] == "WorkerPool"]
    assert {p["metadata"]["name"] for p in pools} >= {
        "microvm-spike",
        "gvisor-fork",
        "code-runner",
        "coder-v2",
        "reviewer-v2-systrap",
        "bazel-rbe",
        "pilot-systrap",
        "evaluator-v2",
        "replay-evaluator-v2",
    }
    special = {
        "bazel-rbe": _BAZEL_RBE_NODES,
        "evaluator-v2": _EVALUATOR_NODES,
        "replay-evaluator-v2": _EVALUATOR_NODES,
    }
    for pool in pools:
        want = special.get(pool["metadata"]["name"], _AGENT_NODES)
        assert pool["spec"]["template"]["nodeAffinity"] == want
    # The control plane of Substrate stays on any node. So does the atelet:
    # Substrate terminates an actor through the atelet on the node that last
    # hosted it, even after that node left the pool (HOME-1516).
    for kind, name in [
        ("DaemonSet", "atelet"),
        ("Deployment", "ate-api-server"),
        ("Deployment", "ate-controller"),
        ("StatefulSet", "postgres"),
    ]:
        pod = _one(docs, kind, name)["spec"]["template"]["spec"]
        assert "nodeAffinity" not in pod.get("affinity", {}), name


def test_worker_certificates_use_p384() -> None:
    controller = _one(_docs(), "Deployment", "ate-controller")["spec"]["template"][
        "spec"
    ]
    (container,) = [
        c for c in controller["containers"] if c["name"] == "ate-controller"
    ]
    assert [
        arg
        for arg in container["args"]
        if arg.startswith("--worker-certificate-key-type=")
    ] == ["--worker-certificate-key-type=ECDSAP384"]


# A completed Job's pod template cannot change, so it keeps the key type it ran
# with.
_COMPLETED_P256_JOBS = {"gvisor-fork-x5-6"}


def test_pod_certificates_use_p384() -> None:
    key_types = {}
    for doc in _docs():
        if doc["kind"] not in {"Deployment", "DaemonSet", "StatefulSet", "Job"}:
            continue
        for volume in doc["spec"]["template"]["spec"].get("volumes", []):
            for source in volume.get("projected", {}).get("sources", []):
                if "podCertificate" in source:
                    key = (doc["kind"], doc["metadata"]["name"], volume["name"])
                    key_types.setdefault(key, set()).add(
                        source["podCertificate"]["keyType"]
                    )
    # Every chart workload that the kustomization patches is present.
    workloads = {(kind, name) for kind, name, _ in key_types}
    assert {
        ("Deployment", "ate-api-server"),
        ("Deployment", "ate-controller"),
        ("Deployment", "ate-idp-server"),
        ("Deployment", "atenet-egress"),
        ("Deployment", "atenet-router"),
        ("Deployment", "k8s-credential-provider"),
        ("StatefulSet", "postgres"),
        ("DaemonSet", "atelet"),
    } <= workloads
    for (kind, name, volume), types in key_types.items():
        want = {"ECDSAP256"} if name in _COMPLETED_P256_JOBS else {"ECDSAP384"}
        assert types == want, (kind, name, volume)


def test_plugin_directory_is_an_emptydir_filled_from_the_pinned_image() -> None:
    pod = _atelet(_docs())
    (bin_volume,) = [
        v for v in pod["volumes"] if v["name"] == "image-credential-provider-bin"
    ]
    assert bin_volume == {"name": "image-credential-provider-bin", "emptyDir": {}}
    (install,) = [
        c for c in pod["initContainers"] if c["name"] == "install-credential-provider"
    ]
    digest = Path(os.environ["PROVIDER_DIGEST"]).read_text().strip()
    assert install["image"] == f"{_IMAGE}@{digest}"
    assert install["args"] == ["install", "/plugins/ghcr-credential-provider"]
    assert install["volumeMounts"] == [
        {"name": "image-credential-provider-bin", "mountPath": "/plugins"}
    ]
    assert {"name": "ghcr-imagepull-secret"} in pod["imagePullSecrets"]


def test_only_the_atelet_container_mounts_the_login() -> None:
    pod = _atelet(_docs())
    (secret,) = [v for v in pod["volumes"] if v.get("secret")]
    assert secret["name"] == "ghcr-pull"
    assert secret["secret"]["secretName"] == "ghcr-imagepull-secret"
    holders = {
        c["name"]: m
        for c in pod["containers"] + pod["initContainers"]
        for m in c.get("volumeMounts", [])
        if m["name"] == "ghcr-pull"
    }
    assert holders == {
        "atelet": {"name": "ghcr-pull", "mountPath": "/run/ghcr-pull", "readOnly": True}
    }


def test_plugin_config_names_the_installed_binary_and_the_login() -> None:
    docs = _docs()
    config = yaml.safe_load(
        _one(docs, "ConfigMap", "atelet-image-credential-provider")["data"][
            "config.yaml"
        ]
    )
    (provider,) = config["providers"]
    assert provider["name"] == "ghcr-credential-provider"
    assert provider["matchImages"] == ["ghcr.io"]
    assert provider["env"] == [
        {"name": "DOCKER_CONFIG_FILE", "value": "/run/ghcr-pull/.dockerconfigjson"}
    ]
    item = _one(docs, "OnePasswordItem", "ghcr-imagepull-secret")
    assert item["type"] == "kubernetes.io/dockerconfigjson"
    assert item["metadata"]["namespace"] == "ate-system"
    assert item["spec"] == {
        "itemPath": "vaults/k8s-homelab/items/ghcr-read-permissions"
    }
    # Not before the Namespace's wave, or a fresh install cannot create it.
    namespace = _one(docs, "Namespace", "ate-system")
    assert _wave(item) >= _wave(namespace)


def _mounted_gateway_config(docs: list[dict]) -> dict:
    gateway = _one(docs, "Deployment", "atenet-egress")
    volumes = gateway["spec"]["template"]["spec"]["volumes"]
    mounted = next(v for v in volumes if v["name"] == "config")["configMap"]["name"]
    assert mounted.startswith("atenet-egress-guard-config-")
    return _one(docs, "ConfigMap", mounted)


def _internal_listener(config: dict, protocol: str) -> dict:
    return next(
        listener
        for bind in config["binds"]
        if bind.get("mode") == "internal"
        for listener in bind["listeners"]
        if listener["protocol"] == protocol
    )


def test_egress_scan_changes_only_the_scanned_routes() -> None:
    applied = _mounted_gateway_config(_docs())
    config = yaml.safe_load(applied["data"]["config.yaml"])
    (route,) = _internal_listener(config, "HTTP")["routes"]
    checks = route["policies"].pop("extAuthz")["conditional"]
    wanted = [
        ("hindsight-api.hindsight.svc.cluster.local", 8888, "hindsight"),
        # Bosun's browser (HOME-932): the URLs and text the agent types.
        ("browser-mcp.factory-discord.svc.cluster.local", 8080, "browser"),
    ]
    assert len(checks) == len(wanted)
    for check, (host, port, name) in zip(checks, wanted):
        assert check["condition"] == (
            f'destination.hostname == "{host}" && destination.port == {port}'
        )
        assert check["host"] == "egress-scan.ate-system.svc:8080"
        assert check["failureMode"] == "deny"
        assert check["protocol"] == {
            "grpc": {
                "context": {"route": name},
                "metadata": {"actor": '{"spiffe": source.spiffeId}'},
            }
        }
        assert check["includeRequestBody"] == {
            "maxRequestBytes": 524288,
            "allowPartialMessage": False,
            "packAsBytes": True,
        }
        assert check["policies"] == {"http": {"requestTimeout": "80ms"}}
    # HOME-938 and HOME-2856: the terminated HTTPS catch-all route scans
    # abliteration.ai and Cloudflare Workers AI.
    (tls_route,) = [
        r for r in _internal_listener(config, "HTTPS")["routes"] if "name" not in r
    ]
    tls_checks = tls_route["policies"].pop("extAuthz")["conditional"]
    tls_wanted = [
        ("api.abliteration.ai", 443, "abliteration"),
        ("api.cloudflare.com", 443, "workers-ai"),
    ]
    assert len(tls_checks) == len(tls_wanted)
    for tls_check, (host, port, name) in zip(tls_checks, tls_wanted):
        assert tls_check["condition"] == (
            f'destination.hostname == "{host}" && destination.port == {port}'
        )
        assert tls_check["failureMode"] == "deny"
        assert tls_check["protocol"]["grpc"]["context"] == {"route": name}
        for key in ("host", "includeRequestBody"):
            assert tls_check[key] == checks[0][key], key
        # An LLM payload scans under the route deadline of 2s (test below).
        assert tls_check["policies"] == {"http": {"requestTimeout": "2005ms"}}
    assert config == yaml.safe_load((_HERE / "atenet-egress-config.yaml").read_text())


def test_the_metric_route_allowlist_names_the_scanned_hosts() -> None:
    # The route label of the scanner metrics is bounded by an allowlist, and a
    # scanned host outside it would count as "other" for ever.
    scanned = set()
    for name in ("gateway-policy.yaml", "gateway-policy-tls.yaml"):
        policy = yaml.safe_load((_HERE / "egress-scan" / name).read_text())
        for check in policy["conditional"]:
            match = re.fullmatch(
                r'destination\.hostname == "([a-z0-9.-]+)" && destination\.port == ([0-9]+)',
                check["condition"],
            )
            assert match, f"cannot read the scanned host from {check['condition']!r}"
            scanned.add(f"{match[1]}:{match[2]}")
    chart_values = _HERE.parent / "egress-scan" / "chart" / "values.yaml"
    routes = set(yaml.safe_load(chart_values.read_text())["metrics"]["routes"])
    assert scanned == routes, (scanned, routes)


def test_egress_gateway_and_its_config_wait_for_the_scanner() -> None:
    docs = _docs()
    scanner = _scanner()
    gateway = _one(docs, "Deployment", "atenet-egress")
    config = _mounted_gateway_config(docs)
    assert _wave(scanner) < _wave(config) == _wave(gateway)


def test_egress_scanner_has_warm_replicas_and_a_gateway_only_listener() -> None:
    docs = _docs()
    spec = _scanner()["spec"]
    assert spec["replicas"] == 2
    pod = spec["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["runtimeClassName"] == "gvisor"
    (container,) = pod["containers"]
    image, _, digest = container["image"].partition("@")
    assert image == _SCANNER_IMAGE
    assert re.fullmatch(r"sha256:[a-f0-9]{64}", digest)
    image_values = yaml.safe_load(Path(os.environ["SCANNER_VALUES"]).read_text())
    assert digest == image_values["image"]["digest"]
    assert container["ports"] == [
        {"name": "grpc", "containerPort": 8080},
        {"name": "metrics", "containerPort": 9090},
    ]
    assert container["readinessProbe"]["grpc"] == {"port": 8080}
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    (ingress,) = _one(docs, "CiliumNetworkPolicy", "egress-scan")["spec"]["ingress"]
    (peer,) = ingress["fromEndpoints"]
    assert peer["matchLabels"] == {"app": "atenet-egress"}
    assert ingress["toPorts"] == [{"ports": [{"port": "8080", "protocol": "TCP"}]}]
    egress_policy = _one(docs, "CiliumNetworkPolicy", "atenet-egress-to-scanner")[
        "spec"
    ]
    assert egress_policy["endpointSelector"]["matchLabels"] == {"app": "atenet-egress"}
    assert egress_policy["egress"] == [
        {
            "toEndpoints": [{"matchLabels": {"app": "egress-scan"}}],
            "toPorts": ingress["toPorts"],
        }
    ]


def test_substrate_sync_uses_the_chart_as_the_only_scanner_deployment() -> None:
    app = yaml.safe_load(Path(os.environ["SCANNER_APPLICATION"]).read_text())
    assert app["metadata"]["name"] == "substrate"
    chart, resources = app["spec"]["sources"]
    assert chart["repoURL"] == "ghcr.io/jomcgi/homelab/charts"
    assert chart["chart"] == chart["helm"]["releaseName"] == "egress-scan"
    assert re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", chart["targetRevision"])
    assert resources["path"] == "projects/home-cluster/platform/substrate/resources"
    assert resources["targetRevision"] == "HEAD"
    assert (
        _scanner()["metadata"]["namespace"] == app["spec"]["destination"]["namespace"]
    )
    assert not any(
        d["kind"] == "Deployment" and d["metadata"]["name"] == "egress-scan"
        for d in _docs()
    )


def test_the_receiver_route_keeps_substrate_authorization_and_scoped_mtls() -> None:
    docs = _docs()
    config_name = "atenet-egress-agentgateway-config"
    current = yaml.safe_load((_HERE / "atenet-egress-config.yaml").read_text())
    mounted = yaml.safe_load(_mounted_gateway_config(docs)["data"]["config.yaml"])
    mounted_https = mounted["binds"][0]["listeners"][0]
    # The egress scan of the catch-all route (HOME-938) is the only change;
    # test_egress_scan_changes_only_the_hindsight_and_abliteration_routes
    # checks it.
    for r in mounted_https["routes"]:
        if "name" not in r:
            r["policies"].pop("extAuthz")
    assert mounted_https == current["binds"][0]["listeners"][0]
    base_path = _HERE / "atenet-egress.yaml"
    base = [item for item in yaml.safe_load_all(base_path.read_text()) if item]
    original = yaml.safe_load(
        _one(base, "ConfigMap", config_name)["data"]["config.yaml"]
    )
    routes = current["binds"][0]["listeners"][0]["routes"]
    route = routes.pop(0)
    assert route["name"] == "factory-push-guard"
    host = "factory-push-guard.factory-r-homelab.svc.cluster.local"
    assert route["hostnames"] == [host]
    assert route["backends"] == [
        {
            "dynamic": {},
            "policies": {
                "backendTLS": {
                    # The servicedns certificate's only name (HOME-804).
                    "hostname": host.removesuffix(".cluster.local"),
                    "cert": "/run/podidentity.podcert.ate.dev/credential-bundle.pem",
                    "key": "/run/podidentity.podcert.ate.dev/credential-bundle.pem",
                    "root": "/run/servicedns.podcert.ate.dev/trust-bundle.pem",
                }
            },
        }
    ]
    # The Workers AI guard (HOME-926) is the only other change to the catch-all
    # route; test_workers_ai_guard_admits_only_clef_and_clairic_runs checks it.
    assert routes[0]["policies"].pop("directResponse")
    assert route["policies"] == routes[0]["policies"]
    assert "substrateEgress" in route["policies"]
    assert current == original


def _routes(config: dict):
    for bind in config["binds"]:
        for listener in bind["listeners"]:
            yield from listener.get("routes", [])
            yield from listener.get("tcpRoutes", [])


def test_substrate_egress_routes_use_only_dynamic_backends() -> None:
    # substrateEgress resolves each request's target and overrides a dynamic
    # backend. agentgateway answers 503 "substrateIngress requires a dynamic
    # route backend" on any other kind, which broke every guarded push
    # (HOME-804). Check the source and the mounted scan patch.
    patch = yaml.safe_load((_HERE / "egress-scan/gateway-patch.yaml").read_text())
    for config in (
        yaml.safe_load((_HERE / "atenet-egress-config.yaml").read_text()),
        yaml.safe_load(patch["data"]["config.yaml"]),
    ):
        routes = [
            r for r in _routes(config) if "substrateEgress" in r.get("policies", {})
        ]
        assert any(r.get("name") == "factory-push-guard" for r in routes)
        for route in routes:
            for backend in route["backends"]:
                assert "dynamic" in backend, (route.get("name"), backend)


_WORKERS_AI_RUN = (
    "/client/v4/accounts/7c56b458cd657d96b095c63d181c051f/ai/run/@cf/cloudflare/"
)


def _workers_ai_denied(route: dict, host: str, method: str, path: str) -> bool:
    """Evaluate the route's guard as agentgateway does for one request.

    `host` is the request's Host or :authority. agentgateway lowercases it and
    drops one trailing dot before it sets destination.hostname, the value that
    substrateEgress authorizes, dials and injects the token for.
    """
    (deny,) = route["policies"]["directResponse"]["conditional"]
    assert deny["status"] == 403
    expression = re.fullmatch(
        r"destination\.hostname == '([^']+)' && "
        r"\(request\.method != '([A-Z]+)' \|\| "
        r"!request\.path\.matches\('(\^[^']+\$)'\)\)",
        " ".join(deny["condition"].split()),
    )
    assert expression, deny["condition"]
    guarded, allowed_method, pattern = expression.groups()
    hostname = host.removesuffix(".").lower()
    return hostname == guarded and (
        method != allowed_method or not re.search(pattern, path)
    )


def test_workers_ai_guard_admits_only_clef_and_clairic_runs() -> None:
    config = yaml.safe_load((_HERE / "atenet-egress-config.yaml").read_text())
    routes = _internal_listener(config, "HTTPS")["routes"]
    # The guard is on the catch-all route, the one that dials
    # destination.hostname. No route selects the origin by its hostname: that
    # match is exact, so another spelling of the host would pass the guard by.
    (route,) = (r for r in routes if "name" not in r)
    assert not [r for r in routes if "api.cloudflare.com" in r.get("hostnames", [])]
    assert "substrateEgress" in route["policies"]
    hosts = ("api.cloudflare.com", "API.Cloudflare.com", "api.cloudflare.com.")
    for host in hosts:
        for model in ("clef", "clef-flash", "clef-omni", "clairic"):
            path = _WORKERS_AI_RUN + model
            assert not _workers_ai_denied(route, host, "POST", path), (host, model)
            for method in ("GET", "PUT", "DELETE", "PATCH"):
                assert _workers_ai_denied(route, host, method, path), (host, method)
        for path in (
            _WORKERS_AI_RUN + "other",
            _WORKERS_AI_RUN + "clef/../other",
            _WORKERS_AI_RUN + "clef-flash/extra",
            _WORKERS_AI_RUN + "clairic-other",
            _WORKERS_AI_RUN.replace("cloudflare/", "meta/llama-3.1-8b-instruct"),
            _WORKERS_AI_RUN.replace("7c56b458", "00000000") + "clef",
            "/client/v4/user/tokens/verify",
            "/client/v4/accounts",
            "/",
        ):
            assert _workers_ai_denied(route, host, "POST", path), (host, path)
    # Other origins keep their own EgressPolicy decision.
    assert not _workers_ai_denied(route, "github.com", "GET", "/jomcgi-org/homelab")


def test_the_mounted_gateway_config_carries_the_workers_ai_guard() -> None:
    # The gateway mounts the generated scan patch, not the source file.
    patch = yaml.safe_load((_HERE / "egress-scan/gateway-patch.yaml").read_text())
    config = yaml.safe_load(patch["data"]["config.yaml"])
    (route,) = (
        r for r in _internal_listener(config, "HTTPS")["routes"] if "name" not in r
    )
    assert "substrateEgress" in route["policies"]
    assert not _workers_ai_denied(
        route, "api.cloudflare.com", "POST", _WORKERS_AI_RUN + "clef-flash"
    )
    assert _workers_ai_denied(
        route, "API.cloudflare.com", "POST", _WORKERS_AI_RUN + "other"
    )


def _microvm_job(docs: list[dict]) -> dict:
    return _one(docs, "Job", "microvm-assets-init")


def _containers(job: dict) -> list[dict]:
    pod = job["spec"]["template"]["spec"]
    return pod["initContainers"] + pod["containers"]


def test_microvm_sandboxconfig_pins_the_upstream_amd64_assets() -> None:
    docs = _docs()
    config = _one(docs, "SandboxConfig", "microvm")
    assert config["spec"]["sandboxClass"] == "microvm"
    assert config["spec"]["defaultVersion"] == "v2"
    (version,) = config["spec"]["versions"]
    assert version["name"] == "v2"
    assert version["state"] == "Enabled"
    assert list(version["assets"]) == ["amd64"]
    assets = version["assets"]["amd64"]
    assert {n: a["sha256"] for n, a in assets.items()} == _UPSTREAM_AMD64
    bucket, prefix = _ASSETS["bucket"], _ASSETS["prefix"]
    for name, asset in assets.items():
        # Digest-keyed, and outside the /atespaces/ snapshot prefix the
        # objectstore plugin refuses to serve as assets.
        assert asset["url"] == f"s3://{bucket}/{prefix}/amd64/{asset['sha256']}", name
        assert "/atespaces/" not in asset["url"]
    # The staging Job's pins are the SandboxConfig's pins.
    assert {n: a["sha256"] for n, a in _ASSETS["assets"].items()} == _UPSTREAM_AMD64
    # gVisor is untouched: its class default stays the only default gvisor
    # config. The fork's config is not a default (see
    # test_gvisor_fork_slice_is_wired).
    names = {d["metadata"]["name"] for d in docs if d["kind"] == "SandboxConfig"}
    assert names == {"gvisor-default", "microvm", "gvisor-fork"}


def test_microvm_assets_come_from_pinned_official_releases() -> None:
    assets = _ASSETS["assets"]
    assert _ASSETS["kata"]["url"].startswith(
        "https://github.com/kata-containers/kata-containers/releases/download/4.3.1/"
    )
    assert assets["cloud-hypervisor"]["url"] == (
        "https://github.com/cloud-hypervisor/cloud-hypervisor/releases/download/"
        "v53.0/cloud-hypervisor-static"
    )
    kata = {n: a["kata"] for n, a in assets.items() if "kata" in a}
    assert set(kata) == {"virtiofsd", "kata-kernel", "kata-image"}
    assert all("sha256" in a for a in assets.values())


def test_microvm_asset_job_is_a_wave_1_sync_hook_with_pinned_images() -> None:
    docs = _docs()
    job = _microvm_job(docs)
    annotations = job["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/hook"] == "Sync"
    assert annotations["argocd.argoproj.io/hook-delete-policy"] == "BeforeHookCreation"
    assert _wave(job) == 1
    for container in _containers(job):
        assert "@sha256:" in container["image"], container["name"]
        assert not container["image"].endswith(":latest")


def test_microvm_asset_job_is_bounded_and_locked_down() -> None:
    pod = _microvm_job(_docs())["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    for container in pod["initContainers"] + pod["containers"]:
        name = container["name"]
        limits = container["resources"]["limits"]
        assert "memory" in limits and "ephemeral-storage" in limits, name
        assert container["resources"]["requests"]["ephemeral-storage"], name
        context = container["securityContext"]
        assert context["allowPrivilegeEscalation"] is False, name
        assert context["capabilities"] == {"drop": ["ALL"]}, name
    (work,) = [v for v in pod["volumes"] if v["name"] == "work"]
    assert "sizeLimit" in work["emptyDir"]


def test_microvm_asset_job_mounts_its_generated_config_and_matches_the_pins() -> None:
    docs = _docs()
    job = _microvm_job(docs)
    (volume,) = [
        v for v in job["spec"]["template"]["spec"]["volumes"] if v["name"] == "config"
    ]
    config = _one(docs, "ConfigMap", volume["configMap"]["name"])
    assert set(config["data"]) == {"assets.json", "stage.py"}
    assert json.loads(config["data"]["assets.json"]) == _ASSETS
    # The shell steps take the bucket and key prefix from env, not assets.json.
    for container in _containers(job):
        env = {e["name"]: e["value"] for e in container.get("env", []) if "value" in e}
        if "BUCKET" in env:
            assert env["BUCKET"] == _ASSETS["bucket"]
            assert env["PREFIX"] == _ASSETS["prefix"]
            assert env["ARCH"] == _ASSETS["arch"]
            assert container["envFrom"] == [
                {"secretRef": {"name": "ate-snapshots-rf1-s3"}}
            ]
    assert _ASSETS["bucket"] == "ate-snapshots"
    assert _ASSETS["tools"]["kubectl-ate"]["url"].startswith(
        "https://github.com/agent-substrate/substrate/releases/download/v1.1.0/"
    )


def test_microvm_asset_job_reaches_only_garage_and_github_releases() -> None:
    docs = _docs()
    policy = _one(docs, "CiliumNetworkPolicy", "microvm-assets-init")["spec"]
    assert policy["endpointSelector"]["matchLabels"] == {"app": "microvm-assets-init"}
    assert "ingress" not in policy
    dns, garage, github = policy["egress"]
    assert dns == {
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
                "rules": {"dns": github["toFQDNs"]},
            }
        ],
    }
    assert garage["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "garage-snapshots",
                "app.kubernetes.io/name": "garage",
            }
        }
    ]
    assert garage["toPorts"] == [{"ports": [{"port": "3900", "protocol": "TCP"}]}]
    assert {f["matchName"] for f in github["toFQDNs"]} == {
        "github.com",
        "release-assets.githubusercontent.com",
        "objects.githubusercontent.com",
    }
    assert github["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
    pod_labels = _microvm_job(docs)["spec"]["template"]["metadata"]["labels"]
    assert pod_labels == {"app": "microvm-assets-init"}


def test_microvm_spike_pool_runs_one_pinned_microvm_worker() -> None:
    docs = _docs()
    namespace = _one(docs, "Namespace", _SPIKE_NS)
    assert (
        namespace["metadata"]["labels"]["factory.jomcgi.dev/substrate-workers"]
        == "true"
    )
    pool = _one(docs, "WorkerPool", "microvm-spike")
    assert pool["metadata"]["namespace"] == _SPIKE_NS
    assert pool["metadata"]["labels"] == {"workload": "microvm-spike"}
    assert pool["spec"]["replicas"] == 1
    assert pool["spec"]["sandboxClasses"] == [
        {"name": "microvm", "configRef": {"name": "microvm"}}
    ]
    assert pool["spec"]["workerImage"] == (
        "ghcr.io/agent-substrate/substrate/ateworker-microvm:v1.1.0"
        "@sha256:1b8424b56729560a33195862341bced4fb0c65b0579d87f9e25c2c63ec1e5364"
    )
    template = pool["spec"]["template"]
    account = _one(docs, "ServiceAccount", template["serviceAccountName"])
    assert account["metadata"]["namespace"] == _SPIKE_NS
    assert account["automountServiceAccountToken"] is False
    assert template["resources"]["limits"]["memory"] == "1Gi"
    assert template["resources"]["requests"]["memory"] == "256Mi"
    # No other pool shares the spike namespace.
    pools = [d for d in docs if d["kind"] == "WorkerPool"]
    assert [
        p["metadata"]["name"] for p in pools if p["metadata"]["namespace"] == _SPIKE_NS
    ] == ["microvm-spike"]


def test_microvm_spike_namespace_allows_only_the_router_and_the_gateway() -> None:
    # The fork pool's namespace has the same policy, so pick the spike's.
    (policy,) = [
        d["spec"]
        for d in _docs()
        if d["kind"] == "CiliumNetworkPolicy"
        and d["metadata"]["name"] == "substrate-workers"
        and d["metadata"].get("namespace") == _SPIKE_NS
    ]
    (ingress,) = policy["ingress"]
    (egress,) = policy["egress"]
    assert ingress["fromEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "ate-system",
                "app": "atenet-router",
            }
        }
    ]
    assert egress["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "ate-system",
                "app": "atenet-egress",
            }
        }
    ]
    for rule in (ingress, egress):
        assert rule["toPorts"] == [{"ports": [{"port": "8443", "protocol": "TCP"}]}]


_ROUTER_CLIENTS = [
    "spiffe://cluster.local/ns/ate-system/sa/atenet-client",
    # The fork Jobs and later the fork runner (Joe, 2026-11-28, HOME-924).
    "spiffe://cluster.local/ns/ate-system/sa/ate-client",
    # factory-run MCP server reaching code-runner fork children (HOME-927).
    "spiffe://cluster.local/ns/factory/sa/factory-run",
    # bazel-scaleset-bridge dispatching GitHub Actions JIT configs to bazel-rbe fork children (HOME-2497).
    "spiffe://cluster.local/ns/ate-system/sa/bazel-scaleset-bridge",
    # session-mesh proxies authorized operator previews.
    "spiffe://cluster.local/ns/session-mesh/sa/session-mesh-session-mesh",
]


def test_router_allows_only_the_expected_client_identities() -> None:
    # The router checks a client by its SPIFFE ID alone, and an allowed ID can
    # reach any actor outside live-apps and bosun-apps. engine-gate left the
    # list when Joe deferred the Semgrep tier (2026-11-24). egress-scan, which
    # parses untrusted bytes, must never be in this list, nor a wildcard, and
    # neither may the deferred engine-gate ID. The list is in atenet-router.yaml.
    config = yaml.safe_load(
        _one(_docs(), "ConfigMap", "atenet-router-agentgateway-config")["data"][
            "config.yaml"
        ]
    )
    (rule,) = config["frontendPolicies"]["networkAuthorization"]["rules"]
    ids = re.search(r"source\.spiffeId in \[(.*?)\]", rule["allow"]).group(1)
    assert re.findall(r'"([^"]+)"', ids) == _ROUTER_CLIENTS
    assert "egress-scan" not in rule["allow"] and "*" not in rule["allow"]
    assert "engine-gate" not in rule["allow"]


_SESSION_MESH_ID = "spiffe://cluster.local/ns/session-mesh/sa/session-mesh-session-mesh"
_FACTORY_RUN_ID = "spiffe://cluster.local/ns/factory/sa/factory-run"
_BAZEL_SCALESET_ID = "spiffe://cluster.local/ns/ate-system/sa/bazel-scaleset-bridge"


def _router_refusal(
    policy: dict,
    spiffe_id: str | None,
    connect: list[str] | None = None,
    inner: list[str] | None = None,
) -> int | None:
    """Evaluate the router's refusals as agentgateway does for one request.

    `connect` and `inner` are the ate-target-actor values of the CONNECT and of
    the inner request. The first matching rule answers. None: no rule matches.
    """
    rules = policy["directResponse"]["conditional"]
    duplicate, namespace, *scoped = rules
    headers = {"source.connectHeaders": connect, "request.headers": inner}
    assert " ".join(duplicate["condition"].split()) == " || ".join(
        f"('ate-target-actor' in {name} && size({name}.raw()['ate-target-actor']) != 1)"
        for name in headers
    )
    if any(values is not None and len(values) != 1 for values in headers.values()):
        return duplicate["status"]

    condition = " ".join(namespace["condition"].split())
    expression = re.fullmatch(
        r"default\(source\.spiffeId, ''\) != '([^']+)' && \((.+)\)", condition
    )
    assert expression, condition
    allowed, targets = expression.groups()
    clause = re.compile(
        r"\('ate-target-actor' in ([\w.]+) && "
        r"\1\['ate-target-actor'\]\.startsWith\('([^']+)'\)\)"
    )
    checks = [clause.fullmatch(part) for part in targets.split(" || ")]
    assert all(checks), targets
    if (spiffe_id or "") != allowed and any(
        headers[check[1]] is not None and headers[check[1]][0].startswith(check[2])
        for check in checks
    ):
        return namespace["status"]

    scoped_clause = re.compile(
        r"\('ate-target-actor' in ([\w.]+) && "
        r"!\1\['ate-target-actor'\]\.startsWith\('([^']+)'\)\)"
    )
    for rule in scoped:
        scond = " ".join(rule["condition"].split())
        sexpr = re.fullmatch(
            r"default\(source\.spiffeId, ''\) == '([^']+)' && \((.+)\)", scond
        )
        assert sexpr, scond
        caller, stargets = sexpr.groups()
        schecks = [scoped_clause.fullmatch(part) for part in stargets.split(" || ")]
        assert all(schecks), stargets
        if (spiffe_id or "") == caller and any(
            headers[check[1]] is not None
            and not headers[check[1]][0].startswith(check[2])
            for check in schecks
        ):
            return rule["status"]
    return None


@pytest.mark.parametrize("atespace", ["live-apps", "bosun-apps"])
def test_only_session_mesh_reaches_the_live_apps(atespace: str) -> None:
    # A live app takes the identity and the admin groups of a caller from its
    # headers, so only session-mesh, which checks the person, may reach one.
    config = yaml.safe_load(
        _one(_docs(), "ConfigMap", "atenet-router-agentgateway-config")["data"][
            "config.yaml"
        ]
    )
    listeners = [li for bind in config["binds"] for li in bind["listeners"]]
    routes = config["routes"] + [r for li in listeners for r in li["routes"]]
    assert len(routes) == 4
    assert _SESSION_MESH_ID in _ROUTER_CLIENTS
    live, other = [f"{atespace}/demo"], ["factory-r-homelab/session-1"]
    scoped_clients = {_FACTORY_RUN_ID, _BAZEL_SCALESET_ID}
    for route in routes:
        policy = route["policies"]
        assert "substrateIngress" in policy, route["name"]
        for client in [*_ROUTER_CLIENTS, None]:
            want = None if client == _SESSION_MESH_ID else 403
            for connect, inner in (
                (live, None),
                (None, live),
                (live, live),
                (live, other),
                (other, live),
            ):
                case = (route["name"], client, connect, inner)
                assert _router_refusal(policy, client, connect, inner) == want, case
            other_want = 403 if client in scoped_clients else None
            for name in (other, [f"{atespace}-other/demo"], [f"other/{atespace}"]):
                assert _router_refusal(policy, client, name, None) == other_want
                assert _router_refusal(policy, client, None, name) == other_want
            # A second value cannot hide the target.
            for values in (live + other, other + live):
                assert _router_refusal(policy, client, None, values) == 404
                assert _router_refusal(policy, client, values, None) == 404


@pytest.mark.parametrize(
    ("client", "allowed_atespace"),
    [
        (_FACTORY_RUN_ID, "code-runner"),
        (_BAZEL_SCALESET_ID, "bazel-rbe"),
    ],
)
def test_scoped_router_clients_reach_only_their_own_atespace(
    client: str, allowed_atespace: str
) -> None:
    # HOME-2856: factory-run and bazel-scaleset-bridge may reach only their own
    # target atespace, never arbitrary actors.
    config = yaml.safe_load(
        _one(_docs(), "ConfigMap", "atenet-router-agentgateway-config")["data"][
            "config.yaml"
        ]
    )
    listeners = [li for bind in config["binds"] for li in bind["listeners"]]
    routes = config["routes"] + [r for li in listeners for r in li["routes"]]
    assert len(routes) == 4
    own = [f"{allowed_atespace}/child-1"]
    forbidden_targets = [
        ["factory-r-homelab/session-1"],
        [f"{allowed_atespace}-other/child-1"],
        [f"other/{allowed_atespace}"],
        ["live-apps/demo"],
        ["bosun-apps/demo"],
    ]
    for route in routes:
        policy = route["policies"]
        assert _router_refusal(policy, client, own, None) is None
        assert _router_refusal(policy, client, None, own) is None
        assert _router_refusal(policy, client, own, own) is None
        for bad in forbidden_targets:
            assert _router_refusal(policy, client, bad, None) == 403
            assert _router_refusal(policy, client, None, bad) == 403
            assert _router_refusal(policy, client, own, bad) == 403
            assert _router_refusal(policy, client, bad, own) == 403
        for dup in (own + forbidden_targets[0], forbidden_targets[0] + own):
            assert _router_refusal(policy, client, dup, None) == 404
            assert _router_refusal(policy, client, None, dup) == 404


def _factory_v2_provision_job(docs: list[dict]) -> dict:
    (provision_job,) = [
        d
        for d in docs
        if d["kind"] == "Job"
        and d["metadata"]["name"].startswith("factory-v2-fork-provision-")
    ]
    return provision_job


def test_router_rolls_out_on_config_change_before_provisioning() -> None:
    # Deployment/atenet-router mounts a static ConfigMap, so its pod template
    # carries the SHA-256 of config.yaml. ArgoCD then rolls out the new router
    # in wave 0 before the wave 5 provisioning Job creates live-app-r2.
    docs = _docs()
    cm = _one(docs, "ConfigMap", "atenet-router-agentgateway-config")
    router = _one(docs, "Deployment", "atenet-router")
    want = hashlib.sha256(cm["data"]["config.yaml"].encode()).hexdigest()
    got = router["spec"]["template"]["metadata"]["annotations"][
        "homelab.jomcgi.dev/config-sha256"
    ]
    assert got == want
    assert _wave(router) < _wave(_factory_v2_provision_job(docs))


def test_substrate_postgres_retires_the_factory_reaper() -> None:
    docs = _docs()
    hba = _one(docs, "ConfigMap", "postgres-config")["data"]["pg_hba.conf"]
    assert "factory_reaper" not in hba
    assert "hostssl atepg substrate_owner_user,substrate_readwrite_user all cert" in hba
    pod = _one(docs, "StatefulSet", "postgres")["spec"]["template"]["spec"]
    postgres = next(c for c in pod["containers"] if c["name"] == "postgres")
    sql = postgres["lifecycle"]["postStart"]["exec"]["command"][-1]
    assert "CREATE ROLE factory_reaper" not in sql
    assert "ALTER ROLE factory_reaper NOLOGIN PASSWORD NULL" in sql
    assert "DROP ROLE factory_reaper" in sql
    assert "CASCADE" not in sql


def test_each_atespace_injects_only_its_own_labelled_secrets() -> None:
    # credential-provider-policy.yaml. An atespace reads only the namespace of its own
    # name, and only Secrets with the injectable label. factory-intsec,
    # factory-fable and factory-arbiter hold only their Agents' Workers AI
    # token (HOME-1458).
    config = _one(_docs(), "ConfigMap", "k8s-credential-provider-namespace-policy")
    policies = yaml.safe_load(config["data"]["namespace-policy.yaml"])["policies"]
    atespaces = [p["atespace"] for p in policies]
    assert len(set(atespaces)) == len(atespaces)
    assert {
        "factory-r-homelab",
        "factory-r-homelab-review",
        "factory-intsec",
        "factory-fable",
        "factory-arbiter",
        "code-runner",
    } <= set(atespaces)
    assert {"factory-r-homelab-planner", "factory-memory-audit"}.isdisjoint(atespaces)
    for policy in policies:
        assert policy == {
            "atespace": policy["atespace"],
            "allowedNamespaces": [policy["atespace"]],
            "secretSelector": {"matchLabels": {"substrate.ate.dev/injectable": "true"}},
        }


def test_engine_gate_is_not_a_global_owner() -> None:
    # The gate gets the editor role of one atespace, not a bootstrap owner seat.
    args = [
        a
        for d in _docs()
        if d["kind"] == "Deployment" and d["metadata"]["name"] == "ate-api-server"
        for c in d["spec"]["template"]["spec"]["containers"]
        for a in c.get("args", [])
    ]
    owners = [a for a in args if a.startswith("--authz-bootstrap-owners=")]
    assert owners == [_BOOTSTRAP_OWNERS]
    assert "engine-gate" not in _BOOTSTRAP_OWNERS


_BOOTSTRAP_OWNERS = (
    "--authz-bootstrap-owners=system:serviceaccount:ate-system:ate-client"
)


def test_ate_client_has_no_extra_role_bindings() -> None:
    docs = _docs()
    server = _one(docs, "Deployment", "ate-api-server")
    args = server["spec"]["template"]["spec"]["containers"][0]["args"]
    assert _BOOTSTRAP_OWNERS in args
    for doc in docs:
        if doc["kind"] in ("RoleBinding", "ClusterRoleBinding"):
            assert "ate-client" not in json.dumps(doc.get("subjects", [])), doc[
                "metadata"
            ]["name"]


_FORK_NS = "substrate-gvisor-fork"
_CODE_RUNNER_NS = "substrate-code-runner"
_CODER_V2_NS = "substrate-coder-v2"
_BAZEL_RBE_NS = "substrate-bazel-rbe"
_PILOT_SYSTRAP_NS = "substrate-pilot-systrap"
_V2_SYSTRAP_POOLS = (
    ("substrate-pilot-systrap", "pilot-systrap"),
    ("substrate-planner-v2", "planner-v2"),
    ("substrate-intsec-v2", "intsec-v2"),
    ("substrate-fable-v2", "fable-v2"),
    ("substrate-arbiter-v2", "arbiter-v2"),
    ("substrate-memory-audit-v2", "memory-audit-v2"),
    ("substrate-storyboard-agent-v2", "storyboard-agent-v2"),
    ("substrate-coder-v2-systrap", "coder-v2-systrap"),
    ("substrate-reviewer-v2-systrap", "reviewer-v2-systrap"),
    ("substrate-orchestrator-v2", "orchestrator-v2"),
    ("substrate-evaluator-v2", "evaluator-v2"),
    ("substrate-replay-evaluator-v2", "replay-evaluator-v2"),
)
_CODE_RUNNER_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/home-cluster/platform/substrate/"
    "gvisor-fork/code-runner"
)
# Every object ../gvisor-fork renders (step 5 of the enable steps). A new object
# there changes the cluster, so it must be listed here in the same change.
_FORK_OBJECTS = {
    ("CiliumNetworkPolicy", "ate-system", "ate-api-server-gvisor-fork-conformance"),
    ("CiliumNetworkPolicy", "ate-system", "gvisor-fork-assets-init"),
    ("CiliumNetworkPolicy", "ate-system", "gvisor-fork-conformance"),
    ("CiliumNetworkPolicy", "ate-system", "ate-api-server-gvisor-fork-x5"),
    ("CiliumNetworkPolicy", "ate-system", "gvisor-fork-x5"),
    ("Job", "ate-system", "gvisor-fork-x5-6"),
    ("CiliumNetworkPolicy", _FORK_NS, "substrate-workers"),
    ("Job", "ate-system", "gvisor-fork-assets-init"),
    ("Job", "ate-system", "gvisor-fork-conformance-9"),
    ("Namespace", None, _FORK_NS),
    ("SandboxConfig", None, "gvisor-fork"),
    ("ServiceAccount", _FORK_NS, "fork-worker"),
    ("WorkerPool", _FORK_NS, "gvisor-fork"),
    ("CiliumNetworkPolicy", _CODE_RUNNER_NS, "substrate-workers"),
    ("Namespace", None, _CODE_RUNNER_NS),
    ("ServiceAccount", _CODE_RUNNER_NS, "fork-worker"),
    ("WorkerPool", _CODE_RUNNER_NS, "code-runner"),
    ("CiliumNetworkPolicy", _CODER_V2_NS, "substrate-workers"),
    ("Namespace", None, _CODER_V2_NS),
    ("ServiceAccount", _CODER_V2_NS, "fork-worker"),
    ("WorkerPool", _CODER_V2_NS, "coder-v2"),
    ("CiliumNetworkPolicy", _BAZEL_RBE_NS, "substrate-workers"),
    ("HorizontalPodAutoscaler", _BAZEL_RBE_NS, "bazel-rbe"),
    ("Namespace", None, _BAZEL_RBE_NS),
    ("ServiceAccount", _BAZEL_RBE_NS, "systrap-worker"),
    ("WorkerPool", _BAZEL_RBE_NS, "bazel-rbe"),
    ("CiliumNetworkPolicy", _PILOT_SYSTRAP_NS, "substrate-workers"),
    ("HorizontalPodAutoscaler", _PILOT_SYSTRAP_NS, "pilot-systrap"),
    ("Namespace", None, _PILOT_SYSTRAP_NS),
    ("ServiceAccount", _PILOT_SYSTRAP_NS, "systrap-worker"),
    ("WorkerPool", _PILOT_SYSTRAP_NS, "pilot-systrap"),
    *(
        obj
        for ns, pool in _V2_SYSTRAP_POOLS
        if pool != "pilot-systrap"
        for obj in (
            ("CiliumNetworkPolicy", ns, "substrate-workers"),
            ("HorizontalPodAutoscaler", ns, pool),
            ("Namespace", None, ns),
            ("ServiceAccount", ns, "systrap-worker"),
            ("WorkerPool", ns, pool),
        )
    ),
    ("CiliumNetworkPolicy", "ate-system", "code-runner-provision"),
    ("CiliumNetworkPolicy", "ate-system", "ate-api-server-code-runner-provision"),
    ("Job", "ate-system", "code-runner-provision-1"),
    ("Job", "ate-system", "code-runner-provision-14"),
    ("Job", "ate-system", "code-runner-provision-13"),
    ("CiliumNetworkPolicy", "ate-system", "factory-v2-fork-provision"),
    ("CiliumNetworkPolicy", "ate-system", "ate-api-server-factory-v2-fork-provision"),
    ("Job", "ate-system", "factory-v2-fork-provision-48"),
}
_GVISOR_DEFAULT = "sandboxconfig.ate.dev/is-class-default"


def test_gvisor_fork_slice_is_wired() -> None:
    # The gVisor sandbox-fork slice lives in ../gvisor-fork. ArgoCD reads only
    # this directory, and since step 5 of the enable steps it lists the slice.
    # The slice runs no factory actor: the pool has one worker (step 6), the
    # ForkSeed gate is on (step 7: test_fork_seed_gate_is_on) and the
    # conformance Job runs once (step 8). The latency Jobs stay out of the render:
    # they need a pool restart first, and the data Job a router grant.
    app = yaml.safe_load(Path(os.environ["SCANNER_APPLICATION"]).read_text())
    paths = [s["path"] for s in app["spec"]["sources"] if "path" in s]
    assert paths == ["projects/home-cluster/platform/substrate/resources"]
    kustomization = yaml.safe_load((_HERE / "kustomization.yaml").read_text())
    listed = kustomization["resources"] + kustomization.get("components", [])
    assert [r for r in listed if r.startswith("..")] == [
        "../gvisor-fork",
    ]
    docs = _docs()

    def key(d: dict) -> tuple:
        return (d["kind"], d["metadata"].get("namespace"), d["metadata"]["name"])

    # Build the slice's own directory, so an object without "gvisor-fork" in
    # its name cannot slip past: every object it renders is listed here, and
    # ../resources renders each of them.
    slice_docs = subprocess.run(
        [os.environ["KUSTOMIZE_BIN"], "build", str(_HERE.parent / "gvisor-fork")],
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    rendered = {key(d) for d in yaml.safe_load_all(slice_docs) if d}
    assert rendered <= {key(d) for d in docs}
    # The generated ConfigMaps carry a content hash in their names.
    configmaps = {k for k in rendered if k[0] == "ConfigMap"}
    assert {k[2].rsplit("-", 1)[0] for k in configmaps} == {
        "code-runner-provision",
        "code-runner-provision-v2",
        "code-runner-provision-v4",
        "factory-v2-fork-provision",
        "gvisor-fork-assets",
        "gvisor-fork-conformance",
        "gvisor-fork-x5",
    }
    assert rendered - configmaps == _FORK_OBJECTS
    classes = {
        d["metadata"]["name"]: d["spec"]["sandboxClass"]
        for d in docs
        if d["kind"] == "SandboxConfig"
    }
    assert classes == {
        "gvisor-default": "gvisor",
        "gvisor-fork": "gvisor",
        "microvm": "microvm",
    }
    # gvisor-default stays the class default, so existing pools resolve it.
    configs = {d["metadata"]["name"]: d for d in docs if d["kind"] == "SandboxConfig"}
    assert configs["gvisor-default"]["metadata"]["annotations"][_GVISOR_DEFAULT]
    assert _GVISOR_DEFAULT not in configs["gvisor-fork"]["metadata"].get(
        "annotations", {}
    )
    # One worker. No template sets fork_config until the conformance Job makes
    # its own (and deletes it), so the worker holds no seed.
    pool = _one(docs, "WorkerPool", "gvisor-fork")
    assert pool["spec"]["replicas"] == 1
    conformance = _one(docs, "Job", "gvisor-fork-conformance-9")
    assert conformance["spec"]["suspend"] is False
    # A Pending Job leaves the Application Degraded and the cluster is request
    # tight, so the pod requests little.
    (container,) = conformance["spec"]["template"]["spec"]["containers"]
    assert container["resources"]["requests"]["memory"] == "64Mi"
    # The Job's config volume names the generated ConfigMap, whose name carries
    # a hash of conformance/. The live Job's pod template is immutable, so a
    # changed hash makes the apply fail and the Job never starts. Editing
    # conformance/ means a new run suffix: change this name and the Job's together.
    (conformance_map,) = [
        k[2] for k in configmaps if k[2].startswith("gvisor-fork-conformance-")
    ]
    (config_volume,) = [
        v
        for v in conformance["spec"]["template"]["spec"]["volumes"]
        if v["name"] == "config"
    ]
    assert config_volume["configMap"]["name"] == conformance_map
    assert conformance_map == "gvisor-fork-conformance-khtmk9cc87"
    assert not [
        d for d in docs if d["metadata"]["name"].startswith("gvisor-fork-latency")
    ]
    # The namespace is kept when the Application goes, like every Namespace.
    namespace = _one(docs, "Namespace", _FORK_NS)
    assert (
        "Prune=false"
        in namespace["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
    )
    # The asset Job is a Sync hook, so Argo runs it on the first sync and holds
    # that sync until its pod is scheduled: keep its pod request small
    # (the nodes are request-tight; node-2 had 1981Mi left on 2026-11-23).
    job = _one(docs, "Job", "gvisor-fork-assets-init")
    assert job["metadata"]["annotations"]["argocd.argoproj.io/hook"] == "Sync"
    pod = job["spec"]["template"]["spec"]
    init = max(
        int(c["resources"]["requests"]["memory"].removesuffix("Mi"))
        for c in pod["initContainers"]
    )
    main = sum(
        int(c["resources"]["requests"]["memory"].removesuffix("Mi"))
        for c in pod["containers"]
    )
    assert max(init, main) <= 256


def test_engine_provisioning_is_not_wired() -> None:
    # Joe deferred the Semgrep tier on 2026-11-24. The provisioning and teardown
    # Jobs (egress-scan/gate/provision) ran their course and are not in the
    # kustomization: the wired render holds none of their objects.
    names = {(d["kind"], d["metadata"]["name"]) for d in _docs()}
    assert not {n for k, n in names if k == "Job" and n.startswith("egress-engine-")}
    assert not {n for k, n in names if n.startswith("egress-engine-provision")}


_GATE_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/platform-factory/substrate/egress-scan/gate"
)
# Every object ../egress-scan/gate/manifests renders. A new object there changes
# the cluster, so it must be listed here in the same change.
_GATE_OBJECTS = {
    ("CiliumClusterwideNetworkPolicy", None, "prometheus-scrape-engine-gate"),
    ("CiliumNetworkPolicy", "ate-system", "ate-api-server-engine-gate"),
    ("CiliumNetworkPolicy", "ate-system", "egress-scan-to-engine-gate"),
    ("CiliumNetworkPolicy", "ate-system", "engine-gate"),
    ("Service", "ate-system", "engine-gate"),
    ("ServiceAccount", "ate-system", "engine-gate"),
    ("StatefulSet", "ate-system", "engine-gate"),
    ("ValidatingAdmissionPolicy", None, "engine-gate-pods"),
    ("ValidatingAdmissionPolicy", None, "engine-gate-serviceaccount"),
    ("ValidatingAdmissionPolicy", None, "engine-gate-workloads"),
    ("ValidatingAdmissionPolicyBinding", None, "engine-gate-pods"),
    ("ValidatingAdmissionPolicyBinding", None, "engine-gate-serviceaccount"),
    ("ValidatingAdmissionPolicyBinding", None, "engine-gate-workloads"),
}


def test_engine_gate_is_not_deployed_and_its_pin_follows_the_build() -> None:
    # Joe deferred the Semgrep tier on 2026-11-24. The gate's manifests stay in
    # the repository (egress-scan/gate/manifests) and are not listed in
    # kustomization.yaml, so the wired render holds none of its objects.
    docs = _docs()

    def key(d: dict) -> tuple:
        return (d["kind"], d["metadata"].get("namespace"), d["metadata"]["name"])

    wired = {key(d) for d in docs}
    # The admission guard of the ServiceAccount left with the router grant: no
    # ID of the gate is trusted any more (test_router_allows_exactly_the_two_...).
    assert not (_GATE_OBJECTS & wired), "engine-gate objects are wired"
    # The gate's own directory still renders exactly _GATE_OBJECTS, so that
    # deploying it again is a one-line change that this test already covers.
    gate_docs = subprocess.run(
        [
            os.environ["KUSTOMIZE_BIN"],
            "build",
            str(_HERE.parent / "egress-scan" / "gate" / "manifests"),
        ],
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    rendered = [d for d in yaml.safe_load_all(gate_docs) if d]
    assert {key(d) for d in rendered} == _GATE_OBJECTS
    sts = _one(rendered, "StatefulSet", "engine-gate")
    (container,) = sts["spec"]["template"]["spec"]["containers"]
    digest = Path(os.environ["GATE_DIGEST"]).read_text().strip()
    # The pin is the digest of the image that main's CI pushed: a change to the
    # gate's code or its image config changes it, and the pin follows in the
    # same change (egress-scan/gate/manifests/kustomization.yaml).
    assert container["image"] == f"{_GATE_IMAGE}@{digest}"


_PREVIEW = ["PerTemplateSnapshotLocation", "GoldenEgressPolicy", "ForkSeed"]


def test_fork_seed_gate_is_on() -> None:
    # Step 7 of the enable steps (projects/home-cluster/README.md, "gVisor
    # sandbox fork"): the API server, the controller and atelet all take
    # ForkSeed in --preview. The controller passes its --preview to worker
    # pods. An upstream v1.1.0 worker does not know ForkSeed and exits on it,
    # so the control plane must be the fork build that gives the gate to
    # workers of KVM pools only (substrate 1e7a877d0ca3, test
    # TestBuildDeploymentPreviewForkSeed: "non-KVM args equal gate-off
    # args"). This test cannot run the controller. It pins that build and
    # checks that the gate is only ever in the three components' --preview
    # and that no non-KVM pool names a worker image that knows the gate. The
    # WorkerPool CRD's field text names the gate, so only container arguments
    # are read.
    previews = {}
    for doc in _docs():
        if doc["kind"] not in {"Deployment", "DaemonSet", "StatefulSet"}:
            continue
        for container in doc["spec"]["template"]["spec"]["containers"]:
            for arg in container.get("args", []):
                if arg.startswith("--preview"):
                    previews[doc["metadata"]["name"]] = arg
    expected = "--preview=" + ",".join(_PREVIEW)
    assert previews == {
        "ate-api-server": expected,
        "ate-controller": expected,
        "atelet": expected,
    }
    # Only the KVM fork pools can hold a seed: no other pool runs on the KVM
    # platform.
    kvm_pools = sorted(
        d["metadata"]["name"]
        for d in _docs()
        if d["kind"] == "WorkerPool"
        and any(c.get("platform") == "kvm" for c in d["spec"]["sandboxClasses"])
    )
    assert kvm_pools == [
        "code-runner",
        "coder-v2",
        "gvisor-fork",
    ]
    # ForkSeed is nowhere else: no other container argument or variable of a
    # rendered workload names it.
    for doc in _docs():
        if doc["kind"] not in {"Deployment", "DaemonSet", "StatefulSet", "Job"}:
            continue
        pod = doc["spec"]["template"]["spec"]
        for container in pod.get("initContainers", []) + pod["containers"]:
            texts = [*container.get("args", []), *container.get("command", [])]
            texts += [e.get("value", "") for e in container.get("env", [])]
            named = [x for x in texts if "ForkSeed" in x]
            if doc["metadata"]["name"] in previews:
                named = [x for x in named if not x.startswith("--preview=")]
            assert not named, (doc["metadata"]["name"], named)
    # The control plane is a build that gives the gate to KVM pools' workers
    # only: add a later build here when the fork controller changes.
    controller = _images(_docs())["ate-controller/ate-controller"]
    assert controller.split("@")[0].rsplit(":", 1)[1] in _KVM_ONLY_GATE_BUILDS
    # Every other pool in this render (the repository's other WorkerPools are
    # in the factory chart) runs an upstream v1.1.0 worker, which
    # does not know ForkSeed. Its --preview must stay as it is with the gate
    # off, which only the build above guarantees.
    for doc in _docs():
        if doc["kind"] == "WorkerPool" and doc["metadata"]["name"] not in set(
            kvm_pools
        ):
            image = doc["spec"]["workerImage"]
            assert image.startswith("ghcr.io/agent-substrate/substrate/ateworker-"), (
                image
            )
            assert ":v1.1.0@sha256:" in image, image


# 8cf248b96e08 contains the earlier KVM-only ForkSeed patch (1e7a877d0ca3), so
# all builds below give the gate to KVM pools' workers only.
_KVM_ONLY_GATE_BUILDS = {
    "fork-1e7a877d0ca3",
    "fork-8cf248b96e08",
    "fork-c7f37a993862",
    "fork-51d92eb8fdc8",
    "fork-8aafbf768247",
    "fork-56e886ae2967",
    "fork-c75f96feaba2",
    "fork-92de8c14ecc2",
    "fork-005fcb5ff18b",
    "fork-3be0beb25e0e",
    "fork-78f4530f5f4b",
    "fork-d2077e5332da",
}
_FORK_IMAGES = "ghcr.io/jomcgi-org/homelab/substrate-fork/"
_FORK_TAG = "fork-d2077e5332da"
# The build the completed conformance Job ran with (a Job's pod template is
# immutable). The provisioning Jobs run the CLI of the control plane's build.
_CONFORMANCE_CLI_TAG = "fork-c7f37a993862"
_FORK_DIGESTS = {
    "ateapi": "6900a4ca5fba1363b7e4483d371ef0db3a12b3d6907f5bd34f41dd352a51d1e6",
    "atecontroller": "77caa0a1451b905c797822ffd6f701cbf148c1d2a0777458b987345f85474b35",
    "atelet": "81231357715c1074d42ae7b516aee114ce993880013404016691f7649b0b6e08",
}


def _images(docs: list[dict]) -> dict[str, str]:
    """Every container image in the rendered Deployments, DaemonSets and
    StatefulSets, keyed by workload and container name."""
    out = {}
    for doc in docs:
        if doc["kind"] not in {"Deployment", "DaemonSet", "StatefulSet"}:
            continue
        pod = doc["spec"]["template"]["spec"]
        for container in pod.get("initContainers", []) + pod["containers"]:
            key = f"{doc['metadata']['name']}/{container['name']}"
            out[key] = container["image"]
    return out


def test_control_plane_and_atelet_run_the_fork_images_by_digest() -> None:
    images = _images(_docs())
    expected = {
        "ate-api-server/ate-api-server": "ateapi",
        "ate-controller/ate-controller": "atecontroller",
        "atelet/atelet": "atelet",
    }
    for key, component in expected.items():
        assert images[key] == (
            f"{_FORK_IMAGES}{component}:{_FORK_TAG}@sha256:{_FORK_DIGESTS[component]}"
        ), key
    # Nothing else moved off the v1.1.0 release.
    forked = {k for k, v in images.items() if v.startswith(_FORK_IMAGES)}
    assert forked == set(expected)
    released = {
        k: v.split("@")[0].rsplit("/", 1)[1]
        for k, v in images.items()
        if "/substrate/" in v and "agent-substrate" in v
    }
    assert released == {
        "ate-api-server/objectstore-plugin": "objectstore-plugin:v1.1.0",
        "ate-idp-server/ate-idp-server": "ate-idp-server:v1.1.0",
        "atelet/objectstore-plugin": "objectstore-plugin:v1.1.0",
        "k8s-credential-provider/k8s-credential-provider": "kubernetes-secrets:v1.1.0",
        "podcertificate-controller/controller": "podcertcontroller:v1.1.0",
    }
    assert not [v for v in images.values() if "kagent-dev" in v or "ko://" in v]
    for key, image in images.items():
        if key not in expected:
            assert "@sha256:" in image, key


def _container(kind: str, workload: str, name: str) -> dict:
    pod = _one(_docs(), kind, workload)["spec"]["template"]["spec"]
    (found,) = [
        c
        for c in pod.get("initContainers", []) + pod["containers"]
        if c["name"] == name
    ]
    return found


def test_the_settings_upstreams_installer_fills_in_are_set() -> None:
    # Upstream's manifests leave these to ate-setup. ate-api-server reads each
    # "@env" flag from its environment, and it and the IdP server exit when a
    # required one is missing.
    docs = _docs()
    server = _container("Deployment", "ate-api-server", "ate-api-server")
    env = {e["name"] for e in server["env"]}
    for source in server["envFrom"]:
        if name := source.get("configMapRef", {}).get("name"):
            env |= {
                k for k, v in _one(docs, "ConfigMap", name)["data"].items() if v != ""
            }
    from_env = {a.split("=")[0] for a in server["args"] if a.endswith("=@env")}
    assert from_env == {
        "--actor-jwt-issuer",
        "--postgres-owner-connection-string",
        "--postgres-owner-role",
        "--postgres-read-write-connection-string",
        "--postgres-read-write-role",
        "--postgres-schema",
        "--snapshot-location",
    }
    for flag in from_env:
        assert "ATE_API_" + flag[2:].replace("-", "_").upper() in env, flag
    assert (
        "--authz-bootstrap-owners=system:serviceaccount:ate-system:ate-client"
        in server["args"]
    )

    # The IdP server publishes the issuer the API server signs for.
    settings = _one(docs, "ConfigMap", "ate-api-server-envvars")
    issuer = settings["data"]["ATE_API_ACTOR_JWT_ISSUER"]
    idp = _container("Deployment", "ate-idp-server", "ate-idp-server")
    assert f"--issuer={issuer}" in idp["args"]


def test_no_substrate_container_repeats_a_flag() -> None:
    # The patches append to upstream's args, so a release that starts to set one
    # of them would pass it twice.
    for doc in _docs():
        if doc["kind"] not in {"Deployment", "DaemonSet"}:
            continue
        pod = doc["spec"]["template"]["spec"]
        for container in pod.get("initContainers", []) + pod["containers"]:
            flags = [
                a.split("=")[0] for a in container.get("args", []) if a.startswith("--")
            ]
            assert len(set(flags)) == len(flags), (doc["metadata"]["name"], flags)


def test_only_the_object_store_plugins_hold_the_garage_settings() -> None:
    # ate-api-server and atelet exit when ATE_STORAGE_BACKEND is set on them.
    for kind, workload in (("Deployment", "ate-api-server"), ("DaemonSet", "atelet")):
        plugin = _container(kind, workload, "objectstore-plugin")
        env = {e["name"]: e for e in plugin["env"]}
        assert env["ATE_STORAGE_BACKEND"]["value"] == "s3"
        assert env["AWS_ENDPOINT_URL"]["value"] == (
            "http://garage.garage-snapshots.svc:3900"
        )
        for key in ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"):
            assert env[key]["valueFrom"]["secretKeyRef"] == {
                "name": "ate-snapshots-rf1-s3",
                "key": key,
            }
        main = _container(kind, workload, workload)
        assert not [
            e["name"]
            for e in main["env"]
            if e["name"].startswith(("ATE_STORAGE", "AWS_"))
        ]


def test_no_component_pushes_telemetry() -> None:
    # atelet starts an OTLP relay, and ate-controller configures its workers,
    # whenever an endpoint is set. Upstream's is GKE's collector.
    data = _one(_docs(), "ConfigMap", "ate-otel-config")["data"]
    assert data == {
        f"{prefix}OTEL_{signal}_EXPORTER": "none"
        for prefix in ("", "ATE_WORKER_")
        for signal in ("TRACES", "METRICS", "LOGS")
    }


def test_the_gateways_name_the_metrics_port_the_network_policy_admits() -> None:
    docs = _docs()
    policy = _one(docs, "NetworkPolicy", "ate-system-observability")
    admitted = {p["port"] for rule in policy["spec"]["ingress"] for p in rule["ports"]}
    for name in ("atenet-router", "atenet-egress"):
        ports = _container("Deployment", name, "agentgateway")["ports"]
        (metrics,) = [p["name"] for p in ports if p["containerPort"] == 15020]
        assert metrics == "stats" and metrics in admitted
    service = _one(docs, "Service", "atenet-router")
    (stats,) = [p for p in service["spec"]["ports"] if p["port"] == 15020]
    assert stats["targetPort"] == "stats"


def test_fork_images_share_one_fork_commit_tag() -> None:
    # The control plane and the pool's worker are built from one fork commit. A worker and a controller from different
    # commits can disagree on the preview gates or the fork wire (the
    # controller passes --preview to the worker).
    docs = _docs()
    images = _images(docs)
    refs = {
        key: images[key]
        for key in (
            "ate-api-server/ate-api-server",
            "ate-controller/ate-controller",
            "atelet/atelet",
        )
    }
    for pool_name in (
        "gvisor-fork",
        "code-runner",
        "coder-v2",
    ):
        refs[f"workerpool/{pool_name}"] = _one(docs, "WorkerPool", pool_name)["spec"][
            "workerImage"
        ]
    tags = {key: ref.split("@")[0].rsplit(":", 1)[1] for key, ref in refs.items()}
    assert set(tags.values()) == {_FORK_TAG}, tags
    # The completed conformance Job cannot change its pod template, so its CLI
    # keeps the build it ran with. The provisioning Jobs follow the control
    # plane.
    for job_name, cli_tag in (
        ("gvisor-fork-conformance-9", _CONFORMANCE_CLI_TAG),
        ("code-runner-provision-14", _FORK_TAG),
        ("code-runner-provision-13", _FORK_TAG),
        ("factory-v2-fork-provision-48", _FORK_TAG),
    ):
        job = _one(docs, "Job", job_name)
        (cli,) = [
            v["image"]["reference"]
            for v in job["spec"]["template"]["spec"]["volumes"]
            if v["name"] == "cli"
        ]
        assert cli.split("@")[0].rsplit(":", 1)[1] == cli_tag, cli
        refs[f"{job_name}/cli"] = cli
    for key, ref in refs.items():
        assert ref.startswith(_FORK_IMAGES), key
        assert re.search(r"@sha256:[0-9a-f]{64}$", ref), key


def test_v2_pool_hpas_sync_after_provisioning() -> None:
    # The census needs the atespaces and actor grants before it can publish
    # demand. An unhealthy HPA in an earlier wave blocks provisioning.
    docs = _docs()
    provision_job = _factory_v2_provision_job(docs)
    for ns, pool in _V2_SYSTRAP_POOLS:
        hpa = _one(docs, "HorizontalPodAutoscaler", pool)
        assert hpa["metadata"]["namespace"] == ns
        assert _wave(hpa) > _wave(provision_job), pool


def test_pilot_systrap_replicas_are_ignored_by_argocd() -> None:
    app = yaml.safe_load(Path(os.environ["SCANNER_APPLICATION"]).read_text())
    for ns, pool in (*_V2_SYSTRAP_POOLS, (_BAZEL_RBE_NS, "bazel-rbe")):
        assert {
            "group": "ate.dev",
            "kind": "WorkerPool",
            "namespace": ns,
            "name": pool,
            "jsonPointers": ["/spec/replicas"],
        } in app["spec"]["ignoreDifferences"]
    assert "RespectIgnoreDifferences=true" in app["spec"]["syncPolicy"]["syncOptions"]


def test_code_runner_template_digest_and_ateapi_fork_flags() -> None:
    docs = _docs()
    # The code-runner template image digest matches the Bazel build output.
    provision_job = _one(docs, "Job", "code-runner-provision-14")
    (cfg_vol,) = [
        v
        for v in provision_job["spec"]["template"]["spec"]["volumes"]
        if v["name"] == "config"
    ]
    cfg = _one(docs, "ConfigMap", cfg_vol["configMap"]["name"])["data"]
    template = yaml.safe_load(cfg["template.yaml"])
    assert template == json.loads(cfg["template.json"])
    digest = Path(os.environ["CODE_RUNNER_DIGEST"]).read_text().strip()
    assert template["containers"][0]["image"] == f"{_CODE_RUNNER_IMAGE}@{digest}"

    # ate-api-server carries the HOME-925 fork parent-egress flags and never
    # allowlists non-MCP or recursive origins.
    server = _one(docs, "Deployment", "ate-api-server")
    args = server["spec"]["template"]["spec"]["containers"][0]["args"]
    assert "--fork-parent-jwt-audiences=substrate-fork-parent,factory-run" in args
    assert (
        "--fork-workers-ai-secret-uri=ate-secret://k8s.io/default/{atespace}/factory-workers-ai/api-token"
        in args
    )
    (mcp_arg,) = [a for a in args if a.startswith("--fork-allowed-mcp-hosts=")]
    hosts = set(mcp_arg.split("=", 1)[1].split(","))
    assert hosts == {
        "factory-observe.factory-discord.svc:8080",
        "factory-mcp-proxy.factory-discord.svc:8080",
        "bosun-artifacts.factory-discord.svc:8080",
        "bosun-history.factory-discord.svc:8080",
        "bosun-requests.factory-discord.svc:8080",
        "browser-mcp.factory-discord.svc:8080",
        "github-mcp.factory-discord.svc:8082",
        "hindsight-api.hindsight.svc:8888",
        "hindsight-api.hindsight-discord.svc:8888",
        "scotland-mcp.jomcgi.dev:443",
    }
    for forbidden in (
        "github.com",
        "api.anthropic.com",
        "api.openai.com",
        "openrouter.ai",
        "api.abliteration.ai",
        "factory-run",
    ):
        assert not any(forbidden in h for h in hosts), forbidden

    # atenet-egress allows factory/factory-run:8080 for callers invoking run/call.
    egress = _one(docs, "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    "app.kubernetes.io/name": "factory-run",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    } in egress
    # Bosun keeps the direct route when factory-run switches to the proxy.
    for service in ("factory-observe", "factory-mcp-proxy"):
        assert {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory-discord",
                        "app.kubernetes.io/name": service,
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        } in egress
    # atenet-egress reaches nativelink on :50051 (read-only AC) only, never the
    # writable AC (:50052) or the WorkerApi (:50062).
    nativelink = {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "nativelink",
            "app.kubernetes.io/name": "nativelink",
        }
    }
    assert [r for r in egress if nativelink in r.get("toEndpoints", [])] == [
        {
            "toEndpoints": [nativelink],
            "toPorts": [{"ports": [{"port": "50051", "protocol": "TCP"}]}],
        }
    ]
    # atenet-egress allows S3 pull-through caches bb-remote-asset:8981, oci-mirror:5000, and athens:3000.
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "nativelink",
                    "app.kubernetes.io/name": "bb-remote-asset",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8981", "protocol": "TCP"}]}],
    } in egress
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "nativelink",
                    "app.kubernetes.io/name": "oci-mirror",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "5000", "protocol": "TCP"}]}],
    } in egress
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "nativelink",
                    "app.kubernetes.io/name": "athens",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "3000", "protocol": "TCP"}]}],
    } in egress


def test_atenet_egress_allows_factory_artifacts_endpoints() -> None:
    # Factory v2 turn-agent reaches factory-artifacts and factory-artifacts-intsec
    # on plain HTTP port 8080 via atenet-egress with the injected Actor JWT (FACT-5).
    egress = _one(_docs(), "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]
    for app_name in ("factory-artifacts", "factory-artifacts-intsec"):
        target = {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "factory",
                "app.kubernetes.io/name": app_name,
            }
        }
        matching = [rule for rule in egress if target in rule.get("toEndpoints", [])]
        assert matching == [
            {
                "toEndpoints": [target],
                "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
            }
        ], app_name


def test_atenet_egress_reaches_the_peer_tools_of_the_discord_bridge() -> None:
    # bosun-peers is the bridge itself (HOME-2791). The bridge's own policy limits
    # the gateway to POST /peers/mcp.
    egress = _one(_docs(), "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]
    target = {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "factory-discord",
            "app.kubernetes.io/name": "factory-discord-bridge",
        }
    }
    assert [rule for rule in egress if target in rule.get("toEndpoints", [])] == [
        {
            "toEndpoints": [target],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
    ]


def test_atenet_egress_reaches_only_the_mcp_port_of_personal_mcp() -> None:
    # personal-mcp admits no other caller (HOME-1936-1), and its admin port 9090
    # stays closed to the gateway.
    egress = _one(_docs(), "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]
    namespace = "k8s:io.kubernetes.pod.namespace"
    assert [
        rule
        for rule in egress
        for peer in rule.get("toEndpoints", [])
        if peer.get("matchLabels", {}).get(namespace) == "personal-mcp"
    ] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        namespace: "personal-mcp",
                        "app.kubernetes.io/name": "personal-mcp",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
    ]


def test_atenet_egress_reaches_only_the_http_port_of_session_mesh() -> None:
    # session-mesh exposes MCP coordination on port 4000 only; epmd (4369),
    # Erlang distribution (9100), and bridge gRPC (50051/50052) stay closed.
    egress = _one(_docs(), "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]
    namespace = "k8s:io.kubernetes.pod.namespace"
    assert [
        rule
        for rule in egress
        for peer in rule.get("toEndpoints", [])
        if peer.get("matchLabels", {}).get(namespace) == "session-mesh"
    ] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        namespace: "session-mesh",
                        "app.kubernetes.io/name": "session-mesh",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "4000", "protocol": "TCP"}]}],
        }
    ]


def test_atenet_egress_reaches_only_the_factory_bazel_session_server() -> None:
    # factory-bazel-remote checks the actor JWT. The remote pod of bazel-scaleset
    # accepts requests without credentials, so no rule may select it. The labels
    # of a rule without the instance would match both releases.
    egress = _one(_docs(), "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]

    def rules_for(release: str, component: str = "controller") -> list[dict]:
        pod = {
            "k8s:io.kubernetes.pod.namespace": "ate-system",
            "app.kubernetes.io/name": "ate-ci-runner",
            "app.kubernetes.io/instance": release,
            "app.kubernetes.io/component": component,
        }
        # A rule without a namespace selects the namespace of the policy.
        return [
            rule
            for rule in egress
            for peer in rule.get("toEndpoints", [])
            if peer.get("matchLabels", {}).items() <= pod.items()
        ]

    assert rules_for("bazel-scaleset", "remote") == []
    assert rules_for("bazel-scaleset") == []
    assert rules_for("factory-bazel-remote") == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app.kubernetes.io/name": "ate-ci-runner",
                        "app.kubernetes.io/instance": "factory-bazel-remote",
                        "app.kubernetes.io/component": "controller",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
    ]


def test_atenet_egress_reaches_only_the_actor_port_of_roam_broker() -> None:
    # Only the listener that checks the actor JWT is open. Roam's own listener
    # (8080) trusts its network policy, and 9090 has the probes.
    egress = _one(_docs(), "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]
    namespace = "k8s:io.kubernetes.pod.namespace"
    assert [
        rule
        for rule in egress
        for peer in rule.get("toEndpoints", [])
        if peer.get("matchLabels", {}).get(namespace) == "roam-broker"
    ] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        namespace: "roam-broker",
                        "app.kubernetes.io/name": "roam-broker",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8081", "protocol": "TCP"}]}],
        }
    ]


def test_atenet_egress_reaches_the_live_app_state_proxy() -> None:
    egress = _one(_docs(), "CiliumNetworkPolicy", "atenet-egress")["spec"]["egress"]
    namespace = "k8s:io.kubernetes.pod.namespace"
    # The worker pods of the same namespace have no listener for the gateway.
    assert [
        rule
        for rule in egress
        for peer in rule.get("toEndpoints", [])
        if peer.get("matchLabels", {}).get(namespace) in ("live-apps", "bosun-apps")
    ] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        namespace: "live-apps",
                        "app.kubernetes.io/name": "live-app-state",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
    ]


def test_workerpool_crd_has_the_fork_platform_field() -> None:
    crd = _one(
        _docs(),
        "CustomResourceDefinition",
        "workerpools.ate.dev",
    )
    (version,) = crd["spec"]["versions"]
    item = version["schema"]["openAPIV3Schema"]["properties"]["spec"]["properties"][
        "sandboxClasses"
    ]["items"]
    assert item["properties"]["platform"]["enum"] == ["systrap", "kvm"]
    (rule,) = item["x-kubernetes-validations"]
    assert rule["rule"] == "!has(self.platform) || self.name == 'gvisor'"
    # Existing pools set no platform, so the new rule changes none of them.
    assert "platform" not in item["required"]


# The gateway gives the whole check requestTimeout. The scanner gives its one
# detector `detector.deadline` (75ms), or the route deadline of the check's
# gateway route (`detector.routeDeadlines`), so the timeout is that deadline plus
# a margin: shorter and the gateway cancels a check that the scanner would still
# answer. The second scan tier (Semgrep) left on 2026-11-24 (egress-scan/
# ARCHITECTURE.md "Decided" 9 and 10).
_GATEWAY_MARGIN_MS = 5
_GATEWAY_TIMEOUT = "80ms"
_DETECTORS = {"gitleaks", "betterleaks"}


def _ms(duration: str) -> int:
    match = re.fullmatch(r"([0-9]+)(ms|s)", duration)
    assert match, f"use a whole number of ms or s, got {duration!r}"
    return int(match[1]) * (1000 if match[2] == "s" else 1)


def _detector_values() -> dict:
    """The chart defaults overlaid with the values the Application passes."""
    chart_values = _HERE.parent / "egress-scan" / "chart" / "values.yaml"
    values = yaml.safe_load(chart_values.read_text())["detector"]
    app = yaml.safe_load(Path(os.environ["SCANNER_APPLICATION"]).read_text())
    helm = app["spec"]["sources"][0]["helm"]
    assert not [
        p for p in helm.get("parameters", []) if p["name"].startswith("detector.")
    ], "set detector values in helm.valuesObject so that this test reads them"
    values.update(helm.get("valuesObject", {}).get("detector", {}))
    return values


def _check_gateway_covers_detector(deadline: str, gateway_timeout: str) -> None:
    needed = _ms(deadline) + _GATEWAY_MARGIN_MS
    assert _ms(gateway_timeout) >= needed, (
        f"requestTimeout {gateway_timeout} is below detector.deadline {deadline}"
        f" + {_GATEWAY_MARGIN_MS}ms; the gateway would cancel the check first"
    )


def test_gateway_timeout_covers_the_detector_deadline() -> None:
    values = _detector_values()
    per_route = values.get("routeDeadlines") or {}
    routes = set()
    for name in ("gateway-policy.yaml", "gateway-policy-tls.yaml"):
        policy = yaml.safe_load((_HERE / "egress-scan" / name).read_text())
        for check in policy["conditional"]:
            route = check["protocol"]["grpc"]["context"]["route"]
            routes.add(route)
            timeout = check["policies"]["http"]["requestTimeout"]
            if route not in per_route:
                assert timeout == _GATEWAY_TIMEOUT, route
            _check_gateway_covers_detector(
                per_route.get(route, values["deadline"]), timeout
            )
    # A route deadline for a route that no policy names would do nothing.
    assert set(per_route) <= routes, set(per_route) - routes
    # The LLM provider routes (abliteration.ai and Cloudflare Workers AI) carry
    # full prompt payloads up to 512 KiB.
    assert per_route.get("abliteration") == "2s"
    assert per_route.get("workers-ai") == "2s"


def test_the_coupling_check_fails_when_the_gateway_is_too_short() -> None:
    _check_gateway_covers_detector("75ms", "80ms")
    _check_gateway_covers_detector("300ms", "310ms")
    for deadline, timeout in (("75ms", "79ms"), ("1s", "80ms")):
        try:
            _check_gateway_covers_detector(deadline, timeout)
        except AssertionError:
            continue
        raise AssertionError(f"accepted {deadline} {timeout}")


def test_the_application_names_its_detector_explicitly() -> None:
    # A typo in the key would leave the chart default without a failure.
    app = yaml.safe_load(Path(os.environ["SCANNER_APPLICATION"]).read_text())
    given = app["spec"]["sources"][0]["helm"]["valuesObject"]
    assert set(given) == {"detector"}
    assert set(given["detector"]) == {"name", "routeDeadlines"}
    assert given["detector"]["name"] in _DETECTORS


def test_the_scanner_runs_one_known_detector_in_enforce_mode() -> None:
    values = _detector_values()
    assert values["name"] in _DETECTORS
    assert values["mode"] == "enforce"
    assert values["failureMode"] == "deny"
    assert values["maxInputBytes"] <= 512 * 1024
    assert not values["dataPath"]


def test_the_application_sets_no_semgrep_values() -> None:
    # The chart has no Semgrep values any more (egress-scan/ARCHITECTURE.md
    # "Decided" 10). The Application must not set them.
    app = yaml.safe_load(Path(os.environ["SCANNER_APPLICATION"]).read_text())
    assert "semgrep" not in str(app["spec"]["sources"][0]["helm"])


@pytest.mark.skipif(
    os.environ.get("FACTORY_DISCOVERY_PROMOTION") != "1",
    reason="serving config is checked when a binding receipt changes",
)
def test_guarded_promotion_matches_rendered_gateway():
    receipt = json.loads(Path(os.environ["DISCOVERY_RECEIPT"]).read_text())
    deployment = _one(_docs(), "Deployment", "atenet-egress")
    _check_gateway_receipt(deployment, receipt)


def _check_gateway_receipt(deployment, receipt):
    pod = deployment["spec"]["template"]["spec"]
    volumes = pod["volumes"]
    (config,) = [v["configMap"]["name"] for v in volumes if v["name"] == "config"]
    expected = (
        "atenet-egress-guard-config-h4mbkf7d96"
        if "baseline" in receipt
        else receipt["revisions"]["config"]
    )
    assert config == expected
    (image,) = [c["image"] for c in pod["containers"] if c["name"] == "agentgateway"]
    expected_image = (
        "cr.agentgateway.dev/agentgateway:v1.7.0@"
        "sha256:60216aafb03d37f94e952ff3d51d2f630a65b10ecaebdc0a864882f92610c45b"
        if "baseline" in receipt
        else receipt["revisions"]["gateway_image"]
    )
    assert image == expected_image


def test_promotion_rejects_different_gateway_image():
    deployment = {
        "spec": {
            "template": {
                "spec": {
                    "volumes": [
                        {"name": "config", "configMap": {"name": "same-config"}}
                    ],
                    "containers": [{"name": "agentgateway", "image": "candidate"}],
                }
            }
        }
    }
    receipt = {"revisions": {"config": "same-config", "gateway_image": "candidate"}}
    _check_gateway_receipt(deployment, receipt)
    receipt["revisions"]["gateway_image"] = "previous"
    with pytest.raises(AssertionError):
        _check_gateway_receipt(deployment, receipt)
