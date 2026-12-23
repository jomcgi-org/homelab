"""Recommend memory requests from seven days of Prometheus history (HOME-1934).

Each run prints one JSON line for each configured container and changes
nothing in the cluster. When ITSAPLAN_URL is set, it also files a HOME issue
for a change whose workload passes the Timestral gate (HOME-1933). Without
that variable every run is a dry run.
"""

import json
import math
import os
import time
from types import SimpleNamespace
from urllib.parse import urlencode
from urllib.request import Request, urlopen

MIB = 2**20
UNITS = {"Mi": MIB, "Gi": 2**30}
STEP = 32 * MIB
# Five-minute slots in seven days, the grid of the shadow scorecard.
SLOTS = 7 * 24 * 12
MIN_COVERAGE = 0.9
# A change must exceed both limits.
MIN_CHANGE_RATIO = 0.15
MIN_CHANGE_BYTES = 128 * MIB
# The shadow gate (HOME-1933). Student's t gives a one-sided 95% bound from this
# number of half-days.
MIN_HALF_DAYS = 12
T_95 = 1.796
# A forecast must not look better because it skipped the hard slots.
MIN_SCORED = 0.99
# A correct 90th percentile is exceeded in 10% of slots. By chance it is above
# 15% in about one week of 100.
MAX_EXCEEDED = 0.15
# The rates of two equal forecasts differ by about two points in a week.
MAX_EXTRA_EXCEEDED = 0.02


def parse_bytes(quantity):
    return int(quantity[:-2]) * UNITS[quantity[-2:]]


def call(url, method="GET", payload=None, headers=None):
    data = None if payload is None else json.dumps(payload).encode()
    request = Request(url, data=data, headers=headers or {}, method=method)
    with urlopen(request, timeout=60) as reply:
        return json.loads(reply.read() or b"null")


def query(url, expression):
    """Return (labels, value) for each series of an instant query."""
    result = call(f"{url}/api/v1/query?{urlencode({'query': expression})}")
    if result["status"] != "success" or result["data"]["resultType"] != "vector":
        raise ValueError("Expected a Prometheus instant vector")
    return [(row["metric"], float(row["value"][1])) for row in result["data"]["result"]]


def usage_queries(namespace, container):
    """Return the queries for one container. A Deployment shares one request, so
    the largest pod in each slot sets it."""
    place = f'namespace="{namespace}",container="{container}"'
    memory = f'container_memory_working_set_bytes{{job="kubelet-resource",{place}}}'
    usage = f"max({memory})[7d:5m]"
    state = f'job="kube-state-metrics",{place}'
    ended = "kube_pod_container_status_last_terminated"
    running = (
        "and on (pod) (kube_pod_status_phase{"
        f'job="kube-state-metrics",namespace="{namespace}",phase="Running"}} == 1)'
    )
    return {
        "p99": f"quantile_over_time(0.99, {usage})",
        # Every scrape: a five-minute grid misses short peaks.
        "peak": f"max(max_over_time({memory}[7d]))",
        "slots": f"count_over_time({usage})",
        "requests": "max by (pod) (kube_pod_container_resource_requests{"
        f'{state},resource="memory"}}) {running}',
        "limits": "max by (pod) (kube_pod_container_resource_limits{"
        f'{state},resource="memory"}}) {running}',
        # A living pod shows an old kill until its next exit, so the time of its
        # last exit must be in the window too.
        "oom_kills": f"max(max_over_time({ended}_timestamp{{{state}}}[7d]) "
        f'and on (pod, uid) max_over_time({ended}_reason{{{state},reason="OOMKilled"}}[7d]))'
        " > time() - 604800",
    }


def score_queries(workload):
    """Return the queries that compare Timestral with the baseline.

    The subtraction pairs the policies, so a slot that only one of them scored
    counts for neither. Neighbouring slots repeat each other, so the sample is
    the mean of half a day. `extra_surplus_mib` is the upper 95% bound of the
    mean difference.
    """
    if "scorecard" not in workload:
        return {}
    card = f'namespace="{workload["namespace"]}",workload="{workload["scorecard"]}"'

    def policies(metric):
        return [
            f'capacity:workload_pod_memory_{metric}{{{card},policy="{policy}"}}'
            for policy in ("timestral", "baseline")
        ]

    def extra(metric):
        return f"({' - on (pod) '.join(policies(metric))})"

    def half_days(metric):
        slots = f"{extra(metric)}[12h:5m]"
        # A half-day needs half of its 144 slots.
        return (
            f"(sum(sum_over_time({slots})) / "
            f"(sum(count_over_time({slots})) >= 72))[7d:12h]"
        )

    surplus = half_days("budget_surplus_bytes")
    # The pinball loss of a 90th percentile is surplus - 0.9 * (budget - memory).
    # Both policies face the same memory, so it leaves the difference. The mean
    # covers each shared slot, because a deep miss counts in a short half-day too.
    loss = (
        f"({extra('budget_surplus_bytes')} - on (pod) "
        f"0.9 * {extra('due_budget_bytes')})[7d:5m]"
    )
    shared = f"sum(count_over_time({loss}))"
    baseline = policies("budget_surplus_bytes")[1]
    return {
        "scored": f"{shared} / sum(count_over_time({baseline}[7d:5m]))",
        "half_days": f"count_over_time({surplus})",
        "exceeded": policies("budget_exceeded:ratio_7d")[0],
        "extra_exceeded": f"avg_over_time({half_days('budget_exceeded')})",
        "extra_surplus_mib": f"(avg_over_time({surplus}) + {T_95} * "
        f"stddev_over_time({surplus}) / sqrt(count_over_time({surplus}) - 1)) / {MIB}",
        "extra_loss_mib": f"sum(sum_over_time({loss})) / {shared} / {MIB}",
    }


def read_usage(url, workload):
    queries = usage_queries(workload["namespace"], workload["container"])
    return {
        name: [value for _, value in query(url, expression)]
        for name, expression in queries.items()
    }


def read_scores(url, workload):
    return {
        name: value
        for name, expression in score_queries(workload).items()
        for _, value in query(url, expression)
    }


def gate(scores):
    """Return each reason the shadow does not pass HOME-1933.

    Every check states what must hold, so a NaN score fails it.
    """
    if len(scores) < 6:
        return ["too few slots that both policies scored"]
    week = SimpleNamespace(**scores)
    checks = {
        f"Timestral scored {week.scored:.1%} of the baseline's slots": week.scored
        >= MIN_SCORED,
        f"the policies share {week.half_days:.0f} of 14 half-days": week.half_days
        >= MIN_HALF_DAYS,
        f"Timestral exceeds its budget in {week.exceeded:.1%} of slots": week.exceeded
        <= MAX_EXCEEDED,
        "Timestral exceeds its budget more often than the baseline": week.extra_exceeded
        <= MAX_EXTRA_EXCEEDED,
        "Timestral can waste as much headroom as the baseline": week.extra_surplus_mib
        < 0,
        "Timestral has as much pinball loss as the baseline": week.extra_loss_mib < 0,
    }
    return [reason for reason, holds in checks.items() if not holds]


def recommend(workload, usage, margin):
    """Return the bounded request for one container and what to do with it."""
    row = {"container": f"{workload['namespace']}/{workload['container']}"}
    if not usage["p99"]:
        return {**row, "action": "error", "holds": ["no memory sample in seven days"]}
    (p99,), (slots,) = usage["p99"], usage["slots"]
    # The slots look back five minutes further than the raw samples.
    peak = max(usage["peak"], default=p99)
    current = max(usage["requests"], default=0)
    target = math.ceil(p99 * (1 + margin) / STEP) * STEP
    if target < current:
        # The 99th percentile ignores 100 minutes of a week. A smaller request
        # must still cover the peak, and a peak alone never raises a request.
        target = min(current, max(target, math.ceil(peak / STEP) * STEP))
    ceiling = min([parse_bytes(workload["max"]), *usage["limits"]])
    proposed = min(max(target, parse_bytes(workload["min"])), ceiling)
    change = proposed - current
    holds = []
    if not slots >= MIN_COVERAGE * SLOTS:
        holds.append(f"samples cover {slots / SLOTS:.0%} of seven days")
    if not usage["requests"]:
        holds.append("no memory request found on a running pod")
    elif len(set(usage["requests"])) != 1:
        holds.append("running pods do not share one memory request")
    if change < 0 and usage["oom_kills"]:
        holds.append("an OOM kill can hide the real peak")
    if change < 0 and proposed < peak:
        holds.append("max is below the peak")
    large = abs(change) > max(MIN_CHANGE_BYTES, MIN_CHANGE_RATIO * current)
    return {
        **row,
        "action": "hold" if holds else "change" if large else "keep",
        "holds": holds,
        "request_mib": round(current / MIB),
        # Rounding up could pass a limit that is not a whole number of MiB.
        "proposed_mib": int(proposed // MIB),
        "p99_mib": round(p99 / MIB, 1),
        "peak_mib": round(peak / MIB, 1),
        "coverage": round(slots / SLOTS, 3),
    }


def issue_text(workload, row, margin):
    """Write the ticket shape from docs/agents/reference.md. The Refs line needs
    the issue number, so file_issue adds it."""
    verb = "Raise" if row["proposed_mib"] > row["request_mib"] else "Lower"
    title = f"{verb} the memory request of {row['container']}"
    body = f"""## Problem
`{row["container"]}` requests {row["request_mib"]}Mi. In the seven days to {time.strftime("%Y-%m-%d", time.gmtime())}, its 99th percentile was {row["p99_mib"]}Mi.

## Goal
Set the memory request to {row["proposed_mib"]}Mi in `{workload["source"]}`.

## Decisions
- The weekly recommender sets the 99th percentile plus {margin:.0%}, between {workload["min"]} and {workload["max"]}. A smaller request also covers the peak of {row["peak_mib"]}Mi (HOME-1934).
- Samples cover {row["coverage"]:.0%} of the week, and the Timestral shadow passed its gate (HOME-1933).
- While the issue is in Backlog, the recommender replaces this text in each week that proposes a change.
- Stop if the manifest on `main` no longer requests {row["request_mib"]}Mi, or if the seven days ended more than 14 days ago.
- Read the commit or the issue that set {row["request_mib"]}Mi. Stop if its reason still holds and rules out {row["proposed_mib"]}Mi, because seven days can be a quiet week.

## Out of scope
Memory limits and direct changes to pods.

## Done when
- [ ] The manifest requests {row["proposed_mib"]}Mi and keeps its memory limit.
"""
    return title, body


def file_issue(tracker, project, title, body):
    """File or refresh the issue of one container, and return its identifier.

    An issue in Backlog belongs to this Job, which replaces its title and text. In
    each other state it belongs to a person. A canceled issue refuses the
    direction in its title until a newer issue is completed.
    """
    path = f"/projects/{project}"
    columns = tracker("GET", path)["columns"]
    kinds = {column["id"]: column["stateType"] for column in columns}
    subject = title.partition(" ")[2]
    titles = (f"Raise {subject}", f"Lower {subject}")
    # The board leaves out archived issues, and its answer has megabytes.
    hits = tracker("GET", f"{path}/issues/search?{urlencode({'q': subject})}")
    issues = {"backlog": [], "taken": [], "canceled": [], "completed": []}
    for hit in hits:
        if hit["title"] in titles:
            kind = kinds[hit["columnId"]]
            # The tracker archives closed issues. A person archives an open one.
            if hit["archived"] and kind != "completed":
                kind = "canceled"
            issues.get(kind, issues["taken"]).append(hit)
    last = max((hit["id"] for hit in issues["completed"]), default=0)
    refused = [
        hit for hit in issues["canceled"] if hit["title"] == title and hit["id"] > last
    ]
    if decided := issues["taken"] + refused:
        return decided[0]["identifier"]
    if issues["backlog"]:
        issue = issues["backlog"][0]
    else:
        backlog = next(key for key, kind in kinds.items() if kind == "backlog")
        new = {"title": title, "description": body, "columnId": backlog}
        issue = tracker("POST", f"{path}/issues", new)
    # A run that stops before this call leaves an issue in Backlog for the next run.
    refs = f"Put `Refs {issue['identifier']}` in the commit message.\n\n"
    change = {"title": title, "description": refs + body}
    tracker("PATCH", f"/issues/{issue['id']}", change)
    return issue["identifier"]


def tracker_client(env):
    with open(env["ITSAPLAN_KEY_FILE"]) as key:
        headers = {"x-api-key": key.read().strip(), "Content-Type": "application/json"}
    return lambda method, path, payload=None: call(
        env["ITSAPLAN_URL"] + path, method, payload, headers
    )


def main(env):
    config = json.loads(env["RECOMMENDER_CONFIG"])
    url, margin = env["PROMETHEUS_URL"].rstrip("/"), config["margin"]
    rows = []
    for workload in config["workloads"]:
        row = recommend(workload, read_usage(url, workload), margin)
        scores = read_scores(url, workload)
        row["gate"] = gate(scores)
        row["scores"] = {name: round(value, 3) for name, value in scores.items()}
        rows.append((workload, row))
        print(json.dumps(row), flush=True)
    if "ITSAPLAN_URL" in env:
        tracker = tracker_client(env)
        for workload, row in rows:
            if row["action"] == "change" and not row["gate"]:
                title, body = issue_text(workload, row, margin)
                issue = file_issue(tracker, env["ITSAPLAN_PROJECT"], title, body)
                # An open issue can ask for the opposite of the needed change.
                print(json.dumps({"change": title, "issue": issue}))


if __name__ == "__main__":
    main(os.environ)
