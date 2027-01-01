"""Check what each runbook page says against the alert that links to it.

The alerts' promtool fixtures supply the series, so a new alert needs no case
here.
"""

import json
import os
from pathlib import Path
import runpy
import subprocess

import pytest
import yaml

HERE = Path(__file__).absolute().parent
RULES = HERE.parents[1] / "prometheus/resources/rules"
APP = runpy.run_path(str(HERE / "runbooks/server.py"))
COMPARE = {"lt": "<", "le": "<=", "ge": ">=", "gt": ">"}
UNKNOWN, PASS, FAIL = range(3)
# These alerts also fire when their data is missing. Unknown is right then.
FIRES_WITHOUT_DATA = {
    "CloudflareCredentialRefused",
    "FactoryHealthStale",
    "FactoryHealthUnhealthy",
}


def state(alert, labels):
    """The result of server.check, as one PromQL number."""
    book = APP["BOOKS"][alert]
    check = APP["bind"](book["check"], {key: [value] for key, value in labels.items()})
    good = f"({check}) {COMPARE[book['condition']]} {book['limit']}"
    rows, passed = (f"(count({expr}) or vector(0))" for expr in (check, good))
    return f"(({rows} > bool 0) + ({rows} > bool {passed}))"


@pytest.mark.parametrize(
    ("values", "result"),
    [([], "Unknown"), (["0", "1"], "Passed"), (["1", "2"], "Failed")],
)
def test_server_shows_the_result(values, result, monkeypatch):
    # state() repeats this decision in PromQL.
    rows = [{"metric": {}, "value": [0, value]} for value in values]
    monkeypatch.setitem(APP["check"].__globals__, "query", lambda expr: rows)
    assert APP["check"]({"condition": "le", "limit": 1}, "")[0] == result


def promtool(tmp_path, suite):
    file = tmp_path / "suite.yml"
    file.write_text(json.dumps(suite))
    run = subprocess.run(
        [os.environ["PROMTOOL"], "test", "rules", file],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    assert run.returncode == 0, run.stdout


def condition_holds(rule, labels):
    """A PromQL query with a result while the rule's condition is true."""
    keys = [key for key in labels if key not in rule["labels"]]
    alert = "vector(1)"
    for key in keys:
        alert = f'label_replace({alert}, "{key}", {json.dumps(labels[key])}, "", "")'
    return f"(({rule['expr']}) and on ({', '.join(keys)}) {alert})"


def disagreement(rule, labels):
    """A PromQL query with a result only if the page contradicts the alert."""
    wrong = f"== {PASS}" if rule["alert"] in FIRES_WITHOUT_DATA else f"!= {FAIL}"
    expr = f"{state(rule['alert'], labels)} {wrong}"
    if "keep_firing_for" in rule:
        # The alert outlasts its condition. The page shows the condition.
        expr += f" and on () {condition_holds(rule, labels)}"
    return f"# {rule['alert']} {labels}\n{expr}"


@pytest.mark.parametrize(
    "fixture", sorted(RULES.rglob("*_test.yml")), ids=lambda file: file.stem
)
def test_page_fails_while_its_alert_fires(fixture, tmp_path):
    # BaseLoader leaves dates and durations as text for promtool.
    suite = yaml.load(fixture.read_text(), yaml.BaseLoader)
    files = [fixture.parent / file for file in suite["rule_files"]]
    suite["rule_files"] = [str(file) for file in files]
    rules = {
        rule["alert"]: rule
        for file in files
        for group in yaml.safe_load(file.read_text())["groups"]
        for rule in group["rules"]
        if "alert" in rule
    }
    for test in suite["tests"]:
        test["promql_expr_test"] = [
            {
                "expr": disagreement(rules[case["alertname"]], alert["exp_labels"]),
                "eval_time": case["eval_time"],
            }
            for case in test.pop("alert_rule_test", [])
            for alert in case["exp_alerts"]
        ]
    promtool(tmp_path, suite)


def test_no_page_passes_without_samples(tmp_path):
    # The rules are loaded because a recording rule can turn no samples into 0.
    cases = [
        {"expr": f"# {alert}\n{state(alert, {})} == {PASS}", "eval_time": "5m"}
        for alert in APP["BOOKS"]
    ]
    rules = [str(f) for f in RULES.rglob("*.yml") if not f.stem.endswith("_test")]
    tests = [{"interval": "1m", "promql_expr_test": cases}]
    promtool(tmp_path, {"rule_files": rules, "tests": tests})


KSM = 'job="kube-state-metrics"'
RESTARTS = "kube_pod_container_status_restarts_total"
LAST_STATE = "kube_pod_container_status_last_terminated"
WEB, SIDECAR = (
    f'namespace="demo",pod="web-1",container="{name}"' for name in ("web", "sidecar")
)
ROOT_DISK = 'node:root_filesystem_usage:ratio{node="a"}'
DRIVE = {"node": "a", "device": "nvme0n1"}
DRIVE_LABELS = 'job="drive-health",node="a",device="nvme0n1"'
DRIVE_WEAR = f"drive_wear_ratio{{{DRIVE_LABELS}}}"
DRIVE_ERRORS = f"drive_media_errors_total{{{DRIVE_LABELS}}}"
DRIVE_HOT = f'drive_warning{{{DRIVE_LABELS},warning="temperature"}}'
OTEL = 'job="otel-collector",exporter="otlp/test"'
OTEL_FAILED = f"otelcol_exporter_send_failed_spans{{{OTEL}}}"
OTEL_SENT = f"otelcol_exporter_sent_spans{{{OTEL}}}"
EGRESS_IP = "factory_egress_ip_observed_timestamp_seconds"
POD_INFO = f'kube_pod_info{{{KSM},namespace="demo",pod="ok"}}'
HEALER_POLL = 'argocd_healer_last_poll_seconds{job="sync-healer"}'
CERT_READY = "cert_manager_certificate_ready"
CERT_RENEWAL = "cert_manager_certificate_renewal_timestamp_seconds"
TLS, CA = (f'{{{KSM},namespace="edge",name="{name}"}}' for name in ("tls", "ca"))
ITEM_READY = f'onepassword_item_ready{{{KSM},namespace="demo",name="a"}}'
FAILED_PODS = f'kube_pod_status_phase{{{KSM},phase="Failed",pod="a",namespace="%s"}}'
RESUMES = 'ate_actor_lifecycle_operation_duration_seconds_count{job="ate-api-server",ate_actor_operation_name="resume",ate_template_atespace="demo"'


@pytest.mark.parametrize(
    ("alert", "labels", "series", "expected"),
    [
        # A counter that no longer grows is a recovery. No counter is not.
        ("OtelExportFailing", {}, {OTEL_FAILED: "5x10"}, PASS),
        ("OtelExportFailing", {}, {OTEL_SENT: "0+9x10"}, PASS),
        ("OtelExportFailing", {}, {OTEL_FAILED: "0+1x10"}, FAIL),
        ("OtelExportFailing", {}, {OTEL_FAILED: "5x3 stale"}, UNKNOWN),
        # The rules fire above the threshold, so the page passes at it.
        ("NodeDiskCritical", {"node": "a"}, {ROOT_DISK: "0.779x10"}, PASS),
        ("NodeDiskCritical", {"node": "a"}, {ROOT_DISK: "0.78x10"}, PASS),
        ("NodeDiskCritical", {"node": "a"}, {ROOT_DISK: "0.781x10"}, FAIL),
        ("NodeDiskFilling", {"node": "a"}, {ROOT_DISK: "0.72x10"}, PASS),
        ("NodeDiskFilling", {"node": "a"}, {ROOT_DISK: "0.721x10"}, FAIL),
        ("NodeDiskMetricsMissing", {"node": "a"}, {ROOT_DISK: "0.5x10"}, PASS),
        ("NodeDriveWorn", DRIVE, {DRIVE_WEAR: "0.79x10"}, PASS),
        ("NodeDriveHealthMissing", {"node": "a"}, {DRIVE_WEAR: "0.79x10"}, PASS),
        # A hot drive is not a failing one.
        ("NodeDriveFailing", DRIVE, {DRIVE_ERRORS: "0x10", DRIVE_HOT: "1x10"}, PASS),
        # Another pod's crash loop is not this pod's.
        *(
            (
                "PodCrashLooping",
                {"namespace": "demo", "pod": pod, "container": "app"},
                {
                    POD_INFO: "1x10",
                    'kube_pod_container_status_waiting_reason{namespace="demo",pod="bad",container="app",reason="CrashLoopBackOff"}': "1x10",
                },
                expected,
            )
            for pod, expected in (("ok", PASS), ("bad", FAIL))
        ),
        # A kill counts for an hour, and only for its own container.
        *(
            (
                "ContainerOOMKilled",
                {"namespace": "demo", "container": container},
                {
                    f"{RESTARTS}{{{KSM},{WEB}}}": "3x70",
                    f"{RESTARTS}{{{KSM},{SIDECAR}}}": "3x70",
                    f'{LAST_STATE}_reason{{{KSM},{WEB},reason="OOMKilled"}}': "1x70",
                    f"{LAST_STATE}_timestamp{{{KSM},{WEB}}}": killed,
                    f'{LAST_STATE}_reason{{{KSM},{SIDECAR},reason="Error"}}': "1x70",
                    f"{LAST_STATE}_timestamp{{{KSM},{SIDECAR}}}": killed,
                },
                expected,
            )
            for container, killed, expected in (
                ("web", "-2999x70", FAIL),
                ("web", "-3000x70", PASS),
                ("sidecar", "0x70", PASS),
            )
        ),
        # The pod of a Job has a final state.
        *(
            (
                "ContainerOOMKilled",
                {"namespace": "demo", "container": "web"},
                {
                    f"{RESTARTS}{{{KSM},{WEB}}}": "0x70",
                    f'kube_pod_container_status_terminated_reason{{{KSM},{WEB},reason="{reason}"}}': "1x70",
                    f'kube_pod_completion_time{{{KSM},namespace="demo",pod="web-1"}}': "0x70",
                },
                expected,
            )
            for reason, expected in (("OOMKilled", FAIL), ("Completed", PASS))
        ),
        # A container at its own limit says nothing about the node.
        (
            "NodeOutOfMemory",
            {"node": "a"},
            {
                f'container_oom_events_total{{job="kubelet-cadvisor",id="{cgroup}",node="a"}}': values
                for cgroup, values in (("/", "0x10"), ("/kubepods.slice/a", "0+1x10"))
            },
            PASS,
        ),
        # Healthy series, for pages that cannot take zero from missing data.
        (
            "AlertDirectDeliveryFailing",
            {},
            {
                'alertmanager_notifications_failed_total{job="alertmanager",integration="discord"}': "1x20"
            },
            PASS,
        ),
        (
            "NodeDiskPressure",
            {"node": "a"},
            {
                f'kube_node_status_condition{{{KSM},condition="DiskPressure",status="true",node="a"}}': "0x10"
            },
            PASS,
        ),
        (
            "CNPGReplicaMissing",
            {"namespace": "factory", "cluster": "temporal-db"},
            {
                f'{metric}{{job="cnpg",namespace="factory",cluster="temporal-db",pod="temporal-db-1"}}': value
                for metric, value in (
                    ("cnpg_pg_wal_senders_streaming", "1x10"),
                    ("cnpg_pg_replication_in_recovery", "0x10"),
                )
            },
            PASS,
        ),
        # A replica that never streamed has no series of a stream.
        *(
            (
                "CNPGStaleReplicaPromoted",
                {"namespace": "db", "pod": "demo-1"},
                {
                    'pod:cnpg_replica_started:timestamp_seconds{namespace="db",cluster="demo",pod="demo-1"}': "100x10",
                    f'pod:cnpg_streaming_replica_started:timestamp_seconds{{namespace="{namespace}",cluster="demo",pod="demo-1"}}': streamed,
                },
                expected,
            )
            for namespace, streamed, expected in (
                ("db", "100x10", PASS),
                ("db", "99x10", FAIL),
                ("other", "100x10", FAIL),
            )
        ),
        (
            "SandboxActorsNotStarting",
            {"ate_template_atespace": "demo"},
            {f"{RESUMES}}}": "1x20"},
            PASS,
        ),
        # One start that succeeds ends the outage.
        *(
            (
                "SandboxActorsNotStarting",
                {"ate_template_atespace": "demo"},
                {
                    f'{RESUMES},error_type="Internal"}}': "0+1x20",
                    f"{RESUMES}}}": started,
                },
                expected,
            )
            for started, expected in (("1x20", FAIL), ("1x5 2x15", PASS))
        ),
        # Another certificate's failure is not this certificate's.
        (
            "CertificateNotReady",
            {"namespace": "edge", "name": "tls"},
            {f"{CERT_READY}{TLS}": "1x10", f"{CERT_READY}{CA}": "0x10"},
            PASS,
        ),
        (
            "CertificateNotRenewed",
            {"namespace": "edge", "name": "tls"},
            {f"{CERT_RENEWAL}{TLS}": "7200x10", f"{CERT_RENEWAL}{CA}": "-90000x10"},
            PASS,
        ),
        ("OnePasswordSyncFailing", {}, {ITEM_READY: "1x10"}, PASS),
        # The rule fires above 100 pods. Another namespace's pile does not count.
        *(
            (
                "FailedPodsPilingUp",
                {"namespace": "demo"},
                {FAILED_PODS % "demo": count, FAILED_PODS % "other": "500x10"},
                expected,
            )
            for count, expected in (("100x10", PASS), ("101x10", FAIL))
        ),
        # A policy without a refusal has no series, so its pass needs a scrape.
        *(
            (
                "EdgeSignInRefused",
                {"policy": "a"},
                {
                    'up{job="edge-proxy",pod="edge-a"}': up,
                    f'policy:edge_sign_in_refused_since_seconds{{policy="{policy}"}}': since,
                },
                expected,
            )
            for up, policy, since, expected in (
                ("1x10", "b", "300x10", PASS),
                ("0x10", "b", "300x10", UNKNOWN),
                ("1x10", "a", "301x10", PASS),
                ("1x10", "a", "300x10", FAIL),
            )
        ),
        (
            "EdgeKeyReadsFailing",
            {},
            {
                'envoy_http_jwt_authn_jwks_fetch_failed{job="edge-proxy",pod="edge-a"}': "7x10"
            },
            PASS,
        ),
        (
            "BosunHistoryPassMissing",
            {},
            {"job:discord_backfill_successes:increase1d": "1x10"},
            PASS,
        ),
        # Without the responder, the rule says zero and the page is unknown.
        (
            "ClusterOperatorBlind",
            {},
            {
                "cluster_operator_blind": "0x10",
                "factory_v2_cluster_incident_last_success_timestamp_seconds": "0+60x10",
            },
            PASS,
        ),
        ("ClusterOperatorBlind", {}, {"cluster_operator_blind": "0x10"}, UNKNOWN),
        ("PodsUnschedulable", {}, {POD_INFO: "1x10"}, PASS),
        ("CPURequestsBlockScheduling", {}, {POD_INFO: "1x10"}, PASS),
        ("ArgoCDHealFailed", {"name": "app"}, {HEALER_POLL: "0+60x10"}, PASS),
        ("ArgoCDHealerCovering", {"name": "app"}, {HEALER_POLL: "0+60x10"}, PASS),
    ],
)
def test_page_state(alert, labels, series, expected, tmp_path):
    promtool(tmp_path, case(series, "10m", alert, labels, expected))


@pytest.mark.parametrize(("minute", "expected"), [(59, FAIL), (61, PASS)])
def test_egress_page_ignores_an_address_last_seen_an_hour_ago(
    minute, expected, tmp_path
):
    # Failed reads leave the old address on the exporter, so a scrape of it
    # does not mean that Cloudflare still sees it.
    series = {
        f'{EGRESS_IP}{{ip="192.0.2.1"}}': "0x70",
        f'{EGRESS_IP}{{ip="192.0.2.2"}}': "_x58 3480+60x12",
    }
    alert = "FactoryEgressIPChanged"
    promtool(tmp_path, case(series, f"{minute}m", alert, {}, expected))


def case(series, time, alert, labels, expected):
    test = {
        "interval": "1m",
        "input_series": [{"series": s, "values": v} for s, v in series.items()],
        "promql_expr_test": [
            {
                "expr": state(alert, labels),
                "eval_time": time,
                "exp_samples": [{"labels": "{}", "value": expected}],
            }
        ],
    }
    return {"tests": [test]}
