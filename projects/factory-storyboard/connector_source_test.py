"""Unit tests for ownership-aware factory_v2 storyboard projection reads."""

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


def _pg_fixture(*schemas):
    """Build an in-memory SQLite fixture with PostgreSQL catalog helpers."""
    db = sqlite3.connect(":memory:")
    db.row_factory = sqlite3.Row
    db.execute("ATTACH ':memory:' AS pg_catalog")
    db.execute(
        "CREATE TABLE pg_catalog.pg_attribute (attrelid INTEGER, attname TEXT, attisdropped INTEGER)"
    )
    for schema in schemas:
        db.execute(f"ATTACH ':memory:' AS {schema}")
    reg = {}
    next_oid = [1]

    def register(relation, columns):
        oid = next_oid[0]
        next_oid[0] += 1
        reg[relation] = oid
        for col in columns:
            db.execute(
                "INSERT INTO pg_catalog.pg_attribute VALUES (?, ?, 0)",
                (oid, col),
            )

    db.create_function("to_regclass", 1, reg.get)
    return db, register


@pytest.mark.parametrize("schema", ["factory_v2", "public", None])
def test_usage_and_messages_views_ready(schema):
    with closing(sqlite3.connect(":memory:")) as db:
        db.row_factory = sqlite3.Row
        registered = (
            {
                f"{schema}.storyboard_run_usage": 1,
                f"{schema}.storyboard_prose_messages": 2,
            }
            if schema
            else {}
        )
        db.create_function("to_regclass", 1, registered.get)
        assert bool(connector_source.usage_view_ready(db.cursor(_Cursor))) is bool(
            schema
        )
        assert bool(connector_source.messages_view_ready(db.cursor(_Cursor))) is bool(
            schema
        )


def test_run_usage_filters_orders_and_preserves_nulls():
    db, register = _pg_fixture("factory_v2")
    with closing(db):
        cols = (
            "itsaplan_project",
            "issue_id",
            "run_id",
            "origin",
            "model",
            "arm",
            "input_tokens",
            "cached_input_tokens",
            "output_tokens",
            "created_at",
            "closed_at",
            "atespace",
            "withheld",
        )
        db.executescript(
            """
            CREATE TABLE factory_v2.storyboard_run_usage (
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
                closed_at TEXT,
                atespace TEXT,
                withheld INTEGER
            );
            INSERT INTO factory_v2.storyboard_run_usage VALUES
                ('HOME', 4, -1, 'temporal', 'gpt-6.2', 'candidate', 500, 250, 60,
                 '2026-11-02T11:00:00Z', '2026-11-02T11:10:00Z', 'factory-r-homelab', 0),
                ('HOME', 4, 101, 'itsaplan', 'gpt-6.2', 'control', 1000, 400, 120,
                 '2026-11-02T10:00:00Z', '2026-11-02T10:15:00Z', 'factory-r-homelab', 0),
                ('HOME', 4, 102, 'itsaplan', NULL, NULL, NULL, NULL, NULL,
                 '2026-11-02T12:00:00Z', NULL, 'factory-r-homelab', 0),
                ('HOME', 4, 103, 'temporal', 'claude', 'intsec', 999, 0, 99,
                 '2026-11-02T12:30:00Z', NULL, 'factory-intsec', 0),
                ('HOME', 4, 104, 'temporal', 'claude', 'secret', 888, 0, 88,
                 '2026-11-02T12:31:00Z', NULL, 'factory-r-homelab', 1),
                ('HOME', 5, 201, 'itsaplan', 'gpt-6.2', 'control', 300, 100, 30,
                 '2026-11-02T09:00:00Z', '2026-11-02T09:05:00Z', 'factory-r-homelab', 0),
                ('PRIV', 4, 301, 'itsaplan', 'gpt-6.2', 'control', 900, 0, 90,
                 '2026-11-02T09:00:00Z', '2026-11-02T09:05:00Z', 'factory-r-homelab', 0),
                ('INTSEC', 4, 401, 'temporal', 'claude', 'intsec', 900, 0, 90,
                 '2026-11-02T09:00:00Z', '2026-11-02T09:05:00Z', 'factory-intsec', 0);
            """
        )
        register("factory_v2.storyboard_run_usage", cols)

        rows = connector_source.run_usage(db.cursor(_Cursor), "HOME", 4)
        assert connector_source.run_usage(db.cursor(_Cursor), "INTSEC", 4) == []
        assert connector_source.run_usage(db.cursor(_Cursor), "PRIV", 4) == []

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


def test_ownership_aware_routing_keeps_v2_and_legacy_issues_disjoint():
    """During coexistence, v2-owned issues read only factory_v2 views and
    legacy-owned issues read only public views without mixing rows."""
    db, register = _pg_fixture("factory_v2", "public")
    with closing(db):
        for schema in ("factory_v2", "public"):
            db.executescript(
                f"""
                CREATE TABLE {schema}.storyboard_delivery (
                    itsaplan_project TEXT, issue_id INTEGER, issue_key TEXT,
                    state TEXT, review_rounds INTEGER, pr_number INTEGER,
                    merged_at TEXT, reverted_at TEXT, atespace TEXT
                );
                CREATE TABLE {schema}.storyboard_prose_messages (
                    itsaplan_project TEXT, issue_id INTEGER, session_id TEXT,
                    task_id TEXT, finished_at TEXT, journal_attempt INTEGER,
                    first_event INTEGER, text TEXT, atespace TEXT
                );
                CREATE TABLE {schema}.storyboard_pull_requests (
                    itsaplan_project TEXT, issue_id INTEGER, pr_number INTEGER,
                    title TEXT, opened_at TEXT, atespace TEXT
                );
                CREATE TABLE {schema}.storyboard_reviews (
                    itsaplan_project TEXT, issue_id INTEGER, pr_number INTEGER,
                    head_sha TEXT, conclusion TEXT, title TEXT, summary TEXT,
                    completed_at TEXT, review_round INTEGER, atespace TEXT
                );
                """
            )
            register(
                f"{schema}.storyboard_delivery",
                (
                    "itsaplan_project",
                    "issue_id",
                    "issue_key",
                    "state",
                    "review_rounds",
                    "pr_number",
                    "merged_at",
                    "reverted_at",
                    "atespace",
                ),
            )
            register(
                f"{schema}.storyboard_prose_messages",
                (
                    "itsaplan_project",
                    "issue_id",
                    "session_id",
                    "task_id",
                    "finished_at",
                    "journal_attempt",
                    "first_event",
                    "text",
                    "atespace",
                ),
            )
            register(
                f"{schema}.storyboard_pull_requests",
                (
                    "itsaplan_project",
                    "issue_id",
                    "pr_number",
                    "title",
                    "opened_at",
                    "atespace",
                ),
            )
            register(
                f"{schema}.storyboard_reviews",
                (
                    "itsaplan_project",
                    "issue_id",
                    "pr_number",
                    "head_sha",
                    "conclusion",
                    "title",
                    "summary",
                    "completed_at",
                    "review_round",
                    "atespace",
                ),
            )

        # Issue 10 is owned by factory_v2 (even if stale legacy rows also exist).
        # Issue 20 is owned only by legacy public.
        db.executescript(
            """
            INSERT INTO factory_v2.storyboard_delivery VALUES
                ('HOME', 10, 'HOME-10', 'done', 1, 110, '2026-12-14T10:00:00Z', NULL, 'factory-r-homelab');
            INSERT INTO public.storyboard_delivery VALUES
                ('HOME', 10, 'HOME-10', 'active', 0, 110, NULL, NULL, 'factory-r-homelab'),
                ('HOME', 20, 'HOME-20', 'review', 2, 120, NULL, NULL, 'factory-r-homelab');

            INSERT INTO factory_v2.storyboard_prose_messages VALUES
                ('HOME', 10, 'wf-10', 'turn-1', '2026-12-14T09:00:00Z', 1, 1, 'v2 coder output', 'factory-r-homelab'),
                ('HOME', 10, 'wf-intsec', 'turn-x', '2026-12-14T09:01:00Z', 1, 1, 'LEAKED INTSEC', 'factory-intsec');
            INSERT INTO public.storyboard_prose_messages VALUES
                ('HOME', 10, 'old-s10', 'old-t1', '2026-12-13T09:00:00Z', 1, 1, 'stale legacy output', 'factory-r-homelab'),
                ('HOME', 20, 'old-s20', 'old-t2', '2026-12-13T10:00:00Z', 1, 1, 'legacy issue output', 'factory-r-homelab');

            INSERT INTO factory_v2.storyboard_pull_requests VALUES
                ('HOME', 10, 110, 'v2 PR title', '2026-12-14T08:00:00Z', 'factory-r-homelab');
            INSERT INTO public.storyboard_pull_requests VALUES
                ('HOME', 10, 110, 'stale PR title', '2026-12-13T08:00:00Z', 'factory-r-homelab'),
                ('HOME', 20, 120, 'legacy PR title', '2026-12-13T08:00:00Z', 'factory-r-homelab');

            INSERT INTO factory_v2.storyboard_reviews VALUES
                ('HOME', 10, 110, 'sha-v2', 'success', 'Clean', 'v2 approved', '2026-12-14T09:30:00Z', 2, 'factory-r-homelab-review');
            INSERT INTO public.storyboard_reviews VALUES
                ('HOME', 10, 110, 'sha-old', 'failure', 'Old', 'stale verdict', '2026-12-13T09:30:00Z', 1, 'factory-r-homelab-review'),
                ('HOME', 20, 120, 'sha-20', 'failure', 'Fix', 'legacy verdict', '2026-12-13T09:30:00Z', 1, 'factory-r-homelab-review');
            """
        )

        cur = db.cursor(_Cursor)
        assert connector_source.revert_column_ready(cur) is True
        assert connector_source.reviews_view_ready(cur) is True
        assert connector_source.issue_owner(cur, "HOME", 10) == "factory_v2"
        assert connector_source.issue_owner(cur, "HOME", 20) == "public"

        # Issue 10 comes strictly from factory_v2 (and strips factory-intsec).
        assert connector_source.delivery(cur, "HOME", 10, True)["state"] == "done"
        assert [
            m["text"] for m in connector_source.session_messages(cur, "HOME", 10)
        ] == ["v2 coder output"]
        assert [
            p["title"] for p in connector_source.pull_requests(cur, "HOME", 10)
        ] == ["v2 PR title"]
        assert [r["head_sha"] for r in connector_source.reviews(cur, "HOME", 10)] == [
            "sha-v2"
        ]

        # Issue 20 comes strictly from public.
        assert connector_source.delivery(cur, "HOME", 20, True)["state"] == "review"
        assert [
            m["text"] for m in connector_source.session_messages(cur, "HOME", 20)
        ] == ["legacy issue output"]
        assert [
            p["title"] for p in connector_source.pull_requests(cur, "HOME", 20)
        ] == ["legacy PR title"]
        assert [r["head_sha"] for r in connector_source.reviews(cur, "HOME", 20)] == [
            "sha-20"
        ]


def test_intsec_embargo_enforced_across_all_five_factory_v2_views():
    """HOME-392-1: factory-intsec rows and INTSEC projects never surface in any
    storyboard view even if present in the underlying factory_v2 relation."""
    db, register = _pg_fixture("factory_v2")
    with closing(db):
        db.executescript(
            """
            CREATE TABLE factory_v2.storyboard_delivery (
                itsaplan_project TEXT, issue_id INTEGER, issue_key TEXT,
                state TEXT, review_rounds INTEGER, pr_number INTEGER,
                merged_at TEXT, reverted_at TEXT, atespace TEXT, pool_namespace TEXT,
                withheld INTEGER
            );
            CREATE TABLE factory_v2.storyboard_prose_messages (
                itsaplan_project TEXT, issue_id INTEGER, session_id TEXT,
                task_id TEXT, finished_at TEXT, journal_attempt INTEGER,
                first_event INTEGER, text TEXT, atespace TEXT, pool_namespace TEXT
            );
            CREATE TABLE factory_v2.storyboard_pull_requests (
                itsaplan_project TEXT, issue_id INTEGER, pr_number INTEGER,
                title TEXT, opened_at TEXT, atespace TEXT
            );
            CREATE TABLE factory_v2.storyboard_reviews (
                itsaplan_project TEXT, issue_id INTEGER, pr_number INTEGER,
                head_sha TEXT, conclusion TEXT, title TEXT, summary TEXT,
                completed_at TEXT, review_round INTEGER, atespace TEXT
            );
            CREATE TABLE factory_v2.storyboard_run_usage (
                itsaplan_project TEXT, issue_id INTEGER, run_id INTEGER,
                origin TEXT, model TEXT, arm TEXT, input_tokens INTEGER,
                cached_input_tokens INTEGER, output_tokens INTEGER,
                created_at TEXT, closed_at TEXT, atespace TEXT
            );

            INSERT INTO factory_v2.storyboard_delivery VALUES
                ('HOME', 99, 'HOME-99', 'done', 0, 999, NULL, NULL, 'factory-intsec', 'factory-intsec', 0),
                ('HOME', 98, 'INTSEC-98', 'done', 0, 998, NULL, NULL, 'factory-r-homelab', 'factory-r-homelab', 0),
                ('HOME', 97, 'HOME-97', 'done', 0, 997, NULL, NULL, 'factory-r-homelab', 'factory-r-homelab', 1),
                ('INTSEC', 7, 'INTSEC-7', 'done', 0, 777, NULL, NULL, 'factory-intsec', 'factory-intsec', 0);
            INSERT INTO factory_v2.storyboard_prose_messages VALUES
                ('HOME', 99, 's99', 't99', '2026-12-14T00:00:00Z', 1, 1, 'SECRET', 'factory-intsec', 'factory-r-homelab'),
                ('HOME', 99, 's99b', 't99b', '2026-12-14T00:01:00Z', 1, 1, 'SECRET2', 'factory-r-homelab', 'factory-intsec');
            INSERT INTO factory_v2.storyboard_pull_requests VALUES
                ('HOME', 99, 999, 'INTSEC fix', '2026-12-14T00:00:00Z', 'factory-intsec');
            INSERT INTO factory_v2.storyboard_reviews VALUES
                ('HOME', 99, 999, 'deadbeef', 'failure', 'INTSEC', 'finding', '2026-12-14T00:00:00Z', 1, 'factory-intsec');
            INSERT INTO factory_v2.storyboard_run_usage VALUES
                ('HOME', 99, 1, 'temporal', 'claude', 'intsec', 10, 0, 5, '2026-12-14T00:00:00Z', NULL, 'factory-intsec');
            """
        )
        register(
            "factory_v2.storyboard_delivery",
            (
                "itsaplan_project",
                "issue_id",
                "issue_key",
                "state",
                "review_rounds",
                "pr_number",
                "merged_at",
                "reverted_at",
                "atespace",
                "pool_namespace",
                "withheld",
            ),
        )
        register(
            "factory_v2.storyboard_prose_messages",
            (
                "itsaplan_project",
                "issue_id",
                "session_id",
                "task_id",
                "finished_at",
                "journal_attempt",
                "first_event",
                "text",
                "atespace",
                "pool_namespace",
            ),
        )
        register(
            "factory_v2.storyboard_pull_requests",
            (
                "itsaplan_project",
                "issue_id",
                "pr_number",
                "title",
                "opened_at",
                "atespace",
            ),
        )
        register(
            "factory_v2.storyboard_reviews",
            (
                "itsaplan_project",
                "issue_id",
                "pr_number",
                "head_sha",
                "conclusion",
                "title",
                "summary",
                "completed_at",
                "review_round",
                "atespace",
            ),
        )
        register(
            "factory_v2.storyboard_run_usage",
            (
                "itsaplan_project",
                "issue_id",
                "run_id",
                "origin",
                "model",
                "arm",
                "input_tokens",
                "cached_input_tokens",
                "output_tokens",
                "created_at",
                "closed_at",
                "atespace",
            ),
        )

        cur = db.cursor(_Cursor)
        embargo_sql = connector_source._embargo_sql(
            cur, "factory_v2.storyboard_delivery"
        )
        assert "%" not in embargo_sql
        for issue_id in (99, 98, 97):
            assert connector_source.issue_owner(cur, "HOME", issue_id) is None
            assert connector_source.delivery(cur, "HOME", issue_id, True) is None
        assert connector_source.delivery(cur, "INTSEC", 7, True) is None
        assert connector_source.session_messages(cur, "HOME", 99) == []
        assert connector_source.pull_requests(cur, "HOME", 99) == []
        assert connector_source.reviews(cur, "HOME", 99) == []
        assert connector_source.run_usage(cur, "HOME", 99) == []
