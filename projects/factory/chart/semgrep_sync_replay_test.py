"""Replay the counterexamples of specs/semgrep_sync.tla on the real script.

The first line of a schedule is a trace of semgrep_sync_bug_<name>.cfg, up to
the step that breaks the invariant there. It is the trace that TLC prints, and
for some bugs also a second one. The rest goes on past that step. The world
checks the invariants of the model after every step.
"""

from pathlib import Path
from random import Random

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
        "fixed_stays_silent",
        """Poll 1 open, Drain 1, SaveEntry 1, Post 1 refused, Poll 1 fixed, Drain 1,
        SaveEntry 1, Post 1, AlertNew 1, GroupWait, Poll 1 fixed, Drain 1, Patch 1""",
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


POLLS = ["open", "open", "open full", "open other", "fixed"]
POLLS += ["missing", "missing soon", "missing full"]
ANSWERS = {
    "drain": ("Drain", ["", "", "", "down"]),
    "save": ("SaveEntry", ["", "", "", "full"]),
    "post": ("Post", ["", "", "lost", "refused", "late"]),
    "other": ("OtherFails", [""]),
    "patch": ("Patch", ["", "", "", "refused"]),
    "twin": ("CloseTwin", ["", "", "", "refused"]),
}


def pick(world, random):
    """Return a step that the model allows now. Most steps go well."""
    if random.random() < 0.25:
        outside = ["PowerLoss", "GroupWait", "AlertmanagerRestart"]
        outside += [f"Kill {number}" for number in world.runs]
        outside += ["LatePost", "LatePost drops"] if world.late else []
        outside += ["Damage"] if world.entry.exists() else []
        return random.choice(outside)
    number = random.choice([1, 1, 2])
    if number not in world.runs:
        return f"Poll {number} {random.choice(POLLS)}"
    run = world.runs[number]
    at = run.at
    if isinstance(at, int):
        at = "patch" if at == run.mine else "twin"
    action, answers = ANSWERS[at]
    answer = random.choice(answers)
    return f"{action} {number} {'' if answer == 'late' and world.late else answer}"


@pytest.mark.parametrize("seed", range(150))
def test_random_schedule(world, seed):
    random = Random(seed)
    for _ in range(30):
        world.play(pick(world, random))
    world.settle()
