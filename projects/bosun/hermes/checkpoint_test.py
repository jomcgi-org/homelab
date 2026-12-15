"""Unit tests for Hermes state.db VACUUM INTO checkpoint and restore helper."""

from __future__ import annotations

import io
from pathlib import Path
import sqlite3
import tarfile

import pytest

from projects.bosun.hermes.checkpoint import (
    CheckpointError,
    checkpoint_and_archive,
    restore_archive,
)


def _create_wal_state_db(db_path: Path) -> sqlite3.Connection:
    conn = sqlite3.connect(str(db_path))
    conn.execute("PRAGMA journal_mode=WAL")
    conn.execute(
        "CREATE TABLE turns (id INTEGER PRIMARY KEY, channel TEXT, summary TEXT)"
    )
    conn.execute(
        "INSERT INTO turns (channel, summary) VALUES (?, ?)",
        ("1575140752776757368", "Turn 1 persisted in WAL"),
    )
    conn.commit()
    return conn


def test_vacuum_into_wal_checkpoint_excludes_sidecars_and_credentials(
    tmp_path: Path,
) -> None:
    src = tmp_path / "src"
    src.mkdir()
    db_path = src / "state.db"
    conn = _create_wal_state_db(db_path)
    try:
        (src / "MEMORY.md").write_text("# Memory\n- Prefers concise answers.\n")
        (src / "USER.md").write_text("# User\n- Operator: Joe\n")
        (src / ".credentials.json").write_text('{"api_key":"should-not-archive"}')
        (src / "auth.json").write_text('{"secret":"should-not-archive"}')
        # Ensure WAL file exists while connection is still open.
        assert (src / "state.db-wal").exists()

        archive = tmp_path / "out" / "hermes-checkpoint.tar.gz"
        meta = checkpoint_and_archive(src, archive)
    finally:
        conn.close()

    assert meta.included_files == ("MEMORY.md", "USER.md", "state.db")
    with tarfile.open(archive, "r:gz") as tf:
        names = tf.getnames()
    assert names == ["MEMORY.md", "USER.md", "state.db"]

    dest = tmp_path / "restored"
    result = restore_archive(archive, dest)
    assert result.state_db_integrity == "ok"
    assert result.restored_files == ("MEMORY.md", "USER.md", "state.db")
    assert (dest / "MEMORY.md").read_text() == "# Memory\n- Prefers concise answers.\n"
    assert (dest / "USER.md").read_text() == "# User\n- Operator: Joe\n"
    assert not (dest / "state.db-wal").exists()
    assert not (dest / "state.db-shm").exists()
    assert not (dest / ".credentials.json").exists()

    verify = sqlite3.connect(str(dest / "state.db"))
    try:
        rows = verify.execute("SELECT channel, summary FROM turns").fetchall()
    finally:
        verify.close()
    assert rows == [("1575140752776757368", "Turn 1 persisted in WAL")]


def test_checkpoint_without_optional_memory_files(tmp_path: Path) -> None:
    src = tmp_path / "src"
    src.mkdir()
    conn = _create_wal_state_db(src / "state.db")
    conn.close()

    archive = tmp_path / "checkpoint.tar.gz"
    meta = checkpoint_and_archive(src, archive)
    assert meta.included_files == ("state.db",)

    dest = tmp_path / "restored"
    result = restore_archive(archive, dest)
    assert result.restored_files == ("state.db",)
    assert result.state_db_integrity == "ok"


def test_restore_rejects_path_traversal_wal_and_symlinks(tmp_path: Path) -> None:
    for bad_name in ("../escape.txt", "state.db-wal", "auth.json", "/etc/passwd"):
        bad_archive = tmp_path / f"bad-{abs(hash(bad_name))}.tar.gz"
        with tarfile.open(bad_archive, "w:gz") as tf:
            info = tarfile.TarInfo(name=bad_name)
            payload = b"bad"
            info.size = len(payload)
            tf.addfile(info, io.BytesIO(payload))
        with pytest.raises(CheckpointError, match="disallowed archive member"):
            restore_archive(bad_archive, tmp_path / "dest")

    symlink_archive = tmp_path / "symlink.tar.gz"
    with tarfile.open(symlink_archive, "w:gz") as tf:
        info = tarfile.TarInfo(name="MEMORY.md")
        info.type = tarfile.SYMTYPE
        info.linkname = "/etc/hosts"
        tf.addfile(info)
    with pytest.raises(CheckpointError, match="disallowed archive member"):
        restore_archive(symlink_archive, tmp_path / "dest-symlink")


def test_restore_rejects_corrupt_sqlite_database(tmp_path: Path) -> None:
    corrupt_archive = tmp_path / "corrupt.tar.gz"
    with tarfile.open(corrupt_archive, "w:gz") as tf:
        payload = b"not a real sqlite database"
        info = tarfile.TarInfo(name="state.db")
        info.size = len(payload)
        tf.addfile(info, io.BytesIO(payload))
    with pytest.raises(CheckpointError, match="integrity check"):
        restore_archive(corrupt_archive, tmp_path / "dest-corrupt")
