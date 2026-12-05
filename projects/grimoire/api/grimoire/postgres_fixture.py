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
                SQLModel.metadata.create_all(connection)
            engine.dispose()
            yield PgInfo(url=url, port=port)
        finally:
            server.terminate()
            try:
                server.wait(timeout=30)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait(timeout=5)
