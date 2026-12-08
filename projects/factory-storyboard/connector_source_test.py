"""Unit tests for connector_source run-usage read helpers."""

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


@pytest.mark.parametrize("migrated", [False, True])
def test_usage_view_ready(migrated):
    with closing(sqlite3.connect(":memory:")) as db:
        db.row_factory = sqlite3.Row
        registered = {"public.storyboard_run_usage": 1} if migrated else {}
        db.create_function("to_regclass", 1, registered.get)
        assert bool(connector_source.usage_view_ready(db.cursor(_Cursor))) is migrated


def test_run_usage_filters_orders_and_preserves_nulls():
    with closing(sqlite3.connect(":memory:")) as db:
        db.row_factory = sqlite3.Row
        db.executescript(
            """
            ATTACH ':memory:' AS public;
            CREATE TABLE public.storyboard_run_usage (
                itsaplan_project TEXT,
                issue_id INTEGER,
                run_id INTEGER,
                origin TEXT,
                model TEXT,
                arm TEXT,
                input_tokens INTEGER,
                cached_input_tokens INTEGER,
                output_tokens INTEGER,
                created_at TEXT,
                closed_at TEXT
            );
            INSERT INTO public.storyboard_run_usage VALUES
                ('HOME', 4, -1, 'connector', 'gpt-6.2', 'candidate', 500, 250, 60,
                 '2026-11-02T11:00:00Z', '2026-11-02T11:10:00Z'),
                ('HOME', 4, 101, 'itsaplan', 'gpt-6.2', 'control', 1000, 400, 120,
                 '2026-11-02T10:00:00Z', '2026-11-02T10:15:00Z'),
                ('HOME', 4, 102, 'itsaplan', NULL, NULL, NULL, NULL, NULL,
                 '2026-11-02T12:00:00Z', NULL),
                ('HOME', 5, 201, 'itsaplan', 'gpt-6.2', 'control', 300, 100, 30,
                 '2026-11-02T09:00:00Z', '2026-11-02T09:05:00Z'),
                ('PRIV', 4, 301, 'itsaplan', 'gpt-6.2', 'control', 900, 0, 90,
                 '2026-11-02T09:00:00Z', '2026-11-02T09:05:00Z');
            """
        )

        rows = connector_source.run_usage(db.cursor(_Cursor), "HOME", 4)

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
            "origin": "connector",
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
