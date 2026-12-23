"""The weekly recommender stays inside its bounds and files nothing by default."""

from http.server import BaseHTTPRequestHandler, HTTPServer
import importlib.util
from itertools import count
import json
import math
import os
from pathlib import Path
import random
from statistics import fmean, stdev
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
    "scorecard": "trial-api",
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


def scores(
    scored=1,
    half_days=13,
    exceeded=0.05,
    extra_exceeded=-0.2,
    extra_surplus_mib=-10,
    extra_loss_mib=-1,
):
    return dict(locals())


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


@pytest.mark.parametrize(
    ("card", "reasons"),
    [
        (scores(), []),
        (scores(0.99, 12, 0.15, 0.02, -0.001, -0.001), []),
        # A policy that skipped hard slots must not look better for it.
        (scores(scored=0.98), ["Timestral scored 98.0% of the baseline's slots"]),
        (scores(half_days=11), ["the policies share 11 of 14 half-days"]),
        # A baseline that fails even more often is no excuse.
        (scores(exceeded=0.151), ["Timestral exceeds its budget in 15.1% of slots"]),
        (
            scores(extra_exceeded=0.021),
            ["Timestral exceeds its budget more often than the baseline"],
        ),
        (
            scores(extra_exceeded=math.nan),
            ["Timestral exceeds its budget more often than the baseline"],
        ),
        (
            scores(extra_surplus_mib=0),
            ["Timestral can waste as much headroom as the baseline"],
        ),
        (
            scores(extra_surplus_mib=math.nan),
            ["Timestral can waste as much headroom as the baseline"],
        ),
        (
            scores(extra_loss_mib=0),
            ["Timestral has as much pinball loss as the baseline"],
        ),
        (
            scores(extra_loss_mib=math.nan),
            ["Timestral has as much pinball loss as the baseline"],
        ),
        # Timestral has scores, and the baseline has none.
        ({"exceeded": 0.05}, ["too few slots that both policies scored"]),
        (
            {name: value for name, value in scores().items() if name != "scored"},
            ["too few slots that both policies scored"],
        ),
        ({}, ["too few slots that both policies scored"]),
        # Hindsight in the week to 2026-12-23.
        (
            scores(0.997, 8, 0.055, -0.322, 0.741, -1.587),
            [
                "the policies share 8 of 14 half-days",
                "Timestral can waste as much headroom as the baseline",
            ],
        ),
    ],
)
def test_gate_needs_less_waste_at_no_more_risk(card, reasons):
    assert recommender.gate(card) == reasons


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


def extra(model, baseline):
    """Compare two {(pod, slot): score} maps as the queries must do. Return the
    number of half-days, the mean difference and its upper 95% bound."""
    half_days = {}
    for pod, slot in model.keys() & baseline.keys():
        half_days.setdefault((slot - 1) // 144, []).append(
            model[pod, slot] - baseline[pod, slot]
        )
    means = [fmean(day) for day in half_days.values() if len(day) >= 72]
    mean = fmean(means)
    return len(means), mean, mean + 1.796 * stdev(means) / math.sqrt(len(means))


def week_scores(memory, budgets):
    """Compute the gate's scores from their definitions. The maps hold bytes for
    each (pod, slot), and a slot without a forecast has no budget."""

    def score(rule):
        return [
            {slot: rule(b - memory[slot]) for slot, b in budgets[policy].items()}
            for policy in ("timestral", "baseline")
        ]

    exceeded = score(lambda spare: spare < 0)
    surplus = score(lambda spare: max(spare, 0))
    # A missing byte weighs as much as nine unused ones.
    model, baseline = score(lambda spare: max(0.1 * spare, -0.9 * spare))
    shared = model.keys() & baseline.keys()
    return {
        "scored": len(shared) / len(baseline),
        "half_days": extra(*surplus)[0],
        "exceeded": fmean(exceeded[0].values()),
        "extra_exceeded": extra(*exceeded)[1],
        "extra_surplus_mib": extra(*surplus)[2] / MIB,
        "extra_loss_mib": fmean(model[k] - baseline[k] for k in shared) / MIB,
    }


@pytest.mark.parametrize("seed", range(3))
def test_scores_pair_the_policies_and_count_half_days(tmp_path, seed):
    draw = random.Random(seed)
    score = "capacity:workload_pod_memory"
    card = 'namespace="trial",workload="trial-api"'
    # Eight days, and only the last seven count. Two pods overlap in a rollout.
    day, last = 288, 288 + SLOTS
    change = draw.randrange(day + 500, day + 1500)
    slots = [("old", i) for i in range(1, change + 6)]
    slots += [("new", i) for i in range(change, last + 1)]
    memory = {slot: draw.randrange(5000, 6000) for slot in slots}
    # Each policy misses slots of its own, and most of one half-day.
    budgets = {}
    for policy, half_day in zip(("timestral", "baseline"), draw.sample(range(14), 2)):
        gap = range(day + half_day * 144 + 1, day + half_day * 144 + 91)
        level = [draw.randrange(1000) for _ in range(16)]
        budgets[policy] = {
            (pod, i): memory[pod, i] + level[(i - 1) // 144] - draw.randrange(900)
            for pod, i in slots
            if draw.random() > 0.05 and i not in gap
        }
    expected = week_scores(
        memory,
        {
            policy: {slot: b for slot, b in values.items() if slot[1] > day}
            for policy, values in budgets.items()
        },
    )
    assert expected["half_days"] == 12
    recorded = {
        "budget_exceeded": lambda budget, used: int(budget < used),
        "budget_surplus_bytes": lambda budget, used: max(budget - used, 0),
        "due_budget_bytes": lambda budget, used: budget,
    }
    series = {
        f'{score}_{metric}{{{card},policy="{policy}",pod="{pod}"}}': " ".join(
            str(rule(values[pod, i], memory[pod, i])) if (pod, i) in values else "_"
            for i in range(last + 1)
        )
        for metric, rule in recorded.items()
        for policy, values in budgets.items()
        for pod in ("old", "new")
    }
    ratio = f"{score}_budget_exceeded:ratio_7d"
    series |= {
        f'{ratio}{{{card},policy="timestral"}}': f"{expected['exceeded']}x{last}",
        f'{ratio}{{{card},policy="baseline"}}': f"0.9x{last}",
    }
    # Neither another policy nor another workload counts.
    series |= {
        f'{score}_budget_surplus_bytes{{{card},policy="forecast",pod="new"}}': f"9e9x{last}",
        f'{score}_budget_surplus_bytes{{namespace="trial",workload="other",policy="baseline",pod="new"}}': f"9e9x{last}",
    }
    queries = recommender.score_queries(WORKLOAD)
    assert list(queries) == list(expected) == list(scores())
    test = {
        "interval": "5m",
        "input_series": [
            {"series": name, "values": values} for name, values in series.items()
        ],
        "promql_expr_test": [
            {
                "expr": f"abs(sum({queries[name]}) / {value} - 1) < bool 1e-9",
                "eval_time": "8d",
                "exp_samples": [{"labels": "{}", "value": 1}],
            }
            for name, value in expected.items()
        ],
    }
    promtool(tmp_path, {"evaluation_interval": "5m", "tests": [test]})


def verdict(memory, timestral, baseline):
    """Return the gate's reasons for one pod. The arguments are functions of the
    slot in MiB, and a budget of None is a slot without a forecast."""
    slots = range(1, SLOTS + 1)
    budgets = {
        policy: {("pod", i): b(i) * MIB for i in slots if b(i) is not None}
        for policy, b in (("timestral", timestral), ("baseline", baseline))
    }
    used = {("pod", i): memory(i) * MIB for i in slots}
    return recommender.gate(week_scores(used, budgets))


DEEP = ["Timestral has as much pinball loss as the baseline"]


@pytest.mark.parametrize(("miss", "reasons"), [(395, []), (0, DEEP)])
def test_a_few_deep_misses_close_the_gate(miss, reasons):
    # Both budgets are too small in each tenth slot, and Timestral wastes half as
    # much in the others. Only the size of its misses differs.
    def budget(low, high):
        return lambda i: low if i % 10 == 0 else high

    assert verdict(lambda i: 400, budget(miss, 410), budget(390, 420)) == reasons


def test_deep_misses_in_a_short_half_day_close_the_gate():
    # Two rollouts leave 70 shared slots in each of two half-days, and Timestral
    # drops to zero in them. It wins every rule that skips these half-days.
    def late(i):
        return (i - 1) // 144 in (3, 9)

    def timestral(i):
        return 0 if late(i) and i % 144 > 74 else 410 + i % 2

    def baseline(i):
        return None if late(i) and 0 < i % 144 <= 74 else 420

    assert verdict(lambda i: 400, timestral, baseline) == DEEP


def test_a_forecast_that_wins_one_half_day_by_far_can_pass():
    # The memory steps up once. Timestral follows after 30 minutes and the
    # baseline after three hours. That gain makes a 95% range very wide.
    def follow(delay, spare):
        return lambda i: (600 if i > 1000 + delay else 400) + spare

    assert verdict(follow(0, 0), follow(6, 10), follow(36, 20)) == []


def test_two_equal_forecasts_seldom_pass():
    draw = random.Random(1933)

    def week(gain):
        """Return if Timestral looks better, and if the bound agrees. Errors last
        for hours, as on a real workload."""
        error, scores = 0, []
        for shift in (gain, 0):
            scores.append({})
            for i in range(1, SLOTS + 1):
                error = 0.97 * error + draw.gauss(0, 0.243)
                scores[-1]["pod", i] = error - shift
        model, baseline = (fmean(slots.values()) for slots in scores)
        return model < baseline, extra(*scores)[2] < 0

    equal = [week(0) for _ in range(200)]
    assert sum(looks for looks, _ in equal) > 80
    assert sum(proven for _, proven in equal) < 20
    # A real gain of one standard deviation passes.
    assert sum(proven for _, proven in (week(1) for _ in range(40))) > 36


COLUMNS = {"backlog": 1, "unstarted": 2, "started": 3, "completed": 4, "canceled": 5}


class Cluster:
    """Answers for the queries of one workload, and an itsaplan project."""

    def __init__(self, workload, measured, card, issues=()):
        self.answers = {
            query: [({"pod": str(i)}, value) for i, value in enumerate(measured[name])]
            for name, query in recommender.usage_queries(
                workload["namespace"], workload["container"]
            ).items()
        }
        for name, query in recommender.score_queries(workload).items():
            self.answers[query] = [({}, card[name])] if name in card else []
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
    cluster = Cluster(WORKLOAD, usage(700, 1536, peak=720), scores())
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
            "gate": [],
            "scores": scores(),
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
    cluster = Cluster(WORKLOAD, usage(716.8, current, peak=750), scores(), issues)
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


def test_each_container_gets_its_own_issue(run):
    other = {**WORKLOAD, "container": "worker"}
    cluster = Cluster(WORKLOAD, usage(700, 1536), scores())
    cluster.answers |= Cluster(other, usage(700, 1536), scores()).answers
    lines = run(cluster, filing=True, workloads=(WORKLOAD, other))[2:]
    assert lines == [
        {"change": "Lower the memory request of trial/api", "issue": "HOME-11"},
        {"change": "Lower the memory request of trial/worker", "issue": "HOME-12"},
    ]


@pytest.mark.parametrize(
    ("measured", "card", "action"),
    [
        # HOME-1933 closes the gate even when the change itself is sound.
        (usage(700, 1536), scores(extra_surplus_mib=1), "change"),
        (usage(700, 1536), {}, "change"),
        (usage(700, 1536, slots=1000), scores(), "hold"),
        (usage(700, 800), scores(), "keep"),
    ],
)
def test_filing_needs_a_change_and_an_open_gate(run, measured, card, action):
    cluster = Cluster(WORKLOAD, measured, card)
    assert [row["action"] for row in run(cluster, filing=True)] == [action]
    assert cluster.tracker == []


def test_a_container_without_samples_does_not_stop_the_report(run):
    # A failed Job keeps the Argo CD app Degraded for a week, so a stale entry
    # is a row and not an exit code.
    retired = {**WORKLOAD, "container": "retired"}
    del retired["scorecard"]
    cluster = Cluster(WORKLOAD, usage(700, 800), scores())
    cluster.answers |= Cluster(retired, {name: [] for name in usage(1, 1)}, {}).answers
    rows = run(cluster, workloads=(retired, WORKLOAD))
    assert [row["action"] for row in rows] == ["error", "keep"]
    assert rows[0]["holds"] == ["no memory sample in seven days"]


def test_a_prometheus_error_fails_the_run(run):
    cluster = Cluster(WORKLOAD, usage(700, 800), scores())
    cluster.answers.clear()
    with pytest.raises(HTTPError):
        run(cluster)


def render(*values):
    command = [os.environ.get("HELM_BIN", "helm"), "template", "capacity-forecast"]
    command += [str(CHART), "--namespace", "capacity-forecast"]
    for value in (f"image.digest=sha256:{'0' * 64}", *values):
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
        ("CiliumNetworkPolicy", "capacity-forecast"),
        ("ConfigMap", "capacity-recommender"),
        ("CronJob", "capacity-recommender"),
        ("Deployment", "capacity-forecast"),
        ("OnePasswordItem", "ghcr-imagepull-secret"),
        ("Service", "capacity-forecast"),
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


def test_the_job_runs_just_after_a_half_day_ends():
    # Prometheus keeps seven days. A run in the middle of a half-day would find
    # only a part of the first one.
    minute, hour, *_ = objects()["CronJob", "capacity-recommender"]["spec"][
        "schedule"
    ].split()
    assert int(hour) % 12 == 0
    # The last slot's scores take a few minutes.
    assert 10 <= int(minute) <= 30


def test_the_job_reads_the_same_prometheus_as_the_worker():
    docs = objects()
    worker = docs["Deployment", "capacity-forecast"]["spec"]["template"]["spec"]
    served = {e["name"]: e["value"] for e in worker["containers"][0]["env"]}
    pod, _, env, _ = job(docs)
    assert env["PROMETHEUS_URL"] == served["PROMETHEUS_URL"]
    # The worker's policy is the Job's route to Prometheus and DNS.
    policy = docs["CiliumNetworkPolicy", "capacity-forecast"]["spec"]
    selector = policy["endpointSelector"]["matchLabels"]
    assert selector.items() <= pod["metadata"]["labels"].items()


def test_each_workload_names_a_container_that_its_source_sets():
    _, _, env, _ = job(objects())
    config = json.loads(env["RECOMMENDER_CONFIG"])
    assert config["margin"] == 0.1
    assert config["workloads"]
    for workload in config["workloads"]:
        low, high = (recommender.parse_bytes(workload[k]) for k in ("min", "max"))
        assert low < high, workload
        # The test runs from the repository root.
        requests = {
            container["name"]: container["resources"]["requests"]
            for doc in yaml.safe_load_all(Path(workload["source"]).read_text())
            if doc["kind"] in ("Deployment", "StatefulSet")
            for container in doc["spec"]["template"]["spec"]["containers"]
        }
        assert "memory" in requests[workload["container"]], workload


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
    policy = docs["CiliumNetworkPolicy", "capacity-recommender"]["spec"]
    selector = policy["endpointSelector"]["matchLabels"]
    assert selector.items() <= pod["metadata"]["labels"].items()
    # The worker shares the name label and must not get this route.
    assert selector["app.kubernetes.io/component"] == "recommender"
    assert policy["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-itsaplan",
                        "app.kubernetes.io/instance": "factory",
                        "app.kubernetes.io/component": "api",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "3000", "protocol": "TCP"}]}],
        }
    ]


def test_disabled_renders_the_worker_only():
    kinds = {name for _, name in objects("recommender.enabled=false")}
    assert "capacity-recommender" not in kinds


def test_only_a_stopped_loop_restarts_the_worker():
    worker = objects()["Deployment", "capacity-forecast"]["spec"]["template"]["spec"]
    (container,) = worker["containers"]
    live, ready = container["livenessProbe"], container["readinessProbe"]
    assert live["httpGet"] == {"path": "/healthz", "port": "metrics"}
    # The first probe can come at once, and the model must load before the server
    # answers. That is slow on a busy node.
    assert 240 <= live["periodSeconds"] * (live["failureThreshold"] - 1) <= 600
    # The Service drops a pod that is not ready, and the scrape then fails.
    assert ready["httpGet"] == {"path": "/metrics", "port": "metrics"}
