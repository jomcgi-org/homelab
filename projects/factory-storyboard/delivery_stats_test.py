from datetime import datetime, timedelta, timezone

from delivery_stats import delivery_statistics


def test_statistics_include_idle_weeks_and_weight_each_merge_once():
    created = datetime(2026, 11, 2, tzinfo=timezone.utc)
    rows = [
        dict(
            issue_key=f"HOME-{i}",
            pr_number=i,
            created_at=created,
            merged_at=created + timedelta(hours=hours) if hours else None,
            state=state,
            review_rounds=rounds,
            reverted_at=None,
        )
        for i, (hours, rounds, state) in enumerate(
            [
                (2, 0, "Shipped"),
                (4, 0, "Shipped"),
                (336, 2, "Shipped"),
                (None, 0, "In review"),
                (None, 0, "Stopped"),
            ]
        )
    ]
    rows[0]["reverted_at"] = created + timedelta(hours=12)
    stats, charts = delivery_statistics(reversed(rows), created + timedelta(days=1))
    assert stats["sevenDayMerges"]["value"] == 2
    assert stats["changeFailureRate"]["value"] == 50
    assert stats["restoreHours"]["value"] == 10
    assert [p["value"] for p in charts["shippedPerWeek"]] == [2, 0, 1]
    assert [p["value"] for p in charts["firstPassReviewRate"]] == [100, 0]
    assert stats["mergeHours"]["value"] == 114
    assert stats["reviewRounds"]["value"] == 5 / 3
    assert stats["firstPass"]["value"] == 200 / 3
    assert stats["active"]["value"] == 1
    assert stats["shipped"]["value"] == 3
    del rows[0]["reverted_at"]
    legacy, _ = delivery_statistics(rows, created + timedelta(days=1))
    assert legacy["sevenDayMerges"]["value"] == 2
    assert "changeFailureRate" not in legacy
    assert "restoreHours" not in legacy


def test_empty_public_issue_set():
    stats, charts = delivery_statistics([], datetime.now(timezone.utc))
    assert set(stats) == {"active", "shipped"}
    assert all(not points for points in charts.values())


def test_no_merges_in_window_preserves_historical_delivery():
    captured = datetime(2026, 11, 12, tzinfo=timezone.utc)
    merged = captured - timedelta(days=8)
    row = dict(
        issue_key="HOME-1",
        created_at=merged - timedelta(hours=2),
        merged_at=merged,
        state="Shipped",
        pr_number=1,
        review_rounds=0,
        reverted_at=None,
    )
    stats, charts = delivery_statistics([row], captured)
    assert stats["shipped"]["value"] == 1
    assert charts["issueToMergeHours"] == [{"label": "HOME-1", "value": 2}]
    assert {"sevenDayMerges", "changeFailureRate", "restoreHours"}.isdisjoint(stats)
