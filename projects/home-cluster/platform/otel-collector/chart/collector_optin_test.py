"""Guard the collector's deny-by-default opt-in (#5362).

This chart's whole point is that "nothing is opted in" is ENFORCED by the
rendered config rather than being a convention about what nobody has pointed at
it yet. Quota is the binding constraint, so the invariant is:

  While allowedServices is empty, the collector has NO otlp receiver, NO traces
  pipeline, and NO OTLP port on either the Deployment or the Service. A service
  that dials it gets connection refused, not a silent accept.

That invariant lives entirely in Helm conditionals, and the argocd_app target
only checks that the chart renders at all. So the cheap way for this to regress
is someone adding an otlp receiver back "so the ports are there for later", or
moving the metrics pipeline onto the otlp receiver while debugging. Either diff
reads as harmless and silently re-opens an unmetered path to a paid backend.

The second invariant is narrower and just as load-bearing: the metrics pipeline
accepts OTLP only when the shared receiver is enabled by a non-empty service
allowlist.

These renders need helm: HELM_BIN comes from the BUILD target under Bazel and
falls back to `helm` on PATH locally. The values files are found beside
Chart.yaml, which holds in the repo and in the runfiles tree alike.
"""

from __future__ import annotations

import contextlib
import fnmatch
import http.server
import json
import os
import re
import shutil
import subprocess
import tarfile
import threading
import time
import urllib.parse
from pathlib import Path

import pytest
import yaml

RELEASE = "otel-collector"


def _chart_dir() -> Path:
    here = Path(__file__).resolve().parent
    if (here / "Chart.yaml").exists():
        return here
    raise RuntimeError("Could not find chart Chart.yaml")


def _values(name: str) -> Path:
    """Values files sit beside Chart.yaml, in the repo and in the runfiles tree
    alike, so no env indirection is needed for them."""
    return _chart_dir() / f"{name}.yaml"


def _render_empty_allowlist() -> list[dict]:
    """The base render opts a service in, so the deny-by-default invariant has
    to be asserted against an explicitly empty list."""
    return _render(["--set", "allowedServices=null"])


# A gateway that ships traces: credentials, an environment and one service.
_GATEWAY = [
    "--set",
    "onepassword.enabled=true",
    "--set",
    "environment=production",
    "--set",
    "allowedServices[0]=app",
    "--set-json",
    'sampling.policies=[{"name":"sample","type":"always_sample"}]',
]


def _render(extra: list[str] | None = None) -> list[dict]:
    return _render_default(_GATEWAY + (extra or []))


def _run_render(
    values_names: list[str],
    extra: list[str] | None = None,
    chart: Path | None = None,
) -> subprocess.CompletedProcess:
    """Run helm template without asserting success, so failure cases can
    inspect the return code and stderr."""
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        RELEASE,
        str(chart or _chart_dir()),
        "--namespace",
        RELEASE,
    ]
    for name in values_names:
        argv += ["--values", str(_values(name))]
    argv += extra or []
    return subprocess.run(
        argv, check=False, capture_output=True, text=True, timeout=120
    )


def _render_overlay(values_name: str, extra: list[str] | None = None) -> list[dict]:
    result = _run_render(["values", values_name], extra)
    assert result.returncode == 0, f"helm template failed:\n{result.stderr}"
    return [d for d in yaml.safe_load_all(result.stdout) if d]


def _render_default(extra: list[str] | None = None) -> list[dict]:
    """Render with values.yaml alone, no prod overlay."""
    result = _run_render(["values"], extra)
    assert result.returncode == 0, f"helm template failed:\n{result.stderr}"
    return [d for d in yaml.safe_load_all(result.stdout) if d]


def _collector_config(docs: list[dict]) -> dict:
    """The collector config is YAML nested inside a ConfigMap string."""
    return _named_collector_config(docs, RELEASE)


def _named_collector_config(docs: list[dict], name: str) -> dict:
    """The gateway and the log agent each carry a collector.yaml, so select by
    ConfigMap name rather than taking whichever renders first."""
    for doc in docs:
        if (
            doc.get("kind") == "ConfigMap"
            and doc["metadata"]["name"] == name
            and "collector.yaml" in doc.get("data", {})
        ):
            return yaml.safe_load(doc["data"]["collector.yaml"])
    pytest.fail(f"no ConfigMap {name} carrying collector.yaml in the render")


def _of_kind(docs: list[dict], kind: str) -> dict:
    matches = [d for d in docs if d.get("kind") == kind]
    assert len(matches) == 1, f"expected exactly one {kind}, got {len(matches)}"
    return matches[0]


def _assert_pipelines_reference_defined_components(config: dict) -> None:
    defined = {
        "receivers": set(config.get("receivers") or {}),
        "processors": set(config.get("processors") or {}),
        "exporters": set(config.get("exporters") or {}),
    }
    for name, pipeline in config["service"]["pipelines"].items():
        for section in ("receivers", "processors", "exporters"):
            missing = set(pipeline.get(section) or []) - defined[section]
            assert not missing, (
                f"pipeline {name} references undefined {section}: {missing}"
            )
        assert pipeline.get("receivers"), f"pipeline {name} has no receivers"


# ---------------------------------------------------------------------------
# Empty allowlist: nothing can send.
# ---------------------------------------------------------------------------


def test_empty_allowlist_defines_no_otlp_receiver():
    config = _collector_config(_render_empty_allowlist())
    assert "otlp" not in (config["receivers"] or {}), (
        "an otlp receiver exists with an empty allowlist: any service that "
        "reaches the collector could ship traces to a paid backend"
    )


def test_empty_allowlist_defines_no_traces_pipeline():
    config = _collector_config(_render_empty_allowlist())
    assert "traces" not in (config["service"]["pipelines"] or {})


def test_empty_allowlist_exposes_no_otlp_ports():
    docs = _render_empty_allowlist()
    service_ports = {p["port"] for p in _of_kind(docs, "Service")["spec"]["ports"]}
    assert 4317 not in service_ports and 4318 not in service_ports

    container = _of_kind(docs, "Deployment")["spec"]["template"]["spec"]["containers"][
        0
    ]
    container_ports = {p["containerPort"] for p in container["ports"]}
    assert 4317 not in container_ports and 4318 not in container_ports


def test_empty_allowlist_defines_no_metrics_pipeline():
    config = _collector_config(_render_empty_allowlist())
    assert "metrics" not in (config["service"]["pipelines"] or {})


# ---------------------------------------------------------------------------
# Populated allowlist: only listed services can reach the shared receiver.
# ---------------------------------------------------------------------------


def test_allowlisted_service_gets_a_filtered_traces_pipeline():
    docs = _render(["--set", "allowedServices[0]=app"])
    config = _collector_config(docs)

    traces = config["service"]["pipelines"]["traces"]
    assert traces["receivers"] == ["otlp"]
    # memory_limiter first (OOM on recovery drain), filter before sampling so
    # a denied service never even reaches the sampler, batch last.
    assert traces["processors"] == [
        "memory_limiter",
        "filter/allowlist",
        "resource/environment",
        "tail_sampling",
        "batch",
    ]

    conditions = config["processors"]["filter/allowlist"]["traces"]["span"]
    assert any("app" in c for c in conditions)


def test_tail_sampling_uses_explicit_policy():
    config = _collector_config(_render())
    sampling = config["processors"]["tail_sampling"]

    assert sampling["decision_wait"] == "10s"
    assert sampling["num_traces"] // 10 >= 5_000
    values = yaml.safe_load(_values("values").read_text())
    assert values["sampling"]["tailStorage"]["maxStorageSizeMib"] == 1_536
    assert sampling["policies"] == [{"name": "sample", "type": "always_sample"}]


def test_trace_receiver_requires_sampling_policy():
    result = _run_render(["values"], ["--set", "allowedServices[0]=app"])
    assert result.returncode != 0
    assert "sampling.policies must be non-empty" in result.stderr


def test_allowlist_drops_services_not_named():
    """The conditions are OR-ed drop rules, so an unlisted service must be
    dropped by the same condition that keeps a listed one."""
    config = _collector_config(_render(["--set", "allowedServices[0]=app"]))
    conditions = config["processors"]["filter/allowlist"]["traces"]["span"]
    joined = " ".join(conditions)
    assert 'resource.attributes["service.name"] != "app"' in joined
    assert 'resource.attributes["service.name"] == nil' in joined


def test_metrics_pipeline_accepts_otlp_when_traces_are_on():
    config = _collector_config(_render(["--set", "allowedServices[0]=app"]))
    assert config["service"]["pipelines"]["metrics"]["receivers"] == ["otlp"]


def test_metrics_pipeline_uses_otlp_http_exporter_with_dataset_header():
    config = _collector_config(_render(["--set", "honeycomb.protocol=http"]))
    metrics = config["service"]["pipelines"]["metrics"]

    assert metrics["exporters"] == ["otlphttp/honeycomb-metrics"]
    headers = config["exporters"]["otlphttp/honeycomb-metrics"]["headers"]
    assert headers["x-honeycomb-team"] == "${env:HONEYCOMB_API_KEY}"
    assert headers["x-honeycomb-dataset"] == "metrics"


# ---------------------------------------------------------------------------
# Config coherence: a pipeline referencing a missing component will not start.
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "extra",
    [
        pytest.param([], id="empty-allowlist"),
        pytest.param(["--set", "allowedServices[0]=app"], id="one-service"),
        pytest.param(
            ["--set", "allowedServices[0]=a", "--set", "allowedServices[1]=b"],
            id="two-services",
        ),
    ],
)
def test_every_pipeline_references_only_defined_components(extra):
    """The collector refuses to start on a dangling reference, which would be
    an ArgoCD-green CrashLoop rather than a render failure."""
    config = _collector_config(_render(extra))
    _assert_pipelines_reference_defined_components(config)


# ---------------------------------------------------------------------------
# Disk-backed tail sampling: three pieces that must move together.
# ---------------------------------------------------------------------------


def _deployment_container(docs):
    return _of_kind(docs, "Deployment")["spec"]["template"]["spec"]["containers"][0]


def test_only_a_new_configuration_restarts_the_pods(tmp_path):
    chart = tmp_path / "chart"
    shutil.copytree(_chart_dir(), chart, copy_function=shutil.copyfile)

    def pods(extra: list[str] | None = None) -> dict[str, dict]:
        result = _run_render(["values", "values-factory"], extra, chart)
        assert result.returncode == 0, result.stderr
        return {
            doc["metadata"]["name"]: doc["spec"]["template"]
            for doc in yaml.safe_load_all(result.stdout)
            if doc and doc["kind"] in ("Deployment", "DaemonSet")
        }

    before = pods()
    assert set(before) == {RELEASE, LOGS, CLUSTER}
    changed = pods(["--set", "honeycomb.httpEndpoint=https://other.example"])
    kept = [name for name in before if changed[name] == before[name]]
    assert not kept, "pods that keep their old configuration"

    meta = chart / "Chart.yaml"
    meta.write_text(re.sub(r"(?m)^version: .*", "version: 99.0.0", meta.read_text()))
    assert pods() == before


def test_tail_storage_gate_extension_and_volume_move_together():
    """tail_storage needs all three or the collector will not start.

    Setting the config key without the feature gate fails config validation
    outright. Setting both without a writable mount fails at runtime, because
    readOnlyRootFilesystem is deliberately kept. Each piece is individually
    plausible to drop in a refactor, and any one missing is a CrashLoop that
    ArgoCD still reports Synced.
    """
    docs = _render()
    config = _collector_config(docs)

    # The component type matters, not just that some extension is referenced.
    # tail_storage takes a component.ID, so any id parses and `validate` exits
    # 0, but the processor type-asserts to the TailStorage interface at Start.
    # file_storage implements the byte-KV storage.Extension and fails that
    # assertion with "non-tail-storage extension", after health_check is up.
    assert (
        config["processors"]["tail_sampling"]["tail_storage"] == "pebble_tail_storage"
    ), (
        "tail_storage must name a TailStorage implementation; file_storage "
        "parses fine and then CrashLoops at Start"
    )
    assert "pebble_tail_storage" in config["extensions"]
    assert "pebble_tail_storage" in config["service"]["extensions"], (
        "an extension not listed under service.extensions is never started"
    )

    container = _deployment_container(docs)
    assert any(
        "processor.tailsamplingprocessor.tailstorageextension" in a
        for a in container["args"]
    ), "tail_storage is set but its feature gate is not enabled"

    ext = config["extensions"]["pebble_tail_storage"]
    directory = ext["directory"]
    assert ext.get("max_storage_size_mib"), (
        "max_storage_size_mib defaults to unlimited; without it Pebble can "
        "outgrow the emptyDir and get the pod evicted for ephemeral storage"
    )
    mounts = {m["mountPath"]: m["name"] for m in container["volumeMounts"]}
    assert directory in mounts, (
        f"{directory} is not mounted; readOnlyRootFilesystem makes it unwritable"
    )


def test_tail_storage_buffer_is_ephemeral_and_capped():
    """The buffer holds only pending decisions, so it must not be a PVC, and it
    must be size-capped or a runaway buffer can fill the node and evict
    unrelated pods."""
    docs = _render()
    volumes = {
        v["name"]: v
        for v in _of_kind(docs, "Deployment")["spec"]["template"]["spec"]["volumes"]
    }
    tail = volumes["tail-storage"]

    assert "emptyDir" in tail, "the tail buffer must not be a PersistentVolumeClaim"
    assert tail["emptyDir"].get("sizeLimit"), "an uncapped emptyDir can fill the node"


def test_disabling_tail_storage_removes_every_piece():
    """Turning it off must leave no dangling reference: a tail_storage key with
    the gate off fails validation, which is a worse state than either extreme."""
    docs = _render(["--set", "sampling.tailStorage.enabled=false"])
    config = _collector_config(docs)

    assert "tail_storage" not in config["processors"]["tail_sampling"]
    assert "pebble_tail_storage" not in config.get("extensions", {})
    assert "pebble_tail_storage" not in config["service"]["extensions"]

    container = _deployment_container(docs)
    assert not any("tailstorageextension" in a for a in container.get("args", []))
    volumes = {
        v["name"]
        for v in _of_kind(docs, "Deployment")["spec"]["template"]["spec"]["volumes"]
    }
    assert "tail-storage" not in volumes


# ---------------------------------------------------------------------------
# Pod log agent: a DaemonSet that must stay inert by default and must never be
# selected by the gateway Service.
# ---------------------------------------------------------------------------

LOGS = f"{RELEASE}-logs"


def test_log_agent_is_absent_by_default():
    for docs in (_render_default(), _render()):
        kinds = {(d["kind"], d["metadata"]["name"]) for d in docs}
        assert ("DaemonSet", LOGS) not in kinds
        assert ("ClusterRole", LOGS) not in kinds
        assert ("ConfigMap", LOGS) not in kinds


def test_log_agent_requires_namespaces():
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        RELEASE,
        str(_chart_dir()),
        "--values",
        str(_values("values")),
        "--set",
        "logs.enabled=true",
    ]
    result = subprocess.run(
        argv, capture_output=True, text=True, timeout=120, check=False
    )
    assert result.returncode != 0
    assert "logs.namespaces" in result.stderr


# A log agent with container metrics, as a cluster that ships pod logs sets it.
_LOGS = [
    "--set",
    "logs.enabled=true",
    "--set",
    "logs.namespaces={app,kargo,kargo-*}",
    "--set",
    "logs.containerMetrics.enabled=true",
    "--set",
    "logs.containerMetrics.namespaces={app}",
    "--set",
    "honeycomb.protocol=http",
]


def test_log_agent_pipeline():
    docs = _render(_LOGS)
    config = _named_collector_config(docs, LOGS)
    _assert_pipelines_reference_defined_components(config)

    # The gateway config is untouched by the agent: no logs pipeline there.
    assert "logs" not in _collector_config(docs)["service"]["pipelines"]

    include = config["receivers"]["file_log"]["include"]
    assert "/var/log/pods/app_*/*/*.log" in include
    assert "/var/log/pods/kargo-*_*/*/*.log" in include
    assert config["receivers"]["file_log"]["start_at"] == "end"

    logs = config["service"]["pipelines"]["logs"]
    processors = logs["processors"]
    assert processors[0] == "memory_limiter"
    assert processors[-1] == "batch"
    # Parse before filtering, filter before the API-backed enrichment.
    assert (
        processors.index("transform/parse")
        < processors.index("filter/severity")
        < processors.index("k8s_attributes")
    )
    assert config["processors"]["filter/severity"]["logs"]["log_record"] == [
        "log.severity_number < 13"
    ]
    assert config["processors"]["k8s_attributes"]["filter"] == {
        "node_from_env_var": "K8S_NODE_NAME"
    }

    (exporter,) = logs["exporters"]
    assert exporter == "otlphttp/honeycomb-logs"
    headers = config["exporters"][exporter]["headers"]
    assert headers["x-honeycomb-team"] == "${env:HONEYCOMB_API_KEY}"
    assert headers["x-honeycomb-dataset"] == "k8s-logs"

    # The environment makes one dataset per service.name (cap 100), so pod
    # logs share one service.name and group by k8s.workload.name.
    (stmts,) = config["processors"]["transform/service"]["log_statements"]
    service_sets = [
        s for s in stmts["statements"] if 'set(resource.attributes["service.name"]' in s
    ]
    assert service_sets == [
        'set(resource.attributes["service.name"], "k8s-logs") where resource.attributes["service.name"] == nil'
    ]


def test_log_agent_workload_shape():
    docs = _render(_LOGS)
    ds = next(d for d in docs if d["kind"] == "DaemonSet")
    pod = ds["spec"]["template"]["spec"]
    labels = ds["spec"]["template"]["metadata"]["labels"]

    # The gateway Service must not select agent pods, or it would send OTLP
    # to pods that do not listen on 4317/4318.
    service_selector = _of_kind(docs, "Service")["spec"]["selector"]
    assert not all(labels.get(k) == v for k, v in service_selector.items())

    assert {"operator": "Exists"} in pod["tolerations"]
    container = pod["containers"][0]
    mounts = {m["name"]: m for m in container["volumeMounts"]}
    assert mounts["varlogpods"]["readOnly"] is True
    volumes = {v["name"]: v for v in pod["volumes"]}
    assert volumes["varlogpods"]["hostPath"]["path"] == "/var/log/pods"
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["capabilities"]["drop"] == ["ALL"]
    assert container["resources"]["limits"]["memory"]
    assert container["resources"]["requests"]["cpu"]

    env = {e["name"]: e for e in container["env"]}
    assert env["HONEYCOMB_API_KEY"]["valueFrom"]["secretKeyRef"] == {
        "name": "honeycomb-ingest",
        "key": "honeycomb-key-secret",
    }

    role = next(d for d in docs if d["kind"] == "ClusterRole")
    for rule in role["rules"]:
        assert set(rule["verbs"]) <= {"get", "list", "watch"}


def test_container_metrics_are_absent_unless_enabled():
    docs = _render_overlay(
        "values", ["--set", "logs.enabled=true", "--set", "logs.namespaces={monolith}"]
    )
    config = _named_collector_config(docs, LOGS)
    assert "metrics" not in config["service"]["pipelines"]
    assert "kubelet_stats" not in config["receivers"]
    role = next(d for d in docs if d["kind"] == "ClusterRole")
    assert not any("nodes/stats" in rule["resources"] for rule in role["rules"])


def test_container_metrics_require_namespaces():
    result = _run_render(
        ["values"],
        [
            "--set",
            "logs.enabled=true",
            "--set",
            "logs.namespaces={monolith}",
            "--set",
            "logs.containerMetrics.enabled=true",
        ],
    )
    assert result.returncode != 0
    assert "logs.containerMetrics.namespaces" in result.stderr


def test_container_metrics_pipeline():
    docs = _render(_LOGS)
    config = _named_collector_config(docs, LOGS)
    _assert_pipelines_reference_defined_components(config)

    receiver = config["receivers"]["kubelet_stats"]
    assert receiver["auth_type"] == "serviceAccount"
    assert receiver["endpoint"] == "https://${env:K8S_NODE_IP}:10250"
    assert receiver["metric_groups"] == ["container"]

    metrics = config["service"]["pipelines"]["metrics"]
    assert metrics["receivers"] == ["kubelet_stats"]
    processors = metrics["processors"]
    assert processors[0] == "memory_limiter"
    assert processors[-1] == "batch"
    # Drop before the API-backed enrichment, as the logs pipeline does.
    assert processors.index("filter/container-metrics") < processors.index(
        "k8s_attributes"
    )
    conditions = config["processors"]["filter/container-metrics"]["metrics"]["metric"]
    assert any("app" in c for c in conditions)
    assert any("working_set" in c for c in conditions)

    (exporter,) = metrics["exporters"]
    assert exporter == "otlphttp/honeycomb-metrics"
    headers = config["exporters"][exporter]["headers"]
    assert headers["x-honeycomb-team"] == "${env:HONEYCOMB_API_KEY}"
    assert headers["x-honeycomb-dataset"] == "k8s-metrics"

    ds = next(d for d in docs if d["kind"] == "DaemonSet")
    env = {e["name"]: e for e in ds["spec"]["template"]["spec"]["containers"][0]["env"]}
    assert env["K8S_NODE_IP"]["valueFrom"]["fieldRef"]["fieldPath"] == "status.hostIP"

    role = next(d for d in docs if d["kind"] == "ClusterRole")
    assert {"apiGroups": [""], "resources": ["nodes/stats"], "verbs": ["get"]} in role[
        "rules"
    ]


# ---------------------------------------------------------------------------
# Factory home cluster: node and cluster agents and the trace gateway.
# ---------------------------------------------------------------------------
CLUSTER = f"{RELEASE}-cluster"


def test_gateway_is_on_by_default():
    kinds = {(d["kind"], d["metadata"]["name"]) for d in _render_default()}
    assert ("Deployment", RELEASE) in kinds
    assert ("Service", RELEASE) in kinds
    assert ("Deployment", CLUSTER) not in kinds


def test_factory_renders_gateway():
    docs = _render_overlay("values-factory")
    config = _named_collector_config(docs, RELEASE)
    pipeline = config["service"]["pipelines"]["traces"]
    assert "metrics" not in config["service"]["pipelines"]
    assert pipeline["receivers"] == ["otlp"]
    assert pipeline["exporters"] == ["otlphttp/honeycomb"]
    assert pipeline["processors"].index("filter/allowlist") < pipeline[
        "processors"
    ].index("tail_sampling")
    policies = config["processors"]["tail_sampling"]["policies"]
    assert {p["type"] for p in policies} == {
        "status_code",
        "latency",
        "probabilistic",
        "string_attribute",
        "ottl_condition",
    }
    bosun = next(p for p in policies if p["name"] == "bosun-runs")
    assert bosun["ottl_condition"]["span"] == [
        'resource.attributes["service.name"] == "factory-run" and name == "factory.run" '
        'and attributes["caller.atespace"] == "discord-1501965852042330302"'
    ]
    assert (
        'resource.attributes["service.name"] != "factory-run"'
        in config["processors"]["filter/allowlist"]["traces"]["span"][1]
    )
    lifecycle = next(p for p in policies if p["name"] == "factory-lifecycle")
    assert lifecycle["string_attribute"] == {
        "key": "factory.lifecycle",
        "values": ["pr_head_delivery", "review_transition"],
    }
    kinds = {(d["kind"], d["metadata"]["name"]) for d in docs}
    for kind in ("Deployment", "Service", "ConfigMap", "ServiceAccount"):
        assert (kind, RELEASE) in kinds
    assert ("DaemonSet", LOGS) in kinds
    assert ("Deployment", CLUSTER) in kinds


# WorkerPools that the platform declares outside the factory chart
# (projects/home-cluster/platform/substrate), and whose log files the agent
# never opens. filter/sandbox-workers covers the workers of every other pool.
PLATFORM_WORKER_NAMESPACES = {
    "substrate-gvisor-fork",
    "substrate-code-runner",
    "substrate-microvm-spike",
}


def _unstamped_tag_pins(chart: Path) -> list[str]:
    """An unstamped release build leaves image tags as "{STABLE_IMAGE_TAG}",
    which YAML reads as a mapping and the chart schema rejects. Pin each such
    tag to a string. Fixture and stamped packages have string tags and get no
    pin."""
    if not chart.is_file():
        return []
    with tarfile.open(chart) as archive:
        member = archive.extractfile("factory/values.yaml")
        assert member is not None, "package is missing values.yaml"
        values = yaml.safe_load(member.read())
    pins: list[str] = []

    def walk(node, path):
        if not isinstance(node, dict):
            return
        for key, value in node.items():
            here = [*path, str(key).replace(".", r"\.")]
            if key == "tag" and isinstance(value, dict):
                pins.extend(["--set-json", ".".join(here) + '="unstamped"'])
            else:
                walk(value, here)

    walk(values, [])
    return pins


def test_factory_worker_log_boundary():
    factory = _chart_dir().parents[3] / "factory"
    chart = Path(os.environ.get("FACTORY_CHART", factory / "chart"))
    if os.environ.get("FACTORY_CHART_FIXTURE") == "1":
        with tarfile.open(chart) as archive:
            member = archive.extractfile("factory/values.yaml")
            assert member is not None
            image = yaml.safe_load(member.read())["broker"]["image"]
            assert image["tag"] == "test"
            assert image["digest"] == f"sha256:{1:064x}"
    manifests = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(chart),
            "--namespace",
            "factory",
            "--values",
            os.environ.get("DEPLOY_VALUES", str(factory / "deploy/values.yaml")),
            *_unstamped_tag_pins(chart),
        ],
        text=True,
        timeout=120,
    )
    namespaces = {
        doc["metadata"]["namespace"]
        for doc in yaml.safe_load_all(manifests)
        if doc and doc["kind"] == "WorkerPool"
    }
    # After cold-turkey v1 exit, the factory chart renders zero v1 WorkerPools;
    # all v2 pools live under platform/substrate/gvisor-fork and bosun.
    assert namespaces == set()
    namespaces |= PLATFORM_WORKER_NAMESPACES | {
        "factory-r-homelab",
        "factory-r-homelab-review",
        "factory-intsec",
        "factory-fable",
        "factory-arbiter",
    }
    config = _named_collector_config(_render_overlay("values-factory"), LOGS)
    receiver = config["receivers"]["file_log"]

    def collects(namespace):
        path = f"/var/log/pods/{namespace}_example_uid/app/0.log"
        return any(
            fnmatch.fnmatchcase(path, g) for g in receiver["include"]
        ) and not any(fnmatch.fnmatchcase(path, g) for g in receiver["exclude"])

    assert not {ns for ns in namespaces if collects(ns)}
    assert collects("ordinary-app")
    pipeline = config["service"]["pipelines"]["logs"]
    assert pipeline["receivers"] == ["file_log"]
    assert "filter/severity" in pipeline["processors"]
    assert config["processors"]["filter/severity"]["logs"]["log_record"] == [
        "log.severity_number < 13"
    ]


# The WorkerPool controller puts this label on each worker pod.
POOL_LABEL = "ate.dev/worker-pool"

# A collector run here waits for its own timers and for nothing else, so the
# tests shorten them. The exporter writes its buffer once a second by default.
COLLECTOR_TIMER = "100ms"


def _file_exporter(output, **options):
    return {"file": {"path": str(output), "flush_interval": COLLECTOR_TIMER, **options}}


@contextlib.contextmanager
def _kubernetes_api(pods):
    """A stand-in for the API server, for the lists and watches of
    k8s_attributes. It has the given pods and no other object. Yields its
    URL."""
    kinds = {
        "pods": ("v1", "Pod", pods),
        "replicasets": ("apps/v1", "ReplicaSet", []),
        "jobs": ("batch/v1", "Job", []),
    }
    stopped = threading.Event()

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            url = urllib.parse.urlsplit(self.path)
            query = urllib.parse.parse_qs(url.query)
            resource = url.path.rsplit("/", 1)[-1]
            # The client then lists and watches in two requests.
            if resource not in kinds or "sendInitialEvents" in query:
                self.send_error(400)
                return
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            if "watch" in query:
                self.wfile.flush()
                stopped.wait()
                return
            version, kind, items = kinds[resource]
            body = {
                "apiVersion": version,
                "kind": f"{kind}List",
                "metadata": {"resourceVersion": "1"},
                "items": items,
            }
            self.wfile.write(json.dumps(body).encode())

        def log_message(self, *args):
            pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        yield f"http://127.0.0.1:{server.server_port}"
    finally:
        stopped.set()
        server.shutdown()
        server.server_close()


def _export_pod_logs(tmp_path, cases, expected, without=()):
    """Runs the factory's pod log pipeline on one line from each pod, until it
    has exported the expected lines. A case is what the line says, then the
    pod: namespace, labels, and whether the Kubernetes API has it. Returns the
    resource attributes of each exported line."""
    pods = []
    for number, (text, (namespace, labels, known)) in enumerate(cases.items()):
        name, uid = f"pod-{number}", f"00000000-0000-0000-0000-{number:012}"
        log = tmp_path / f"pods/{namespace}_{name}_{uid}/worker/0.log"
        log.parent.mkdir(parents=True)
        log.write_text(f"2026-12-23T06:00:00.000000000Z stderr F ERROR {text}\n")
        if known:
            metadata = {"name": name, "namespace": namespace, "uid": uid}
            pods.append(
                {
                    "metadata": metadata | {"labels": labels},
                    "spec": {"nodeName": "fixture", "containers": [{"name": "worker"}]},
                    "status": {"phase": "Running"},
                }
            )

    config = _named_collector_config(_render_overlay("values-factory"), LOGS)
    receiver = config["receivers"]["file_log"]
    # excludeNamespaces must not help the pipeline's own rules.
    del receiver["exclude"]
    receiver["include"] = [
        path.replace("/var/log/pods/", f"{tmp_path}/pods/")
        for path in receiver["include"]
    ]
    receiver["start_at"] = "beginning"
    pipeline = config["service"]["pipelines"]["logs"]
    for name in ("memory_limiter", *without):
        pipeline["processors"].remove(name)
    pipeline["exporters"] = ["file"]
    processors = {name: config["processors"][name] for name in pipeline["processors"]}
    processors["k8s_attributes"]["auth_type"] = "kubeConfig"
    processors["log_dedup"]["interval"] = COLLECTOR_TIMER
    processors["batch"]["timeout"] = COLLECTOR_TIMER
    output = tmp_path / "export.json"
    conf = tmp_path / "config.yaml"
    conf.write_text(
        yaml.safe_dump(
            {
                "extensions": {
                    "file_storage/logs": {
                        "directory": str(tmp_path / "state"),
                        "create_directory": True,
                    }
                },
                "receivers": {"file_log": receiver},
                "processors": processors,
                "exporters": _file_exporter(output),
                "service": {
                    "extensions": ["file_storage/logs"],
                    "telemetry": {"metrics": {"level": "none"}},
                    "pipelines": {"logs": pipeline},
                },
            }
        )
    )

    with _kubernetes_api(pods) as server:
        kubeconfig = tmp_path / "kubeconfig"
        kubeconfig.write_text(
            yaml.safe_dump(
                {
                    "clusters": [{"name": "fixture", "cluster": {"server": server}}],
                    "contexts": [
                        {"name": "fixture", "context": {"cluster": "fixture"}}
                    ],
                    "current-context": "fixture",
                }
            )
        )
        _collect(
            conf,
            output,
            expected,
            KUBECONFIG=str(kubeconfig),
            K8S_NODE_NAME="fixture",
        )
    return {
        record["body"]["stringValue"].removeprefix("ERROR "): {
            attribute["key"]: attribute["value"].get("stringValue")
            for attribute in resource["resource"]["attributes"]
        }
        for line in output.read_text().splitlines()
        for resource in json.loads(line)["resourceLogs"]
        for scope in resource["scopeLogs"]
        for record in scope["logRecords"]
    }


# invariant: HOME-281-1
@pytest.mark.parametrize("rule", ["rendered", "removed"])
def test_factory_sandbox_worker_logs_stay_on_the_node(tmp_path, rule):
    """Runs the factory's pod log pipeline on one warning from each pod below.
    Without the rule it exports them all, so the agent reads and parses every
    one of them."""
    manifest = "substrate/gvisor-fork/bazel-rbe-pool.yaml"
    docs = list(yaml.safe_load_all((_chart_dir().parents[1] / manifest).read_text()))
    (build_pool,) = [d["metadata"] for d in docs if d["kind"] == "WorkerPool"]
    # The build pool runs no agent, and values-factory.yaml says why it is
    # exported. No other pool is.
    values = yaml.safe_load(_values("values-factory").read_text())["logs"]
    assert values["exportSandboxNamespaces"] == [build_pool["namespace"]]
    # The workers' only way out of the pod depends on the same label. When the
    # controller renames it, this manifest changes, and the rule must follow.
    (policy,) = [d["spec"] for d in docs if d["kind"] == "CiliumNetworkPolicy"]
    assert policy["endpointSelector"]["matchExpressions"] == [
        {"key": POOL_LABEL, "operator": "Exists"}
    ]

    cases = {
        "worker of the build pool": (
            build_pool["namespace"],
            {POOL_LABEL: build_pool["name"]},
            True,
        ),
        "worker of an agent pool": ("substrate-new", {POOL_LABEL: "new"}, True),
        "worker in a namespace of another kind": ("shop", {POOL_LABEL: "new"}, True),
        "worker in a namespace that starts like the build pool's": (
            build_pool["namespace"] + "-2",
            {POOL_LABEL: build_pool["name"]},
            True,
        ),
        "pod of no pool": ("shop", {"app.kubernetes.io/name": "shop"}, True),
        "pod that the API does not know": ("shop", {}, False),
    }
    expected = {"worker of the build pool", "pod of no pool"}
    without = []
    if rule == "removed":
        expected, without = set(cases), ["filter/sandbox-workers"]
    assert set(_export_pod_logs(tmp_path, cases, expected, without)) == expected


def test_factory_pod_logs_name_the_workload_by_its_app_label(tmp_path):
    cases = {
        "pod with an app label": ("shop", {"app.kubernetes.io/name": "till"}, True),
        "pod without an app label": ("shop", {"app": "till"}, True),
    }
    exported = _export_pod_logs(tmp_path, cases, cases)
    assert {
        line: attributes["k8s.workload.name"] for line, attributes in exported.items()
    } == {
        "pod with an app label": "till",
        # Nothing owns these pods, so the container names this one.
        "pod without an app label": "worker",
    }


# invariant: HOME-975-1
@pytest.mark.parametrize("rule", ["rendered", "removed"])
def test_factory_pod_logs_leave_without_the_query_of_a_url(tmp_path, rule):
    pod = ("cfgate-system", {"app.kubernetes.io/name": "cloudflared"}, True)
    expected, without = TUNNEL_LINE, ["transform/redact"]
    if rule == "rendered":
        expected, without = CONTEXT_EXPECTED[TUNNEL_LINE], []
    exported = _export_pod_logs(tmp_path, {TUNNEL_LINE: pod}, ["type=http"], without)
    assert set(exported) == {expected}


def test_factory_node_agent_pipelines():
    docs = _render_overlay("values-factory")
    config = _named_collector_config(docs, LOGS)
    _assert_pipelines_reference_defined_components(config)

    pipelines = config["service"]["pipelines"]
    assert set(pipelines) == {
        "logs",
        "logs/audit",
        "logs/discord-turns",
        "metrics/node",
    }
    turns = pipelines["logs/discord-turns"]
    assert turns["exporters"] == pipelines["logs"]["exporters"]
    assert turns["processors"][1:3] == ["transform/discord-turns", "transform/redact"]
    assert turns["receivers"] == ["file_log/discord-turns"]
    receiver = config["receivers"]["file_log/discord-turns"]
    assert receiver["include"] == [
        "/var/log/pods/factory-discord_discord-bridge-*_*/bridge/*.log"
    ]
    assert receiver["operators"][-1]["expr"] == (
        'body.level != "INFO" or body.msg != "discord turn"'
    )
    assert pipelines["logs/audit"]["receivers"] == ["file_log/audit"]
    assert config["receivers"]["file_log/audit"]["include"] == [
        "/var/log/k3s-audit/audit.log",
        "/var/log/k3s-audit/audit-*.log",
    ]
    node = pipelines["metrics/node"]
    assert node["receivers"] == [
        "kubelet_stats/node",
        "host_metrics",
        "prometheus/node",
    ]
    processors = node["processors"]
    assert processors[0] == "memory_limiter"
    assert processors[-1] == "batch"
    assert processors.index("filter/node-metrics") < processors.index("k8s_attributes")
    for pipeline in pipelines.values():
        assert "resource/cluster" in pipeline["processors"]
    assert config["processors"]["resource/cluster"]["attributes"] == [
        {"key": "k8s.cluster.name", "value": "factory", "action": "upsert"}
    ]

    kubelet = config["receivers"]["kubelet_stats/node"]
    assert kubelet["metric_groups"] == ["node", "pod"]
    assert config["receivers"]["file_log"]["exclude"] == [
        f"/var/log/pods/{ns}_*/*/*.log"
        for ns in (
            "otel-collector",
            "authentik",
            "ate-system",
            "hindsight",
            "hindsight-discord",
            "factory-r-homelab",
            "factory-r-homelab-review",
            "factory-r-homelab-planner",
            "factory-memory-audit",
            "factory-discord-operator",
            "discord-explorer",
            "discord-unsafe",
            "factory-intsec",
            "factory-fable",
            "factory-arbiter",
            "substrate-gvisor-fork",
            "substrate-code-runner",
            "substrate-microvm-spike",
            "factory-discord-agent",
            "factory-discord",
            "discord-1501965852042330302",
        )
    ]
    # Sanitize before parsing; redact and dedup after filtering and before
    # anything is enriched or exported.
    order = pipelines["logs"]["processors"]
    assert (
        order.index("transform/sanitize")
        < order.index("transform/parse")
        < order.index("filter/severity")
        < order.index("transform/redact")
        < order.index("log_dedup")
        < order.index("k8s_attributes")
    )
    redact = config["processors"]["transform/redact"]["log_statements"][0]["statements"]
    # $${1}: the collector would otherwise expand ${1} as a config variable.
    assert any("$${1}[REDACTED]" in st for st in redact)
    assert not any(re.search(r"(?<!\$)\$\{", st) for st in redact)
    assert any("bearer" in st for st in redact)
    assert any("authorization" in st for st in redact)
    assert any("password" in st for st in redact)
    jobs = {
        c["job_name"]: c
        for c in config["receivers"]["prometheus/node"]["config"]["scrape_configs"]
    }
    assert set(jobs) == {"cilium-agent", "hubble"}
    for job in jobs.values():
        (target,) = job["static_configs"][0]["targets"]
        assert target.startswith("${env:K8S_NODE_IP}:")
        assert job["metric_relabel_configs"][0]["action"] == "keep"

    ds = next(d for d in docs if d["kind"] == "DaemonSet")
    pod = ds["spec"]["template"]["spec"]
    # Host metrics read the container's /proc; no host filesystem beyond the
    # pod logs, audit logs and the agent's own state directory is mounted.
    host_paths = {v["hostPath"]["path"] for v in pod["volumes"] if "hostPath" in v}
    assert host_paths == {
        "/var/log/k3s-audit",
        "/var/log/pods",
        "/var/lib/otel-collector-logs",
    }
    assert "hostNetwork" not in pod


def test_factory_cluster_agent():
    docs = _render_overlay("values-factory")
    config = _named_collector_config(docs, CLUSTER)
    _assert_pipelines_reference_defined_components(config)
    assert set(config["service"]["pipelines"]) == {"logs/events", "metrics/cluster"}
    events = config["receivers"]["k8s_objects"]["objects"]
    assert events == [
        {"name": "events", "mode": "watch", "field_selector": "type=Warning"}
    ]

    deployment = next(
        d
        for d in docs
        if d["kind"] == "Deployment" and d["metadata"]["name"] == CLUSTER
    )
    # One watcher, never two: a surge replica would ship every event twice.
    assert deployment["spec"]["replicas"] == 1
    assert deployment["spec"]["strategy"]["type"] == "Recreate"
    container = deployment["spec"]["template"]["spec"]["containers"][0]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["capabilities"]["drop"] == ["ALL"]
    # Room to parse three ~11 MB API server /metrics bodies, with the Go
    # runtime told to collect below the container limit.
    assert container["resources"]["limits"]["memory"] == "512Mi"
    env = {e["name"]: e for e in container["env"]}
    assert env["GOMEMLIMIT"]["value"] == "400MiB"

    # Repeating Events ship on threshold bumps only; expiries never.
    conditions = config["processors"]["filter/events"]["logs"]["log_record"]
    assert any('"DELETED"' in c for c in conditions)
    assert any('"MODIFIED"' in c and "64" in c for c in conditions)

    # Cluster-wide: Events and the metrics paths only. Discovery is namespaced.
    role = next(
        d
        for d in docs
        if d["kind"] == "ClusterRole" and d["metadata"]["name"] == CLUSTER
    )
    for rule in role["rules"]:
        assert set(rule["verbs"]) <= {"get", "list", "watch"}
        assert set(rule.get("resources", [])) <= {"events"}
    roles = {
        d["metadata"]["namespace"]: d
        for d in docs
        if d["kind"] == "Role" and d["metadata"]["name"] == CLUSTER
    }
    assert set(roles) == {"default", "kube-system"}
    assert roles["kube-system"]["rules"] == [
        {"apiGroups": [""], "resources": ["pods"], "verbs": ["get", "list", "watch"]}
    ]
    bindings = {
        d["metadata"]["namespace"]
        for d in docs
        if d["kind"] == "RoleBinding" and d["metadata"]["name"] == CLUSTER
    }
    assert bindings == {"default", "kube-system"}


def test_cluster_agent_requires_a_source():
    result = _run_render(
        ["values"],
        [
            "--set",
            "gateway.enabled=false",
            "--set",
            "clusterAgent.enabled=true",
            "--set",
            "clusterAgent.events.enabled=false",
        ],
    )
    assert result.returncode != 0
    assert "clusterAgent" in result.stderr


# ---------------------------------------------------------------------------
PEM = (
    "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAsecretkeymaterial\n"
    "-----END RSA PRIVATE KEY-----"
)


# Fake credentials, split or named so that Semgrep Secrets does not report
# them. On 2026-11-30 it reported two of the whole strings as new secrets
# (HOME-1173).
USERPASS_B64 = "dXNlcjpwYXNz"  # base64 of "user:pass"

# A request that ended early, as the tunnel connector logs it.
TUNNEL_LINE = (
    'Request failed error="Incoming request ended abruptly: context canceled" '
    "connIndex=0 dest=https://app.example/find?q=loch&page=2 event=0 type=http"
)

MASKED_LINES = [
    ("connecting to postgres://app:" + "s3cr3tpw@db:5432/app", "s3cr3tpw"),
    ("redis://:r3dispw@cache:6379/0", "r3dispw"),
    ("ALTER ROLE app WITH LOGIN PASSWORD 'hunter2'", "hunter2"),
    ("CREATE USER x PASSWORD 'it''s-quoted'", "it''s-quoted"),
    ("push with ghp_" + "a" * 36, "ghp_" + "a" * 36),
    ("auth gho_" + "B1" * 18 + " ok", "gho_" + "B1" * 18),
    ("ghs_" + "c" * 36, "ghs_" + "c" * 36),
    ("token github_pat_11ABCDEFG0" + "x" * 40, "github_pat_11ABCDEFG0"),
    ("gitlab glpat-" + "g" * 20, "glpat-" + "g" * 20),
    ("aws key AKIAIOSFODNN7EXAMPLE used", "AKIAIOSFODNN7EXAMPLE"),
    ("session key ASIAIOSFODNN7EXAMPLE used", "ASIAIOSFODNN7EXAMPLE"),
    ("key sk-ant-api03-" + "Z" * 40, "sk-ant-api03-"),
    ("openai sk-proj-" + "q" * 30, "sk-proj-"),
    ("honeycomb hcaik_01" + "k" * 40, "hcaik_01"),
    (
        "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJqb2UifQ.c2lnbmF0dXJlLXBhcnQ",
        "c2lnbmF0dXJlLXBhcnQ",
    ),
    ("loaded key " + PEM, "secretkeymaterial"),
    ("-----BEGIN PRIVATE KEY----- MIIEvQIBADANsecret", "MIIEvQIBADANsecret"),
    ("Cookie: session=abc123; csrftoken=def456", "abc123"),
    ("Set-Cookie: id=a3fWa; Expires=Wed, 21 Oct 2026 07:28:00 GMT", "a3fWa"),
    (
        'headers={"Authorization":["Basic '
        + USERPASS_B64
        + '"],"Cookie":["session=abc123"]}',
        USERPASS_B64,
    ),
    (
        'headers={"Authorization":["Basic '
        + USERPASS_B64
        + '"],"Cookie":["session=abc123"]}',
        "abc123",
    ),
    ("header map[Authorization:[Bearer t0ken.v4lue] Accept:[*/*]]", "t0ken.v4lue"),
    ("X-Api-Key: k3y-v4lue", "k3y-v4lue"),
    ("x-auth-token: aut4-v4lue", "aut4-v4lue"),
    ("Private-Token: pr1v-v4lue", "pr1v-v4lue"),
    ("x-honeycomb-team: hcteam-v4lue", "hcteam-v4lue"),
    ("run psql --password s3cret-flag -h db", "s3cret-flag"),
    ("run cli --api-key=flagk3y", "flagk3y"),
    ("api_key: yamlk3yv4lue", "yamlk3yv4lue"),
    ("  token: yamlt0ken", "yamlt0ken"),
    ('payload {\\"user\\":\\"joe\\",\\"password\\":\\"pa55w0rd\\"}', "pa55w0rd"),
    ('payload {\\"password\\":\\"pa\\\\\\"55tail\\"}', "55tail"),
    ('{"client_secret":"cs-value","user":"joe"}', "cs-value"),
    ('{"password":"pa\\"ss-tail","user":"joe"}', "ss-tail"),
    ("Authorization: Basic " + USERPASS_B64, USERPASS_B64),
    ("Authorization: Bearer abc.DEF-123", "abc.DEF-123"),
    ("GET /cb?code=1&access_token=tok123&x=1", "tok123"),
    ("password=hunter2 user=joe", "hunter2"),
    ("retry with password: pw456", "pw456"),
]
ORDINARY_LINES = [
    "Secret: ns/name not found",
    'secret "monolith/db-credentials" not found',
    "failed to refresh token: context canceled",
    "failed to set cookie: invalid domain example.com",
    "token: refresh failed after 3 attempts",
    "max_tokens=4096 temperature=0",
    "dial tcp 10.0.0.1:5432: connect: connection refused",
    "GET http://argocd-server:8080/api/v1/applications@latest",
    "task-runner-controller-manager restarted",
    "user=joe action=login result=ok",
    "--password-stdin given; reading from stdin",
    # No query: the mark ends a question.
    "is https://app.example/find up? yes",
    "did you mean https://app.example/find?",
    '"https://app.example/find" is down, why? see above',
    # Not a URL of a web request.
    "PUT /bucket/key?partNumber=2&uploadId=abc",
    "postgres://db:5432/app?sslmode=require",
    # The path of this call holds no credential.
    'Post "https://discord.com/api/v10/channels/12/messages": EOF',
]
CONTEXT_EXPECTED = {
    'payload {\\"user\\":\\"joe\\",\\"password\\":\\"x-y\\"}': 'payload {\\"user\\":\\"joe\\",\\"password\\":\\"[REDACTED]\\"}',
    "postgres://app:pw@db:5432/app?sslmode=require": "postgres://app:[REDACTED]@db:5432/app?sslmode=require",
    'headers={"Authorization":["Basic '
    + USERPASS_B64
    + '"],"Accept":["*/*"]}': 'headers={"Authorization":["Basic [REDACTED]"],"Accept":["*/*"]}',
    "Cookie: a=1; b=2": "Cookie: [REDACTED]",
    # The query of a URL, in each form that a logger gives the URL. zerolog
    # and logfmt write the value bare, or quoted when it needs that.
    TUNNEL_LINE: TUNNEL_LINE.replace("q=loch&page=2", "[REDACTED]"),
    r'dest="https://app.example/a \"b\"?q=\"loch ness\"&page=2" event=0': (
        r'dest="https://app.example/a \"b\"?[REDACTED]" event=0'
    ),
    # Go's url.Error, and the same text inside a quoted value.
    'Get "https://api.example/pods?limit=500": i/o timeout': (
        'Get "https://api.example/pods?[REDACTED]": i/o timeout'
    ),
    r'err="Get \"https://api.example/pods?limit=500\": i/o timeout" try=2': (
        r'err="Get \"https://api.example/pods?[REDACTED]\": i/o timeout" try=2'
    ),
    # JSON inside a string, with a quote in the query.
    r"{\"url\":\"https://app.example/find?q=\\\"loch\\\"&page=2\",\"status\":502}": (
        r"{\"url\":\"https://app.example/find?[REDACTED]\",\"status\":502}"
    ),
    # httpx puts the URL in apostrophes, and does not escape one in the query.
    "error for url 'https://api.example/find?q=o'clock&page=2' after 3 tries": (
        "error for url 'https://api.example/find?[REDACTED] after 3 tries"
    ),
    # A signed link, a WebSocket, and a line that ends inside the quotes.
    "GET HTTPS://files.example/s/a.html?X-Amz-Date=1&X-Amz-Signature=0a1b 403": (
        "GET HTTPS://files.example/s/a.html?[REDACTED] 403"
    ),
    "closed wss://app.example/socket?ticket=0a1b (1006)": (
        "closed wss://app.example/socket?[REDACTED] (1006)"
    ),
    'open "https://app.example/find?q=loch\nnext "line"': (
        'open "https://app.example/find?[REDACTED]\nnext "line"'
    ),
    # A webhook's path is its credential: Discord's, then Home Assistant's. So
    # is the path of a Discord interaction, for as long as its token lives.
    r'err="Post \"https://discord.com/api/webhooks/12/t0k\": i/o timeout" try=2': (
        r'err="Post \"https://discord.com/api/webhooks/[REDACTED]\": i/o timeout" try=2'
    ),
    'Patch "https://discord.com/api/v10/webhooks/12/t0k/messages/@original": EOF': (
        'Patch "https://discord.com/api/v10/webhooks/[REDACTED]": EOF'
    ),
    'Post "https://discord.com/api/v10/interactions/34/t0k/callback": EOF': (
        'Post "https://discord.com/api/v10/interactions/[REDACTED]": EOF'
    ),
    "dest=https://home.example/api/webhook/0a1b?wait=true event=0": (
        "dest=https://home.example/api/webhook/[REDACTED]?[REDACTED] event=0"
    ),
}


def test_redaction_is_off_by_default():
    for doc in _render(_LOGS):
        if doc["kind"] == "ConfigMap" and "collector.yaml" in doc.get("data", {}):
            assert "transform/redact" not in doc["data"]["collector.yaml"]


def _collect(conf, output, expected, **env):
    """Run the collector until its output holds each expected string, then
    stop it. A stop exports what the pipeline still holds."""
    proc = subprocess.Popen(
        [os.environ["OTELCOL_BIN"], "--config", str(conf)], env={**os.environ, **env}
    )
    try:
        for _ in range(300):
            assert proc.poll() is None
            if output.exists() and all(s in output.read_text() for s in expected):
                break
            time.sleep(0.1)
        else:
            pytest.fail(f"timed out waiting for {expected}")
    finally:
        proc.terminate()
        proc.wait(timeout=10)


def _factory_audit_pipeline(tmp_path):
    """The factory's logs/audit pipeline as a config the collector can run in
    a test: the rendered receiver and processors, reading tmp_path/audit*.log
    and writing tmp_path/export.json. memory_limiter is left out. Returns the
    config file, the output file and a function that runs the collector until
    the output holds each given string."""
    collector = os.environ["OTELCOL_BIN"]
    version = yaml.safe_load(_values("values").read_text())["image"]["tag"]
    assert (
        subprocess.check_output([collector, "--version"], text=True).strip().split()[-1]
        == version
    )
    config = _named_collector_config(_render_overlay("values-factory"), LOGS)
    pipeline = config["service"]["pipelines"]["logs/audit"]
    assert pipeline["processors"] == [
        "memory_limiter",
        "transform/audit",
        "filter/audit",
        "resource/environment",
        "resource/cluster",
        "batch",
    ]
    receiver = config["receivers"]["file_log/audit"]
    receiver["include"] = [
        str(tmp_path / Path(path).name) for path in receiver["include"]
    ]
    pipeline["processors"].remove("memory_limiter")
    pipeline["exporters"] = ["file"]
    batch = config["processors"]["batch"]
    # The collector does not read the chart's own value, so check its form here.
    assert re.fullmatch(r"\d+(ms|s)", batch["timeout"])
    batch["timeout"] = COLLECTOR_TIMER
    state = tmp_path / "state"
    output = tmp_path / "export.json"
    config = {
        "extensions": {
            "file_storage/logs": {"directory": str(state), "create_directory": True}
        },
        "receivers": {"file_log/audit": receiver},
        "processors": {
            name: config["processors"][name] for name in pipeline["processors"]
        },
        "exporters": _file_exporter(output, append=True),
        "service": {
            "extensions": ["file_storage/logs"],
            "telemetry": {"metrics": {"level": "none"}},
            "pipelines": {"logs/audit": pipeline},
        },
    }
    conf = tmp_path / "config.yaml"
    conf.write_text(yaml.safe_dump(config))
    return output, lambda *expected: _collect(conf, output, expected)


def test_factory_audit_export_after_offline_rotation(tmp_path):
    output, collect = _factory_audit_pipeline(tmp_path)
    active = tmp_path / "audit.log"
    path = "/api/v1/namespaces/default/pods/example/exec"

    def append(event_id):
        event = {
            "auditID": event_id,
            "requestURI": path + "?command=secret-password",
            "annotations": {"private": "secret-password" * 150},
        }
        with active.open("a") as stream:
            print(json.dumps(event), file=stream)

    append("audit-first")
    collect("audit-first")
    append("audit-offline")
    active.rename(tmp_path / "audit-2026-11-19T12-00-00.000.log")
    append("audit-current")
    collect("audit-current", "audit-offline")
    exported = output.read_text()
    assert "secret-password" not in exported
    assert exported.count(path) == 3
    for event_id in ("audit-first", "audit-offline", "audit-current"):
        assert exported.count(event_id) == 1


# ---------------------------------------------------------------------------
# Audit export filter (HOME-1195): which API audit events leave the node.
# ---------------------------------------------------------------------------
ARGOCD = "system:serviceaccount:argocd:argocd-application-controller"
SESSIONS = "system:serviceaccount:kube-system:factory-node1-sessions"
KAGENT = "system:serviceaccount:kagent:kagent-controller"
KUBELET = "system:node:server-a"
BROKER = "system:serviceaccount:factory:factory-broker"
KUBE_SYSTEM = "system:serviceaccount:kube-system:"
SENSITIVE = ("secrets", "roles", "rolebindings", "clusterroles", "clusterrolebindings")
CHANGES = ("create", "update", "patch", "delete", "deletecollection")


def _audit(user, verb, resource=None, sub=None, **fields):
    """One audit event at the Metadata level, as the API server writes it.
    Returns (the line the routine patterns match, event)."""
    path = fields.pop("uri", None)
    event = {
        "kind": "Event",
        "apiVersion": "audit.k8s.io/v1",
        "level": "Metadata",
        "stage": fields.pop("stage", "ResponseComplete"),
        "verb": verb,
        "user": {"username": user, "groups": ["system:authenticated"]},
        "sourceIPs": ["192.0.2.10"],
        "responseStatus": {"metadata": {}, "code": fields.pop("code", 200)},
        # Written for every request that RBAC allows.
        "annotations": {
            "authorization.k8s.io/decision": "allow",
            "authorization.k8s.io/reason": "private-reason",
            **fields.pop("annotations", {}),
        },
    }
    if "message" in fields:
        event["responseStatus"]["message"] = fields.pop("message")
    if resource:
        ref = {"resource": resource, "namespace": "factory", "name": "example"}
        path = path or f"/api/v1/namespaces/factory/{resource}/example"
        if sub:
            ref["subresource"] = sub
            path += f"/{sub}"
        event["objectRef"] = ref
    query = fields.pop("query", "")
    event["requestURI"] = path + query
    if "impersonate" in fields:
        event["impersonatedUser"] = {"username": fields.pop("impersonate")}
    assert not fields, fields
    what = " ".join([user, verb, "/".join(filter(None, [resource, sub]))])
    dry_run = (
        verb in ("create", "update", "patch")
        and sub is None
        and re.search(r"^[^?]*\?([^&]*&)*dryRun=All(&|$)", event["requestURI"])
    )
    return what + (" dry-run" if dry_run else ""), event


DRY_RUN = "?dryRun=All&fieldManager=argocd-controller&force=true"


def _policy_failures(*policies):
    """The annotation for a request that fails policies in audit mode."""
    return {
        "validation.policy.admission.k8s.io/validation_failure": json.dumps(
            [
                {
                    "message": f"Reported by {policy}.",
                    "policy": policy,
                    "binding": policy,
                    "expressionIndex": 0,
                    "validationActions": ["Audit", "Warn"],
                }
                for policy in policies
            ],
            separators=(",", ":"),
        )
    }


# The audit level of Pod Security, and what it writes for a pod that passes.
POD_SECURITY = {
    "pod-security.kubernetes.io/enforce-policy": "privileged:latest",
    "pod-security.kubernetes.io/audit-violations": (
        'would violate PodSecurity "baseline:latest": '
        'hostPath volumes (volume "ate-base")'
    ),
}
POD_SECURITY_PASSED = {"pod-security.kubernetes.io/enforce-policy": "baseline:latest"}
DENIED = (
    'pods "example-" is forbidden: ValidatingAdmissionPolicy '
    "'factory-t3-socket' with binding 'example-binding' denied request: "
    "private-message"
)
REPLICASETS = KUBE_SYSTEM + "replicaset-controller"

# (name, expected audit.keep or None when the event is dropped, event). Each
# rule of transform/audit and each routine entry has a case.
AUDIT_CASES = [
    # Refused requests are kept, whoever asks and whatever they ask for.
    ("refused-machine-read", "refused", _audit(SESSIONS, "get", "secrets", code=403)),
    ("refused-lease", "refused", _audit(KUBELET, "update", "leases", code=403)),
    (
        "refused-anonymous",
        "refused",
        _audit("system:anonymous", "get", uri="/api", code=401),
    ),
    (
        "refused-health",
        "refused",
        _audit("system:anonymous", "get", uri="/readyz", code=403),
    ),
    # A policy that denies answers 422. Its dry run is refused in the same way.
    (
        "refused-policy",
        "refused",
        _audit(REPLICASETS, "create", "pods", code=422, message=DENIED),
    ),
    (
        "refused-policy-dry-run",
        "refused",
        _audit(ARGOCD, "patch", "pods", code=422, message=DENIED, query=DRY_RUN),
    ),
    # An identity that is not a machine: every request, reads included.
    ("user-oidc-read", "user", _audit("authentik:joe", "list", "pods")),
    ("user-admin-cert", "user", _audit("system:admin", "get", "configmaps")),
    ("user-admin-watch", "user", _audit("system:admin", "watch", "secrets")),
    ("user-unknown-name", "user", _audit("new-component", "watch", "pods")),
    ("user-lease", "user", _audit("authentik:joe", "update", "leases")),
    ("user-dry-run", "user", _audit("authentik:joe", "patch", "pods", query=DRY_RUN)),
    (
        "user-impersonated",
        "user",
        _audit(SESSIONS, "get", "pods", impersonate="system:admin"),
    ),
    # exec, attach, portforward and proxy, from a machine identity too.
    ("exec", "interactive", _audit(SESSIONS, "create", "pods", "exec", code=101)),
    ("attach", "interactive", _audit(SESSIONS, "get", "pods", "attach", code=101)),
    (
        "portforward",
        "interactive",
        _audit(SESSIONS, "get", "pods", "portforward", code=101),
    ),
    ("service-proxy", "interactive", _audit(SESSIONS, "get", "services", "proxy")),
    ("node-proxy", "interactive", _audit(KAGENT, "get", "nodes", "proxy")),
    # A change that admission let through and reported, also when it is routine.
    (
        "policy-routine",
        "policy",
        _audit(REPLICASETS, "create", "pods", annotations=_policy_failures("a", "b")),
    ),
    (
        "policy-change",
        "policy",
        _audit(ARGOCD, "patch", "onepassworditems", annotations=_policy_failures("a")),
    ),
    (
        "policy-pod-security",
        "policy",
        _audit(REPLICASETS, "create", "pods", annotations=POD_SECURITY),
    ),
    (
        "user-policy",
        "user",
        _audit("system:admin", "create", "pods", annotations=_policy_failures("a")),
    ),
    # Secret reads by machine identities.
    ("secret-get", "secret", _audit(KAGENT, "get", "secrets")),
    ("secret-list", "secret", _audit(ARGOCD, "list", "secrets")),
    (
        "secret-watch-start",
        "secret",
        _audit(KAGENT, "watch", "secrets", stage="ResponseStarted"),
    ),
    ("secret-dry-run", "secret", _audit(KAGENT, "patch", "secrets", query=DRY_RUN)),
    ("secret-argocd-get", "secret", _audit(ARGOCD, "get", "secrets")),
    ("secret-broker-list", "secret", _audit(BROKER, "list", "secrets")),
    ("secret-watch-end", None, _audit(KAGENT, "watch", "secrets")),
    # Changes by machine identities. Secrets and RBAC objects first.
    *[
        (f"change-{verb}-{resource}", "change", _audit(ARGOCD, verb, resource))
        for resource in SENSITIVE
        for verb in CHANGES
    ],
    (
        "change-gc-secret",
        "change",
        _audit(KUBE_SYSTEM + "generic-garbage-collector", "delete", "secrets"),
    ),
    ("change-pod", "change", _audit(KAGENT, "create", "pods")),
    ("change-policy", "change", _audit(ARGOCD, "patch", "ciliumnetworkpolicies")),
    ("change-configmap", "change", _audit(KAGENT, "update", "configmaps")),
    ("change-eviction", "change", _audit(KAGENT, "create", "pods", "eviction")),
    (
        "change-token",
        "change",
        _audit("system:kube-controller-manager", "create", "serviceaccounts", "token"),
    ),
    ("change-application", "change", _audit(KAGENT, "patch", "applications")),
    ("change-broker-grant", "change", _audit(BROKER, "update", "secrets")),
    (
        "change-no-object",
        "change",
        _audit(KAGENT, "create", uri="/apis/unknown.example/v1/things"),
    ),
    # A cluster-scoped object and a response with no code: fields are absent.
    (
        "change-sparse",
        "change",
        (
            f"{KAGENT} create namespaces",
            {
                "stage": "ResponseComplete",
                "verb": "create",
                "user": {"username": KAGENT},
                "objectRef": {"resource": "namespaces"},
                "responseStatus": {"metadata": {}},
                "requestURI": "/api/v1/namespaces",
            },
        ),
    ),
    # Reads and dry runs by machine identities are dropped.
    ("read-get", None, _audit(ARGOCD, "get", "configmaps")),
    ("read-list", None, _audit(SESSIONS, "list", "pods")),
    ("read-watch", None, _audit(KUBELET, "watch", "pods", stage="ResponseStarted")),
    ("read-rbac", None, _audit(ARGOCD, "get", "rolebindings")),
    ("read-log", None, _audit(SESSIONS, "get", "pods", "log")),
    ("read-discovery", None, _audit(ARGOCD, "get", uri="/openapi/v2")),
    ("read-metrics", None, _audit("system:apiserver", "get", uri="/metrics")),
    ("read-supervisor", None, _audit("system:k3s-supervisor", "get", "nodes")),
    ("dry-run-patch", None, _audit(ARGOCD, "patch", "deployments", query=DRY_RUN)),
    ("dry-run-rbac", None, _audit(ARGOCD, "patch", "rolebindings", query=DRY_RUN)),
    (
        "dry-run-create",
        None,
        _audit(ARGOCD, "create", "services", query="?fieldManager=x&dryRun=All"),
    ),
    # Argo CD repeats a dry run on every refresh, so a report on one is dropped.
    (
        "dry-run-policy",
        None,
        _audit(
            ARGOCD,
            "patch",
            "onepassworditems",
            query=DRY_RUN,
            annotations=_policy_failures("a"),
        ),
    ),
    (
        "dry-run-invalid",
        None,
        _audit(ARGOCD, "patch", "pods", query=DRY_RUN, code=422, message="private"),
    ),
    # Health endpoints are dropped for every identity.
    ("health-readyz", None, _audit("system:anonymous", "get", uri="/readyz")),
    ("health-livez", None, _audit("system:admin", "get", uri="/livez/ping")),
    ("health-healthz", None, _audit("health-checker", "get", uri="/healthz")),
    # Routine requests: the chart's list.
    ("routine-lease", None, _audit("k3s-cloud-controller-manager", "update", "leases")),
    ("routine-node-lease", None, _audit(KUBELET, "update", "leases")),
    ("routine-event", None, _audit(KUBELET, "create", "events")),
    ("routine-event-patch", None, _audit(KAGENT, "patch", "events")),
    (
        "routine-endpoints",
        None,
        _audit(KUBE_SYSTEM + "endpoint-controller", "update", "endpoints"),
    ),
    (
        "routine-endpointslices",
        None,
        _audit(KUBE_SYSTEM + "endpointslice-controller", "update", "endpointslices"),
    ),
    ("routine-tokenreview", None, _audit(KUBELET, "create", "tokenreviews")),
    ("routine-access-review", None, _audit(KAGENT, "create", "subjectaccessreviews")),
    ("routine-status", None, _audit(KAGENT, "update", "deployments", "status")),
    ("routine-pod-status", None, _audit(KUBELET, "patch", "pods", "status")),
    ("routine-kubelet-secret", None, _audit(KUBELET, "get", "secrets")),
    (
        "routine-kubelet-secret-watch",
        None,
        _audit(KUBELET, "watch", "secrets", stage="ResponseStarted"),
    ),
    (
        "routine-kubelet-token",
        None,
        _audit(KUBELET, "create", "serviceaccounts", "token"),
    ),
    (
        "routine-binding",
        None,
        _audit("system:kube-scheduler", "create", "pods", "binding"),
    ),
    ("routine-job-pod", None, _audit(KUBE_SYSTEM + "job-controller", "create", "pods")),
    (
        "routine-admitted-pod",
        None,
        _audit(REPLICASETS, "create", "pods", annotations=POD_SECURITY_PASSED),
    ),
    (
        "routine-cronjob",
        None,
        _audit(KUBE_SYSTEM + "cronjob-controller", "delete", "jobs"),
    ),
    (
        "routine-replicaset",
        None,
        _audit(KUBE_SYSTEM + "deployment-controller", "update", "replicasets"),
    ),
    (
        "routine-gc",
        None,
        _audit(KUBE_SYSTEM + "generic-garbage-collector", "delete", "pods"),
    ),
    # Routine requests: the factory's list.
    ("routine-argocd-status", None, _audit(ARGOCD, "patch", "applications")),
    (
        "routine-argocd-secret-diff",
        None,
        _audit(ARGOCD, "patch", "secrets", query=DRY_RUN),
    ),
    (
        "routine-cilium-identity",
        None,
        _audit(KUBE_SYSTEM + "cilium-operator", "delete", "ciliumidentities"),
    ),
    (
        "routine-cilium-endpoint",
        None,
        _audit(KUBE_SYSTEM + "cilium", "create", "ciliumendpoints"),
    ),
    (
        "routine-garage",
        None,
        _audit("system:serviceaccount:garage:garage", "update", "garagenodes"),
    ),
    ("routine-broker-quota", None, _audit(BROKER, "update", "configmaps")),
    # Secret reads by the broker and garage-init stay exported.
    ("secret-broker-grant", "secret", _audit(BROKER, "get", "secrets")),
    (
        "secret-garage-init",
        "secret",
        _audit("system:serviceaccount:garage:garage-init", "get", "secrets"),
    ),
    # A dryRun=All that is not a whole query segment, a delete, or a
    # subresource is a real request and stays a change.
    (
        "spoof-dry-run-segment",
        "change",
        _audit(
            ARGOCD, "create", "clusterrolebindings", query="?fieldManager=x?dryRun=All"
        ),
    ),
    (
        "spoof-dry-run-delete",
        "change",
        _audit(ARGOCD, "delete", "rolebindings", query="?dryRun=All"),
    ),
    (
        "spoof-dry-run-token",
        "change",
        _audit(KAGENT, "create", "serviceaccounts", "token", query="?dryRun=All"),
    ),
    # Endpoints written by any other identity, and self reviews, stay
    # exported.
    ("endpoints-other-writer", "change", _audit(KAGENT, "update", "endpointslices")),
    (
        "access-review-self",
        "change",
        _audit(KAGENT, "create", "selfsubjectrulesreviews"),
    ),
]


def _factory_routine():
    """The routine patterns the factory render joins, read from the values
    files (the rendered statement holds them escaped)."""
    base = yaml.safe_load(_values("values").read_text())["logs"]["auditFilter"]
    factory = yaml.safe_load(_values("values-factory").read_text())["logs"]
    extra = factory["auditFilter"]["routineExtra"]
    assert base["routine"] and extra
    return base["routine"] + extra


def _export_audit_cases(tmp_path):
    """The attributes of each case that leaves the node, by case name."""
    output, collect = _factory_audit_pipeline(tmp_path)
    names = [name for name, _, _ in AUDIT_CASES]
    assert len(set(names)) == len(names)
    with (tmp_path / "audit.log").open("w") as stream:
        for name, _, (_, event) in AUDIT_CASES:
            print(json.dumps({**event, "auditID": name}), file=stream)
        # Kept, and last in the file: when it is exported, every line before
        # it has passed the filter.
        _, last = _audit("system:admin", "get", "pods", "log")
        print(json.dumps({**last, "auditID": "last-line"}), file=stream)
    collect("last-line")

    exported = {}
    for line in output.read_text().splitlines():
        for resource in json.loads(line)["resourceLogs"]:
            for scope in resource["scopeLogs"]:
                for record in scope["logRecords"]:
                    attrs = {
                        a["key"]: next(iter(a["value"].values()))
                        for a in record["attributes"]
                    }
                    assert record["body"] == {"stringValue": "Kubernetes API audit"}
                    assert attrs["audit.id"] not in exported
                    exported[attrs["audit.id"]] = attrs
    assert exported.pop("last-line")["audit.keep"] == "user"
    return exported


def test_factory_audit_filter_exports_security_events_only(tmp_path):
    exported = _export_audit_cases(tmp_path)
    kept = {name: attrs["audit.keep"] for name, attrs in exported.items()}
    assert kept == {name: keep for name, keep, _ in AUDIT_CASES if keep}

    # The fields a query groups by.
    assert exported["exec"] == {
        "audit.id": "exec",
        "audit.keep": "interactive",
        "audit.verb": "create",
        "audit.stage": "ResponseComplete",
        "audit.user": SESSIONS,
        "audit.path": "/api/v1/namespaces/factory/pods/example/exec",
        "audit.resource": "pods",
        "audit.namespace": "factory",
        "audit.subresource": "exec",
        "audit.response_code": "101",
        "log.file.name": "audit.log",
    }
    assert exported["user-impersonated"]["audit.impersonated_user"] == "system:admin"
    assert exported["secret-dry-run"]["audit.path"].endswith("/secrets/example")
    assert exported["secret-dry-run"]["audit.dry_run"] is True
    assert "audit.dry_run" not in exported["spoof-dry-run-segment"]
    assert "audit.dry_run" not in exported["spoof-dry-run-delete"]
    assert "audit.resource" not in exported["refused-anonymous"]


# invariant: HOME-2370-1
def test_factory_audit_export_names_the_policy(tmp_path):
    exported = _export_audit_cases(tmp_path)
    reports = {
        name: {
            key: value
            for key, value in attrs.items()
            if key in ("audit.policy_failures", "audit.pod_security", "audit.denied_by")
        }
        for name, attrs in exported.items()
    }
    (failed_a,) = _policy_failures("a").values()
    (failed_both,) = _policy_failures("a", "b").values()
    assert {name: report for name, report in reports.items() if report} == {
        "refused-policy": {"audit.denied_by": "factory-t3-socket"},
        "refused-policy-dry-run": {"audit.denied_by": "factory-t3-socket"},
        "policy-routine": {"audit.policy_failures": failed_both},
        "policy-change": {"audit.policy_failures": failed_a},
        "policy-pod-security": {
            "audit.pod_security": POD_SECURITY[
                "pod-security.kubernetes.io/audit-violations"
            ]
        },
        "user-policy": {"audit.policy_failures": failed_a},
    }
    # Other annotations and messages can quote the object, so they stay here.
    assert "private" not in json.dumps(exported)


def test_audit_routine_entries_cover_no_secret_or_rbac_change():
    """An entry that matched a Secret or RBAC change would drop it without a
    sign. Every entry must also drop one of the cases above, so a pattern
    that matches nothing does not stay in the list."""
    routine = [re.compile(pattern) for pattern in _factory_routine()]
    users = {event["user"]["username"] for _, _, (_, event) in AUDIT_CASES}
    for pattern in routine:
        for user in users:
            for verb in CHANGES:
                for resource in SENSITIVE:
                    line = f"{user} {verb} {resource}"
                    assert not pattern.search(line), (pattern.pattern, line)
    dropped = [
        what
        for name, keep, (what, _) in AUDIT_CASES
        if keep is None and name.startswith("routine-")
    ]
    for pattern in routine:
        assert any(pattern.search(what) for what in dropped), pattern.pattern


def test_audit_filter_requires_a_routine_list():
    """An empty list would join to a pattern that matches every line, and
    drop every machine change."""
    result = _run_render(
        ["values", "values-factory"],
        [
            "--set-json",
            "logs.auditFilter.routine=[]",
            "--set-json",
            "logs.auditFilter.routineExtra=[]",
        ],
    )
    assert result.returncode != 0
    assert "logs.auditFilter.routine" in result.stderr


@pytest.mark.parametrize(
    "service_name", ["factory-broker", "factory-run", "factory-artifacts"]
)
def test_factory_trace_content_removed_before_sampling(tmp_path, service_name):
    config = _named_collector_config(_render_overlay("values-factory"), RELEASE)
    processors = config["service"]["pipelines"]["traces"]["processors"]
    clean = processors[1 : processors.index("tail_sampling")]
    assert clean == [
        "filter/allowlist",
        "transform/trace_content",
        "resource/environment",
    ]
    marker = "private-test-content"
    sensitive = [
        {"key": key, "value": {"stringValue": marker}}
        for key in [
            "gen_ai.prompt",
            "gen_ai.prompt.0.content",
            "gen_ai.completion",
            "gen_ai.input.messages",
            "gen_ai.output.messages",
            "gen_ai.system_instructions",
            "gen_ai.tool.call.arguments",
            "gen_ai.tool.call.result",
        ]
    ]
    kept_attrs = [
        {"key": "gen_ai.usage.input_tokens", "value": {"intValue": "42"}},
        {"key": "gen_ai.request.model", "value": {"stringValue": "gpt-test"}},
        {"key": "gen_ai.tool.name", "value": {"stringValue": "shell"}},
        {"key": "factory.pr.number", "value": {"intValue": "8351"}},
    ]
    span = {
        "traceId": "1" * 32,
        "spanId": "2" * 16,
        "name": "review",
        "attributes": [*sensitive, *kept_attrs],
        "events": [
            {
                "name": "state",
                "attributes": [
                    *sensitive,
                    {"key": "factory.round", "value": {"intValue": "2"}},
                ],
            }
        ],
    }
    service = {"key": "service.name", "value": {"stringValue": service_name}}
    resource = {"attributes": [service]}
    scoped = {"scope": {}, "spans": [span]}
    batch = {"resourceSpans": [{"resource": resource, "scopeSpans": [scoped]}]}
    exported = _replay_otlp(
        tmp_path, "traces", batch, {name: config["processors"][name] for name in clean}
    )
    assert marker not in exported
    (kept,) = json.loads(exported)["resourceSpans"][0]["scopeSpans"][0]["spans"]
    # The file receiver adds log.file.name to every span it reads.
    attrs = [a for a in kept["attributes"] if a["key"] != "log.file.name"]
    assert attrs == kept_attrs
    (event,) = kept["events"]
    assert event["name"] == "state"
    assert event["attributes"] == [{"key": "factory.round", "value": {"intValue": "2"}}]


def _replay_otlp(tmp_path, signal, batch, processors):
    source = tmp_path / "input.json"
    output = tmp_path / "export.json"
    source.write_text(json.dumps(batch) + "\n")
    conf = tmp_path / "config.yaml"
    conf.write_text(
        yaml.safe_dump(
            {
                "receivers": {
                    "otlp_json_file": {
                        "include": [str(source)],
                        "start_at": "beginning",
                    }
                },
                "processors": processors,
                "exporters": _file_exporter(output),
                "service": {
                    "telemetry": {"metrics": {"level": "none"}},
                    "pipelines": {
                        signal: {
                            "receivers": ["otlp_json_file"],
                            "processors": list(processors),
                            "exporters": ["file"],
                        }
                    },
                },
            }
        )
    )
    proc = subprocess.Popen([os.environ["OTELCOL_BIN"], "--config", str(conf)])
    try:
        for _ in range(100):
            assert proc.poll() is None
            if output.exists() and output.read_text().endswith("\n"):
                break
            time.sleep(0.1)
        else:
            pytest.fail("timed out waiting for collector export")
    finally:
        proc.terminate()
        proc.wait(timeout=10)
    return output.read_text()


# invariant: OTEL-1
# invariant: HOME-975-1
@pytest.mark.parametrize("mutation", [None, "body_guard", "delete_attribute"])
def test_rendered_redaction_in_collector(tmp_path, mutation):
    docs = _render_default(
        ["--set", "logs.enabled=true,logs.redact=true,logs.namespaces={fixture}"]
    )
    processor = _named_collector_config(docs, LOGS)["processors"]["transform/redact"]
    statements = processor["log_statements"][0]["statements"]
    if mutation == "body_guard":
        (index,) = [
            i
            for i, statement in enumerate(statements)
            if statement.startswith("replace_pattern(log.body")
            and "PRIVATE KEY" in statement
        ]
        statements[index] = statements[index].rsplit(" where ", 1)[0] + " where false"
    elif mutation == "delete_attribute":
        (delete,) = [
            statement
            for statement in statements
            if statement.startswith("delete_matching_keys(")
        ]
        statements.remove(delete)

    lines = [line for line, _ in MASKED_LINES] + ORDINARY_LINES + list(CONTEXT_EXPECTED)
    records = [{"body": _otlp_value(line)} for line in lines]
    attributes = {
        "record": {
            "message": "c9 password=nestedpw rejected",
            "user_name": "app",
            "password": "plainnested",
        },
        "headers": {
            "Authorization": ["Basic " + USERPASS_B64],
            "Cookie": ["session=abc123"],
            "X-Api-Key": ["k3y"],
            "Accept": ["*/*"],
        },
        "client_secret": "cs",
        "detail": "retry with password: pw456",
        "secretName": "db-credentials",
        "max_tokens": 4096,
        "request": {"url": "https://app.example/find?q=loch&page=2"},
    }
    records[0]["attributes"] = _otlp_attributes(attributes)
    records.append({"body": _otlp_value(17)})
    batch = {"resourceLogs": [{"scopeLogs": [{"logRecords": records}]}]}
    exported = _replay_otlp(tmp_path, "logs", batch, {"transform/redact": processor})
    logs = json.loads(exported)["resourceLogs"][0]["scopeLogs"][0]["logRecords"]
    assert logs[-1]["body"] == _otlp_value(17)
    bodies = [record["body"]["stringValue"] for record in logs[:-1]]
    assert len(bodies) == len(lines)
    for body, (line, secret) in zip(bodies, MASKED_LINES):
        if mutation == "body_guard" and "PRIVATE KEY-----" in line:
            assert body == line
        else:
            assert secret not in body
            assert "[REDACTED" in body
    assert bodies[len(MASKED_LINES) :] == ORDINARY_LINES + list(
        CONTEXT_EXPECTED.values()
    )
    expected = {
        "record.message": "c9 password=[REDACTED] rejected",
        "record.user_name": "app",
        "headers.Accept.0": "*/*",
        "detail": "retry with password: [REDACTED]",
        "secretName": "db-credentials",
        "max_tokens": 4096,
        "request.url": "https://app.example/find?[REDACTED]",
    }
    if mutation == "delete_attribute":
        expected.update(
            {
                "record.password": "plainnested",
                "headers.Authorization.0": "Basic " + USERPASS_B64,
                "headers.Cookie.0": "session=abc123",
                "headers.X-Api-Key.0": "k3y",
                "client_secret": "cs",
            }
        )
    assert {
        a["key"]: a["value"]
        for a in logs[0]["attributes"]
        if a["key"] != "log.file.name"
    } == {key: _otlp_value(value) for key, value in expected.items()}


def _otlp_value(value):
    if isinstance(value, dict):
        return {"kvlistValue": {"values": _otlp_attributes(value)}}
    if isinstance(value, list):
        return {"arrayValue": {"values": [_otlp_value(item) for item in value]}}
    if isinstance(value, int):
        return {"intValue": str(value)}
    return {"stringValue": value}


def _otlp_attributes(values):
    return [{"key": key, "value": _otlp_value(value)} for key, value in values.items()]


def test_factory_known_noise_in_collector(tmp_path):
    config = _named_collector_config(_render_overlay("values-factory"), LOGS)
    port = 'level=warn msg="Skipping named port" pod=ate-system/example'
    structured = {
        "msg": "Skipping named port",
        "level": "warn",
        "pod": "ate-system/example",
    }
    glob = (
        "[WARNING] No files matching import glob pattern: /etc/coredns/custom/*.server"
    )
    warning = 'level=warn msg="Endpoint regeneration failed"'
    error = "[ERROR] plugin/errors: upstream timeout"
    other_pod = port.replace("ate-system/", "other/") + " service=ate-system/backend"
    other_json = json.dumps(
        {**structured, "pod": "other/example", "service": "ate-system/backend"}
    )
    samples = {
        "cilium-agent": [
            port,
            json.dumps(structured),
            json.dumps(dict(reversed(structured.items()))),
            warning,
            other_pod,
            other_json,
        ],
        "coredns": [glob, error],
        "other": [glob, port],
    }
    resources = [
        {
            "resource": {
                "attributes": _otlp_attributes(
                    {
                        "k8s.namespace.name": "kube-system",
                        "k8s.container.name": container,
                    }
                )
            },
            "scopeLogs": [{"logRecords": [{"body": _otlp_value(s)} for s in lines]}],
        }
        for container, lines in samples.items()
    ]
    processors = {
        name: config["processors"][name]
        for name in config["service"]["pipelines"]["logs"]["processors"]
        if name in {"filter/known-noise", "transform/parse", "filter/severity"}
    }
    exported = _replay_otlp(tmp_path, "logs", {"resourceLogs": resources}, processors)
    kept = {}
    for resource in json.loads(exported)["resourceLogs"]:
        container = next(
            attr["value"]["stringValue"]
            for attr in resource["resource"]["attributes"]
            if attr["key"] == "k8s.container.name"
        )
        kept[container] = [
            record["body"]["stringValue"]
            for scope in resource["scopeLogs"]
            for record in scope["logRecords"]
        ]
    assert kept == {
        "cilium-agent": [warning, other_pod, structured["msg"]],
        "coredns": [error],
        "other": [glob, port],
    }


def test_factory_collectors_expose_telemetry():
    docs = _render_overlay("values-factory")
    workloads = [doc for doc in docs if doc["kind"] in ("Deployment", "DaemonSet")]
    assert len(workloads) == 3
    for workload in workloads:
        pod = workload["spec"]["template"]
        assert pod["metadata"]["labels"]["app.kubernetes.io/instance"] == RELEASE
        assert {"name": "telemetry", "containerPort": 8888} in pod["spec"][
            "containers"
        ][0]["ports"]
        config = _named_collector_config(docs, workload["metadata"]["name"])
        (reader,) = config["service"]["telemetry"]["metrics"]["readers"]
        endpoint = reader["pull"]["exporter"]["prometheus"]
        assert (endpoint["host"], endpoint["port"]) == ("0.0.0.0", 8888)
