"""Recommend memory requests from seven days of Prometheus history (HOME-1934).

Each run prints one JSON line for each configured container and changes
nothing in the cluster. When ITSAPLAN_URL is set, it also files a HOME issue
for a change whose workload passes the Timestral gate (HOME-1933). Without
that variable every run is a dry run.
"""

import json
import math
import os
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
SCORES = {
    "exceeded": "capacity:workload_pod_memory_budget_exceeded:ratio_7d",
    "surplus": "capacity:workload_pod_memory_budget_surplus_bytes:avg_7d",
    "slots": "capacity:workload_pod_memory_budget_scored_samples:count_7d",
}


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
    """Return the queries for the seven-day scorecard of one workload."""
    if "scorecard" not in workload:
        return {}
    card = (
        f'namespace="{workload["namespace"]}",workload="{workload["scorecard"]}",'
        'policy=~"timestral|baseline"'
    )
    return {name: f"{metric}{{{card}}}" for name, metric in SCORES.items()}


def read_usage(url, workload):
    queries = usage_queries(workload["namespace"], workload["container"])
    return {
        name: [value for _, value in query(url, expression)]
        for name, expression in queries.items()
    }


def read_scores(url, workload):
    """Return the scores of each policy."""
    scores = {}
    for name, expression in score_queries(workload).items():
        for labels, value in query(url, expression):
            scores.setdefault(labels["policy"], {})[name] = value
    return scores


def gate(scores):
    """Return each reason the shadow does not pass HOME-1933.

    Every check states what must hold, so a NaN score fails it.
    """
    model, baseline = scores.get("timestral", {}), scores.get("baseline", {})
    if set(model) != set(SCORES) or set(baseline) != set(SCORES):
        return ["no Timestral and baseline scores for this workload"]
    fewest, most = sorted((model["slots"], baseline["slots"]))
    checks = {
        f"scored slots are below {MIN_COVERAGE:.0%} of seven days": fewest
        >= MIN_COVERAGE * SLOTS,
        "the policies scored different slots": fewest >= 0.99 * most,
        "Timestral exceeds its budget more often than the baseline": model["exceeded"]
        <= baseline["exceeded"],
        "Timestral wastes no less headroom than the baseline": model["surplus"]
        < baseline["surplus"],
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
    title = f"Set the memory request of {row['container']}"
    body = f"""## Problem
`{row["container"]}` requests {row["request_mib"]}Mi. Its 99th percentile over seven days is {row["p99_mib"]}Mi.

## Goal
Set the memory request to {row["proposed_mib"]}Mi in `{workload["source"]}`.

## Decisions
- The weekly recommender sets the 99th percentile plus {margin:.0%}, between {workload["min"]} and {workload["max"]}. A smaller request also covers the peak of {row["peak_mib"]}Mi (HOME-1934).
- Samples cover {row["coverage"]:.0%} of the week, and the Timestral shadow passed its gate (HOME-1933).

## Out of scope
Memory limits and direct changes to pods.

## Done when
- [ ] The manifest requests {row["proposed_mib"]}Mi and keeps its memory limit.
"""
    return title, body


def file_issue(tracker, project, title, body):
    """Put the text in a Backlog issue and return the issue's identifier.

    The newest issue with this title decides. A completed one gets a successor.
    A started one keeps the text that its pull request is checked against. A
    canceled one records the decision against the change.
    """
    columns = tracker("GET", f"/projects/{project}")["columns"]
    states = {column["id"]: column["stateType"] for column in columns}
    board = tracker("GET", f"/projects/{project}/issues/board")["issues"]
    same = [issue for issue in board if issue["title"] == title]
    issue = max(same, key=lambda issue: issue["id"], default=None)
    state = issue and states[issue["columnId"]]
    if state in ("started", "canceled"):
        return issue["identifier"]
    if state in (None, "completed"):
        backlog = next(key for key, kind in states.items() if kind == "backlog")
        new = {"title": title, "description": body, "columnId": backlog}
        issue = tracker("POST", f"/projects/{project}/issues", new)
    refs = f"Put `Refs {issue['identifier']}` in the commit message.\n\n"
    tracker("PATCH", f"/issues/{issue['id']}", {"description": refs + body})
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
        row["gate"] = gate(read_scores(url, workload))
        rows.append((workload, row))
        print(json.dumps(row), flush=True)
    if "ITSAPLAN_URL" in env:
        tracker = tracker_client(env)
        for workload, row in rows:
            if row["action"] == "change" and not row["gate"]:
                title, body = issue_text(workload, row, margin)
                issue = file_issue(tracker, env["ITSAPLAN_PROJECT"], title, body)
                print(json.dumps({"container": row["container"], "issue": issue}))


if __name__ == "__main__":
    main(os.environ)
