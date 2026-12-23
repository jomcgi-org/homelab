"""Replay the counterexamples of specs/semgrep_sync.tla on the real script.

The first line of a schedule is a trace of semgrep_sync_bug_<name>.cfg, up to
the step that breaks the invariant there. It is the trace that TLC prints, and
for some bugs also a second one. The rest goes on past that step. The world
checks the invariants of the model after every step.
"""

from pathlib import Path

import pytest

from projects.factory.chart.semgrep_sync_world import World

SCHEDULES = [
    (
        "alert_first",
        """Poll 1 open, Drain 1, SaveEntry 1,
        Kill 1, Poll 1 fixed, Drain 1""",
    ),
    (
        "confirm_early",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1, AlertNew 1, Poll 2 missing, Drain 2,
        AlertmanagerRestart""",
    ),
    (
        "damage_stops_run",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1, Damage, AlertNew 1""",
    ),
    (
        "drop_unposted",
        """Poll 1 missing, Poll 2 open, Drain 2, SaveEntry 2, Drain 1, Post 2,
        Kill 2""",
    ),
    (
        "drop_unposted",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1 late, Poll 1 fixed, Drain 1, LatePost""",
    ),
    (
        "error_stops_run",
        """Poll 1 open other, Drain 1, OtherFails 1,
        SaveEntry 1, Post 1, AlertNew 1""",
    ),
    (
        "no_fsync",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1,
        PowerLoss""",
    ),
    (
        "one_poll_closes",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1, Poll 2 missing,
        Drain 2""",
    ),
    (
        "outage_stops_run",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1 lost, Poll 1 fixed, Drain 1 down,
        Patch 1""",
    ),
    (
        "record_stops_run",
        """Poll 1 open full,
        Drain 1, SaveEntry 1, Post 1, AlertNew 1""",
    ),
    (
        "retry_counts",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1 lost, Poll 1 missing, Poll 2 missing soon,
        Drain 2""",
    ),
    (
        "send_once",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1, AlertNew 1,
        AlertmanagerRestart""",
    ),
    (
        "stale_record",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1, Poll 2 missing, PowerLoss, Poll 1 open, Poll 2 missing,
        Drain 2""",
    ),
    (
        "stale_record",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1 lost, Poll 1 missing, Drain 1, Poll 1 open full, PowerLoss, Poll 1 missing,
        Drain 1""",
    ),
    (
        "twins_stop_run",
        """Poll 1 open, Drain 1, SaveEntry 1, Poll 2 open, Post 1 lost, Drain 2, SaveEntry 2, Post 2 lost, Poll 1 missing,
        Drain 1, CloseTwin 1""",
    ),
]


@pytest.fixture
def world(monkeypatch, tmp_path):
    return World(monkeypatch, tmp_path)


@pytest.mark.parametrize("bug, schedule", SCHEDULES, ids=[bug for bug, _ in SCHEDULES])
def test_counterexample(world, bug, schedule):
    world.play(*(step.strip() for step in schedule.split(",")))
    world.settle()


def test_every_bug_config_has_a_schedule():
    configs = (Path(__file__).parent / "specs").glob("semgrep_sync_bug_*.cfg")
    names = {config.stem.removeprefix("semgrep_sync_bug_") for config in configs}
    assert names == {bug for bug, _ in SCHEDULES}
