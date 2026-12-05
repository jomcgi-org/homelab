"""The Postgres fixture creates the Grimoire tables with the vector type."""

from sqlalchemy import text
from sqlmodel import SQLModel, create_engine


def test_fixture_creates_the_grimoire_tables_with_the_vector_type(pg):
    engine = create_engine(pg.url)
    try:
        with engine.connect() as connection:
            tables = set(
                connection.execute(
                    text(
                        "SELECT table_name FROM information_schema.tables "
                        "WHERE table_schema = 'grimoire'"
                    )
                ).scalars()
            )
            vector_type = connection.execute(
                text(
                    "SELECT format_type(atttypid, atttypmod) FROM pg_attribute "
                    "WHERE attrelid = 'grimoire.embedding'::regclass "
                    "AND attname = 'vector'"
                )
            ).scalar_one()
            distance = connection.execute(
                text("SELECT '[1,0,0]'::vector <=> '[0,1,0]'::vector")
            ).scalar_one()
    finally:
        engine.dispose()
    expected = {
        table.name
        for table in SQLModel.metadata.tables.values()
        if table.schema == "grimoire"
    }
    assert {"entity", "embedding", "alias_candidate"} <= expected
    assert tables == expected
    assert vector_type == "vector(1024)"
    assert distance == 1
