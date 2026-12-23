"""What the login ``grimoire_corpus`` can read, with the grants of production.

The owner login runs ``grants.sql`` here, as the grimoire-db-grants Job does.
Every corpus route then reads through the real login. A route that needs a
table outside the login's list fails here, not on the page that friends use.
"""

from __future__ import annotations

import os
from pathlib import Path
from types import SimpleNamespace

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient
from sqlalchemy import make_url, select, text
from sqlalchemy.exc import OperationalError, ProgrammingError
from sqlalchemy.pool import NullPool
from sqlmodel import Session, SQLModel, create_engine

from grimoire import corpus_friends, images, router_public
from grimoire.access import get_authenticated_email
from grimoire.admission import require_admission
from grimoire.db import get_corpus_session, get_session
from grimoire.extract import current_extraction_key
from grimoire.models import (
    Adventure,
    Book,
    Campaign,
    ChunkEntityMention,
    ChunkExtraction,
    Entity,
    EntityCreature,
    EntityLocation,
    EntityNpc,
    EntitySpell,
    KnowledgeChunk,
    Note,
    Relationship,
)
from grimoire.testing.leak_harness import BUCKET_URI

OWNER = "grimoire_restore"
CORPUS = "grimoire_corpus"
WRITERS = ("grimoire_api", "grimoire_worker")
# The reviewed list: the tables behind the corpus routes, and no other.
SHARED_TABLES = {
    "adventure",
    "book",
    "chunk_entity_mention",
    "chunk_extraction",
    "entity",
    "entity_creature",
    "entity_location",
    "entity_npc",
    "entity_spell",
    "knowledge_chunk",
    "relationship",
}
DETAILS = {
    "creature": lambda key: EntityCreature(entity_id=key, size="Large"),
    "location": lambda key: EntityLocation(entity_id=key, region="North"),
    "npc": lambda key: EntityNpc(entity_id=key, race="human"),
    "spell": lambda key: EntitySpell(entity_id=key, level=3),
    # Its detail is a column of the entity.
    "event": lambda key: None,
}


def entity_columns(table):
    """The columns of ``table`` that name an entity."""
    if table.name == "entity":
        return [table.c.id]
    return [
        key.parent
        for key in sorted(table.foreign_keys, key=lambda key: key.parent.name)
        if key.target_fullname == "grimoire.entity.id"
    ]


ENTITY_TABLES = sorted(
    name
    for name in SHARED_TABLES
    if entity_columns(SQLModel.metadata.tables[f"grimoire.{name}"])
)


def run_grants(database):
    script = Path(os.environ["GRANTS_SQL"]).read_text()
    with database.engines[OWNER].begin() as connection:
        # Without parameters the driver leaves the format() placeholders alone.
        connection.execution_options(no_parameters=True).exec_driver_sql(script)


def query(database, login, statement):
    with database.engines[login].connect() as connection:
        return {tuple(row) for row in connection.execute(statement)}


def entity_rows(database, login, table):
    columns = entity_columns(SQLModel.metadata.tables[f"grimoire.{table}"])
    return query(database, login, select(*columns))


@pytest.fixture(scope="module")
def database(pg):
    """The tables, owned and granted as in production, with shared entities
    and entities of one campaign (``Hidden``) in the same tables."""
    url = make_url(pg.url)
    # Above the lock limit of grants.sql, so a missing limit fails, not hangs.
    limit = {"options": "-c statement_timeout=10000"}
    database = SimpleNamespace(
        engines={
            login: create_engine(
                url.set(username=login), poolclass=NullPool, connect_args=limit
            )
            for login in (OWNER, CORPUS, *WRITERS)
        }
    )
    admin = create_engine(url, poolclass=NullPool)
    with admin.begin() as connection:
        for login in database.engines:
            connection.execute(text(f"CREATE ROLE {login} LOGIN NOINHERIT"))
        connection.execute(text(f"ALTER DATABASE grimoire OWNER TO {OWNER}"))
        # CloudNativePG does this in each database that it creates.
        connection.execute(text("REVOKE CONNECT ON DATABASE grimoire FROM PUBLIC"))
        for schema in ("grimoire", "grimoire_chat"):
            connection.execute(text(f"ALTER SCHEMA {schema} OWNER TO {OWNER}"))
        for table in SQLModel.metadata.sorted_tables:
            if table.schema == "grimoire":
                connection.execute(text(f"ALTER TABLE {table} OWNER TO {OWNER}"))
    # The Job runs after every sync, so a second run must change nothing.
    run_grants(database)
    run_grants(database)

    model, prompt_version = current_extraction_key()
    with Session(database.engines["grimoire_worker"]) as session:
        session.add(Book(id="open", display_name="Open", copyrighted_content=False))
        text_chunk = KnowledgeChunk(
            book_id="open", chunk_ref="0", content="Shared text", seq=0
        )
        image_chunk = KnowledgeChunk(
            book_id="open",
            chunk_ref="1",
            content="Shared map",
            seq=1,
            image_ref=BUCKET_URI + "books/open/map.png",
        )
        adventure = Adventure(book_id="open", name="Shared road", seq=0, start_seq=0)
        session.add_all([text_chunk, image_chunk, adventure])
        entities = {
            (owner, kind): Entity(
                entity_type=kind,
                name=f"{owner} {kind}",
                is_global=owner == "Shared",
                detail={"about": f"{owner} detail"} if kind == "event" else None,
                temporality="historical" if kind == "event" else None,
            )
            for owner in ("Shared", "Hidden")
            for kind in DETAILS
        }
        session.add_all(entities.values())
        session.flush()
        session.add(
            ChunkExtraction(
                chunk_id=text_chunk.id,
                model=model,
                prompt_version=prompt_version,
                status="ok",
            )
        )
        for (owner, kind), entity in entities.items():
            session.add_all(filter(None, [DETAILS[kind](entity.id)]))
            session.add_all(
                ChunkEntityMention(
                    chunk_id=chunk.id, entity_id=entity.id, mention_text=f"{owner} name"
                )
                for chunk in (text_chunk, image_chunk)
            )
        ends = [entities[key].id for key in entities]
        shared, hidden = ends[: len(DETAILS)], ends[len(DETAILS) :]
        session.add_all(
            Relationship(from_entity_id=start, to_entity_id=end, rel_type=kind)
            for start, end, kind in (
                (shared[0], shared[1], "shared"),
                (shared[0], hidden[0], "to_hidden"),
                (hidden[0], shared[0], "from_hidden"),
                (hidden[0], hidden[1], "hidden"),
            )
        )
        session.commit()
        database.shared, database.hidden = set(shared), set(hidden)
        database.adventure, database.chunk = adventure.id, image_chunk.id
    with Session(database.engines["grimoire_api"]) as session:
        campaign = Campaign(name="Hidden campaign")
        session.add(campaign)
        session.flush()
        session.add(Note(campaign_id=campaign.id, kind="dm", title="Hidden note"))
        session.commit()
    yield database
    for engine in (admin, *database.engines.values()):
        engine.dispose()


@pytest.fixture
def client(database, monkeypatch):
    """Both corpus APIs, with sessions of the corpus login."""

    def session():
        with Session(database.engines[CORPUS]) as session:
            yield session

    app = FastAPI()
    app.include_router(corpus_friends.router)
    app.include_router(router_public.router)
    app.dependency_overrides[get_session] = session
    app.dependency_overrides[get_corpus_session] = session
    app.dependency_overrides[get_authenticated_email] = lambda: "friend@example.test"
    app.dependency_overrides[require_admission] = lambda: None
    monkeypatch.setattr(images, "derivative", lambda key, preset: b"webp")
    return TestClient(app)


def corpus_tables(database, held):
    """The tables on which the corpus login holds a privilege."""
    statement = text(
        "SELECT relname FROM pg_class WHERE relnamespace = 'grimoire'::regnamespace"
        f" AND relkind IN ('r', 'v', 'm', 'p') AND {held}"
    )
    return {name for (name,) in query(database, CORPUS, statement)}


def assert_reviewed_tables_only(database):
    # The column check covers a grant on one column too.
    readable = corpus_tables(database, "has_any_column_privilege(oid, 'SELECT')")
    assert readable == SHARED_TABLES
    writes = "'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER'"
    assert corpus_tables(database, f"has_table_privilege(oid, {writes})") == set()
    defaults = query(
        database, CORPUS, text("SELECT defaclacl::text FROM pg_default_acl")
    )
    assert defaults and not [acl for (acl,) in defaults if CORPUS in acl]


@pytest.mark.parametrize("login", (CORPUS, *WRITERS))
def test_a_login_may_connect_and_make_nothing(database, login):
    rights = text(
        "SELECT has_database_privilege(current_database(), 'CONNECT'),"
        " has_database_privilege(current_database(), 'CREATE'),"
        " has_database_privilege(current_database(), 'TEMPORARY')"
    )
    assert query(database, login, rights) == {(True, False, False)}


def test_only_the_grants_let_a_login_in(database):
    with database.engines[OWNER].connect() as connection:
        other = "SELECT has_database_privilege('pg_monitor', 'grimoire', 'CONNECT')"
        assert connection.scalar(text(other)) is False


def test_the_grants_open_the_database_that_they_run_in(database, pg):
    url = make_url(pg.url)
    admin = create_engine(url, poolclass=NullPool, isolation_level="AUTOCOMMIT")
    copy = "Grimoire copy"
    with admin.connect() as connection:
        connection.execute(text(f'CREATE DATABASE "{copy}" OWNER {OWNER}'))
        connection.execute(text(f'REVOKE CONNECT ON DATABASE "{copy}" FROM PUBLIC'))
    engines = {
        login: create_engine(url.set(username=login, database=copy), poolclass=NullPool)
        for login in (OWNER, CORPUS, *WRITERS)
    }
    run_grants(SimpleNamespace(engines=engines))
    for login in (CORPUS, *WRITERS):
        with engines[login].connect() as connection:
            assert connection.scalar(text("SELECT 1")) == 1


def test_the_login_reads_only_the_shared_corpus_tables(database):
    assert_reviewed_tables_only(database)


@pytest.mark.parametrize("table", ENTITY_TABLES)
def test_the_login_sees_only_the_rows_of_shared_entities(database, table):
    every = entity_rows(database, "grimoire_worker", table)
    shared = {row for row in every if set(row) <= database.shared}
    assert shared and shared != every
    assert entity_rows(database, CORPUS, table) == shared


@pytest.mark.parametrize("login", WRITERS)
def test_the_writers_keep_every_row(database, login):
    for table in ENTITY_TABLES:
        assert entity_rows(database, login, table) == entity_rows(
            database, OWNER, table
        )
    with Session(database.engines[login]) as session:
        entity = Entity(entity_type="npc", name="Hidden guest", is_global=False)
        session.add(entity)
        session.flush()
        detail = EntityNpc(entity_id=entity.id, race="elf")
        session.add(detail)
        session.commit()
        entity.name = "Hidden visitor"
        session.commit()
        session.delete(detail)
        session.commit()
        session.delete(entity)
        session.commit()


def test_a_later_table_is_closed_to_the_login(database):
    with database.engines[OWNER].begin() as connection:
        connection.execute(text("CREATE TABLE grimoire.later (id int)"))
    try:
        read = text("SELECT id FROM grimoire.later")
        assert query(database, "grimoire_worker", read) == set()
        with pytest.raises(ProgrammingError, match="permission denied for table later"):
            query(database, CORPUS, read)
    finally:
        with database.engines[OWNER].begin() as connection:
            connection.execute(text("DROP TABLE grimoire.later"))


def test_the_grants_replace_what_the_login_held_before(database):
    """Grants made by hand, and the default privileges of the first grants.sql,
    which the live database still holds."""
    with database.engines[OWNER].begin() as connection:
        for scope in ("", "IN SCHEMA grimoire", "IN SCHEMA grimoire_chat"):
            for right in ("SELECT ON TABLES", "USAGE ON SEQUENCES"):
                connection.execute(
                    text(f"ALTER DEFAULT PRIVILEGES {scope} GRANT {right} TO {CORPUS}")
                )
        for change in (
            f"ALTER DEFAULT PRIVILEGES GRANT USAGE ON SCHEMAS TO {CORPUS}",
            f"GRANT ALL ON DATABASE grimoire TO {', '.join((CORPUS, *WRITERS))}",
            "GRANT ALL ON DATABASE grimoire TO PUBLIC",
            f"GRANT SELECT ON grimoire.note TO {CORPUS}",
            f"GRANT SELECT (email) ON grimoire.app_user TO {CORPUS}",
            f"CREATE POLICY by_hand ON grimoire.entity TO {CORPUS} USING (true)",
            "ALTER TABLE grimoire.relationship DISABLE ROW LEVEL SECURITY",
        ):
            connection.execute(text(change))
    run_grants(database)
    for login in (CORPUS, *WRITERS):
        test_a_login_may_connect_and_make_nothing(database, login)
    assert_reviewed_tables_only(database)
    for table in ("entity", "relationship"):
        test_the_login_sees_only_the_rows_of_shared_entities(database, table)


def test_the_grants_do_not_wait_behind_a_long_read(database):
    # A waiting policy change would hold up every later read of the table.
    with database.engines["grimoire_worker"].connect() as reader:
        reader.execute(text("SELECT FROM grimoire.entity"))
        with pytest.raises(OperationalError, match="lock timeout"):
            run_grants(database)
    run_grants(database)


def corpus_urls(database, entity_id):
    """Each GET route of both APIs, for one entity. A new route joins by itself."""
    queries = {
        "/api/grimoire/corpus/search": "?q=e",
        "/api/grimoire/search": "?q=e",
        "/api/grimoire/corpus/graph/ego": f"?id={entity_id}&lens=everything",
        "/api/grimoire/explore/ego": f"?id={entity_id}&lens=everything",
    }
    for route in (*corpus_friends.router.routes, *router_public.router.routes):
        assert route.methods == {"GET"}
        yield (
            route.path.format(
                adventure_id=database.adventure,
                book_id="open",
                chunk_id=database.chunk,
                entity_id=entity_id,
            )
            + queries.get(route.path, "")
        )


def test_every_corpus_route_reads_through_the_login(client, database):
    urls = {url for key in database.shared for url in corpus_urls(database, key)}
    for prefix in ("/api/grimoire/corpus/entities", "/api/grimoire/entities"):
        urls |= {f"{prefix}?{q}" for q in ("q=e", "type=creature", "type=spell")}
    urls |= {
        f"/api/grimoire/corpus/graph?scope={scope}&lens=everything"
        for scope in ("everything", "book:open", f"adventure:{database.adventure}")
    }
    for url in sorted(urls):
        response = client.get(url)
        assert response.status_code == 200, (url, response.text)
        assert "Hidden" not in response.text, url
        assert "hidden" not in response.text, url


def test_a_campaign_entity_is_not_found(client, database):
    for entity_id in database.hidden:
        for url in corpus_urls(database, entity_id):
            if entity_id not in url:
                continue
            response = client.get(url)
            if "/ego" in url:
                assert response.json()["nodes"] == [], url
            else:
                assert response.status_code == 404, url
