"""Verify that a configured target receives the right historical signals."""

from contextlib import redirect_stderr
from http.client import IncompleteRead
from io import StringIO
import json
import os
import signal
import socket
import subprocess
import sys
import time
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlsplit
from urllib.request import urlopen
from unittest.mock import Mock, patch

import numpy as np

from worker import (
    HORIZONS,
    STEP,
    MetricsHandler,
    collect_profiles,
    forecast_points,
    main,
    render_metrics,
    run_batch,
    serve,
)

END = 604800
PROFILE = {
    "namespace": "trial",
    "workload": "example",
    "target": "configured_memory_query",
    "past_covariates": ["configured_cpu_query", "configured_queue_query"],
    "min_samples": 6,
}


def samples(value):
    return [(END - delta * STEP, str(value)) for delta in range(5, -1, -1)]


def test_configured_target_joins_pod_and_shared_signals_on_the_time_grid():
    # The CPU signal has a gap and another pod's data. Both must stay separate
    # from the target and the workload-wide queue signal.
    cpu = samples(3)
    cpu.insert(0, (END - 6 * STEP, "3"))
    cpu.pop(-2)
    inputs = {
        PROFILE["target"]: {"pod-a": samples(650), "short": samples(650)[-1:]},
        "configured_cpu_query": {"pod-a": cpu, "pod-b": samples(99)},
        "configured_queue_query": {"": samples(4)},
    }
    model = Mock()
    model.forecast.return_value.quantile.return_value = np.full(HORIZONS, 700)

    with patch(
        "worker.read_history", side_effect=lambda _, __, query: inputs[query]
    ) as read:
        with redirect_stderr(StringIO()) as log:
            points = collect_profiles(model, "http://prometheus", [PROFILE], END)

    assert log.getvalue().splitlines() == [
        "Forecast batch profile=trial/example series=2 skipped_too_few_samples=1"
    ]
    assert [call.args[2] for call in read.call_args_list] == list(inputs)
    (observed,) = model.forecast.call_args.args
    np.testing.assert_array_equal(observed[-6:], [650] * 6)
    past = model.forecast.call_args.kwargs["past_covariates"]
    np.testing.assert_equal(past[0, :, -6:], [[3, 3, 3, 3, np.nan, 3], [4] * 6])
    assert model.forecast.call_args.kwargs["prediction_length"] == 6
    assert len(points) == 12
    assert (
        'namespace="trial",workload="example",pod="pod-a",policy="timestral"'
        in render_metrics(points, END)
    )


def test_unavailable_optional_signal_keeps_memory_forecast():
    model = Mock()
    model.forecast.return_value.quantile.return_value = np.full(HORIZONS, 700)

    def history(_url, _end, query):
        if query == PROFILE["target"]:
            return {"pod-a": samples(650)}
        raise TimeoutError("forecast signal unavailable")

    with patch("worker.read_history", side_effect=history):
        points = collect_profiles(model, "http://prometheus", [PROFILE], END)

    assert model.forecast.call_args.kwargs["past_covariates"] is None
    assert len(points) == 12


def test_a_bad_reply_costs_only_its_own_query():
    row = {"metric": {"pod": "pod-a"}, "values": samples(650)}
    data = {"resultType": "matrix", "result": [row]}
    good = json.dumps({"status": "success", "data": data}).encode()
    model = Mock()
    model.forecast.return_value.quantile.return_value = np.full(HORIZONS, 700)
    profiles = [{**PROFILE, "workload": name, "target": name} for name in ("bad", "ok")]

    for bad in (b"null", b'{"status": "success"}', IncompleteRead(b"")):

        def reply(url, timeout):
            (query,) = parse_qs(urlsplit(url).query)["query"]
            body = bad if query in ("bad", "configured_cpu_query") else good
            read = Mock(side_effect=[body])
            return Mock(__enter__=lambda _: Mock(read=read), __exit__=lambda *_: None)

        with patch("worker.urlopen", reply), redirect_stderr(StringIO()) as log:
            points = collect_profiles(model, "http://prometheus", profiles, END)
        # The second profile keeps its memory history and its other signal.
        assert {dict(point.labels)["workload"] for point in points} == {"ok"}
        assert model.forecast.call_args.kwargs["past_covariates"].shape[1] == 1
        assert "Profile unavailable for bad: " in log.getvalue()
        assert "Optional signal unavailable: " in log.getvalue()


def test_a_failed_forecast_costs_only_its_own_pod():
    forecast = Mock()
    forecast.quantile.return_value = np.full(HORIZONS, 700)
    model = Mock(**{"forecast.side_effect": [TypeError("model"), forecast]})
    history = {"pod-a": samples(650), "pod-b": samples(650)}
    profile = {**PROFILE, "past_covariates": []}
    with patch("worker.read_history", return_value=history):
        with redirect_stderr(StringIO()) as log:
            points = collect_profiles(model, "http://prometheus", [profile], END)
    assert {dict(point.labels)["pod"] for point in points} == {"pod-b"}
    assert "Forecast unavailable for example/pod-a: TypeError" in log.getvalue()


def test_a_profile_without_a_query_stops_the_start():
    # The loop survives a failed query, so only the start can show this mistake.
    no_target = {key: value for key, value in PROFILE.items() if key != "target"}
    no_signals = {**PROFILE, "past_covariates": None}
    started = AssertionError("the worker started")
    for profile in (no_target, no_signals, {**PROFILE, "target": 5}):
        env = {"PROMETHEUS_URL": "http://prometheus"}
        env["FORECAST_PROFILES"] = json.dumps([profile])
        with patch.dict(os.environ, env), patch("worker.TimestralForecaster"):
            with patch("worker.serve", side_effect=started):
                try:
                    main()
                except (KeyError, TypeError, ValueError):
                    pass


def get(server, path):
    try:
        with urlopen(
            f"http://127.0.0.1:{server.server_port}{path}", timeout=5
        ) as reply:
            return reply.status, reply.read().decode()
    except HTTPError as error:
        return error.code, ""


def test_a_silent_client_does_not_block_a_scrape():
    with serve(("127.0.0.1", 0)) as server, redirect_stderr(StringIO()) as log:
        with socket.create_connection(("127.0.0.1", server.server_port)):
            status, body = get(server, "/metrics")
        assert status == 200 and "# HELP" in body
        # A scrape every 30 seconds must not fill the log.
        assert log.getvalue() == ""
        server.shutdown()
    assert MetricsHandler.timeout


def test_a_stalled_loop_fails_the_liveness_probe():
    with serve(("127.0.0.1", 0)) as server, redirect_stderr(StringIO()):
        for age, status in ((0, 200), (2 * STEP, 200), (3 * STEP + 1, 503)):
            ended = time.monotonic() - age
            with patch.object(MetricsHandler, "last_batch", ended):
                assert get(server, "/healthz")[0] == status
                # The scrape still works, and it shows the age of the last batch.
                shown = get(server, "/metrics")[1].split("batch_age_seconds ")[-1]
            assert age <= float(shown) < age + STEP
        server.shutdown()


def test_a_batch_without_any_forecast_still_counts_as_a_batch():
    # A restart does not help while Prometheus is down.
    start = time.monotonic()
    with patch.object(MetricsHandler, "points", ("old",)):
        with patch.object(MetricsHandler, "last_batch", 0), redirect_stderr(StringIO()):
            run_batch(Mock(), "http://127.0.0.1:1", [PROFILE])
            assert MetricsHandler.points == ()
            assert start <= MetricsHandler.last_batch <= time.monotonic()


def test_sigterm_ends_the_worker():
    program = """
import worker
from unittest.mock import Mock
serve = worker.serve
worker.serve = lambda _: serve(("127.0.0.1", 0))
worker.TimestralForecaster = Mock()
worker.main()
"""
    profile = {"namespace": "trial", "workload": "example", "target": "up"}
    env = {"PROMETHEUS_URL": "http://127.0.0.1:1", "PYTHONPATH": ":".join(sys.path)}
    env["FORECAST_PROFILES"] = json.dumps([profile])
    with subprocess.Popen(
        [sys.executable, "-c", program], env=env, stderr=subprocess.PIPE, text=True
    ) as process:
        # The first batch ends, and the loop then waits for the next slot.
        assert any("Profile unavailable" in line for line in process.stderr)
        process.send_signal(signal.SIGTERM)
        try:
            assert process.wait(timeout=10) == 0
        finally:
            process.kill()


def test_sparse_zero_history_and_nonfinite_predictions():
    history = [(END - 3 * STEP, "0"), (END - STEP, "NaN"), (END, "0")]
    model = Mock()
    model.forecast.return_value.quantile.return_value = np.array(
        [-1000, np.nan, 12, np.inf, 0, 9000]
    )
    points = forecast_points(model, history, END, (), min_samples=2)
    (observed,) = model.forecast.call_args.args
    np.testing.assert_equal(observed[-4:], [0, np.nan, np.nan, 0])
    assert [(p.horizon, p.budget) for p in points if p.policy == "timestral"] == [
        (STEP, 0),
        (3 * STEP, 12),
        (5 * STEP, 0),
        (6 * STEP, 9000),
    ]
    assert [p.budget for p in points if p.policy == "baseline"] == [0] * HORIZONS


if __name__ == "__main__":
    for name, test in list(globals().items()):
        if name.startswith("test_"):
            test()
