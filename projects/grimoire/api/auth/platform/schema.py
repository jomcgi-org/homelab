"""Create the empty platform account tables.

The restored dump holds schema ``grimoire`` only and this repository holds no
migration files, so the tables come from the SQLModel metadata. The models
carry the constraints, indexes and column defaults of the hub migration
``20261005060000_platform_auth.sql``. Each statement skips an object that
exists, so it never alters a table that is already there. Run it once against
the factory database with ``python -m auth.platform.schema``.
"""

from sqlalchemy import text
from sqlmodel import SQLModel

from auth.platform.models import SCHEMA


def platform_tables():
    return [
        table for table in SQLModel.metadata.sorted_tables if table.schema == SCHEMA
    ]


def create_tables(connection):
    connection.execute(text(f"CREATE SCHEMA IF NOT EXISTS {SCHEMA}"))
    SQLModel.metadata.create_all(connection, tables=platform_tables())
    # The hub's public_reader and public_writer roles exist on no factory
    # database, so revoke from them only where a dump brought them along.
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


if __name__ == "__main__":
    from grimoire.db import engine

    with engine().begin() as connection:
        create_tables(connection)
