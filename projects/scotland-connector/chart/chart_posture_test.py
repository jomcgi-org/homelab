"""Posture pins for the public connector chart: the public route reaches only
the API and MCP paths, the admin port is never exposed, ingress is admitted
only from the Envoy Gateway, the pod runs restricted, and the image deploys by
digest."""

from __future__ import annotations

import hashlib
import os
import shutil
import subprocess
from pathlib import Path
from typing import Any

import pytest
import yaml

_CHART_DIR = Path(__file__).resolve().parent
_DEPLOY_VALUES = Path(
    os.environ.get("DEPLOY_VALUES", _CHART_DIR.parent / "deploy" / "values.yaml")
)
_FACTORY_VALUES = Path(
    os.environ.get("FACTORY_VALUES", _CHART_DIR.parent / "factory" / "values.yaml")
)
# RE2-compatible canonical IPv4 or IPv6, as the retired monolith-public chart
# pinned it (tag hub-final). rate_limit_acceptance_test proves it in Envoy.
_CLIENT_IP_PATTERN = (
    r"^(?:(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])"
    r"(?:\.(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])){3}"
    r"|(?:[0-9A-Fa-f]{1,4}:){7}[0-9A-Fa-f]{1,4}"
    r"|(?:[0-9A-Fa-f]{1,4}:){1,7}:"
    r"|(?:[0-9A-Fa-f]{1,4}:){1,6}:[0-9A-Fa-f]{1,4}"
    r"|(?:[0-9A-Fa-f]{1,4}:){1,5}(?::[0-9A-Fa-f]{1,4}){1,2}"
    r"|(?:[0-9A-Fa-f]{1,4}:){1,4}(?::[0-9A-Fa-f]{1,4}){1,3}"
    r"|(?:[0-9A-Fa-f]{1,4}:){1,3}(?::[0-9A-Fa-f]{1,4}){1,4}"
    r"|(?:[0-9A-Fa-f]{1,4}:){1,2}(?::[0-9A-Fa-f]{1,4}){1,5}"
    r"|[0-9A-Fa-f]{1,4}:(?:(?::[0-9A-Fa-f]{1,4}){1,6})"
    r"|:(?:(?::[0-9A-Fa-f]{1,4}){1,7}|:))$"
)
_ROUTE_ON = ["route.enabled=true", "route.hostname=connector.example.test"]


def test_warnings_reader_is_off_by_default_and_on_in_the_factory() -> None:
    for values, enabled, bucket in (
        ([_CHART_DIR / "values.yaml"], "false", None),
        ([_DEPLOY_VALUES, _FACTORY_VALUES], "true", "factory-public"),
    ):
        deployment = _one(
            _render(["config.r2Endpoint=https://r2.example.test"], values), "Deployment"
        )
        container = deployment["spec"]["template"]["spec"]["containers"][0]
        env = {item["name"]: item.get("value") for item in container["env"]}
        assert env["WARNINGS_ENABLED"] == enabled
        assert env["STARS_WARNINGS_KEY"] == "warnings.json"
        assert env.get("STARS_WARNINGS_BUCKET") == bucket


@pytest.mark.parametrize("deployed", [False, True])
def test_ukv_consumer_defaults_off(deployed):
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "scotland-connector",
        str(_CHART_DIR),
        "--set",
        "config.r2Endpoint=https://storage.invalid",
    ]
    if deployed:
        command += ["-f", str(_DEPLOY_VALUES)]
        assert (
            yaml.safe_load(_DEPLOY_VALUES.read_text())["config"]["ukvEnabled"] is False
        )
    output = subprocess.run(command, check=True, capture_output=True, text=True)
    docs = [d for d in yaml.safe_load_all(output.stdout) if d]
    container = _one(docs, "Deployment")["spec"]["template"]["spec"]["containers"][0]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["UKV_CONSUMER_ENABLED"] == "false"
    assert env["UKV_SUMMITS_KEY"] == "summits.json"
    enabled = _one(_render(["config.ukvEnabled=true"]), "Deployment")
    env = {
        e["name"]: e.get("value")
        for e in enabled["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    assert env["UKV_CONSUMER_ENABLED"] == "true"


def test_factory_copy_reads_ukv_samples():
    # HOME-1118: the factory copy reads the Hikes ukv snapshot.
    deployment = _one(_render(values=[_DEPLOY_VALUES, _FACTORY_VALUES]), "Deployment")
    container = deployment["spec"]["template"]["spec"]["containers"][0]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["UKV_CONSUMER_ENABLED"] == "true"
    assert env["UKV_SUMMITS_BUCKET"] == "factory-public"
    assert env["UKV_SUMMITS_KEY"] == "ukv-summits/latest.json"


def test_aurora_source_and_older_chart_compatibility() -> None:
    assert yaml.safe_load(_DEPLOY_VALUES.read_text())["config"]["auroraEnabled"] is True
    docs = _render([])
    deployment = _one(docs, "Deployment")
    container = deployment["spec"]["template"]["spec"]["containers"][0]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert "AURORA_ENABLED" not in env
    assert env["STARS_AURORA_KEY"] == "aurora.json"
    assert env["STARS_BUCKET"] == "stars"


def test_only_a_new_image_restarts_the_pods(tmp_path: Path) -> None:
    # CI publishes a new version of each chart after a shared change.
    published = tmp_path / "chart"
    shutil.copytree(_CHART_DIR, published, copy_function=shutil.copyfile)
    chart = yaml.safe_load((published / "Chart.yaml").read_text())
    (published / "Chart.yaml").write_text(yaml.safe_dump(chart | {"version": "9.9.9"}))

    def pod(digit: str, chart: Path = _CHART_DIR) -> dict[str, Any]:
        # A publish stamps a new tag too, and keeps the digest of the same image.
        image = [f"image.digest=sha256:{digit * 64}", f"image.tag={chart.parent.name}"]
        deployment = _one(_render(image, chart=chart), "Deployment")
        is_new = deployment["metadata"]["labels"]["helm.sh/chart"].endswith("9.9.9")
        assert is_new == (chart == published)
        return deployment["spec"]["template"]

    assert pod("a") == pod("a", published)
    env = {e["name"]: e.get("value") for e in pod("b")["spec"]["containers"][0]["env"]}
    assert env["SERVICE_VERSION"] == "b" * 12
    # Only this annotation restarts the pods after a rotation of the R2 key.
    item = _one(_render(), "OnePasswordItem")["metadata"]
    assert item["annotations"]["operator.1password.io/auto-restart"] == "true"


def _template(
    overrides: list[str] | None = None,
    values: list[Path] | None = None,
    chart: Path = _CHART_DIR,
) -> str:
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "scotland-connector",
        str(chart),
        "--namespace",
        "scotland-connector",
    ]
    for path in values or [_DEPLOY_VALUES]:
        argv += ["--values", str(path)]
    for override in overrides or []:
        argv += ["--set", override]
    result = subprocess.run(argv, check=False, capture_output=True, text=True)
    if result.returncode != 0:
        raise RuntimeError(f"helm template failed: {result.stderr}")
    return result.stdout


def _render(
    overrides: list[str] | None = None,
    values: list[Path] | None = None,
    chart: Path = _CHART_DIR,
) -> list[dict[str, Any]]:
    return [d for d in yaml.safe_load_all(_template(overrides, values, chart)) if d]


def _one(docs: list[dict[str, Any]], kind: str) -> dict[str, Any]:
    found = [d for d in docs if d["kind"] == kind]
    assert len(found) == 1, f"want one {kind}, got {len(found)}"
    return found[0]


@pytest.mark.parametrize("key", [None, "connector-sites.json"])
def test_sites_key_selection_preserves_default(key):
    docs = _render([f"config.sitesKey={key}"] if key else [])
    container = _one(docs, "Deployment")["spec"]["template"]["spec"]["containers"][0]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["STARS_SITES_KEY"] == (key or "sites.json")


def _rules(route: dict[str, Any]) -> list[tuple[str, str, dict[str, Any] | None]]:
    """(match type, match value, rewrite path or None) per rule."""
    out = []
    for rule in route["spec"]["rules"]:
        (match,) = rule["matches"]
        rewrite = None
        for f in rule.get("filters", []):
            if f["type"] == "URLRewrite":
                rewrite = f["urlRewrite"]["path"]
        out.append((match["path"]["type"], match["path"]["value"], rewrite))
    return out


def test_configured_route_serves_under_scotland_on_the_apex() -> None:
    # Rendered with the route forced on so this pins the configured hostname
    # and prefix independently of the deploy toggle.
    docs = _render(["route.enabled=true"])
    route = _one(docs, "HTTPRoute")
    assert route["metadata"]["labels"]["ingress-tier"] == "public"
    assert route["spec"]["hostnames"] == ["jomcgi.dev"]
    # Only the API and MCP paths, each stripped back to what the service serves.
    assert _rules(route) == [
        (
            "PathPrefix",
            "/scotland/v1",
            {"type": "ReplacePrefixMatch", "replacePrefixMatch": "/v1"},
        ),
        (
            "Exact",
            "/scotland/mcp",
            {"type": "ReplaceFullPath", "replaceFullPath": "/mcp"},
        ),
    ]
    # The URL the API reports as its own must be where the route serves it.
    container = _one(docs, "Deployment")["spec"]["template"]["spec"]["containers"][0]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["PUBLIC_BASE_URL"] == "https://jomcgi.dev/scotland"


def test_route_without_a_prefix_serves_the_root_paths() -> None:
    docs = _render(_ROUTE_ON + ["route.pathPrefix="])
    route = _one(docs, "HTTPRoute")
    assert route["spec"]["hostnames"] == ["connector.example.test"]
    assert _rules(route) == [("PathPrefix", "/v1", None), ("Exact", "/mcp", None)]
    with pytest.raises(RuntimeError, match="pathPrefix must start with /"):
        _render(_ROUTE_ON + ["route.pathPrefix=scotland"])


def test_route_backends_are_only_the_public_service_port() -> None:
    docs = _render(["route.enabled=true"])
    service = _one(docs, "Service")
    for rule in _one(docs, "HTTPRoute")["spec"]["rules"]:
        (backend,) = rule["backendRefs"]
        assert backend["name"] == service["metadata"]["name"]
        assert backend["port"] == service["spec"]["ports"][0]["port"]


def test_route_carries_per_client_limits_and_worker_denies() -> None:
    docs = _render(_ROUTE_ON)
    policy = _one(docs, "BackendTrafficPolicy")
    fallback, assistant, per_client = policy["spec"]["rateLimit"]["local"]["rules"]
    assert "clientSelectors" not in fallback
    # One shared bucket for the assistant ranges: no Distinct.
    (assistant_match,) = assistant["clientSelectors"][0]["headers"]
    assert assistant_match["type"] == "RegularExpression"
    assert assistant["limit"]["requests"] > per_client["limit"]["requests"]
    headers = per_client["clientSelectors"][0]["headers"]
    assert [(h["name"], h["type"], h.get("invert", False)) for h in headers] == [
        ("CF-Connecting-IP", "Distinct", False),
        ("CF-Connecting-IP", "RegularExpression", False),
        ("CF-Connecting-IP", "RegularExpression", True),
    ]
    # The per-client rule excludes exactly the shared bucket's addresses.
    assert headers[2]["value"] == assistant_match["value"]
    # A pattern that drifts from the pinned one is untested.
    assert headers[1]["value"] == _CLIENT_IP_PATTERN, "client identity regex drifted"
    deny = {
        r["name"]
        for r in _one(docs, "SecurityPolicy")["spec"]["authorization"]["rules"]
    }
    assert deny == {"deny-same-zone-workers", "deny-cross-zone-workers"}


def test_admin_port_is_never_exposed() -> None:
    docs = _render(_ROUTE_ON)
    service = _one(docs, "Service")
    assert [p["targetPort"] for p in service["spec"]["ports"]] == ["http"]
    container = _one(docs, "Deployment")["spec"]["template"]["spec"]["containers"][0]
    ports = {p["name"]: p["containerPort"] for p in container["ports"]}
    for probe in ("startupProbe", "readinessProbe", "livenessProbe"):
        assert container[probe]["httpGet"]["port"] == "admin"
    policy = next(
        d
        for d in docs
        if d["kind"] == "NetworkPolicy" and d["metadata"]["name"].endswith("-ingress")
    )
    (rule,) = policy["spec"]["ingress"]
    assert [p["port"] for p in rule["ports"]] == [ports["http"]]


def test_ingress_is_admitted_only_from_the_envoy_gateway() -> None:
    docs = _render()
    policy = next(
        d
        for d in docs
        if d["kind"] == "NetworkPolicy" and d["metadata"]["name"].endswith("-ingress")
    )
    assert policy["spec"]["podSelector"] == {}
    (rule,) = policy["spec"]["ingress"]
    (peer,) = rule["from"]
    assert peer["namespaceSelector"]["matchLabels"] == {
        "kubernetes.io/metadata.name": "envoy-gateway-system"
    }
    assert peer["podSelector"]["matchLabels"] == {
        "gateway.envoyproxy.io/owning-gateway-name": "cloudflare-ingress",
        "gateway.envoyproxy.io/owning-gateway-namespace": "envoy-gateway-system",
    }


def test_egress_policy_refuses_to_render_without_a_resolver() -> None:
    with pytest.raises(RuntimeError, match="dnsServiceCidrs"):
        _render(["networkPolicy.egress.enabled=true"])
    docs = _render(
        [
            "networkPolicy.egress.enabled=true",
            "networkPolicy.egress.dnsServiceCidrs[0]=10.0.0.10/32",
        ]
    )
    egress = next(
        d
        for d in docs
        if d["kind"] == "NetworkPolicy" and d["metadata"]["name"].endswith("-egress")
    )
    https = egress["spec"]["egress"][1]
    assert https["ports"] == [{"protocol": "TCP", "port": 443}]
    assert {"10.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"} <= set(
        https["to"][0]["ipBlock"]["except"]
    )


def test_pod_runs_restricted_without_an_api_token() -> None:
    docs = _render()
    ns = _one(docs, "Namespace")
    assert (
        ns["metadata"]["labels"]["pod-security.kubernetes.io/enforce"] == "restricted"
    )
    pod = _one(docs, "Deployment")["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532
    container = pod["containers"][0]
    sc = container["securityContext"]
    assert sc["readOnlyRootFilesystem"] is True
    assert sc["allowPrivilegeEscalation"] is False
    assert sc["capabilities"]["drop"] == ["ALL"]
    resources = container["resources"]
    assert resources["requests"]["memory"] == resources["limits"]["memory"]
    assert "cpu" not in resources["limits"]


def test_image_deploys_by_digest_when_stamped() -> None:
    digest = "sha256:" + "a" * 64
    container = _one(_render([f"image.digest={digest}"]), "Deployment")["spec"][
        "template"
    ]["spec"]["containers"][0]
    assert (
        container["image"]
        == f"ghcr.io/jomcgi/homelab/projects/scotland-connector@{digest}"
    )


def test_factory_hpa_owns_replicas_with_a_floor_of_two() -> None:
    # The factory copy serves the connector, with the values its Application
    # layers. Its public route is factory/resources/route.yaml.
    docs = _render(values=[_DEPLOY_VALUES, _FACTORY_VALUES])
    hpa = _one(docs, "HorizontalPodAutoscaler")
    assert hpa["spec"]["minReplicas"] >= 2
    assert (
        hpa["spec"]["scaleTargetRef"]["name"]
        == _one(docs, "Deployment")["metadata"]["name"]
    )
    assert _one(docs, "Deployment")["spec"]["replicas"] == 2
    assert _one(docs, "PodDisruptionBudget")["spec"]["maxUnavailable"] == 1
    assert "HTTPRoute" not in {d["kind"] for d in docs}


def test_forecast_manifest_is_selected_only_by_factory_values() -> None:
    for values, bucket, manifest, hikes_manifest, hills in (
        ([_DEPLOY_VALUES], "", "", "", "false"),
        (
            [_DEPLOY_VALUES, _FACTORY_VALUES],
            "factory-public",
            "stars-forecast/latest.json",
            "hikes/latest.json",
            "true",
        ),
    ):
        deployment = _one(_render(values=values), "Deployment")
        container = deployment["spec"]["template"]["spec"]["containers"][0]
        env = {item["name"]: item.get("value") for item in container["env"]}
        assert env["STARS_FORECAST_BUCKET"] == bucket
        assert env["STARS_FORECAST_MANIFEST_KEY"] == manifest
        assert env["STARS_BUCKET"] == "stars"
        assert env["STARS_WALKS_KEY"] == "walks.json"
        assert env["HIKES_MANIFEST_BUCKET"] == bucket
        assert env["HIKES_MANIFEST_KEY"] == hikes_manifest
        # The hikes manifest names the hill index.
        assert env["HILLS_ENABLED"] == hills
        assert env["STARS_AURORA_KEY"] == "aurora.json"


def test_hub_copy_runs_no_pods_and_claims_no_route() -> None:
    # HOME-540 scaled the hub copy to zero. The jomcgi-site Worker answers its
    # old URLs with a 308 to scotland-mcp.jomcgi.dev.
    docs = _render()
    assert _one(docs, "Deployment")["spec"]["replicas"] == 0
    kinds = {d["kind"] for d in docs}
    for kind in (
        "HorizontalPodAutoscaler",
        "HTTPRoute",
        "BackendTrafficPolicy",
        "SecurityPolicy",
    ):
        assert kind not in kinds


def test_hub_only_values_leave_the_factory_render_unchanged(tmp_path: Path) -> None:
    # Rebuild the values as they were before HOME-540: the factory render from
    # them must be the same bytes as the render from the current values.
    hub = yaml.safe_load(_DEPLOY_VALUES.read_text())
    factory = yaml.safe_load(_FACTORY_VALUES.read_text())
    assert hub.pop("replicas") == 0
    assert hub.pop("autoscaling") == {"enabled": False}
    assert hub["route"]["enabled"] is False
    hub["route"]["enabled"] = True
    assert factory.pop("replicas") == 2
    assert factory.pop("autoscaling") == {"enabled": True}
    before = [tmp_path / "deploy.yaml", tmp_path / "factory.yaml"]
    before[0].write_text(yaml.safe_dump(hub))
    before[1].write_text(yaml.safe_dump(factory))
    assert _template(values=before) == _template(
        values=[_DEPLOY_VALUES, _FACTORY_VALUES]
    )


def test_rate_limit_rules_cannot_mix_units() -> None:
    # Envoy Gateway 1.8.3 drops the route's whole local rate limit, silently,
    # when its rules use different units; the template must refuse that.
    with pytest.raises(RuntimeError, match="must equal route.rateLimit.unit"):
        _render(["route.enabled=true", "route.assistantBucket.unit=Second"])


def test_factory_routes_preserve_the_exercised_gateway_policies():
    resources = _CHART_DIR.parent / "factory" / "resources"
    docs = list(yaml.safe_load_all((resources / "route.yaml").read_text()))
    reference = _render(["route.enabled=true"])
    # The public route replaces gateway OIDC with the hub's origin policy.
    policy = _one(docs, "SecurityPolicy")
    assert policy["metadata"]["namespace"] == "edge"
    assert policy["spec"] == _one(reference, "SecurityPolicy")["spec"]
    tunnel = yaml.safe_load_all(
        (
            _CHART_DIR.parents[1]
            / "home-cluster/platform/edge-tunnel/resources/route.yaml"
        ).read_text()
    )
    # The file holds one route per 16 hostnames (the HTTPRoute limit).
    assert "scotland-mcp.jomcgi.dev" in {
        host for doc in tunnel if doc for host in doc["spec"]["hostnames"]
    }
    assert (
        _one(docs, "BackendTrafficPolicy")["spec"]
        == _one(reference, "BackendTrafficPolicy")["spec"]
    )
    route = _one(docs, "HTTPRoute")
    assert route["metadata"]["namespace"] == "edge"
    assert route["spec"]["hostnames"] == ["scotland-mcp.jomcgi.dev"]
    assert _rules(route) == [("PathPrefix", "/v1", None), ("Exact", "/mcp", None)]
    for rule in route["spec"]["rules"]:
        (backend,) = rule["backendRefs"]
        assert (backend["namespace"], backend["name"], backend["port"]) == (
            "scotland-connector",
            "scotland-connector",
            80,
        )


def test_warning_collection_requires_opt_in() -> None:
    for docs in (
        _render(
            ["config.r2Endpoint=https://example.invalid"], [_CHART_DIR / "values.yaml"]
        ),
        _render(values=[_DEPLOY_VALUES]),
    ):
        assert all(
            doc["kind"] not in {"CronJob", "CiliumNetworkPolicy", "ConfigMap"}
            for doc in docs
        )


def _warnings_job(docs: list[dict[str, Any]]) -> dict[str, Any]:
    (job,) = [d for d in docs if d["kind"] == "CronJob"]
    return job


@pytest.mark.parametrize(
    "docs",
    [
        pytest.param(lambda: _render(["warningsProducer.enabled=true"]), id="chart"),
        pytest.param(
            lambda: _render(values=[_DEPLOY_VALUES, _FACTORY_VALUES]), id="factory"
        ),
    ],
)
def test_warning_producer_publishes_to_its_garage_claim(docs) -> None:
    docs = docs()
    job = _warnings_job(docs)
    pod = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    (container,) = pod["containers"]
    assert container["command"] == ["/usr/local/bin/warnings-producer"]
    assert container["args"] == ["--collect", "--publish"]
    env = {e["name"]: e for e in container["env"]}
    assert env["WARNINGS_KEY"]["value"] == "warnings.json"
    secret = "scotland-connector-warnings-s3"
    for key in (
        "AWS_ENDPOINT_URL",
        "AWS_REGION",
        "AWS_ACCESS_KEY_ID",
        "AWS_SECRET_ACCESS_KEY",
        "BUCKET",
    ):
        assert env[key]["valueFrom"]["secretKeyRef"] == {"name": secret, "key": key}
    policy = _one(docs, "CiliumNetworkPolicy")
    labels = job["spec"]["jobTemplate"]["spec"]["template"]["metadata"]["labels"]
    assert policy["spec"]["endpointSelector"]["matchLabels"] == {
        "app.kubernetes.io/component": "warnings-producer"
    }
    # Garage's ingress policy admits port 3900 only from labelled clients.
    assert labels == {
        "app.kubernetes.io/component": "warnings-producer",
        "factory.jomcgi.dev/garage-client": "true",
    }
    assert policy["spec"]["egress"] == [
        {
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
                    "rules": {"dns": [{"matchName": "www.metoffice.gov.uk"}]},
                }
            ],
        },
        {
            "toFQDNs": [{"matchName": "www.metoffice.gov.uk"}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        },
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
        },
    ]
    # The factory library's claim shape: garage-init grants only a claim whose
    # name is the SHA-256 of "<namespace>/<secret>".
    claim = _one(docs, "ConfigMap")
    namespace = job["metadata"]["namespace"]
    digest = hashlib.sha256(f"{namespace}/{secret}".encode()).hexdigest()
    assert claim["metadata"]["name"] == f"garage-claim-{digest}"
    assert claim["metadata"]["namespace"] == "garage"
    assert claim["data"] == {
        "namespace": namespace,
        "secretName": secret,
        "bucket": "weather-warnings",
        "access": "write",
    }
    key = [d for d in docs if d["kind"] == "Secret" and d["metadata"]["name"] == secret]
    assert len(key) == 1 and "data" not in key[0]
    role = [d for d in docs if d["kind"] == "Role" and d["metadata"]["name"] == secret]
    assert role[0]["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [secret],
            "verbs": ["get", "update"],
        }
    ]


@pytest.mark.parametrize(
    ("docs", "schedule"),
    [
        pytest.param(
            lambda: _render(["warningsProducer.enabled=true"]),
            "*/2 * * * *",
            id="chart",
        ),
        pytest.param(
            lambda: _render(values=[_DEPLOY_VALUES, _FACTORY_VALUES]),
            "* * * * *",
            id="factory",
        ),
    ],
)
def test_warnings_job_stays_inside_the_five_minute_limit(docs, schedule) -> None:
    """The reader calls a region unknown when its check is five minutes old."""
    cron = _warnings_job(docs())["spec"]
    job = cron["jobTemplate"]["spec"]
    assert cron["schedule"] == schedule
    # A second run could publish an older check over a newer one.
    assert cron["concurrencyPolicy"] == "Forbid"
    assert cron["startingDeadlineSeconds"] == 30
    # The next scheduled run is fresher than a retry of this one.
    assert job["backoffLimit"] == 0
    assert job["template"]["spec"]["restartPolicy"] == "Never"
    # The producer stops itself after 75 seconds and then logs why. A shorter
    # deadline here would remove the pod before it can.
    assert job["activeDeadlineSeconds"] == 90
    # An operator reads that log from the last failed Job.
    assert cron["failedJobsHistoryLimit"] == 1


def test_warnings_bucket_override() -> None:
    def env(overrides: list[str]) -> dict[str, Any]:
        deployment = _one(_render(overrides), "Deployment")
        container = deployment["spec"]["template"]["spec"]["containers"][0]
        return {item["name"]: item.get("value") for item in container["env"]}

    assert "STARS_WARNINGS_BUCKET" not in env([])
    assert (
        env(["config.warningsBucket=factory-public"])["STARS_WARNINGS_BUCKET"]
        == "factory-public"
    )


def test_roadworks_consumer_flag():
    # Deployed values turn the reader on (HOME-1123); the flag still rolls back.
    for overrides, expected in (
        ([], "true"),
        (["config.roadworksEnabled=false"], "false"),
    ):
        deployment = _one(_render(overrides), "Deployment")
        container = deployment["spec"]["template"]["spec"]["containers"][0]
        env = {item["name"]: item.get("value") for item in container["env"]}
        assert env["ROADWORKS_ENABLED"] == expected
        assert env["ROADWORKS_KEY"] == "roadworks.json"
        assert "ROADWORKS_BUCKET" not in env
    # HOME-1123: the factory copy reads the Hikes roadworks snapshot.
    deployment = _one(_render(values=[_DEPLOY_VALUES, _FACTORY_VALUES]), "Deployment")
    container = deployment["spec"]["template"]["spec"]["containers"][0]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["ROADWORKS_ENABLED"] == "true"
    assert env["ROADWORKS_BUCKET"] == "factory-public"
    assert env["ROADWORKS_KEY"] == "roadworks/latest.json"


def test_optional_snapshot_buckets_render_only_when_set():
    deployment = _one(
        _render(
            [
                "config.roadworksBucket=factory-public",
                "config.summitsBucket=factory-public",
            ]
        ),
        "Deployment",
    )
    container = deployment["spec"]["template"]["spec"]["containers"][0]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["ROADWORKS_BUCKET"] == "factory-public"
    assert env["UKV_SUMMITS_BUCKET"] == "factory-public"
    # The other stars reads keep STARS_BUCKET.
    assert env["STARS_BUCKET"] == "stars"
