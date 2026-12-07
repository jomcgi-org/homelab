"""A PostgreSQL 16 server with pgvector and the Grimoire tables, for tests.

Load it as a pytest plugin: ``-p grimoire.postgres_fixture``. The server comes
from the ``@postgres_test`` runfiles. The tables come from the SQLModel
metadata, because the factory database receives its schema from a restored
dump and this repository holds no migration files.
"""

from __future__ import annotations

import os
import pwd
import shutil
import socket
import subprocess
import time
from dataclasses import dataclass
from pathlib import Path

import pytest
from sqlalchemy import text
from sqlmodel import SQLModel, create_engine

import grimoire.models  # noqa: F401  (registers the tables on the metadata)

# Without a UTF-8 client encoding psycopg can return the server version as
# bytes, and the SQLAlchemy version check then raises a TypeError.
os.environ.setdefault("PGCLIENTENCODING", "UTF8")


# Schema parts that only the hub migrations made, which create_all cannot
# derive from the models. Each part is copied from the hub-final migration
# named above it. The restored dump carries all of them.
HUB_DDL = [
    # 20260617000000_public_reader_role: the role that tests prove has no grant.
    """
    DO $$
    BEGIN
        IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'public_reader') THEN
            CREATE ROLE public_reader NOLOGIN;
        END IF;
    END $$
    """,
    # 20260703070000_grimoire_schema: column defaults and one active session.
    "ALTER TABLE grimoire.entity ALTER COLUMN source_type SET DEFAULT 'extracted'",
    "ALTER TABLE grimoire.entity ALTER COLUMN is_global SET DEFAULT TRUE",
    "ALTER TABLE grimoire.game_session ALTER COLUMN status SET DEFAULT 'active'",
    "CREATE UNIQUE INDEX idx_grimoire_game_session_one_active"
    " ON grimoire.game_session (campaign_id) WHERE status != 'ended'",
    # 20261001180000_grimoire_session_event, 20261002110000_grimoire_note and
    # 20261011000000_grimoire_inventory: generated row ids.
    "ALTER TABLE grimoire.session_event ALTER COLUMN id SET DEFAULT gen_random_uuid()",
    "ALTER TABLE grimoire.note ALTER COLUMN id SET DEFAULT gen_random_uuid()",
    "ALTER TABLE grimoire.inventory_item ALTER COLUMN id SET DEFAULT gen_random_uuid()",
    "ALTER TABLE grimoire.inventory_change ALTER COLUMN id SET DEFAULT gen_random_uuid()",
    # 20261011000000_grimoire_inventory: the append-only audit and soft delete.
    """
    CREATE FUNCTION grimoire.inventory_change_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
    BEGIN
        IF pg_trigger_depth() > 1
           AND (to_jsonb(NEW) - ARRAY['who_member_id', 'session_id', 'event_id'])
             = (to_jsonb(OLD) - ARRAY['who_member_id', 'session_id', 'event_id'])
           AND (NEW.who_member_id IS NULL OR NEW.who_member_id IS NOT DISTINCT FROM OLD.who_member_id)
           AND (NEW.session_id IS NULL OR NEW.session_id IS NOT DISTINCT FROM OLD.session_id)
           AND (NEW.event_id IS NULL OR NEW.event_id IS NOT DISTINCT FROM OLD.event_id)
        THEN
            RETURN NEW;
        END IF;
        RAISE EXCEPTION 'inventory_change is append-only';
    END;
    $$
    """,
    """
    CREATE TRIGGER inventory_change_append_only
        BEFORE UPDATE ON grimoire.inventory_change
        FOR EACH ROW EXECUTE FUNCTION grimoire.inventory_change_append_only()
    """,
    """
    CREATE FUNCTION grimoire.inventory_change_no_delete() RETURNS trigger
    LANGUAGE plpgsql AS $$
    BEGIN
        IF pg_trigger_depth() > 1 THEN
            RETURN OLD;
        END IF;
        RAISE EXCEPTION 'inventory_change is append-only';
    END;
    $$
    """,
    """
    CREATE TRIGGER inventory_change_no_delete
        BEFORE DELETE ON grimoire.inventory_change
        FOR EACH ROW EXECUTE FUNCTION grimoire.inventory_change_no_delete()
    """,
    """
    CREATE FUNCTION grimoire.inventory_item_no_hard_delete() RETURNS trigger
    LANGUAGE plpgsql AS $$
    BEGIN
        IF pg_trigger_depth() > 1 THEN
            RETURN OLD;
        END IF;
        RAISE EXCEPTION 'inventory_item is soft-deleted';
    END;
    $$
    """,
    """
    CREATE TRIGGER inventory_item_no_hard_delete
        BEFORE DELETE ON grimoire.inventory_item
        FOR EACH ROW EXECUTE FUNCTION grimoire.inventory_item_no_hard_delete()
    """,
]


@dataclass
class PgInfo:
    """Connection info for the test PostgreSQL instance."""

    url: str
    port: int


def _pg_paths() -> tuple[Path, Path]:
    srcdir = Path(os.environ.get("TEST_SRCDIR", ""))
    for name in ("+postgres+postgres_test", "postgres_test"):
        root = srcdir / name
        binary = root / "usr/lib/postgresql/16/bin"
        if (binary / "postgres").exists():
            return binary, root / "usr/share/postgresql/16"
    raise FileNotFoundError(f"@postgres_test runfiles are missing under {srcdir}")


def _pg_preexec() -> None:
    """PostgreSQL refuses to run as root, and CI runs tests as root."""
    if os.getuid() == 0:
        nobody = pwd.getpwnam("nobody")
        os.setgid(nobody.pw_gid)
        os.setuid(nobody.pw_uid)


@pytest.fixture(scope="session")
def pg(tmp_path_factory):
    """Start PostgreSQL with pgvector and create the Grimoire tables."""
    tmp = tmp_path_factory.mktemp("pg")
    pg_bin, pg_share = _pg_paths()
    # initdb needs the sample files, and the runfiles are read-only.
    share = tmp / "share"
    shutil.copytree(pg_share, share)
    for name, content in {
        "postgresql.conf.sample": "listen_addresses = '127.0.0.1'\n",
        "pg_hba.conf.sample": "host all all 127.0.0.1/32 trust\n",
        "pg_ident.conf.sample": "# test identity map\n",
    }.items():
        if not (share / name).exists():
            (share / name).write_text(content)
    data = tmp / "data"
    data.mkdir()
    if os.getuid() == 0:
        nobody = pwd.getpwnam("nobody")
        os.chown(data, nobody.pw_uid, nobody.pw_gid)
        for parent in (tmp, *tmp.parents):
            parent.chmod(parent.stat().st_mode | 0o111)
    initdb = subprocess.run(
        [pg_bin / "initdb", "-D", data, "-U", "test", "--no-locale", "-L", share],
        capture_output=True,
        text=True,
        preexec_fn=_pg_preexec,
    )
    if initdb.returncode:
        raise RuntimeError(f"initdb failed:\n{initdb.stdout}{initdb.stderr}")
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
    # A file, not a pipe: expected SQL errors must not fill a pipe and block.
    with (tmp / "postgres.log").open("w+") as log:
        server = subprocess.Popen(
            [pg_bin / "postgres", "-D", data, "-h", "127.0.0.1", "-p", str(port)]
            + ["-c", "unix_socket_directories=", "-c", "fsync=off"],
            stdout=log,
            stderr=subprocess.STDOUT,
            preexec_fn=_pg_preexec,
        )
        try:
            ready = [pg_bin / "pg_isready", "-h", "127.0.0.1", "-p", str(port)]
            deadline = time.monotonic() + 30
            while subprocess.run(ready, capture_output=True).returncode:
                if server.poll() is not None or time.monotonic() > deadline:
                    log.seek(0)
                    raise RuntimeError(f"PostgreSQL did not start:\n{log.read()}")
                time.sleep(0.2)
            base_url = f"postgresql+psycopg://test@127.0.0.1:{port}"
            admin = create_engine(f"{base_url}/postgres", isolation_level="AUTOCOMMIT")
            with admin.connect() as connection:
                connection.execute(text("CREATE DATABASE grimoire"))
            admin.dispose()
            url = f"{base_url}/grimoire"
            engine = create_engine(url)
            with engine.begin() as connection:
                connection.execute(text("CREATE EXTENSION vector"))
                connection.execute(text("CREATE SCHEMA grimoire"))
                # Empty unless a test imports the platform account models.
                connection.execute(text("CREATE SCHEMA platform_auth"))
                # Empty unless a test imports the private chat models.
                connection.execute(text("CREATE SCHEMA grimoire_chat"))
                SQLModel.metadata.create_all(connection)
                for statement in HUB_DDL:
                    connection.execute(text(statement))
            engine.dispose()
            yield PgInfo(url=url, port=port)
        finally:
            server.terminate()
            try:
                server.wait(timeout=30)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait(timeout=5)
