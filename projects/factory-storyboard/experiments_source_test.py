"""The experiment reader can project only public facts of an allowed ledger."""

from datetime import UTC, datetime
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import threading
from unittest.mock import Mock
from urllib.error import HTTPError

import pytest

import experiments_source as source
import publisher
import public_schema

NOW = datetime(2026, 12, 31, tzinfo=UTC)
CONTRACT = b"""schema: experiment_contract_v1
issue_key: HOME-7
target_area: projects/factory/discord/render
benchmark_gate:
  metric: cycles
  direction: min
  guard_metrics:
    - {metric: allocs, max_regression_pct: 2}
  cmd: private
evaluator:
  holdout: {name: private}
"""
TRIAL = dict(
    trial=1,
    explorer="e1",
    hypothesis="Ask joe@example.test about user-a",
    gate1_status="pass",
    gate2_metric=80,
    baseline_metric=100,
    delta_pct=-20,
    decision="kept",
    microdollars=7,
    candidate_sha="private",
    trace="private",
)
RECEIPT = dict(
    schema="experiment_outcome_v1",
    exp_id="HOME-7-abc",
    issue_key="HOME-7",
    target_area="projects/factory/discord/render",
    metric="cycles",
    direction="min",
    contract_path="projects/factory/discord/render/experiment.yaml",
    outcome="pr_open",
    pr_number=12,
    pr_url="private",
    stop_reason="user-a",
    baseline_metrics={"cycles": 110, "allocs": 6, "private": 7},
    best_metrics={"cycles": 88, "allocs": 5},
    delta_pct=-20,
    trials_submitted=3,
    trials_kept=1,
    total_microdollars=42,
    started_at="2026-12-23T10:00:00Z",
    finished_at="2026-12-23T11:00:00Z",
)
PR = dict(
    headRefName="factory/exp-home-7-abc",
    state="merged",
    number=12,
    title="By user-a",
    names=["HOME-7"],
    createdAt="2026-12-23T11:00:01Z",
)


def no_secrets(bodies):
    return set()


def document(
    *, contract=CONTRACT, trials=(TRIAL,), receipt=None, pulls=(), scan=no_secrets
):
    objects = {
        "": b'{"experiments":["HOME-7-abc","HOME-8-abc","OTHER-1-abc","replay-holdout","../"]}',
        "/HOME-7-abc/contract.yaml": contract,
        "/HOME-7-abc/outcome.json": publisher.encode(receipt) if receipt else None,
        "/HOME-7-abc/log.jsonl": b"".join(publisher.encode(t) + b"\n" for t in trials)
        or None,
    }
    doc = source.document(objects.__getitem__, {"HOME-7"}, ["user-a"], pulls, NOW, scan)
    assert public_schema.broken_rule("experiments", publisher.encode(doc)) is None
    return doc


@pytest.mark.parametrize("state", ["open", "closed", "merged", None])
def test_history_joins_the_exact_branch_and_uses_only_kept_trials(state):
    pulls = [dict(PR, headRefName="factory/exp-home-7-aaa")]
    if state:
        pulls.append(dict(PR, state=state))
    discarded = dict(
        TRIAL, trial=2, decision="discarded_guard_regression", gate2_metric=20
    )
    failed = dict(
        TRIAL,
        trial=3,
        decision="discarded_gate1",
        gate1_status="fail",
        gate1_failed_check="unit",
        gate2_metric=None,
        baseline_metric=None,
        delta_pct=None,
    )
    (run,) = document(trials=[TRIAL, discarded, failed], pulls=pulls)["runs"]
    assert run["target"] == "discord/render"
    assert run["guards"] == [{"metric": "allocs", "maxRegressionPct": 2}]
    assert run["outcome"] == ("pr_" + state if state else "no_pr")
    assert run.get("prNumber") == (12 if state else None)
    assert run.get("prTitle") == ("By [redacted]" if state else None)
    assert run.get("finishedAt") == (PR["createdAt"] if state else None)
    assert "startedAt" not in run and run["stopReason"] == "unknown"
    assert (run["baselineMetric"], run["bestMetric"], run["deltaPct"]) == (100, 80, -20)
    assert (run["trialsSubmitted"], run["trialsKept"], run["totalMicrodollars"]) == (
        3,
        1,
        21,
    )
    assert run["trials"][0]["hypothesis"] == "Ask [redacted] about [redacted]"
    assert run["trials"][2]["gate1FailedCheck"] == "unit"
    assert "gate2Metric" not in run["trials"][2]
    assert "private" not in json.dumps(run)


def test_max_history_and_no_improvement():
    contract = CONTRACT.replace(b"direction: min", b"direction: max")
    (run,) = document(
        contract=contract,
        trials=[dict(TRIAL, gate2_metric=150), dict(TRIAL, trial=2, gate2_metric=120)],
    )["runs"]
    assert (run["bestMetric"], run["deltaPct"]) == (150, 50)
    (run,) = document(trials=[dict(TRIAL, decision="discarded_no_improvement")])["runs"]
    assert run["bestMetric"] == run["baselineMetric"] == 100
    assert run["deltaPct"] == 0
    assert document(trials=[])["runs"] == []


def test_receipt_has_priority_over_the_log_and_github_has_current_state():
    (run,) = document(receipt=RECEIPT, pulls=[PR])["runs"]
    assert run["outcome"] == "pr_merged" and run["prState"] == "merged"
    assert run["totalMicrodollars"] == 42 and run["trialsSubmitted"] == 3
    assert run["baselineMetrics"] == {"cycles": 110, "allocs": 6}
    assert run["bestMetrics"] == {"cycles": 88, "allocs": 5}
    assert run["stopReason"] == "[redacted]"
    assert run["finishedAt"] == RECEIPT["finished_at"]
    assert "private" not in json.dumps(run)


@pytest.mark.parametrize("outcome", ["baseline_failed", "stopped", "no_pr"])
def test_unmeasured_terminal_run_has_no_invented_points(outcome):
    receipt = dict(
        RECEIPT,
        pr_number=0,
        outcome=outcome,
        baseline_metrics=None,
        best_metrics=None,
        delta_pct=None,
        trials_submitted=0,
        trials_kept=0,
        total_microdollars=0,
    )
    (run,) = document(receipt=receipt, trials=[])["runs"]
    assert run["outcome"] == outcome and run["trials"] == []
    assert not {"baselineMetric", "bestMetric", "deltaPct", "prNumber"} & run.keys()


def test_visibility_must_agree_across_all_sources():
    assert document(contract=CONTRACT.replace(b"issue_key: HOME-7", b""))["runs"] == []
    assert document(receipt={"schema": "experiment_outcome_v1"})["runs"] == []
    for other in ("HOME-8", "INTSEC-1", "intsec-12", "INTSEC-012"):
        if other.isupper() and "-0" not in other:
            assert (
                document(contract=CONTRACT.replace(b"HOME-7", other.encode()))["runs"]
                == []
            )
            assert (
                document(receipt=dict(RECEIPT, issue_key=other), pulls=[PR])["runs"]
                == []
            )
        assert document(trials=[dict(TRIAL, hypothesis=other)])["runs"] == []
    assert document(pulls=[dict(PR, names=["HOME-7", "HOME-8"])])["runs"] == []
    assert (
        document(receipt=dict(RECEIPT, exp_id="HOME-7-aaa"), pulls=[PR])["runs"] == []
    )
    (tech_run,) = document(
        trials=[dict(TRIAL, hypothesis="Skip SHA-256 and UTF-8 work (RFC-4)")]
    )["runs"]
    assert "SHA-256" in tech_run["trials"][0]["hypothesis"]


def test_every_public_string_is_scanned_and_the_write_is_independent(monkeypatch):
    if binary := os.environ.get("GITLEAKS_BIN"):
        monkeypatch.setenv(
            "PATH", str(Path(binary).resolve().parent) + os.pathsep + os.environ["PATH"]
        )
    secret = "ghp_" + "6rQ0cV2qN5mHt8ZkFx9AbR3WgY4DuL7PjE1s"
    doc = document(trials=[dict(TRIAL, hypothesis=secret)], scan=publisher.gitleaks)
    assert not doc["runs"]
    store = Mock()
    doc = document(pulls=[PR])
    publisher.publish_experiments(store, "public", doc)
    store.put_object.assert_called_once_with(
        Bucket="public",
        Key="experiments.json",
        Body=publisher.encode(doc),
        ContentType="application/json",
    )
    doc["runs"][0]["prTitle"] = secret
    with pytest.raises(ValueError, match="secret detected"):
        publisher.publish_experiments(store, "public", doc)
    doc["runs"][0]["trace"] = "x"
    with pytest.raises(ValueError, match="additionalProperties"):
        publisher.publish_experiments(store, "public", doc, scan=no_secrets)
    assert store.put_object.call_count == 1


def test_reader_sends_only_the_projected_token_and_refuses_redirects(
    tmp_path, monkeypatch
):
    calls = []

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            calls.append((self.path, self.headers.get("Authorization")))
            if self.path == source.ROOT:
                self.send_response(200)
            elif self.path.endswith("outcome.json"):
                self.send_response(404)
            else:
                self.send_response(302)
                self.send_header("Location", "/other")
            self.end_headers()

    token = tmp_path / "token"
    monkeypatch.setattr(source, "TOKEN", token)
    token.write_text("first\n")
    with HTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            get = source.reader(f"http://127.0.0.1:{server.server_port}")
            assert get("") == b""
            token.write_text("next")
            assert get("/HOME-7-abc/outcome.json") is None
            with pytest.raises(HTTPError):
                get("/HOME-7-abc/log.jsonl")
        finally:
            server.shutdown()
            thread.join()
    assert calls == [
        (source.ROOT, "Bearer first"),
        (source.ROOT + "/HOME-7-abc/outcome.json", "Bearer next"),
        (source.ROOT + "/HOME-7-abc/log.jsonl", "Bearer next"),
    ]


@pytest.mark.parametrize(
    "area,mode,target",
    [
        ("projects/session-mesh/envoy-module", "offline", "envoy-module"),
        (
            "projects/home-cluster/platform/substrate/egress-scan",
            "offline",
            "egress-scan",
        ),
        ("projects/factory/v2/worker/review", "offline", "v2/worker/review"),
        ("projects/factory/v2/worker/review", "broker_replay", "reviewer/eval"),
    ],
)
def test_historical_contract_locations(area, mode, target):
    contract = CONTRACT.replace(
        b"projects/factory/discord/render", area.encode()
    ).replace(b"evaluator:", b"evaluator:\n  mode: " + mode.encode())
    (run,) = document(contract=contract)["runs"]
    assert run["target"] == target
    assert run["contractPath"].endswith("/" + target + "/experiment.yaml")
