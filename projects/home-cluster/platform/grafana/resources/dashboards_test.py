"""Check that Grafana can load each dashboard and that no panel invents a value."""

from collections import Counter
import json
import os
from pathlib import Path
import re
import subprocess

import pytest
import yaml

HERE = Path(__file__).absolute().parent
DASHBOARDS = {
    file.name: json.loads(file.read_text())
    for file in sorted((HERE / "dashboards").glob("*.json"))
}
DURATIONS = {"__range": "1h", "__rate_interval": "2m", "window": "1h"}
# This panel maps -1 to the text "No targets".
WITHOUT_SAMPLES = {("egress-scanning.json", "Scrape status"): -1}


def queries(name):
    """Each query of a dashboard, with a value for each Grafana variable."""
    for panel in DASHBOARDS[name]["panels"]:
        for target in panel.get("targets", []):
            expr = re.sub(
                r"\$(\w+)", lambda m: DURATIONS.get(m[1], ".*"), target["expr"]
            )
            yield panel, expr


def query(name, title):
    (expr,) = [expr for panel, expr in queries(name) if panel["title"] == title]
    return expr


def promtool(tmp_path, command, content):
    file = tmp_path / "rules.yml"
    file.write_text(json.dumps(content))
    run = subprocess.run(
        [os.environ["PROMTOOL"], *command, file],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    assert run.returncode == 0, run.stdout


def evaluate(tmp_path, cases, series=None):
    """Compare each query with the samples that it must return after 10 minutes."""
    test = {
        "interval": "1m",
        "input_series": [
            {"series": key, "values": values} for key, values in (series or {}).items()
        ],
        "promql_expr_test": [
            {
                "expr": expr,
                "eval_time": "10m",
                "exp_samples": [
                    {"labels": labels, "value": value}
                    for labels, value in expected.items()
                ],
            }
            for expr, expected in cases
        ],
    }
    promtool(tmp_path, ["test", "rules"], {"tests": [test]})


def test_grafana_gets_every_dashboard():
    kustomization = yaml.safe_load((HERE / "kustomization.yaml").read_text())
    (files,) = [
        generator["files"]
        for generator in kustomization["configMapGenerator"]
        if generator["name"] == "grafana-dashboards"
    ]
    assert sorted(files) == [f"dashboards/{name}" for name in DASHBOARDS]
    uids = Counter(dashboard["uid"] for dashboard in DASHBOARDS.values())
    assert not [uid for uid, count in uids.items() if count > 1]


@pytest.mark.parametrize("name", DASHBOARDS)
def test_panels_are_addressable(name):
    panels = DASHBOARDS[name]["panels"]
    ids = Counter(panel["id"] for panel in panels)
    assert not [panel for panel, count in ids.items() if count > 1]
    cells = {}
    for panel in panels:
        refs = [target["refId"] for target in panel.get("targets", [])]
        assert len(refs) == len(set(refs)), panel["title"]
        grid = panel["gridPos"]
        assert grid["x"] + grid["w"] <= 24, panel["title"]
        for x in range(grid["x"], grid["x"] + grid["w"]):
            for y in range(grid["y"], grid["y"] + grid["h"]):
                first = cells.setdefault((x, y), panel["id"])
                assert first == panel["id"], f"{first} and {panel['id']} overlap"


def datasources(node):
    if isinstance(node, dict):
        if isinstance(node.get("datasource"), dict):
            yield node["datasource"]
        node = list(node.values())
    if isinstance(node, list):
        for child in node:
            yield from datasources(child)


@pytest.mark.parametrize("name", DASHBOARDS)
def test_panels_use_a_provisioned_datasource(name):
    provisioned = yaml.safe_load((HERE / "datasources.yaml").read_text())
    known = {(d["type"], d["uid"]) for d in provisioned["datasources"]}
    assert {(d["type"], d["uid"]) for d in datasources(DASHBOARDS[name])} <= known


def test_every_query_parses(tmp_path):
    rules = [
        {"record": f"query:{number}", "expr": f"# {name}, {panel['title']}\n{expr}"}
        for name in DASHBOARDS
        for number, (panel, expr) in enumerate(queries(name))
    ]
    groups = {"groups": [{"name": "dashboards", "rules": rules}]}
    promtool(tmp_path, ["check", "rules"], groups)


def test_no_query_returns_a_value_without_samples(tmp_path):
    cases = []
    for name in DASHBOARDS:
        for panel, expr in queries(name):
            value = WITHOUT_SAMPLES.get((name, panel["title"]))
            expected = {} if value is None else {"{}": value}
            cases.append((f"# {name}, {panel['title']}\n{expr}", expected))
    evaluate(tmp_path, cases)


STATS = [
    pytest.param(panel, id=f"{name}-{panel['title']}")
    for name, dashboard in DASHBOARDS.items()
    for panel in dashboard["panels"]
    if panel["type"] == "stat"
]


@pytest.mark.parametrize("panel", STATS)
def test_a_stat_without_a_value_does_not_look_good(panel):
    # Grafana takes the text and the colour of a missing value from the first
    # mapping for null, then from noValue and the base threshold.
    defaults = panel["fieldConfig"]["defaults"]
    # Without thresholds, Grafana shows green, and red from 80 up.
    shown = {
        "text": defaults.get("noValue", "No data"),
        "color": defaults["thresholds"]["steps"][0]["color"],
    }
    for mapping in defaults.get("mappings", []):
        if mapping["options"].get("match") in ("null", "null+nan"):
            shown |= mapping["options"]["result"]
            break
    assert not re.search(r"\d", shown["text"])
    assert shown["color"] != "green"


KSM = 'up{job="kube-state-metrics"}'
HUBBLE = [f'up{{job="hubble",node="{node}",pod="cilium-{node}"}}' for node in "abc"]
HUBBLE_UP = {target: "1x10" for target in HUBBLE}
NODES = {f'kube_node_info{{node="{node}"}}': "1x10" for node in "abc"}
DROPS = 'hubble_drop_total{node="a",reason="POLICY_DENIED"}'
LOST = 'hubble_lost_events_total{node="a"}'
ZERO, NOTHING = {"{}": 0}, {}


@pytest.mark.parametrize(
    "title",
    ["Policy drops/s", "Policy drops (24h)", "All drops/s", "Hubble lost events/s"],
)
@pytest.mark.parametrize(
    ("series", "expected"),
    [
        pytest.param({**HUBBLE_UP, DROPS: "7x10", LOST: "7x10"}, ZERO, id="flat"),
        # Hubble creates a counter at its first event.
        pytest.param(HUBBLE_UP, ZERO, id="no event yet"),
        pytest.param(
            {HUBBLE[0]: "_x9 1", DROPS: "_x9 7", LOST: "_x9 7"},
            NOTHING,
            id="new target",
        ),
        pytest.param({target: "0x10" for target in HUBBLE}, NOTHING, id="down"),
    ],
)
def test_drop_stats_show_zero_only_when_measured(title, series, expected, tmp_path):
    evaluate(tmp_path, [(query("cilium-drops.json", title), expected)], series)


@pytest.mark.parametrize(
    ("series", "expected"),
    [
        pytest.param(HUBBLE_UP, 1, id="all nodes"),
        pytest.param({**HUBBLE_UP, HUBBLE[2]: "0x10"}, 2 / 3, id="one node down"),
        pytest.param(dict.fromkeys(HUBBLE[:2], "1x10"), 2 / 3, id="one node missing"),
        pytest.param({**HUBBLE_UP, HUBBLE[2]: "_x9 1"}, 2 / 3, id="one scrape"),
        pytest.param(
            {
                **HUBBLE_UP,
                HUBBLE[2]: "1x7 stale",
                'up{job="hubble",node="c",pod="cilium-new"}': "_x7 1x3",
            },
            1,
            id="pod replaced",
        ),
    ],
)
def test_drop_coverage_counts_nodes(series, expected, tmp_path):
    expr = query("cilium-drops.json", "Nodes measured")
    evaluate(tmp_path, [(expr, {"{}": expected})], {**NODES, **series})


def instance(namespace, pod, recovery, receiver, streaming, senders, cluster="db"):
    labels = f'{{namespace="{namespace}",cluster="{cluster}",pod="{pod}"}}'
    values = {
        "cnpg_pg_replication_in_recovery": recovery,
        "cnpg_pg_replication_is_wal_receiver_up": receiver,
        "cnpg_pg_wal_senders_streaming": streaming,
        # Upstream counts every sender here, also one that still catches up.
        "cnpg_pg_replication_streaming_replicas": senders,
    }
    return {f"{metric}{labels}": f"{value}x10" for metric, value in values.items()}


@pytest.mark.parametrize(
    ("series", "streaming", "receivers_down"),
    [
        pytest.param(
            {**instance("a", "pg-1", 0, 0, 1, 2), **instance("a", "pg-2", 1, 1, 0, 0)},
            {'{cluster="db"}': 1},
            0,
            id="one of two senders catches up",
        ),
        pytest.param(
            {**instance("a", "pg-1", 0, 0, 0, 0), **instance("a", "pg-2", 1, 0, 0, 0)},
            {'{cluster="db"}': 0},
            1,
            id="receiver down",
        ),
        pytest.param(
            instance("a", "pg-1", 0, 0, 0, 0),
            {'{cluster="db"}': 0},
            0,
            id="one instance",
        ),
        # The other namespace has a pod with the same name in the other role.
        pytest.param(
            {
                **instance("a", "pg-1", 0, 0, 1, 1, cluster="db-a"),
                **instance("b", "pg-1", 1, 1, 3, 3, cluster="db-b"),
            },
            {'{cluster="db-a"}': 1},
            0,
            id="same pod name",
        ),
    ],
)
def test_replication_stats(series, streaming, receivers_down, tmp_path):
    cases = [
        (query("cnpg.json", "Streaming replicas"), streaming),
        (query("cnpg.json", "WAL receivers down"), {"{}": receivers_down}),
    ]
    evaluate(tmp_path, cases, series)


def test_time_series_match_the_whole_pod(tmp_path):
    # Two namespaces have a pod "pg-1". It is the primary in only one of them.
    primary = 'namespace="a",cluster="db-a",pod="pg-1"'
    replica = 'namespace="b",cluster="db-b",pod="pg-1"'
    other = 'namespace="c",pod="pg-1"'
    memory = (
        'container_memory_working_set_bytes{job="kubelet-resource",container="postgres"'
    )
    series = {
        f"cnpg_pg_replication_in_recovery{{{primary}}}": "0x10",
        f"cnpg_pg_replication_in_recovery{{{replica}}}": "1x10",
        f"{memory},{other}}}": "9x10",
    }
    for pod in (primary, replica):
        series |= {
            f"cnpg_collector_up{{{pod}}}": "1x10",
            f"cnpg_pg_stat_archiver_seconds_since_last_archival{{{pod}}}": "30x10",
            f"cnpg_pg_stat_database_xact_commit{{{pod}}}": "0+60x10",
            f"{memory},{pod.replace('cluster', 'unused')}}}": "5x10",
        }
    cases = {
        "Seconds since last WAL archived": {'{cluster="db-a"}': 30},
        "Commits": {'{cluster="db-a"}': 1},
        "Instance memory": {
            '{namespace="a",pod="pg-1"}': 5,
            '{namespace="b",pod="pg-1"}': 5,
        },
    }
    evaluate(
        tmp_path,
        [(query("cnpg.json", title), expected) for title, expected in cases.items()],
        series,
    )


WORKLOADS = {
    'kube_deployment_status_replicas_unavailable{deployment="a"}': "0x10",
    'kube_statefulset_replicas{statefulset="b"}': "2x10",
    'kube_statefulset_status_replicas_ready{statefulset="b"}': "2x10",
    'kube_daemonset_status_number_unavailable{daemonset="c"}': "0x10",
}
SHORT = {
    'kube_deployment_status_replicas_unavailable{deployment="d"}': "3x10",
    'kube_statefulset_replicas{statefulset="e"}': "2x10",
    'kube_statefulset_status_replicas_ready{statefulset="e"}': "1x10",
}
# One kind of workload is not measured.
PARTIAL = {key: value for key, value in WORKLOADS.items() if "deployment" not in key}
RUNNING = 'kube_pod_status_phase{namespace="pool",pod="a",phase="Running"}'
REJECTED = 'factory_broker_actor_jwt_rejections_total{reason="expired"}'
FOUND = 'factory_egress_scan_detector_findings_total{job="egress-scan",class="block"}'
BROKERS = ['up{job="factory-broker"}', 'up{job="factory-review-broker"}']
SCANNERS = ['up{job="egress-scan",pod="a"}', 'up{job="egress-scan",pod="b"}']


@pytest.mark.parametrize(
    ("name", "title", "series", "expected"),
    [
        ("cluster.json", "Workloads short of replicas", WORKLOADS, ZERO),
        ("cluster.json", "Workloads short of replicas", WORKLOADS | SHORT, {"{}": 2}),
        ("cluster.json", "Workloads short of replicas", PARTIAL, NOTHING),
        ("cluster.json", "Scrape targets down", {KSM: "1x10"}, ZERO),
        (
            "cluster.json",
            "Scrape targets down",
            {KSM: "0x10", HUBBLE[0]: "1x10"},
            {"{}": 1},
        ),
        ("factory-agents.json", "Worker pods running", {KSM: "1x10"}, ZERO),
        ("factory-agents.json", "Worker pods running", {KSM: "0x10"}, NOTHING),
        (
            "factory-agents.json",
            "Worker pods running",
            {KSM: "1x10", RUNNING: "1x10"},
            {'{namespace="pool"}': 1},
        ),
        (
            "factory-delivery.json",
            "Actor JWT rejections (range)",
            dict.fromkeys(BROKERS, "1x10"),
            ZERO,
        ),
        (
            "factory-delivery.json",
            "Actor JWT rejections (range)",
            {BROKERS[0]: "1x10", BROKERS[1]: "0x10"},
            NOTHING,
        ),
        (
            "factory-delivery.json",
            "Actor JWT rejections (range)",
            {REJECTED: "0+6x10"},
            {"{}": 60},
        ),
        (
            "egress-scanning.json",
            "Block findings in range",
            dict.fromkeys(SCANNERS, "1x10"),
            ZERO,
        ),
        (
            "egress-scanning.json",
            "Block findings in range",
            {SCANNERS[0]: "1x10", SCANNERS[1]: "0x10"},
            NOTHING,
        ),
        (
            "egress-scanning.json",
            "Block findings in range",
            {FOUND: "0+6x10"},
            {"{}": 60},
        ),
    ],
)
def test_stat_shows_what_was_measured(name, title, series, expected, tmp_path):
    evaluate(tmp_path, [(query(name, title), expected)], series)


def test_requests_include_native_sidecars(tmp_path):
    # kube-state-metrics gives no node label for the request of an init
    # container, and it marks only a native sidecar with restart_policy.
    series = {
        'kube_node_status_allocatable{node="a",resource="memory",unit="byte"}': "1000x10",
        'kube_node_status_allocatable{node="b",resource="memory",unit="byte"}': "1000x10",
    }
    for pod, node, phase in (
        ("main", "a", "Running"),
        ("new", "b", "Pending"),
        ("done", "a", "Succeeded"),
    ):
        name = f'namespace="apps",pod="{pod}"'
        request = f'{name},resource="memory",unit="byte"'
        init = "kube_pod_init_container"
        series |= {
            f'kube_pod_info{{{name},node="{node}"}}': "1x10",
            f'kube_pod_status_phase{{{name},phase="{phase}"}}': "1x10",
            f'kube_pod_container_resource_requests{{{request},container="app",node="{node}"}}': "100x10",
            f'{init}_resource_requests{{{request},container="proxy"}}': "40x10",
            f'{init}_info{{{name},container="proxy",restart_policy="Always"}}': "1x10",
            # It stops before the app starts, so its request is not on top.
            f'{init}_resource_requests{{{request},container="setup"}}': "90x10",
            f'{init}_info{{{name},container="setup"}}': "1x10",
        }
    by_node = {'{node="a"}': 0.14, '{node="b"}': 0.14}
    expected = {
        "Memory requested": {"{}": 0.14},
        "Memory free to schedule": {"{}": 1720},
        "Largest memory gap": {"{}": 860},
        "Memory requested by node": by_node,
        "Memory free to schedule by node": dict.fromkeys(by_node, 860),
    }
    cases = [(query("capacity.json", title), want) for title, want in expected.items()]
    (requested, *_) = [
        expr
        for panel, expr in queries("capacity.json")
        if panel["title"] == "Requests and use by namespace"
    ]
    cases.append((requested, {'{namespace="apps"}': 280}))
    evaluate(tmp_path, cases, series)


CALLS = 'factory_mandoline_calls_total{{role="coder",subcommand="find",outcome="{}"}}'


@pytest.mark.parametrize(
    ("calls", "expected"),
    [("7x10", NOTHING), ("0+3x10", {"{}": 0.75})],
    ids=["no calls", "calls"],
)
def test_a_share_needs_calls(calls, expected, tmp_path):
    good = "0+9x10" if expected else "7x10"
    series = {CALLS.format("ok"): good, CALLS.format("timeout"): calls}
    evaluate(
        tmp_path, [(query("mandoline.json", "Functional yield"), expected)], series
    )
