"""Unit tests for the storyboard reads of the connector views."""

from contextlib import closing
import sqlite3

import pytest

import connector_source


class _Cursor(sqlite3.Cursor):
    def execute(self, sql, params=()):
        return super().execute(sql.replace("%s", "?"), params)

    def fetchone(self):
        row = super().fetchone()
        return dict(row) if row is not None else None

    def fetchall(self):
        return [dict(row) for row in super().fetchall()]


@pytest.fixture
def db():
    """The five views as empty tables. SQLite resolves the names and columns."""
    with closing(sqlite3.connect(":memory:")) as db:
        db.row_factory = sqlite3.Row
        db.executescript("""
            ATTACH ':memory:' AS public;
            CREATE TABLE public.storyboard_delivery (
                itsaplan_project, issue_id, issue_key, state, review_rounds,
                pr_number, merged_at, reverted_at
            );
            CREATE TABLE public.storyboard_prose_messages (
                itsaplan_project, issue_id, session_id, task_id, finished_at,
                journal_attempt, first_event, text
            );
            CREATE TABLE public.storyboard_pull_requests (
                itsaplan_project, issue_id, pr_number, title, opened_at
            );
            CREATE TABLE public.storyboard_reviews (
                itsaplan_project, issue_id, pr_number, head_sha, conclusion,
                title, summary, completed_at, review_round
            );
            CREATE TABLE public.storyboard_run_usage (
                itsaplan_project, issue_id, run_id, origin, model, arm,
                input_tokens, cached_input_tokens, output_tokens, created_at,
                closed_at
            );
        """)
        yield db


def test_only_the_token_metrics_need_the_usage_view(db):
    cursor = db.cursor(_Cursor)
    connector_source.check_views(cursor, True)
    db.execute("DROP TABLE public.storyboard_run_usage")
    connector_source.check_views(cursor, False)
    with pytest.raises(sqlite3.OperationalError, match="storyboard_run_usage"):
        connector_source.check_views(cursor, True)


def test_each_read_takes_one_issue_of_home(db):
    db.executescript("""
        INSERT INTO public.storyboard_delivery VALUES
            ('HOME', 4, 'HOME-4', 'done', 1, 40, 'm4', NULL),
            ('HOME', 5, 'HOME-5', 'review', 0, 50, NULL, NULL),
            ('HOME', 6, 'OTHER-6', 'review', 0, 60, NULL, NULL),
            ('OTHER', 4, 'OTHER-4', 'review', 0, 41, NULL, NULL);
        INSERT INTO public.storyboard_prose_messages VALUES
            ('HOME', 4, 's', 'b', '2026-12-14T10:00:00Z', 1, 1, 'fourth'),
            ('HOME', 4, 's', 'a', '2026-12-14T09:00:00Z', 2, 1, 'third'),
            ('HOME', 4, 's', 'a', '2026-12-14T09:00:00Z', 1, 7, 'second'),
            ('HOME', 4, 's', 'a', '2026-12-14T09:00:00Z', 1, 2, 'first'),
            ('HOME', 5, 't', 'a', '2026-12-14T09:00:00Z', 1, 1, 'other issue'),
            ('OTHER', 4, 'u', 'a', '2026-12-14T09:00:00Z', 1, 1, 'other project');
        INSERT INTO public.storyboard_pull_requests VALUES
            ('HOME', 4, 40, 'Fix it', '2026-12-14T08:00:00Z'),
            ('HOME', 5, 50, 'Other issue', NULL),
            ('OTHER', 4, 41, 'Other project', NULL);
        INSERT INTO public.storyboard_reviews VALUES
            ('HOME', 4, 40, 'late', 'success', 'Clean', '', '2026-12-14T11:00:00Z', 2),
            ('HOME', 4, 40, 'early', 'failure', 'Fix', '', '2026-12-14T10:00:00Z', 1),
            ('HOME', 5, 50, 'five', 'failure', 'Fix', '', '2026-12-14T10:00:00Z', 1),
            ('OTHER', 4, 41, 'other', 'failure', 'Fix', '', '2026-12-14T10:00:00Z', 1);
    """)
    cursor = db.cursor(_Cursor)
    assert connector_source.delivery(cursor, "HOME", 4) == {
        "issue_key": "HOME-4",
        "state": "done",
        "review_rounds": 1,
        "pr_number": 40,
        "merged_at": "m4",
        "reverted_at": None,
    }
    assert [
        row["text"] for row in connector_source.session_messages(cursor, "HOME", 4)
    ] == ["first", "second", "third", "fourth"]
    assert connector_source.pull_requests(cursor, "HOME", 4) == [
        {"pr_number": 40, "title": "Fix it", "opened_at": "2026-12-14T08:00:00Z"}
    ]
    assert [row["head_sha"] for row in connector_source.reviews(cursor, "HOME", 4)] == [
        "early",
        "late",
    ]

    # No row, and a row with the key of another project.
    assert connector_source.delivery(cursor, "HOME", 7) is None
    assert connector_source.delivery(cursor, "HOME", 6) is None
    # A project other than HOME gets no answer, whatever the views hold.
    assert connector_source.delivery(cursor, "OTHER", 4) is None
    assert connector_source.session_messages(cursor, "OTHER", 4) == []
    assert connector_source.pull_requests(cursor, "OTHER", 4) == []
    assert connector_source.reviews(cursor, "OTHER", 4) == []


def test_a_row_of_home_shows_that_the_view_is_not_empty(db):
    cursor = db.cursor(_Cursor)
    assert not connector_source.has_delivery(cursor, "HOME")
    db.executescript("""
        INSERT INTO public.storyboard_delivery VALUES
            ('OTHER', 4, 'HOME-4', 'review', 0, 41, NULL, NULL),
            ('HOME', 6, 'OTHER-6', 'review', 0, 60, NULL, NULL),
            ('HOME', 7, NULL, 'review', 0, 70, NULL, NULL);
    """)
    assert not connector_source.has_delivery(cursor, "HOME")
    assert not connector_source.has_delivery(cursor, "OTHER")
    db.execute(
        "INSERT INTO public.storyboard_delivery VALUES "
        "('HOME', 5, 'HOME-5', 'review', 0, 50, NULL, NULL)"
    )
    assert connector_source.has_delivery(cursor, "HOME")


def test_run_usage_filters_orders_and_preserves_nulls(db):
    db.executescript("""
        INSERT INTO public.storyboard_run_usage VALUES
            ('HOME', 4, -1, 'temporal', 'gpt-6.2', 'candidate', 500, 250, 60,
             '2026-11-02T11:00:00Z', '2026-11-02T11:10:00Z'),
            ('HOME', 4, 101, 'itsaplan', 'gpt-6.2', 'control', 1000, 400, 120,
             '2026-11-02T10:00:00Z', '2026-11-02T10:15:00Z'),
            ('HOME', 4, 102, 'itsaplan', NULL, NULL, NULL, NULL, NULL,
             '2026-11-02T12:00:00Z', NULL),
            ('HOME', 5, 201, 'itsaplan', 'gpt-6.2', 'control', 300, 100, 30,
             '2026-11-02T09:00:00Z', '2026-11-02T09:05:00Z'),
            ('PRIV', 4, 301, 'itsaplan', 'gpt-6.2', 'control', 900, 0, 90,
             '2026-11-02T09:00:00Z', '2026-11-02T09:05:00Z');
    """)
    cursor = db.cursor(_Cursor)
    rows = connector_source.run_usage(cursor, "HOME", 4)
    assert connector_source.run_usage(cursor, "PRIV", 4) == []

    assert rows == [
        {
            "run_id": 101,
            "origin": "itsaplan",
            "model": "gpt-6.2",
            "arm": "control",
            "input_tokens": 1000,
            "cached_input_tokens": 400,
            "output_tokens": 120,
            "created_at": "2026-11-02T10:00:00Z",
            "closed_at": "2026-11-02T10:15:00Z",
        },
        {
            "run_id": -1,
            "origin": "temporal",
            "model": "gpt-6.2",
            "arm": "candidate",
            "input_tokens": 500,
            "cached_input_tokens": 250,
            "output_tokens": 60,
            "created_at": "2026-11-02T11:00:00Z",
            "closed_at": "2026-11-02T11:10:00Z",
        },
        {
            "run_id": 102,
            "origin": "itsaplan",
            "model": None,
            "arm": None,
            "input_tokens": None,
            "cached_input_tokens": None,
            "output_tokens": None,
            "created_at": "2026-11-02T12:00:00Z",
            "closed_at": None,
        },
    ]
