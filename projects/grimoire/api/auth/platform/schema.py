"""Create the empty platform account tables.

The restored dump holds schema ``grimoire`` only and this repository holds no
migration files, so the tables come from the SQLModel metadata. Each statement
skips an object that exists. Run it once against the factory database with
``python -m auth.platform.schema``.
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


if __name__ == "__main__":
    from grimoire.db import engine

    with engine().begin() as connection:
        create_tables(connection)
