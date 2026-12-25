"""The weekly recommender stays inside its bounds and files nothing by default."""

from http.server import BaseHTTPRequestHandler, HTTPServer
import importlib.util
from itertools import count
import json
import os
from pathlib import Path
import subprocess
from threading import Thread
import time
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlsplit

import pytest
import yaml

CHART = Path(__file__).resolve().parent
SCRIPT = CHART / "files" / "recommender.py"
SPEC = importlib.util.spec_from_file_location("recommender", SCRIPT)
recommender = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(recommender)

MIB = recommender.MIB
SLOTS = recommender.SLOTS
MARGIN = 0.1
WORKLOAD = {
    "namespace": "trial",
    "container": "api",
    "min": "512Mi",
    "max": "2Gi",
    "source": "projects/trial/resources/api.yaml",
}


def usage(p99, request, slots=SLOTS, limits=(), oom_kills=(), pods=1, peak=None):
    return {
        "p99": [p99 * MIB],
        "peak": [(p99 if peak is None else peak) * MIB],
        "slots": [slots],
        "requests": [request * MIB] * pods,
        "limits": [limit * MIB for limit in limits],
        "oom_kills": list(oom_kills),
    }


@pytest.mark.parametrize(
    ("measured", "proposed", "action"),
    [
        # 1000Mi plus 10% rounds up to the next 32Mi step.
        (usage(1000, 768), 1120, "change"),
        (usage(700, 1536), 800, "change"),
        # The bounds win over the measured use.
        (usage(100, 1024), 512, "change"),
        (usage(4000, 1024), 2048, "change"),
        # So does a live limit that is lower than either bound.
        (usage(4000, 1024, limits=(1536, 1792)), 1536, "change"),
        (usage(100, 384, limits=(448,)), 448, "keep"),
        # 128Mi and 15 percent are limits, not targets: equal is no change.
        (usage(550, 480), 608, "keep"),
        (usage(550, 479), 608, "change"),
        # A large byte change below 15 percent, then a large share below 128Mi.
        (usage(1650, 2016), 1824, "keep"),
        (usage(550, 512), 608, "keep"),
        # A limit of 1G is 953.67Mi. The proposal stays below it.
        (usage(4000, 512, limits=(1e9 / MIB,)), 953, "change"),
    ],
)
def test_proposal_is_bounded_and_ignores_small_changes(measured, proposed, action):
    row = recommender.recommend(WORKLOAD, measured, MARGIN)
    assert (row["proposed_mib"], row["action"], row["holds"]) == (proposed, action, [])


@pytest.mark.parametrize(
    ("measured", "proposed", "action"),
    [
        # A 90-minute burst is under 1% of the week, so the percentile misses it.
        (usage(700, 1536, peak=900), 928, "change"),
        (usage(700, 1536, peak=1400), 1408, "keep"),
        # A peak above the request stops the shrink and asks for no increase.
        (usage(700, 1536, peak=3000), 1536, "keep"),
        # The request is above max, and max still covers the peak.
        (usage(700, 3072, peak=2048), 2048, "change"),
        (usage(1000, 768, peak=1400), 1120, "change"),
    ],
)
def test_a_smaller_request_still_covers_the_peak(measured, proposed, action):
    row = recommender.recommend(WORKLOAD, measured, MARGIN)
    assert (row["proposed_mib"], row["action"], row["holds"]) == (proposed, action, [])


def test_a_last_sample_at_the_edge_of_the_week_gives_a_report():
    # A slot looks back five minutes and still finds it. The raw range does not.
    row = recommender.recommend(WORKLOAD, {**usage(700, 1536), "peak": []}, MARGIN)
    assert row["peak_mib"] == 700


def test_fifteen_percent_is_a_limit_of_its_own():
    # From 2560Mi the 15 percent limit is 384Mi, far above 128Mi.
    wide = {**WORKLOAD, "max": "8Gi"}
    kept = recommender.recommend(wide, usage(2676, 2560), MARGIN)
    changed = recommender.recommend(wide, usage(2705, 2560), MARGIN)
    assert (kept["proposed_mib"], kept["action"]) == (2944, "keep")
    assert (changed["proposed_mib"], changed["action"]) == (2976, "change")


@pytest.mark.parametrize(
    ("measured", "reason"),
    [
        (usage(700, 1536, slots=0.89 * SLOTS), "samples cover 89% of seven days"),
        # A rollout in progress, then no running pod.
        (
            {**usage(700, 1536), "requests": [1536 * MIB, 1024 * MIB]},
            "running pods do not share one memory request",
        ),
        (
            usage(700, 1536, pods=0),
            "no memory request found on a running pod",
        ),
        (usage(700, 1536, oom_kills=(1,)), "an OOM kill can hide the real peak"),
        (usage(700, 3072, peak=2049), "max is below the peak"),
        # A check states what must hold, so an unknown coverage fails it.
        (usage(700, 1536, slots=float("nan")), "samples cover nan% of seven days"),
    ],
)
def test_weak_evidence_holds_the_change(measured, reason):
    row = recommender.recommend(WORKLOAD, measured, MARGIN)
    assert (row["action"], row["holds"]) == ("hold", [reason])


def test_an_oom_kill_does_not_hold_an_increase():
    measured = usage(1000, 768, oom_kills=(1,), pods=3)
    row = recommender.recommend(WORKLOAD, measured, MARGIN)
    assert (row["action"], row["holds"]) == ("change", [])


def test_queries_select_the_running_container(tmp_path):
    api = 'namespace="trial",container="api"'
    memory = f'container_memory_working_set_bytes{{job="kubelet-resource",{api}'
    state = f'job="kube-state-metrics",{api}'
    series = {
        # The new pod's burst lasts 31 slots, longer than 1% of the week.
        f'{memory},pod="old"}}': "100x1499 stale",
        f'{memory},pod="new"}}': "_x1399 40x586 900x30",
        # An idle replica must not hide the busy one.
        f'{memory},pod="idle"}}': "10x2016",
        # A 50-minute burst does not set a request. A scrape gap costs slots.
        'container_memory_working_set_bytes{job="kubelet-resource",namespace="trial",container="gappy",pod="g"}': "40x1000 _x500 40x505 900x9",
        # The same container name in another namespace, and a sidecar.
        'container_memory_working_set_bytes{job="kubelet-resource",namespace="other",container="api",pod="x"}': "5000x2016",
        'container_memory_working_set_bytes{job="kubelet-resource",namespace="trial",container="sidecar",pod="new"}': "5000x2016",
        f'kube_pod_container_resource_requests{{{state},resource="memory",pod="new"}}': "768x2016",
        f'kube_pod_container_resource_requests{{{state},resource="cpu",pod="new"}}': "2x2016",
        # A finished pod reserves nothing.
        f'kube_pod_container_resource_requests{{{state},resource="memory",pod="old"}}': "512x2016",
        f'kube_pod_container_resource_limits{{{state},resource="memory",pod="new"}}': "3072x2016",
        f'kube_pod_container_resource_limits{{{state},resource="memory",pod="old"}}': "1024x2016",
        'kube_pod_status_phase{job="kube-state-metrics",namespace="trial",pod="new",phase="Running"}': "1x2016",
        'kube_pod_status_phase{job="kube-state-metrics",namespace="trial",pod="old",phase="Running"}': "0x2016",
        # The kill was six days ago, on a pod that no longer exists.
        f'kube_pod_container_status_last_terminated_reason{{{state},pod="old",reason="OOMKilled"}}': "_x99 1x9 stale",
        f'kube_pod_container_status_last_terminated_timestamp{{{state},pod="old"}}': "_x99 29700x9 stale",
        # A recent exit for another reason is no OOM kill.
        'kube_pod_container_status_last_terminated_reason{job="kube-state-metrics",namespace="trial",container="gappy",pod="g",reason="Error"}': "1x2016",
        'kube_pod_container_status_last_terminated_timestamp{job="kube-state-metrics",namespace="trial",container="gappy",pod="g"}': "600000x2016",
    }
    expected = {
        "p99": [{"labels": "{}", "value": 900}],
        "peak": [{"labels": "{}", "value": 900}],
        "slots": [{"labels": "{}", "value": SLOTS}],
        "requests": [{"labels": '{pod="new"}', "value": 768}],
        "limits": [{"labels": '{pod="new"}', "value": 3072}],
        "oom_kills": [{"labels": "{}", "value": 29700}],
    }
    queries = recommender.usage_queries("trial", "api")
    gappy = recommender.usage_queries("trial", "gappy")
    absent = recommender.usage_queries("trial", "gone")
    assert set(queries) == set(expected)
    checks = [(queries[name], samples) for name, samples in expected.items()]
    checks += [
        (gappy["p99"], [{"labels": "{}", "value": 40}]),
        (gappy["peak"], [{"labels": "{}", "value": 900}]),
        (gappy["oom_kills"], []),
        (gappy["slots"], [{"labels": "{}", "value": SLOTS - 500}]),
    ]
    checks += [(expression, []) for expression in absent.values()]
    rules = {
        "evaluation_interval": "5m",
        "tests": [
            {
                "interval": "5m",
                "input_series": [
                    {"series": name, "values": values}
                    for name, values in series.items()
                ],
                "promql_expr_test": [
                    {"expr": expression, "eval_time": "7d", "exp_samples": samples}
                    for expression, samples in checks
                ],
            },
            # One scrape between two five-minute slots sees the peak and the kill,
            # and the next one sees another exit. promtool stops at 10,000 samples,
            # so this week has two minutes between scrapes.
            {
                "interval": "2m",
                "input_series": [
                    {"series": name, "values": values}
                    for name, values in {
                        f'{memory},pod="new"}}': "40x1000 900 40x4038",
                        f'kube_pod_container_status_last_terminated_reason{{{state},pod="new",reason="OOMKilled"}}': "_x1001 1 stale",
                        f'kube_pod_container_status_last_terminated_reason{{{state},pod="new",reason="Error"}}': "_x1002 1x4037",
                        f'kube_pod_container_status_last_terminated_timestamp{{{state},pod="new"}}': "_x1001 120060 120200x4037",
                    }.items()
                ],
                "promql_expr_test": [
                    {
                        "expr": queries[name],
                        "eval_time": "7d",
                        "exp_samples": [{"labels": "{}", "value": value}],
                    }
                    for name, value in (("peak", 900), ("oom_kills", 120200))
                ],
            },
            # A living pod still shows a kill that is almost eight days old.
            {
                "interval": "1h",
                "input_series": [
                    {
                        "series": f'kube_pod_container_status_last_terminated_reason{{{state},pod="new",reason="OOMKilled"}}',
                        "values": "1x192",
                    },
                    {
                        "series": f'kube_pod_container_status_last_terminated_timestamp{{{state},pod="new"}}',
                        "values": "3600x192",
                    },
                ],
                "promql_expr_test": [
                    {
                        "expr": queries["oom_kills"],
                        "eval_time": "8d",
                        "exp_samples": [],
                    }
                ],
            },
        ],
    }
    promtool(tmp_path, rules)


def promtool(tmp_path, rules):
    path = tmp_path / "queries_test.yml"
    path.write_text(json.dumps(rules))
    result = subprocess.run(
        [os.environ["PROMTOOL"], "test", "rules", str(path)],
        capture_output=True,
        text=True,
    )
    assert result.returncode == 0, result.stdout + result.stderr


COLUMNS = {"backlog": 1, "unstarted": 2, "started": 3, "completed": 4, "canceled": 5}


class Cluster:
    """Answers for the queries of one workload, and an itsaplan project."""

    def __init__(self, workload, measured, issues=()):
        self.answers = {
            query: [({"pod": str(i)}, value) for i, value in enumerate(measured[name])]
            for name, query in recommender.usage_queries(
                workload["namespace"], workload["container"]
            ).items()
        }
        self.project = {
            "columns": [{"id": i, "stateType": kind} for kind, i in COLUMNS.items()]
        }
        self.issues = list(issues)
        self.numbers = count(11)
        self.keys = set()
        self.tracker = []

    def reply(self, method, path, body, key):
        url = urlsplit(path)
        if url.path == "/api/v1/query":
            (query,) = parse_qs(url.query)["query"]
            rows = [
                {"metric": labels, "value": [0, str(value)]}
                for labels, value in self.answers[query]
            ]
            return {
                "status": "success",
                "data": {"resultType": "vector", "result": rows},
            }
        self.keys.add(key)
        self.tracker.append((method, url.path, body))
        if url.path == "/projects/HOME/issues/search":
            (text,) = parse_qs(url.query)["q"]
            limit = int(parse_qs(url.query).get("limit", [50])[0])
            return [issue for issue in self.issues if text in issue["title"]][:limit]
        if url.path == "/projects/HOME/issues":
            number = next(self.numbers)
            return {**body, "id": 3000 + number, "identifier": f"HOME-{number}"}
        return {"/projects/HOME": self.project}.get(url.path)


@pytest.fixture
def run(tmp_path, capsys):
    servers = []

    def start(cluster, filing=False, workloads=(WORKLOAD,)):
        class Handler(BaseHTTPRequestHandler):
            def respond(self):
                size = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(size)) if size else None
                try:
                    reply = cluster.reply(
                        self.command, self.path, body, self.headers.get("x-api-key")
                    )
                except KeyError:
                    self.send_error(503)
                    return
                self.send_response(200)
                self.end_headers()
                if reply is not None:
                    self.wfile.write(json.dumps(reply).encode())

            do_GET = do_POST = do_PATCH = respond

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Handler)
        servers.append(server)
        Thread(target=server.serve_forever, daemon=True).start()
        url = f"http://127.0.0.1:{server.server_port}"
        env = {
            "PROMETHEUS_URL": url,
            "RECOMMENDER_CONFIG": json.dumps(
                {"margin": 0.25, "workloads": list(workloads)}
            ),
        }
        if filing:
            key = tmp_path / "apiKey"
            key.write_text("agent-key\n")
            env |= {
                "ITSAPLAN_URL": url,
                "ITSAPLAN_PROJECT": "HOME",
                "ITSAPLAN_KEY_FILE": str(key),
            }
        recommender.main(env)
        return [json.loads(line) for line in capsys.readouterr().out.splitlines()]

    yield start
    for server in servers:
        server.shutdown()
        server.server_close()


def test_a_dry_run_reports_a_change_and_never_calls_the_tracker(run):
    cluster = Cluster(WORKLOAD, usage(700, 1536, peak=720))
    assert run(cluster) == [
        {
            "container": "trial/api",
            "action": "change",
            "holds": [],
            "request_mib": 1536,
            "proposed_mib": 896,
            "p99_mib": 700.0,
            "peak_mib": 720.0,
            "coverage": 1.0,
        }
    ]
    assert cluster.tracker == []


def issue(number, state, verb="Lower", name="trial/api", archived=False):
    """One hit of the tracker's search. It has no description."""
    return {
        "id": 3000 + number,
        "identifier": f"HOME-{number}",
        "title": f"{verb} the memory request of {name}",
        "columnId": COLUMNS[state],
        "archived": archived,
    }


def filed(run, *issues, current=1536):
    """Run with filing on and a proposal of 896Mi. Return the reported issue and
    the writes to the tracker."""
    cluster = Cluster(WORKLOAD, usage(716.8, current, peak=750), issues)
    report, line = run(cluster, filing=True)
    assert report["proposed_mib"] == 896
    verb = "Raise" if current < 896 else "Lower"
    assert line["change"] == f"{verb} the memory request of trial/api"
    assert cluster.keys == {"agent-key"}
    return line["issue"], [call for call in cluster.tracker if call[0] != "GET"]


@pytest.mark.parametrize(
    "known",
    [
        (),
        (issue(8, "started", name="trial/api-2"),),
        (issue(7, "completed"),),
        (issue(7, "completed", archived=True),),
        # A refused increase says nothing about a decrease.
        (issue(7, "canceled", "Raise"),),
        # A newer completed issue ends a refusal. "HOME-9" sorts after "HOME-10".
        (issue(9, "canceled"), issue(10, "completed", "Raise")),
        # The tracker archives closed issues, and the same rules hold.
        (issue(9, "canceled"), issue(10, "completed", archived=True)),
        (issue(7, "canceled", "Raise", archived=True),),
        (issue(7, "started", "Raise", archived=True),),
    ],
)
def test_filing_creates_an_issue(run, monkeypatch, known):
    monkeypatch.setattr(time, "gmtime", lambda: (2026, 12, 9, 8, 15, 0, 2, 343, 0))
    identifier, (create, update) = filed(run, *known)
    assert identifier == "HOME-11"
    text = create[2]["description"]
    title = "Lower the memory request of trial/api"
    new = {"title": title, "description": text, "columnId": COLUMNS["backlog"]}
    assert create == ("POST", "/projects/HOME/issues", new)
    text = "Put `Refs HOME-11` in the commit message.\n\n" + text
    change = {"title": title, "description": text}
    assert update == ("PATCH", "/issues/3011", change)
    assert "\n\n## Problem\n`trial/api` requests 1536Mi. In the seven days to " in text
    assert "to 2026-12-09, its 99th percentile was 716.8Mi.\n" in text
    assert "Set the memory request to 896Mi in `projects/trial/" in text
    assert "99th percentile plus 25%, between 512Mi and 2Gi" in text
    assert "- While the issue is in Backlog, the recommender replaces this" in text
    assert "- Stop if the manifest on `main` no longer requests 1536Mi, or" in text
    assert "that set 1536Mi. Stop if its reason still holds and rules out 896Mi" in text


@pytest.mark.parametrize("verb", ["Lower", "Raise"])
def test_filing_refreshes_the_issue_in_backlog(run, verb):
    # A second issue could contradict the first one.
    known = (issue(7, "backlog", verb), issue(8, "completed"))
    identifier, (update,) = filed(run, *known)
    method, path, change = update
    assert (identifier, method, path) == ("HOME-7", "PATCH", "/issues/3007")
    assert change["title"] == "Lower the memory request of trial/api"
    assert change["description"].startswith("Put `Refs HOME-7` in the commit message.")
    assert "Set the memory request to 896Mi" in change["description"]


@pytest.mark.parametrize(
    "known",
    [
        (issue(7, "unstarted"),),
        (issue(7, "started"),),
        (issue(7, "started", "Raise"),),
        (issue(7, "unstarted"), issue(9, "completed"), issue(10, "backlog")),
        (issue(7, "canceled"),),
        (issue(7, "canceled", archived=True),),
        # The tracker archives only closed issues, so a person archived this one.
        (issue(7, "backlog", archived=True),),
        (issue(7, "canceled"), issue(3, "completed"), issue(9, "canceled", "Raise")),
        (issue(7, "canceled"), issue(9, "backlog", "Raise")),
    ],
)
def test_filing_leaves_a_decision_to_a_person(run, known):
    assert filed(run, *known) == ("HOME-7", [])


def test_the_title_names_the_direction_of_the_change(run):
    # The margin takes this request up, although the 99th percentile is below it.
    _, ((_, _, new), _) = filed(run, issue(7, "canceled"), current=736)
    assert new["title"] == "Raise the memory request of trial/api"


def test_the_issue_names_the_helm_value_of_a_chart():
    row = recommender.recommend(WORKLOAD, usage(700, 1536), MARGIN)
    chart = {**WORKLOAD, "source": "projects/trial/values.yaml", "key": "api.resources"}
    _, body = recommender.issue_text(chart, row, MARGIN)
    goal = "Set the memory request to 800Mi in `projects/trial/values.yaml`"
    assert f"{goal}, at the Helm value `api.resources.requests.memory`.\n" in body


def test_each_container_gets_its_own_issue(run):
    other = {**WORKLOAD, "container": "worker"}
    cluster = Cluster(WORKLOAD, usage(700, 1536))
    cluster.answers |= Cluster(other, usage(700, 1536)).answers
    lines = run(cluster, filing=True, workloads=(WORKLOAD, other))[2:]
    assert lines == [
        {"change": "Lower the memory request of trial/api", "issue": "HOME-11"},
        {"change": "Lower the memory request of trial/worker", "issue": "HOME-12"},
    ]


@pytest.mark.parametrize(
    ("measured", "action"),
    [
        (usage(700, 1536, slots=1000), "hold"),
        (usage(700, 800), "keep"),
    ],
)
def test_filing_needs_a_change(run, measured, action):
    cluster = Cluster(WORKLOAD, measured)
    assert [row["action"] for row in run(cluster, filing=True)] == [action]
    assert cluster.tracker == []


def test_a_container_without_samples_does_not_stop_the_report(run):
    # A failed Job keeps the Argo CD app Degraded for a week, so a stale entry
    # is a row and not an exit code.
    retired = {**WORKLOAD, "container": "retired"}
    cluster = Cluster(WORKLOAD, usage(700, 800))
    cluster.answers |= Cluster(retired, {name: [] for name in usage(1, 1)}).answers
    rows = run(cluster, workloads=(retired, WORKLOAD))
    assert [row["action"] for row in rows] == ["error", "keep"]
    assert rows[0]["holds"] == ["no memory sample in seven days"]


def test_a_prometheus_error_fails_the_run(run):
    cluster = Cluster(WORKLOAD, usage(700, 800))
    cluster.answers.clear()
    with pytest.raises(HTTPError):
        run(cluster)


def render(*values):
    command = [os.environ.get("HELM_BIN", "helm"), "template", "capacity-forecast"]
    command += [str(CHART), "--namespace", "capacity-forecast"]
    for value in values:
        command += ["--set", value]
    return subprocess.run(command, capture_output=True, text=True)


def objects(*values):
    result = render(*values)
    assert result.returncode == 0, result.stderr
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(result.stdout)
        if doc
    }


def job(docs):
    """Return the Job's pod template with its environment and mounts by name."""
    spec = docs["CronJob", "capacity-recommender"]["spec"]["jobTemplate"]["spec"]
    (container,) = spec["template"]["spec"]["containers"]
    env = {entry["name"]: entry["value"] for entry in container["env"]}
    mounts = {mount["name"]: mount["mountPath"] for mount in container["volumeMounts"]}
    return spec["template"], container, env, mounts


def test_the_default_job_is_a_dry_run_without_credentials():
    docs = objects()
    # No ServiceAccount, Role or binding: the chart grants no cluster access.
    assert set(docs) == {
        ("CiliumNetworkPolicy", "capacity-recommender"),
        ("ConfigMap", "capacity-recommender"),
        ("CronJob", "capacity-recommender"),
    }
    pod, container, env, mounts = job(docs)
    assert set(env) == {"PROMETHEUS_URL", "RECOMMENDER_CONFIG"}
    assert pod["spec"]["automountServiceAccountToken"] is False
    (volume,) = pod["spec"]["volumes"]
    assert volume == {
        "name": "scripts",
        "configMap": {"name": "capacity-recommender"},
    }
    assert container["command"][-1] == f"{mounts['scripts']}/recommender.py"
    script = docs["ConfigMap", "capacity-recommender"]["data"]["recommender.py"]
    assert script.strip() == SCRIPT.read_text().strip()


def allow(namespace, labels, port, protocol="TCP"):
    peer = {"matchLabels": {"k8s:io.kubernetes.pod.namespace": namespace, **labels}}
    return {
        "toEndpoints": [peer],
        "toPorts": [{"ports": [{"port": port, "protocol": protocol}]}],
    }


READS = [
    allow("prometheus", {"app.kubernetes.io/name": "prometheus"}, "9090"),
    allow("kube-system", {"k8s-app": "kube-dns"}, "53", "ANY"),
]


def egress(docs):
    """Return the rules of the one policy, which must select the Job's pod."""
    (policy,) = [doc for (kind, _), doc in docs.items() if "NetworkPolicy" in kind]
    selector = policy["spec"]["endpointSelector"]["matchLabels"]
    assert selector.items() <= job(docs)[0]["metadata"]["labels"].items()
    return policy["spec"]["egress"]


def test_the_default_job_reaches_prometheus_and_dns_only():
    docs = objects()
    assert egress(docs) == READS
    pod, _, env, _ = job(docs)
    assert env["PROMETHEUS_URL"] == "http://prometheus.prometheus.svc:9090"
    # Prometheus admits this name (prometheus/resources/network-policy.yaml).
    assert pod["metadata"]["labels"]["app.kubernetes.io/name"] == "capacity-forecast"


def manifest_resources(workload):
    """Return the resources block of one container in the file that sets it."""
    # The test runs from the repository root.
    docs = list(yaml.safe_load_all(Path(workload["source"]).read_text()))
    if "key" in workload:
        (block,) = docs
        for part in workload["key"].split("."):
            block = block[part]
        return block
    (block,) = [
        container["resources"]
        for doc in docs
        if doc and doc["kind"] in ("Deployment", "StatefulSet")
        for container in doc["spec"]["template"]["spec"]["containers"]
        if container["name"] == workload["container"]
    ]
    return block


def test_each_workload_names_a_container_that_its_source_sets():
    _, _, env, _ = job(objects())
    config = json.loads(env["RECOMMENDER_CONFIG"])
    assert config["margin"] == 0.1
    names = [(row["namespace"], row["container"]) for row in config["workloads"]]
    assert names
    assert names == sorted(set(names))
    for workload in config["workloads"]:
        low, high = (recommender.parse_bytes(workload[k]) for k in ("min", "max"))
        assert low < high, workload
        request = manifest_resources(workload)["requests"]["memory"]
        assert recommender.parse_bytes(request), workload


def test_filing_adds_the_tracker_key_and_route_only():
    refused = render("recommender.filing.enabled=true")
    assert refused.returncode != 0
    assert "recommender.filing.secretName is required" in refused.stderr

    docs = objects(
        "recommender.filing.enabled=true", "recommender.filing.secretName=agent"
    )
    pod, _, env, mounts = job(docs)
    assert set(env) == {
        "PROMETHEUS_URL",
        "RECOMMENDER_CONFIG",
        "ITSAPLAN_URL",
        "ITSAPLAN_PROJECT",
        "ITSAPLAN_KEY_FILE",
    }
    (secret,) = [v["secret"] for v in pod["spec"]["volumes"] if "secret" in v]
    assert secret["secretName"] == "agent"
    assert secret["items"] == [{"key": "apiKey", "path": "apiKey"}]
    assert env["ITSAPLAN_KEY_FILE"] == f"{mounts['itsaplan']}/apiKey"
    assert env["ITSAPLAN_URL"].endswith(":3000")
    tracker = {
        "app.kubernetes.io/name": "factory-itsaplan",
        "app.kubernetes.io/instance": "factory",
        "app.kubernetes.io/component": "api",
    }
    assert egress(docs) == [*READS, allow("factory", tracker, "3000")]


def test_disabled_renders_nothing():
    assert objects("recommender.enabled=false") == {}
