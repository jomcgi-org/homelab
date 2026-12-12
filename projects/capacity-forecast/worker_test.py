"""Verify that a configured target receives the right historical signals."""

from contextlib import redirect_stderr
from http.server import HTTPServer
from io import StringIO
from threading import Thread
from urllib.request import urlopen
from unittest.mock import Mock, patch

import numpy as np

from worker import (
    HORIZONS,
    STEP,
    MetricsHandler,
    collect_profiles,
    forecast_points,
    render_metrics,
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


def test_metrics_scrape_is_quiet():
    with HTTPServer(("127.0.0.1", 0), MetricsHandler) as server:
        thread = Thread(target=server.handle_request)
        with redirect_stderr(StringIO()) as log:
            thread.start()
            with urlopen(
                f"http://127.0.0.1:{server.server_port}/metrics", timeout=5
            ) as response:
                assert response.status == 200
                assert b"# HELP" in response.read()
            thread.join()
        assert log.getvalue() == ""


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
    test_configured_target_joins_pod_and_shared_signals_on_the_time_grid()
    test_unavailable_optional_signal_keeps_memory_forecast()
    test_metrics_scrape_is_quiet()
    test_sparse_zero_history_and_nonfinite_predictions()
