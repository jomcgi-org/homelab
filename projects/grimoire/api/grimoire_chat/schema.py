"""Create the empty private chat tables.

The restored dump holds schema ``grimoire`` only and this repository holds no
migration files, so the tables come from the SQLModel metadata. The models
carry the constraints, indexes and column defaults of the hub migration
``20260706200000_grimoire_chat.sql``, less the shared snapshot table. Each
statement skips an object that exists, so it never alters a table that is
already there. Run it once against the factory database with
``python -m grimoire_chat.schema``.
"""

from sqlalchemy import text
from sqlmodel import SQLModel

from grimoire_chat.models import SCHEMA


def chat_tables():
    return [
        table for table in SQLModel.metadata.sorted_tables if table.schema == SCHEMA
    ]


def create_tables(connection):
    connection.execute(text(f"CREATE SCHEMA IF NOT EXISTS {SCHEMA}"))
    SQLModel.metadata.create_all(connection, tables=chat_tables())
    # The hub granted this schema to public_reader and public_writer. Those
    # roles exist on no factory database, so revoke from them only where a dump
    # brought them along. Transcripts stay readable by the API role alone.
    roles = connection.execute(
        text(
            "SELECT quote_ident(rolname) FROM pg_roles"
            " WHERE rolname IN ('public_reader', 'public_writer') ORDER BY rolname"
        )
    ).scalars()
    grantees = ", ".join(["PUBLIC", *roles])
    connection.execute(text(f"REVOKE ALL ON SCHEMA {SCHEMA} FROM {grantees}"))
    connection.execute(
        text(f"REVOKE ALL ON ALL TABLES IN SCHEMA {SCHEMA} FROM {grantees}")
    )
    connection.execute(
        text(f"REVOKE ALL ON ALL SEQUENCES IN SCHEMA {SCHEMA} FROM {grantees}")
    )


if __name__ == "__main__":
    from grimoire.db import engine

    with engine().begin() as connection:
        create_tables(connection)
