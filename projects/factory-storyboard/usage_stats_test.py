from datetime import datetime, timedelta, timezone
import json

import pytest

from usage_stats import UNKNOWN_MODEL, public_model, usage_statistics

# A Wednesday, in the week of 2026-12-07.
CLOSED = datetime(2026, 12, 9, 12, tzinfo=timezone.utc)
COUNTS = ("input_tokens", "cached_input_tokens", "output_tokens")


def run(counts=(1000, 900, 50), model="gpt-6.2-astra", closed_at=CLOSED):
    return dict(
        zip(COUNTS, counts or (None, None, None)),
        run_id=8675309,
        origin="connector",
        model=model,
        arm="secret-arm",
        created_at=CLOSED - timedelta(days=1),
        closed_at=closed_at,
    )


def issue(key, *runs, merged=True):
    return dict(issue_key=key, merged_at=CLOSED if merged else None, runs=runs)


def values(stats):
    """Measured runs, unmeasured runs, unmeasured merged issues."""
    return [
        stats[key]["value"]
        for key in ("usageMeasuredRuns", "usageUnmeasuredRuns", "usageUnmeasuredIssues")
    ]


def test_a_total_adds_input_and_output_over_all_runs_of_the_issue():
    stats, charts = usage_statistics(
        [
            issue("HOME-2", run((400, 0, 10))),
            # The cached 900 is part of the 1000 and is not added again.
            issue("HOME-1", run((1000, 900, 50)), run((200, 100, 5))),
        ]
    )
    assert charts["tokensPerShippedIssue"] == [
        {"label": "HOME-1", "value": 1255},
        {"label": "HOME-2", "value": 410},
    ]
    assert values(stats) == [3, 0, 0]


# invariant: HOME-1941-1
def test_one_unmeasured_run_leaves_out_the_issue_and_counts_it():
    stats, charts = usage_statistics(
        [
            issue("HOME-1", run((1000, 900, 50)), run(None)),
            issue("HOME-2", run((400, 100, 10))),
        ]
    )
    # A partial total for HOME-1 would read as a cheap issue.
    assert charts["tokensPerShippedIssue"] == [{"label": "HOME-2", "value": 410}]
    assert values(stats) == [2, 1, 1]
    # Its measured run is still a measurement of its week and its model.
    assert charts["weeklyCacheHitRate"] == [
        {"label": "Week of 2026-12-07", "value": 100 * 1000 / 1400}
    ]
    assert charts["tokensByModel"] == [{"label": "gpt-6.2-astra", "value": 1460}]


@pytest.mark.parametrize("missing", COUNTS)
def test_a_run_that_lacks_one_count_is_unmeasured(missing):
    stats, charts = usage_statistics([issue("HOME-1", {**run(), missing: None})])
    assert values(stats) == [0, 1, 1]
    assert not any(charts.values())


def test_a_model_with_only_unmeasured_runs_has_no_point():
    stats, charts = usage_statistics(
        [
            issue("HOME-1", run(None, model="model-b"), run(None, model="model-b")),
            issue("HOME-2", run((400, 100, 10), model="model-a")),
        ]
    )
    # A zero would claim that model-b used no tokens.
    assert charts["tokensByModel"] == [{"label": "model-a", "value": 410}]
    assert values(stats) == [1, 2, 1]


def test_only_unmeasured_runs_publish_counts_and_no_points():
    stats, charts = usage_statistics([issue("HOME-1", run(None), run(None))])
    assert not any(charts.values())
    assert values(stats) == [0, 2, 1]


def test_a_measured_zero_is_a_measurement():
    stats, charts = usage_statistics([issue("HOME-1", run((0, 0, 0)))])
    assert charts["tokensPerShippedIssue"] == [{"label": "HOME-1", "value": 0}]
    assert charts["tokensByModel"] == [{"label": "gpt-6.2-astra", "value": 0}]
    # No input to divide by: the week has no rate, and it does not raise.
    assert charts["weeklyCacheHitRate"] == []
    assert values(stats) == [1, 0, 0]


@pytest.mark.parametrize(
    "counts,rate", [((3, 0, 1), 0), ((3, 1, 1), 100 / 3), ((3, 3, 1), 100)]
)
def test_the_cache_rate_stays_in_its_bounds(counts, rate):
    _, charts = usage_statistics([issue("HOME-1", run(counts))])
    assert charts["weeklyCacheHitRate"] == [
        {"label": "Week of 2026-12-07", "value": rate}
    ]


@pytest.mark.parametrize("counts", [(100, 101, 5), (-1, 0, 5), (100, 0, -5)])
def test_counts_that_contradict_each_other_are_unmeasured(counts):
    stats, charts = usage_statistics([issue("HOME-1", run(counts))])
    assert not any(charts.values())
    assert values(stats) == [0, 1, 1]


def test_a_week_weighs_each_input_token_the_same():
    _, charts = usage_statistics(
        [
            issue("HOME-1", run((900, 900, 1))),
            issue("HOME-2", run((100, 0, 1)), merged=False),
        ]
    )
    # The mean of the two run rates would be 50%.
    assert [p["value"] for p in charts["weeklyCacheHitRate"]] == [90]


def test_a_run_belongs_to_the_utc_week_in_which_it_closed():
    sunday = datetime(2026, 12, 13, 23, 59, 59, tzinfo=timezone.utc)
    # Monday 00:30 in UTC+1 is still Sunday in UTC.
    offset = datetime(2026, 12, 14, 0, 30, tzinfo=timezone(timedelta(hours=1)))
    _, charts = usage_statistics(
        [
            issue("HOME-1", run((100, 10, 1), closed_at=sunday)),
            issue("HOME-2", run((100, 30, 1), closed_at=offset)),
            issue("HOME-3", run((100, 50, 1), closed_at=sunday + timedelta(seconds=1))),
            issue("HOME-4", run((100, 70, 1), closed_at=sunday + timedelta(days=21))),
        ]
    )
    # No measured run closed in the week of 2026-12-21, so it has no rate.
    assert charts["weeklyCacheHitRate"] == [
        {"label": "Week of 2026-12-07", "value": 20},
        {"label": "Week of 2026-12-14", "value": 50},
        {"label": "Week of 2026-12-28", "value": 70},
    ]


def test_an_open_run_is_neither_measured_nor_missing():
    stats, charts = usage_statistics(
        [
            # A partial count of an open run is not its total.
            issue("HOME-1", run(), run((10, 5, 1), closed_at=None)),
            issue("HOME-2", run(None, closed_at=None), merged=False),
        ]
    )
    assert values(stats) == [1, 0, 1]
    assert charts["tokensPerShippedIssue"] == []
    assert charts["tokensByModel"] == [{"label": "gpt-6.2-astra", "value": 1050}]


def test_an_issue_without_runs_counts_only_once_it_merges():
    stats, charts = usage_statistics([issue("HOME-1"), issue("HOME-2", merged=False)])
    assert values(stats) == [0, 0, 1]
    assert not any(charts.values())


def test_an_issue_in_progress_adds_to_its_week_and_model_only():
    stats, charts = usage_statistics([issue("HOME-1", run(), merged=False)])
    assert charts["tokensPerShippedIssue"] == []
    assert [p["value"] for p in charts["weeklyCacheHitRate"]] == [90]
    assert charts["tokensByModel"] == [{"label": "gpt-6.2-astra", "value": 1050}]
    assert values(stats) == [1, 0, 0]


@pytest.mark.parametrize(
    "model",
    [
        None,
        "",
        "agent@example.com",
        "https://user:pass@example.com",
        "http://broker.example.com/v1",
        "broker.example.com/gpt",
        "broker:8080/gpt",
        "broker:8080",
        "192.0.2.7:8080",
        "192.0.2.7",
        "home/agent/gpt",
        "gpt-6.2 (private preview)",
        "gpt-6.2\n",
        "x" * 65,
    ],
)
def test_text_that_is_no_model_id_stays_private(model):
    _, charts = usage_statistics(
        [
            issue("HOME-1", run((100, 0, 1), model=model)),
            issue("HOME-2", run((200, 0, 2), model=None)),
        ]
    )
    assert charts["tokensByModel"] == [{"label": UNKNOWN_MODEL, "value": 303}]


@pytest.mark.parametrize(
    "model",
    [
        "gpt-6.2-astra",
        "claude-opus-5-5",
        "claude-opus-5-6",
        "qwen2.5-72b",
        "deepseek/deepseek-v4.1-flash-1017",
        "openrouter/vendor:free",
        "x" * 64,
    ],
)
def test_a_model_id_publishes_as_it_is(model):
    _, charts = usage_statistics([issue("HOME-1", run(model=model))])
    assert charts["tokensByModel"] == [{"label": model, "value": 1050}]


@pytest.mark.parametrize(
    "key",
    [
        "HOME-2",
        "A-1",
        "B2-123",
        "vendor/DEMO-104",
        "vendor/HOME-4-preview",
        "vendor/home-004-preview",
        "Home-04",
        "HOME-2/model",
        "vendor/model:A-1",
    ],
)
def test_an_issue_key_is_no_model_id(key):
    assert public_model(key) == UNKNOWN_MODEL


def test_models_are_in_order_of_use_and_unknown_is_last():
    models = ["model-c", "model-b", "model-a", "model-c"] + [None] * 3
    _, charts = usage_statistics(
        [issue(f"HOME-{n}", run((100, 0, 1), model=m)) for n, m in enumerate(models, 1)]
    )
    assert charts["tokensByModel"] == [
        {"label": "model-c", "value": 202},
        {"label": "model-a", "value": 101},
        {"label": "model-b", "value": 101},
        {"label": UNKNOWN_MODEL, "value": 303},
    ]


def test_run_identity_never_reaches_the_public_series():
    public = json.dumps(usage_statistics([issue("HOME-1", run(), run(None))]))
    for private in ("8675309", "secret-arm", "connector", "origin", "run_id"):
        assert private not in public


def bucket(day, model, counts):
    return dict(zip(COUNTS, counts), day=day, model=model, sessions=2)


def test_t3_usage_adds_to_the_weeks_and_the_models_only():
    issues = [issue("HOME-1", run((1000, 900, 50)), run(None))]
    base_stats, base_charts = usage_statistics(issues)
    extra = [
        # The Sunday of the week of the run, and the Monday after it.
        bucket("2026-12-13", "gpt-6.2-astra", (1000, 100, 10)),
        bucket("2026-12-14", "claude-opus-5-6", (400, 300, 5)),
        bucket("2026-12-16", "Not recorded", (60, 60, 0)),
        # The form of a model ID is not enough for the T3 usage.
        bucket("2026-12-16", "team/project", (40, 40, 1)),
    ]
    stats, charts = usage_statistics(issues, extra)
    assert charts == {
        "tokensPerShippedIssue": base_charts["tokensPerShippedIssue"],
        "weeklyCacheHitRate": [
            {"label": "Week of 2026-12-07", "value": 50},
            {"label": "Week of 2026-12-14", "value": 80},
        ],
        "tokensByModel": [
            {"label": "gpt-6.2-astra", "value": 1050 + 1010},
            {"label": "claude-opus-5-6", "value": 405},
            {"label": UNKNOWN_MODEL, "value": 101},
        ],
    }
    # The counts of runs and issues stay the counts of the coder runs.
    assert stats.pop("t3Tokens") == {
        "label": "Tokens of T3 Code sessions on a workstation",
        "value": 1516,
        "unit": "tokens",
    }
    assert stats == base_stats
    assert values(stats) == [1, 1, 1]


@pytest.mark.parametrize("extra", [None, []])
def test_no_t3_usage_changes_nothing(extra):
    issues = [issue("HOME-1", run())]
    assert usage_statistics(issues, extra) == usage_statistics(issues)
    assert "t3Tokens" not in usage_statistics(issues, extra)[0]


def test_empty_public_issue_set():
    stats, charts = usage_statistics([])
    assert values(stats) == [0, 0, 0]
    assert charts == {
        "tokensPerShippedIssue": [],
        "weeklyCacheHitRate": [],
        "tokensByModel": [],
    }
