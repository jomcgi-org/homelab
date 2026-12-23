from datetime import datetime
import os
from pathlib import Path
import re
import shutil
import subprocess

import pytest
import yaml


def render(*args):
    return list(yaml.safe_load_all(subprocess.check_output(args, text=True)))


def deployment(docs, name):
    return next(
        doc
        for doc in docs
        if doc["kind"] == "Deployment" and doc["metadata"]["name"] == name
    )


def sync_wave(doc):
    return int(
        doc["metadata"].get("annotations", {}).get("argocd.argoproj.io/sync-wave", 0)
    )


def alertmanager_config(docs):
    pod = deployment(docs, "alertmanager")["spec"]["template"]["spec"]
    config = next(
        vol["configMap"]["name"] for vol in pod["volumes"] if vol["name"] == "config"
    )
    cm = next(
        doc
        for doc in docs
        if doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == config
    )
    return yaml.safe_load(cm["data"]["alertmanager.yml"])


def receivers(config, alertname):
    # Alertmanager takes the first route that matches, and looks further only
    # after a route with continue. No match gives the default receiver.
    found = []
    for route in config["route"]["routes"]:
        (matcher,) = route["matchers"]
        regex, value = re.fullmatch(r'alertname=(~?)"(.+)"', matcher).groups()
        if re.fullmatch(value if regex else re.escape(value), alertname):
            found.append(route.get("receiver", config["route"]["receiver"]))
            if not route.get("continue"):
                break
    return found or [config["route"]["receiver"]]


def test_receiver_cutover(tmp_path):
    # Kustomize's load restriction requires real files inside the base and overlay.
    source = Path(__file__).absolute().parent
    base = shutil.copytree(source.parent / "resources", tmp_path / "resources")
    stack = shutil.copytree(source, tmp_path / "stack")
    chart = base / "alert-relay/chart"
    app = yaml.safe_load((chart.parent / "deploy/application.yaml").read_text())
    assert app["metadata"]["name"] == "prometheus"
    assert {s.get("chart") or s["path"] for s in app["spec"]["sources"]} == {
        "alert-relay",
        "projects/home-cluster/platform/prometheus/stack",
    }
    kustomize = os.environ["KUSTOMIZE_BIN"]
    assert not any(
        doc["kind"] == "ConfigMap"
        and doc["metadata"]["name"].startswith("alertmanager-config-")
        for doc in render(kustomize, "build", base)
    )
    desired = render(kustomize, "build", stack)
    # ATE already admits hostPath for its node agent (nodes/pod-security.yaml).
    for name in ("ate-exporter", "drive-exporter"):
        exporter = next(
            doc
            for doc in desired
            if doc["kind"] == "DaemonSet" and doc["metadata"]["name"] == name
        )
        assert exporter["metadata"]["namespace"] == "ate-system"
        volumes = exporter["spec"]["template"]["spec"]["volumes"]
        script = next(v["configMap"]["name"] for v in volumes if "configMap" in v)
        assert any(
            doc["kind"] == "ConfigMap"
            and doc["metadata"]["namespace"] == "ate-system"
            and doc["metadata"]["name"] == script
            for doc in desired
        )
    config = alertmanager_config(desired)
    assert config["route"]["receiver"] == "relay"
    assert {
        "matchers": ['alertname="AlertNotificationsFailing"'],
        "receiver": "discord",
    } in config["route"]["routes"]
    # Each path carries the alert for a failure of the other one.
    for alertname, receiver in (
        ("AlertRelayDown", "discord"),
        ("AlertNotificationsFailing", "discord"),
        ("AlertDirectDeliveryFailing", "relay"),
    ):
        assert receivers(config, alertname) == [receiver], alertname
    # These alerts report one event, so a resolved message says nothing.
    for alertname in ("CNPGStaleReplicaPromoted", "NodeRestarted"):
        assert receivers(config, alertname) == ["relay-no-resolved"], alertname
    assert {
        "matchers": ['alertname=~"FactoryGuardedPush(ProbeFailed|CleanupOverdue)"'],
        "receiver": "delivery-owner",
        "continue": True,
        "group_wait": "0s",
    } in config["route"]["routes"]
    probe_routes = [
        route
        for route in config["route"]["routes"]
        if route.get("matchers")
        == ['alertname=~"FactoryGuardedPush(ProbeFailed|CleanupOverdue)"']
    ]
    assert [route["receiver"] for route in probe_routes] == ["delivery-owner", "relay"]
    assert probe_routes[1]["group_wait"] == "0s"
    owner = next(r for r in config["receivers"] if r["name"] == "delivery-owner")
    assert (
        owner["discord_configs"][0]["webhook_url_file"]
        == "/etc/alertmanager/delivery-owner/webhook-url"
    )
    pod = deployment(desired, "alertmanager")["spec"]["template"]["spec"]
    container = next(c for c in pod["containers"] if c["name"] == "alertmanager")
    mount = next(
        m
        for m in container["volumeMounts"]
        if m["mountPath"] == "/etc/alertmanager/delivery-owner"
    )
    secret = next(v["secret"] for v in pod["volumes"] if v["name"] == mount["name"])
    assert secret["secretName"] == "alertmanager-discord"
    assert {"key": "delivery-owner-webhook-url", "path": "webhook-url"} in secret[
        "items"
    ]
    discord = next(r for r in config["receivers"] if r["name"] == "discord")
    assert set(discord) == {"name", "discord_configs"}
    (destination,) = discord["discord_configs"]
    assert destination["webhook_url_file"] == "/etc/alertmanager/discord/webhook-url"
    assert {r["name"] for r in config["receivers"] if "webhook_configs" in r} == {
        "relay",
        "relay-no-resolved",
    }
    assert_inhibitions_and_quota_route(config)
    relay = deployment(
        render(
            os.environ["HELM_BIN"],
            "template",
            "alert-relay",
            chart,
            "--set",
            "image.digest=sha256:" + "a" * 64,
        ),
        "alert-relay",
    )
    # The kubelet writes the keys in this order, so the last key that exists
    # gives the file. The direct path has a webhook of its own to survive the
    # loss of the relay's, and must also work before it has one.
    for workload, keys, optional in (
        (relay, ["webhook-url"], None),
        (
            deployment(desired, "alertmanager"),
            ["webhook-url", "direct-webhook-url"],
            True,
        ),
    ):
        volumes = workload["spec"]["template"]["spec"]["volumes"]
        webhook = next(v["secret"] for v in volumes if v["name"] == "discord")
        assert webhook["items"] == [{"key": k, "path": "webhook-url"} for k in keys]
        assert webhook.get("optional") is optional
    assert relay["spec"]["template"]["spec"]["containers"][0]["readinessProbe"]
    assert sync_wave(relay) < sync_wave(deployment(desired, "alertmanager"))


def test_alert_links_open_grafana_explore(tmp_path):
    source = Path(__file__).absolute().parent
    base = shutil.copytree(source.parent / "resources", tmp_path / "resources")
    docs = render(os.environ["KUSTOMIZE_BIN"], "build", base)
    prometheus = next(
        doc
        for doc in docs
        if doc["kind"] == "StatefulSet" and doc["metadata"]["name"] == "prometheus"
    )
    pod = prometheus["spec"]["template"]["spec"]
    args = pod["containers"][0]["args"]
    assert "--web.external-url=https://factory-grafana.jomcgi.dev/explore" in args
    assert "--web.route-prefix=/" in args


def assert_inhibitions_and_quota_route(config):
    assert config["route"]["receiver"] == "relay"
    # ArgoCDAppStuck keeps the default route: it pages unless the healer
    # covers that app.
    assert not any(
        "ArgoCDAppStuck" in matcher
        for route in config["route"]["routes"]
        for matcher in route["matchers"]
    )
    (silent,) = [r for r in config["receivers"] if r["name"] == "silent"]
    assert silent == {"name": "silent"}
    assert [
        route["receiver"]
        for route in config["route"]["routes"]
        if route["matchers"] == ['alertname="ArgoCDHealerCovering"']
    ] == ["silent"]
    assert config["inhibit_rules"] == [
        {
            "source_matchers": ['alertname="FactoryCodexQuotaExhausted"'],
            "target_matchers": ['alertname="FactoryCodexQuotaLow"'],
            "equal": ["grant"],
        },
        {
            "source_matchers": ['alertname="FactoryCodexGrantNotReady"'],
            "target_matchers": ['alertname=~"FactoryCodexQuota(Low|Exhausted)"'],
            "equal": ["grant"],
        },
        {
            "source_matchers": ['alertname="NodeNotReady"'],
            "target_matchers": ['alertname=~"Node(Memory|PID)Pressure"'],
            "equal": ["node"],
        },
        {
            "source_matchers": ['alertname="NodeNotReady"'],
            "target_matchers": ['alertname="ScrapeTargetDown"'],
        },
        {
            "source_matchers": ['alertname="NodeDiskPressure"'],
            "target_matchers": ['alertname=~"NodeDisk(Critical|Filling)"'],
            "equal": ["node"],
        },
        {
            "source_matchers": ['alertname="NodeDiskCritical"'],
            "target_matchers": ['alertname="NodeDiskFilling"'],
            "equal": ["node"],
        },
        {
            "source_matchers": ['alertname="AteFilesystemCritical"'],
            "target_matchers": ['alertname="AteFilesystemFilling"'],
            "equal": ["node", "mount"],
        },
        {
            "source_matchers": ['alertname="NodeDriveFailing"'],
            "target_matchers": ['alertname="NodeDriveWorn"'],
            "equal": ["node", "device"],
        },
        {
            "source_matchers": ['alertname="ArgoCDHealerCovering"'],
            "target_matchers": ['alertname="ArgoCDAppStuck"'],
            "equal": ["name"],
        },
        {
            "source_matchers": ['alertname="CertificateNotReady"'],
            "target_matchers": ['alertname="CertificateNotRenewed"'],
            "equal": ["namespace", "name"],
        },
    ]
    # These states last for days. They send once per notification log
    # retention, not every 12 h.
    for alerts in ("FactoryCodexQuota(Low|Exhausted)", "NodeDrive(Worn|Failing)"):
        (route,) = [
            route
            for route in config["route"]["routes"]
            if route["matchers"] == [f'alertname=~"{alerts}"']
        ]
        assert route["repeat_interval"] == "120h"


RULES = Path(__file__).absolute().parent.parent / "resources/rules"


def test_snapshot_gauges():
    config = yaml.safe_load(
        (RULES.parent / "kube-state-metrics-argocd.yaml").read_text()
    )
    snapshot = {
        "apiVersion": "k3s.cattle.io/v1",
        "kind": "ETCDSnapshotFile",
        "metadata": {"name": "snapshot-1"},
        "status": {
            "creationTime": "2026-01-01T00:00:00Z",
            "size": "1048576",
            "readyToUse": True,
        },
    }
    resource = next(
        resource
        for resource in config["spec"]["resources"]
        if resource["groupVersionKind"]
        == {"group": "k3s.cattle.io", "version": "v1", "kind": snapshot["kind"]}
    )

    def value_at(path):
        value = snapshot
        for key in path:
            value = value[key]
        return value

    assert {
        label: value_at(path) for label, path in resource["labelsFromPath"].items()
    } == {"name": "snapshot-1", "ready": True}
    samples = {}
    for metric in resource["metrics"]:
        assert metric["each"]["type"] == "Gauge"
        value = value_at(metric["each"]["gauge"]["path"])
        samples[f"{resource['metricNamePrefix']}_{metric['name']}"] = (
            datetime.fromisoformat(value).timestamp()
            if value.endswith("Z")
            else float(value)
        )
    assert samples == {
        "k3s_etcd_snapshot_creation_timestamp_seconds": 1767225600,
        "k3s_etcd_snapshot_size_bytes": 1048576,
    }


def rule_files():
    # <group>.yml holds the rules; <group>_test.yml holds its promtool tests.
    files = sorted(
        file for file in RULES.rglob("*.yml") if not file.name.endswith("_test.yml")
    )
    assert files, f"{RULES} has no rule files"
    return files


def alert_rules():
    alerts = [
        rule
        for file in rule_files()
        for group in yaml.safe_load(file.read_text())["groups"]
        for rule in group["rules"]
        if "alert" in rule
    ]
    assert alerts, f"{RULES} has no alert rules"
    return alerts


def test_prometheus_loads_every_rule_file(tmp_path):
    source = Path(__file__).absolute().parent
    base = shutil.copytree(source.parent / "resources", tmp_path / "resources")
    for directory in {file.parent for file in rule_files()}:
        component = yaml.safe_load((directory / "kustomization.yaml").read_text())
        (generator,) = component["configMapGenerator"]
        assert generator["files"] == [
            file.name for file in rule_files() if file.parent == directory
        ]
    docs = render(os.environ["KUSTOMIZE_BIN"], "build", base)
    prometheus = next(
        doc
        for doc in docs
        if doc["kind"] == "StatefulSet" and doc["metadata"]["name"] == "prometheus"
    )
    pod = prometheus["spec"]["template"]["spec"]
    (container,) = pod["containers"]

    def mounted(path):
        # The data of the ConfigMap that the container mounts at this path.
        (mount,) = [m for m in container["volumeMounts"] if m["mountPath"] == path]
        (volume,) = [v for v in pod["volumes"] if v["name"] == mount["name"]]
        (config,) = [
            doc
            for doc in docs
            if doc["kind"] == "ConfigMap"
            and doc["metadata"]["namespace"] == "prometheus"
            and doc["metadata"]["name"] == volume["configMap"]["name"]
        ]
        return config["data"]

    assert "--config.file=/etc/prometheus/prometheus.yml" in container["args"]
    config = yaml.safe_load(mounted("/etc/prometheus")["prometheus.yml"])
    (healer,) = [
        job for job in config["scrape_configs"] if job["job_name"] == "sync-healer"
    ]
    assert healer["static_configs"] == [{"targets": ["sync-healer.argocd:9091"]}]
    (pattern,) = config["rule_files"]
    directory, _, glob = pattern.rpartition("/")
    assert glob == "*.yml"
    assert mounted(directory) == {file.name: file.read_text() for file in rule_files()}


def test_alertmanager_waits_for_the_alerts_that_hold_others_back():
    def args(name):
        docs = yaml.safe_load_all((RULES.parent / f"{name}.yaml").read_text())
        (workload,) = [d for d in docs if d["kind"] in ("Deployment", "StatefulSet")]
        return workload["spec"]["template"]["spec"]["containers"][0]["args"]

    def seconds(duration):
        number, unit = re.fullmatch(r"(\d+)([smh])", duration).groups()
        return int(number) * {"s": 1, "m": 60, "h": 3600}[unit]

    flag = "--dispatch.start-delay="
    (delay,) = [a for a in args("alertmanager") if a.startswith(flag)]
    # Prometheus sends a firing alert again at the first evaluation after its
    # resend delay, which is 1 minute by default.
    assert not [a for a in args("prometheus") if "resend-delay" in a]
    longest = seconds(delay.removeprefix(flag)) - 60

    stack = Path(__file__).absolute().parent
    config = yaml.safe_load((stack / "alertmanager.yml").read_text())
    sources = {
        re.fullmatch(r'alertname="(\w+)"', rule["source_matchers"][0])[1]
        for rule in config["inhibit_rules"]
    }
    prometheus = yaml.safe_load((RULES.parent / "prometheus.yml").read_text())
    interval = prometheus["global"]["evaluation_interval"]
    for file in rule_files():
        (group,) = yaml.safe_load(file.read_text())["groups"]
        if here := sources & {rule.get("alert") for rule in group["rules"]}:
            assert seconds(group.get("interval", interval)) <= longest, here
            sources -= here
    assert not sources


def test_one_group_in_each_rule_file():
    # Two PRs that change different groups then change different files.
    for file in rule_files():
        groups = yaml.safe_load(file.read_text())["groups"]
        assert [group["name"] for group in groups] == [file.stem], (
            f"{file.name} must hold one group named {file.stem}"
        )


# The scrape alerts leave out these jobs. The alert named here covers a target
# that fails or is gone, so one failure sends one message.
OWN_SCRAPE_ALERT = {
    "alertmanager": "AlertmanagerScrapeDown",
    "drive-health": "NodeDriveHealthMissing",
    "egress-scan": "EgressScanScrapeDown",
    "factory-artifacts": "FactoryV2ArtifactsDown",
    "factory-artifacts-intsec": "FactoryV2ArtifactsIntsecDown",
    "factory-discord-bridge": "BosunDiscordBridgeMissing",
    "factory-health": "FactoryHealthStale",
    "factory-v2-worker": "FactoryV2WorkerDown",
    "garage": "GarageNodeDown",
    # A stopped healer no longer holds this alert back.
    "sync-healer": "ArgoCDAppStuck",
    "temporal-server": "FactoryV2TemporalDown",
}


def test_every_scrape_job_has_an_alert():
    config = yaml.safe_load((RULES.parent / "prometheus.yml").read_text())
    jobs = {job["job_name"] for job in config["scrape_configs"]}
    # A static target always has an up series. Discovery can find no target.
    discovered = {
        job["job_name"]
        for job in config["scrape_configs"]
        if "static_configs" not in job
    }
    rules = yaml.safe_load((RULES / "home-cluster/scrape.yml").read_text())
    exprs = {
        rule.get("alert", rule.get("record")): rule["expr"]
        for rule in rules["groups"][0]["rules"]
    }
    (pattern,) = re.findall(
        r'up\{job!~"([^"]+)"\}', exprs["instance:scrape_down_since_seconds"]
    )
    left_out = set(pattern.split("|"))
    required = set(re.findall(r'up\{job="([^"]+)"\}', exprs["ScrapeJobMissing"]))
    assert left_out == set(OWN_SCRAPE_ALERT)
    assert set(OWN_SCRAPE_ALERT.values()) <= {rule["alert"] for rule in alert_rules()}
    # A name that is no longer a job would hide nothing, or alert forever.
    assert left_out <= jobs
    assert discovered - left_out <= required <= jobs - left_out


def scraped(job, labels):
    """Whether the metric filters of a scrape job keep a series."""
    for rule in job.get("metric_relabel_configs", []):
        if (action := rule.get("action", "replace")) in ("keep", "drop"):
            value = ";".join(labels.get(name, "") for name in rule["source_labels"])
            if bool(re.fullmatch(rule["regex"], value)) != (action == "keep"):
                return False
    return True


def test_rules_read_series_that_the_scrape_keeps():
    # A rule on a series that its scrape job drops never fires, and nothing
    # else shows that.
    config = yaml.safe_load((RULES.parent / "prometheus.yml").read_text())
    jobs = {job["job_name"]: job for job in config["scrape_configs"]}
    exprs = [
        rule["expr"]
        for file in rule_files()
        for group in yaml.safe_load(file.read_text())["groups"]
        for rule in group["rules"]
    ]
    read = [
        {"__name__": metric, **dict(re.findall(r'(\w+)="([^"]*)"', selector))}
        for expr in exprs
        for metric, selector in re.findall(r"(\w+)\{([^}]*)\}", expr)
        # Prometheus writes `up` itself, after the filters.
        if metric != "up"
    ]
    checked = [labels for labels in read if labels.get("job") in jobs]
    assert checked
    for labels in checked:
        assert scraped(jobs[labels["job"]], labels), f"the scrape drops {labels}"
    # The filters drop the counter of a container, and a metric not in the list.
    for labels in (
        {"__name__": "container_oom_events_total", "id": "/kubepods.slice/a"},
        {"__name__": "container_memory_rss", "id": "/"},
    ):
        assert not scraped(jobs["kubelet-cadvisor"], labels)


def test_every_database_has_a_primary_alert():
    config = yaml.safe_load((RULES.parent / "prometheus.yml").read_text())
    (job,) = [job for job in config["scrape_configs"] if job["job_name"] == "cnpg"]
    (discovery,) = job["kubernetes_sd_configs"]
    (rule,) = [rule for rule in alert_rules() if rule["alert"] == "CNPGPrimaryMissing"]
    named = re.findall(r'namespace="([^"]+)",cluster="[^"]+"', rule["expr"])
    assert sorted(named) == sorted(discovery["namespaces"]["names"])


def test_alert_runbook_coverage():
    cluster = RULES.parents[3]
    books = cluster / "platform/grafana/resources/runbooks"
    generators = yaml.safe_load((books.parent / "kustomization.yaml").read_text())[
        "configMapGenerator"
    ]
    mounted = next(item["files"] for item in generators if item["name"] == "runbooks")
    readme = (cluster / "README.md").read_text().split("### Alerts\n", 1)[1]
    rows = readme.split("#### Alert issues", 1)[0].splitlines()
    for rule in alert_rules():
        name = rule["alert"]
        url = f"https://factory-runbooks.jomcgi.dev/{name}"
        assert (books / f"{name}.json").is_file(), f"{name} needs a runbook"
        assert any(row.startswith(f"| [{name}]({url}) |") for row in rows), (
            f"{name} needs a README row"
        )
        assert f"runbooks/{name}.json" in mounted, f"{name} needs to be mounted"
        assert rule["annotations"]["runbook"] == url


def test_alert_annotations():
    for rule in alert_rules():
        assert_alert_annotations(rule)


def test_alert_labels_are_identity():
    # A label whose value changes while the incident lasts (a count, a start
    # time, a Job name) makes each change a new alert and a new message.
    for rule in alert_rules():
        assert_identity_labels(rule)


def assert_identity_labels(rule):
    assert "count_values" not in rule["expr"], (
        f"{rule['alert']} turns a value into a label; put it in an annotation"
    )
    for key, value in rule.get("labels", {}).items():
        assert "{{" not in str(value), (
            f"{rule['alert']} label {key} is a template; put it in an annotation"
        )


def test_count_label_fails():
    rule = {
        "alert": "Example",
        "expr": 'count_values by (pod) ("timeouts", errors_total > 0)',
    }
    with pytest.raises(AssertionError, match="Example turns a value into a label"):
        assert_identity_labels(rule)


def assert_alert_annotations(rule):
    for key in ("summary", "action", "graph", "threshold", "runbook"):
        assert rule.get("annotations", {}).get(key, "").strip(), (
            f"{rule['alert']} needs a non-empty {key} annotation"
        )


def test_alert_without_action_fails():
    rule = {
        "alert": "Example",
        "annotations": {
            "summary": "Usage is 95% (threshold 90%)",
            "graph": "usage_percent",
            "threshold": "90",
            "runbook": "https://example.org/runbook",
        },
    }
    with pytest.raises(AssertionError, match="Example needs a non-empty action"):
        assert_alert_annotations(rule)


def test_cron_jobs_left_out_have_their_own_alert():
    exprs = {rule["alert"]: rule["expr"] for rule in alert_rules()}
    (names,) = re.findall(r'cronjob!~"([^"]+)"', exprs["CronJobNotSucceeding"])
    covered = re.findall(
        r'kube_cronjob_status_last_successful_time\{[^}]*cronjob=~?"([^"]+)"',
        "\n".join(exprs.values()),
    )
    for name in names.split("|"):
        assert any(re.fullmatch(pattern, name) for pattern in covered), name


def test_collector_scrape_path():
    base = Path(__file__).resolve().parent.parent / "resources"
    jobs = yaml.safe_load((base / "prometheus.yml").read_text())["scrape_configs"]
    job = next(job for job in jobs if job["job_name"] == "otel-collector")
    (discovery,) = job["kubernetes_sd_configs"]
    assert discovery["namespaces"]["names"] == ["otel-collector"]
    collector = {"app.kubernetes.io/instance": "otel-collector"}
    assert discovery["selectors"] == [
        {"role": "pod", "label": "app.kubernetes.io/instance=otel-collector"}
    ]
    assert job["relabel_configs"][0] == {
        "source_labels": [
            "__meta_kubernetes_pod_container_port_name",
            "__meta_kubernetes_pod_phase",
        ],
        "regex": "telemetry;Running",
        "action": "keep",
    }
    prometheus = {"app.kubernetes.io/name": "prometheus"}
    namespace_label = "k8s:io.kubernetes.pod.namespace"
    collectors = {namespace_label: "otel-collector", **collector}
    port = [{"ports": [{"port": "8888", "protocol": "TCP"}]}]

    def policy(file, name):
        policies = yaml.safe_load_all((base / file).read_text())
        return next(p for p in policies if p["metadata"]["name"] == name)

    source = policy("network-policy.yaml", "prometheus")
    assert source["metadata"]["namespace"] == "prometheus"
    assert source["spec"]["endpointSelector"] == {"matchLabels": prometheus}
    assert {"toEndpoints": [{"matchLabels": collectors}], "toPorts": port} in source[
        "spec"
    ]["egress"]
    target = policy("scrape-ingress.yaml", "prometheus-collector-telemetry")
    assert target["spec"]["endpointSelector"] == {"matchLabels": collectors}
    assert target["spec"]["ingress"] == [
        {
            "fromEndpoints": [
                {"matchLabels": {namespace_label: "prometheus", **prometheus}}
            ],
            "toPorts": port,
        }
    ]


def test_drive_exporter_scrape():
    base = Path(__file__).resolve().parent.parent / "resources"
    jobs = yaml.safe_load((base / "prometheus.yml").read_text())["scrape_configs"]
    job = next(job for job in jobs if job["job_name"] == "drive-health")
    exporter = yaml.safe_load((base / "drive-exporter.yaml").read_text())
    namespace = exporter["metadata"]["namespace"]
    pod = exporter["spec"]["template"]
    name = {
        "app.kubernetes.io/name": pod["metadata"]["labels"]["app.kubernetes.io/name"]
    }
    (container,) = pod["spec"]["containers"]
    (port,) = container["ports"]

    (discovery,) = job["kubernetes_sd_configs"]
    assert discovery == {"role": "pod", "namespaces": {"names": [namespace]}}
    keep, node = job["relabel_configs"]
    assert keep == {
        "source_labels": [
            "__meta_kubernetes_pod_label_app_kubernetes_io_name",
            "__meta_kubernetes_pod_container_port_name",
        ],
        "regex": f"{name['app.kubernetes.io/name']};{port['name']}",
        "action": "keep",
    }
    # The alerts name the node, and the exporter does not know it.
    assert node == {
        "source_labels": ["__meta_kubernetes_pod_node_name"],
        "target_label": "node",
    }

    policies = {
        (policy["metadata"].get("namespace"), policy["metadata"]["name"]): policy[
            "spec"
        ]
        for policy in yaml.safe_load_all((base / "network-policy.yaml").read_text())
    }
    namespace_label = "k8s:io.kubernetes.pod.namespace"
    ports = [{"ports": [{"port": str(port["containerPort"]), "protocol": "TCP"}]}]
    assert any(
        {"matchLabels": {namespace_label: namespace, **name}} in rule["toEndpoints"]
        and rule["toPorts"] == ports
        for rule in policies["prometheus", "prometheus"]["egress"]
        if "toEndpoints" in rule
    )
    prometheus = {namespace_label: "prometheus", "app.kubernetes.io/name": "prometheus"}
    assert policies[namespace, "drive-exporter"] == {
        "endpointSelector": {"matchLabels": name},
        "ingress": [{"fromEndpoints": [{"matchLabels": prometheus}], "toPorts": ports}],
    }


def test_edge_proxy_scrape():
    base = Path(__file__).resolve().parent.parent / "resources"
    jobs = yaml.safe_load((base / "prometheus.yml").read_text())["scrape_configs"]
    job = next(job for job in jobs if job["job_name"] == "edge-proxy")
    gateway = "gateway.envoyproxy.io/owning-gateway-name"
    (discovery,) = job["kubernetes_sd_configs"]
    assert discovery["namespaces"]["names"] == ["edge"]
    assert discovery["selectors"] == [{"role": "pod", "label": f"{gateway}=edge"}]
    assert job["metrics_path"] == "/stats/prometheus"
    port_filter, phase_filter, *labels = job["relabel_configs"]
    assert port_filter["source_labels"] == [
        "__meta_kubernetes_pod_container_port_number"
    ]
    assert (port_filter["regex"], port_filter["action"]) == ("19001", "keep")
    assert phase_filter["source_labels"] == ["__meta_kubernetes_pod_phase"]
    assert (phase_filter["regex"], phase_filter["action"]) == ("Running", "keep")
    assert {
        "source_labels": ["__meta_kubernetes_pod_name"],
        "target_label": "pod",
    } in labels

    # A proxy exports about 10,000 series. The rules read only two kinds.
    answers = "envoy_cluster_upstream_rq_xx"
    policy = "securitypolicy/edge/edge-authentik-oidc"
    for metric, cluster, kept in (
        ("envoy_http_jwt_authn_jwks_fetch_failed", "", True),
        (answers, f"{policy}/oidc/0", True),
        (answers, f"{policy}/jwt/0", False),
        (answers, "httproute/edge/tunnel/rule/0", False),
        ("envoy_http_downstream_rq_xx", "", False),
    ):
        labels = {"__name__": metric, "envoy_cluster_name": cluster}
        assert scraped(job, labels) is kept, labels

    policies = {
        policy["metadata"]["name"]: policy["spec"]
        for file in ("network-policy.yaml", "scrape-ingress.yaml")
        for policy in yaml.safe_load_all((base / file).read_text())
    }
    namespace = "k8s:io.kubernetes.pod.namespace"
    proxies = {"matchLabels": {namespace: "edge", gateway: "edge"}}
    prometheus = {
        "matchLabels": {
            namespace: "prometheus",
            "app.kubernetes.io/name": "prometheus",
        }
    }
    port = [{"ports": [{"port": "19001", "protocol": "TCP"}]}]
    assert {"toEndpoints": [proxies], "toPorts": port} in policies["prometheus"][
        "egress"
    ]
    target = policies["prometheus-scrape-edge-proxy"]
    assert target["endpointSelector"] == proxies
    assert target["ingress"] == [{"fromEndpoints": [prometheus], "toPorts": port}]


def test_prometheus_healer_poll_and_scrape_paths():
    path = Path(__file__).resolve().parent.parent / "resources" / "network-policy.yaml"
    policy = next(
        p
        for p in yaml.safe_load_all(path.read_text())
        if p["metadata"]["name"] == "prometheus"
    )
    healer = {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "argocd",
            "app": "sync-healer",
        }
    }
    for direction, peers, port in (
        ("ingress", "fromEndpoints", "9090"),
        ("egress", "toEndpoints", "9091"),
    ):
        assert any(
            healer in rule.get(peers, [])
            and rule.get("toPorts") == [{"ports": [{"port": port, "protocol": "TCP"}]}]
            for rule in policy["spec"][direction]
        ), direction


def test_factory_v2_scrape_paths():
    base = Path(__file__).resolve().parent.parent / "resources"
    jobs = {
        job["job_name"]: job
        for job in yaml.safe_load((base / "prometheus.yml").read_text())[
            "scrape_configs"
        ]
    }
    netpol = next(
        p
        for p in yaml.safe_load_all((base / "network-policy.yaml").read_text())
        if p["metadata"]["name"] == "prometheus"
    )
    ingress_policies = {
        p["metadata"]["name"]: p
        for p in yaml.safe_load_all((base / "scrape-ingress.yaml").read_text())
        if p
    }
    namespace_label = "k8s:io.kubernetes.pod.namespace"
    prometheus_peer = {
        "matchLabels": {
            namespace_label: "prometheus",
            "app.kubernetes.io/name": "prometheus",
        }
    }
    port_9090 = [{"ports": [{"port": "9090", "protocol": "TCP"}]}]
    expected = [
        ("factory-artifacts", "10s"),
        ("factory-artifacts-intsec", "10s"),
        ("factory-v2-worker", "10s"),
        ("temporal-server", None),
        ("factory-run", None),
    ]
    for name, interval in expected:
        job = jobs[name]
        assert job.get("scrape_interval") == interval, name
        (discovery,) = job["kubernetes_sd_configs"]
        assert discovery["role"] == "pod"
        assert discovery["namespaces"]["names"] == ["factory"]
        assert discovery["selectors"] == [
            {"role": "pod", "label": f"app.kubernetes.io/name={name}"}
        ]
        assert {
            "source_labels": ["__meta_kubernetes_pod_container_port_number"],
            "regex": "9090",
            "action": "keep",
        } in job["relabel_configs"]
        target_selector = {
            "matchLabels": {
                namespace_label: "factory",
                "app.kubernetes.io/name": name,
            }
        }
        assert any(
            target_selector in rule.get("toEndpoints", [])
            and rule.get("toPorts") == port_9090
            for rule in netpol["spec"]["egress"]
        ), name
        if name == "factory-run":
            # The factory chart admits Prometheus in factory-run's own policy.
            continue
        ingress = ingress_policies[f"prometheus-scrape-{name}"]
        assert ingress["spec"]["endpointSelector"] == target_selector
        assert ingress["spec"]["ingress"] == [
            {"fromEndpoints": [prometheus_peer], "toPorts": port_9090}
        ]
