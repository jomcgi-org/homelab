"""Create the chat tables on real PostgreSQL and compare them with the hub migration."""

from uuid import uuid4

import pytest
from sqlalchemy import create_engine, text
from sqlalchemy.exc import IntegrityError
from sqlalchemy.pool import NullPool

from grimoire_chat.schema import create_tables

TABLES = ["messages", "response_cache", "sessions"]

MIGRATION_CONSTRAINTS = {
    ("sessions_pkey", "p"),
    ("sessions_status_chk", "c"),
    ("sessions_turn_count_nonneg_chk", "c"),
    ("sessions_total_tokens_nonneg_chk", "c"),
    ("messages_pkey", "p"),
    ("messages_session_id_fkey", "f"),
    ("messages_role_chk", "c"),
    ("messages_tokens_nonneg_chk", "c"),
    ("response_cache_pkey", "p"),
    ("response_cache_hit_count_nonneg_chk", "c"),
}

# The hub's two indexes, plus the owner and cache-scope lookups of private chat.
MIGRATION_INDEXES = {
    ("sessions_last_seen", "(last_seen_at)"),
    ("sessions_owner", "(campaign_id, app_user_id)"),
    ("messages_session_time", "(session_id, created_at)"),
    ("response_cache_scope", "(scope)"),
}

MIGRATION_DEFAULTS = {
    ("sessions", "created_at", "now()"),
    ("sessions", "last_seen_at", "now()"),
    ("sessions", "turn_count", "0"),
    ("sessions", "total_tokens", "0"),
    ("sessions", "status", "'active'"),
    ("messages", "id", "nextval('grimoire_chat.messages_id_seq'"),
    ("messages", "tokens", "0"),
    ("messages", "touched", "'[]'"),
    ("messages", "created_at", "now()"),
    ("response_cache", "touched", "'[]'"),
    ("response_cache", "created_at", "now()"),
    ("response_cache", "hit_count", "0"),
}


@pytest.fixture
def connection(pg):
    engine = create_engine(pg.url, poolclass=NullPool)
    with engine.connect() as connection:
        # Start empty: the fixture's create_all already built the tables.
        connection.execute(text("DROP SCHEMA IF EXISTS grimoire_chat CASCADE"))
        create_tables(connection)
        create_tables(connection)
        yield connection
        # Nothing commits: the drop and the probes roll back.
        connection.rollback()
    engine.dispose()


def test_table_creation_is_repeatable_and_matches_the_hub_migration(connection):
    tables = connection.execute(
        text(
            "SELECT table_name FROM information_schema.tables"
            " WHERE table_schema = 'grimoire_chat' ORDER BY table_name"
        )
    ).scalars()
    assert list(tables) == TABLES
    constraints = connection.execute(
        text(
            "SELECT conname, contype::text FROM pg_constraint"
            " WHERE connamespace = 'grimoire_chat'::regnamespace"
        )
    ).all()
    assert {tuple(row) for row in constraints} == MIGRATION_CONSTRAINTS
    cascade = connection.execute(
        text(
            "SELECT confdeltype::text FROM pg_constraint"
            " WHERE conname = 'messages_session_id_fkey'"
        )
    ).scalar()
    assert cascade == "c"
    indexes = connection.execute(
        text(
            "SELECT indexname, indexdef FROM pg_indexes"
            " WHERE schemaname = 'grimoire_chat' AND indexname NOT IN"
            " (SELECT conname FROM pg_constraint"
            " WHERE connamespace = 'grimoire_chat'::regnamespace)"
        )
    ).all()
    assert {
        (name, definition[definition.rindex("(") :]) for name, definition in indexes
    } == MIGRATION_INDEXES
    defaults = connection.execute(
        text(
            "SELECT table_name, column_name, column_default"
            " FROM information_schema.columns"
            " WHERE table_schema = 'grimoire_chat' AND column_default IS NOT NULL"
        )
    ).all()
    assert {
        (table, column, default.split("::")[0]) for table, column, default in defaults
    } == MIGRATION_DEFAULTS
    id_type = connection.execute(
        text(
            "SELECT data_type FROM information_schema.columns"
            " WHERE table_schema = 'grimoire_chat' AND table_name = 'messages'"
            " AND column_name = 'id'"
        )
    ).scalar()
    assert id_type == "bigint"


SESSION = (
    "INSERT INTO grimoire_chat.sessions (id, campaign_id, app_user_id, status,"
    " turn_count) VALUES (:id, 'campaign', 'user', :status, :turns)"
)


@pytest.mark.parametrize(
    "statement,values",
    [
        (SESSION, {"status": "shared", "turns": 0}),
        (SESSION, {"status": "active", "turns": -1}),
        (
            "INSERT INTO grimoire_chat.messages (session_id, role, content)"
            " VALUES (:id, 'tool', 'x')",
            {},
        ),
        (
            "INSERT INTO grimoire_chat.response_cache (cache_key, scope,"
            " normalized_message, prompt_version, notes_watermark, response_text,"
            " hit_count) VALUES (:id, 's', 'm', 'p', 'w', 'r', -1)",
            {},
        ),
    ],
)
def test_raw_sql_cannot_store_an_invalid_state(connection, statement, values):
    session_id = uuid4().hex
    connection.execute(
        text(SESSION), {"id": session_id, "status": "active", "turns": 0}
    )
    with pytest.raises(IntegrityError) as error:
        # The failed statement rolls back to the savepoint, not the fixture.
        with connection.begin_nested():
            connection.execute(text(statement), {"id": session_id, **values})
    assert "check constraint" in str(error.value)


def test_deleting_a_session_deletes_its_messages(connection):
    session_id = uuid4().hex
    connection.execute(
        text(SESSION), {"id": session_id, "status": "active", "turns": 0}
    )
    connection.execute(
        text(
            "INSERT INTO grimoire_chat.messages (session_id, role, content)"
            " VALUES (:id, 'user', 'hello')"
        ),
        {"id": session_id},
    )
    connection.execute(
        text("DELETE FROM grimoire_chat.sessions WHERE id = :id"), {"id": session_id}
    )
    assert (
        connection.execute(text("SELECT count(*) FROM grimoire_chat.messages")).scalar()
        == 0
    )


def test_a_new_role_has_no_access_after_table_creation(connection):
    role = "chat_probe_" + uuid4().hex
    connection.execute(text(f"CREATE ROLE {role}"))
    connection.execute(text("GRANT USAGE ON SCHEMA grimoire_chat TO PUBLIC"))
    connection.execute(text("GRANT SELECT ON grimoire_chat.messages TO PUBLIC"))
    create_tables(connection)
    for privilege in ("USAGE", "CREATE"):
        assert not connection.execute(
            text("SELECT has_schema_privilege(:role, 'grimoire_chat', :privilege)"),
            {"role": role, "privilege": privilege},
        ).scalar()
    for table in TABLES:
        assert not connection.execute(
            text(
                "SELECT has_table_privilege(:role, :table, 'SELECT,INSERT,UPDATE,DELETE')"
            ),
            {"role": role, "table": f"grimoire_chat.{table}"},
        ).scalar()


def test_turn_reads_keep_the_permission_snapshot(pg, monkeypatch):
    from contextlib import closing

    from grimoire_chat import db

    engine = create_engine(pg.url)
    monkeypatch.setattr(db, "engine", lambda: engine)
    # A second transaction commits a permission between stamping and retrieval.
    with engine.begin() as writer:
        writer.execute(text("CREATE TABLE chat_permission_probe (entity_id integer)"))
    try:
        with closing(db.get_turn_read_session()) as reads:
            reader = next(reads)
            query = text("SELECT entity_id FROM chat_permission_probe")
            assert reader.execute(query).all() == []
            with engine.begin() as writer:
                writer.execute(text("INSERT INTO chat_permission_probe VALUES (1)"))
            assert reader.execute(query).all() == []
        with closing(db.get_turn_read_session()) as reads:
            assert next(reads).execute(query).scalar_one() == 1
    finally:
        with engine.begin() as writer:
            writer.execute(text("DROP TABLE chat_permission_probe"))
        engine.dispose()
