"""Project controller measurements into the public experiment ledger."""

from datetime import timezone
import json
from pathlib import Path
import re
from urllib.error import HTTPError
from urllib.request import HTTPRedirectHandler, Request, build_opener

import yaml

import github_source
from publisher import _strings, encode, gitleaks, redact

TOKEN = Path("/var/run/factory-artifacts/token")
ROOT = "/internal/v1/storyboard/experiments"
ID = re.compile(r"(HOME-[1-9][0-9]*)-[a-f0-9]+")
MAX_BYTES = 8 * 1024 * 1024


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def reader(url):
    """Keep the projected credential on the configured artifact service."""
    opener = build_opener(_NoRedirect())

    def get(path):
        token = TOKEN.read_text().strip()
        if not token:
            raise ValueError("the artifact token is empty")
        request = Request(
            url.rstrip("/") + ROOT + path, headers={"Authorization": "Bearer " + token}
        )
        try:
            with opener.open(request, timeout=15) as response:
                if response.status != 200:
                    raise ValueError("unexpected artifact status")
                body = response.read(MAX_BYTES + 1)
        except HTTPError as error:
            with error:
                if path and error.code == 404:
                    return None
                raise
        if len(body) > MAX_BYTES:
            raise ValueError("experiment object too large")
        return body

    return get


def _trial(line):
    entry = json.loads(line)
    trial = dict(
        trial=entry["trial"],
        explorer=entry["explorer"],
        hypothesis=entry["hypothesis"],
        gate1Status=entry["gate1_status"],
        decision=entry["decision"],
        microdollars=entry["microdollars"],
    )
    for field, name in (
        ("gate1_failed_check", "gate1FailedCheck"),
        ("gate2_metric", "gate2Metric"),
        ("baseline_metric", "baselineMetric"),
        ("delta_pct", "deltaPct"),
    ):
        if entry.get(field) is not None:
            trial[name] = entry[field]
    return trial


def _historical(contract, trials):
    """The first measured comparison and the kept trials are all the log proves."""
    gate = contract["benchmark_gate"]
    metric = gate["metric"]
    baseline = next(
        (t["baselineMetric"] for t in trials if "baselineMetric" in t), None
    )
    kept = [t["gate2Metric"] for t in trials if t["decision"] == "kept"]
    best = (min if gate["direction"] == "min" else max)(kept, default=baseline)
    area = contract["target_area"]
    if (
        contract.get("evaluator", {}).get("mode") == "broker_replay"
        and area == "projects/factory/v2/worker/review"
    ):
        area = "projects/factory/reviewer/eval"
    return dict(
        contract_path=area + "/experiment.yaml",
        baseline_metrics={metric: baseline} if baseline is not None else {},
        best_metrics={metric: best} if best is not None else {},
        delta_pct=(best - baseline) / abs(baseline) * 100 if baseline else None,
        outcome="no_pr",
        stop_reason="unknown",
        trials_submitted=max(t["trial"] for t in trials),
        trials_kept=len(kept),
        total_microdollars=sum(t["microdollars"] for t in trials),
    )


def _run(get, identifier, key, pull):
    prefix = "/" + identifier + "/"
    raw = get(prefix + "contract.yaml")
    if raw is None:
        return None
    contract = yaml.safe_load(raw)
    if (
        not isinstance(contract, dict)
        or contract.get("schema") != "experiment_contract_v1"
        or contract.get("issue_key") != key
    ):
        return None
    gate = contract["benchmark_gate"]
    metric = gate["metric"]
    guards = [
        dict(metric=g["metric"], maxRegressionPct=g.get("max_regression_pct", 0))
        for g in gate.get("guard_metrics", [])
    ]
    raw = get(prefix + "outcome.json")
    if raw is not None:
        receipt = json.loads(raw)
        if (
            not isinstance(receipt, dict)
            or receipt.get("schema") != "experiment_outcome_v1"
            or receipt.get("issue_key") != key
            or receipt.get("exp_id") != identifier
            or receipt.get("metric") != metric
            or receipt.get("direction") != gate["direction"]
            or receipt.get("target_area") != contract["target_area"]
        ):
            return None
    log = get(prefix + "log.jsonl") or b""
    trials = [_trial(line) for line in log.splitlines()]
    if raw is None:
        if not trials:
            return None
        receipt = _historical(contract, trials)
    path = receipt["contract_path"]
    target = (
        path.removesuffix("/experiment.yaml")
        if path.endswith("/experiment.yaml")
        else contract["target_area"]
    )
    for prefix in (
        "projects/factory/",
        "projects/home-cluster/platform/substrate/",
        "projects/session-mesh/",
    ):
        if target.startswith(prefix):
            target = target.removeprefix(prefix)
            break
    names = [metric, *(g["metric"] for g in guards)]

    def metrics(field):
        values = receipt[field] or {}
        return {name: values[name] for name in names if name in values}

    run = dict(
        id=identifier,
        issueKey=key,
        target=target,
        contractPath=path,
        metric=metric,
        direction=gate["direction"],
        guards=guards,
        outcome=receipt["outcome"],
        stopReason=receipt["stop_reason"],
        baselineMetrics=metrics("baseline_metrics"),
        bestMetrics=metrics("best_metrics"),
        trialsSubmitted=receipt["trials_submitted"],
        trialsKept=receipt["trials_kept"],
        totalMicrodollars=receipt["total_microdollars"],
        trials=trials,
    )
    for field in ("baselineMetric", "bestMetric"):
        if metric in run[field + "s"]:
            run[field] = run[field + "s"][metric]
    for field, name in (
        ("started_at", "startedAt"),
        ("finished_at", "finishedAt"),
        ("delta_pct", "deltaPct"),
    ):
        if receipt.get(field) is not None:
            run[name] = receipt[field]
    if pull and receipt.get("pr_number", pull["number"]) == pull["number"]:
        run.update(
            prNumber=pull["number"],
            prState=pull["state"],
            prTitle=pull["title"],
            outcome="pr_" + pull["state"],
        )
        # Opening the pull request is the final action of a successful workflow.
        run.setdefault("finishedAt", pull["createdAt"])
    elif receipt.get("pr_number"):
        # Do not publish a private link or infer the current state from a receipt.
        return None
    return run


def _redacted(value, users):
    if isinstance(value, str):
        return redact(value, users)
    if isinstance(value, list):
        return [_redacted(item, users) for item in value]
    if isinstance(value, dict):
        return {key: _redacted(item, users) for key, item in value.items()}
    return value


_PRIVATE_KEY = re.compile(r"(?<![A-Za-z0-9])INTSEC-[1-9][0-9]*(?![A-Za-z0-9])")


def visible(run, allowed):
    """Check references in free text too, including titles from an older cycle."""
    text = "\n".join(_strings(run))
    return (
        run["issueKey"] in allowed
        and ID.fullmatch(run["id"])
        and run["id"].rsplit("-", 1)[0] == run["issueKey"]
        and github_source.named_keys("HOME", text) <= allowed
        and _PRIVATE_KEY.search(text) is None
    )


def document(get, allowed, users, facts, now, scan=gitleaks):
    """Read only ledgers whose IDs and contracts name the same public issue."""
    pulls = {p["headRefName"]: p for p in facts if "headRefName" in p}
    runs = []
    for identifier in sorted(set(json.loads(get(""))["experiments"])):
        match = ID.fullmatch(identifier)
        if not match or match[1] not in allowed:
            continue
        pull = pulls.get("factory/exp-" + identifier.lower())
        if pull and not allowed.issuperset(pull["names"]):
            continue
        run = _run(get, identifier, match[1], pull)
        if run and visible(run, allowed):
            runs.append(_redacted(run, users))
    flagged = scan([encode(run) for run in runs])
    return dict(
        version=1,
        kind="experiments",
        generatedAt=now.astimezone(timezone.utc)
        .isoformat(timespec="seconds")
        .replace("+00:00", "Z"),
        runs=[run for index, run in enumerate(runs) if index not in flagged],
    )
