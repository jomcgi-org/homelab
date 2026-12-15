"""Hermes state.db VACUUM INTO checkpoint and MEMORY.md/USER.md archive helper.

Factory v2 Slice 5 (projects/factory/v2-architecture.md):
- Snapshots Hermes `state.db` with SQLite `VACUUM INTO` so WAL/SHM sidecars are
  never archived and the restored DB is clean and self-contained.
- Archives only the strict allowlist (`state.db`, `MEMORY.md`, `USER.md`),
  excluding WAL/SHM files, credentials, and unexpected paths.
- Restores into a fresh directory with path/type/size validation and SQLite
  `PRAGMA integrity_check`.
"""

from __future__ import annotations

from dataclasses import dataclass
import gzip
import hashlib
import io
from pathlib import Path
import sqlite3
import tarfile
import tempfile

ALLOWED_ARCHIVE_FILES = frozenset({"state.db", "MEMORY.md", "USER.md"})
OPTIONAL_MEMORY_FILES = ("MEMORY.md", "USER.md")
DEFAULT_MAX_ARCHIVE_BYTES = 8 * 1024 * 1024
DEFAULT_MAX_EXTRACTED_BYTES = 32 * 1024 * 1024


class CheckpointError(ValueError):
    """Raised when a Hermes checkpoint archive or restore fails validation."""


@dataclass(frozen=True)
class CheckpointMetadata:
    archive_path: Path
    archive_sha256: str
    archive_bytes: int
    state_db_sha256: str
    state_db_bytes: int
    included_files: tuple[str, ...]


@dataclass(frozen=True)
class RestoreResult:
    target_dir: Path
    restored_files: tuple[str, ...]
    state_db_integrity: str


def _sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def _verify_sqlite_integrity(db_path: Path) -> str:
    conn = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    try:
        row = conn.execute("PRAGMA integrity_check").fetchone()
    except sqlite3.DatabaseError as exc:
        raise CheckpointError(f"sqlite integrity check failed: {exc}") from exc
    finally:
        conn.close()
    if not row or row[0] != "ok":
        raise CheckpointError(f"sqlite integrity check returned {row!r}")
    return str(row[0])


def _vacuum_into(source_db: Path, dest_db: Path) -> None:
    if not source_db.exists() or source_db.is_symlink() or not source_db.is_file():
        raise CheckpointError(f"source state.db must be a regular file: {source_db}")
    if dest_db.exists():
        dest_db.unlink()
    conn = sqlite3.connect(str(source_db))
    try:
        conn.execute("VACUUM INTO ?", (str(dest_db),))
    except sqlite3.DatabaseError as exc:
        raise CheckpointError(f"VACUUM INTO failed: {exc}") from exc
    finally:
        conn.close()


def checkpoint_and_archive(
    source_dir: Path,
    archive_path: Path,
    *,
    max_archive_bytes: int = DEFAULT_MAX_ARCHIVE_BYTES,
) -> CheckpointMetadata:
    """Create a deterministic tar.gz containing a VACUUM INTO state.db plus MEMORY.md/USER.md."""
    source_dir = Path(source_dir)
    archive_path = Path(archive_path)
    source_db = source_dir / "state.db"

    with tempfile.TemporaryDirectory(prefix="hermes-checkpoint-") as tmp:
        staged_db = Path(tmp) / "state.db"
        _vacuum_into(source_db, staged_db)
        _verify_sqlite_integrity(staged_db)

        state_bytes = staged_db.read_bytes()
        members: list[tuple[str, bytes]] = [("state.db", state_bytes)]

        for name in OPTIONAL_MEMORY_FILES:
            candidate = source_dir / name
            if not candidate.exists():
                continue
            if candidate.is_symlink() or not candidate.is_file():
                raise CheckpointError(f"refusing non-regular file {name}")
            members.append((name, candidate.read_bytes()))

        buf = io.BytesIO()
        with gzip.GzipFile(filename="", mode="wb", fileobj=buf, mtime=0) as gz:
            with tarfile.open(fileobj=gz, mode="w", format=tarfile.USTAR_FORMAT) as tf:
                for rel_name, payload in sorted(members, key=lambda item: item[0]):
                    info = tarfile.TarInfo(name=rel_name)
                    info.size = len(payload)
                    info.mode = 0o600
                    info.mtime = 0
                    info.uid = 0
                    info.gid = 0
                    info.uname = ""
                    info.gname = ""
                    tf.addfile(info, io.BytesIO(payload))

        archive_bytes = buf.getvalue()
        if len(archive_bytes) > max_archive_bytes:
            raise CheckpointError(
                f"checkpoint archive size {len(archive_bytes)} exceeds limit {max_archive_bytes}"
            )

        archive_path.parent.mkdir(parents=True, exist_ok=True)
        archive_path.write_bytes(archive_bytes)

        return CheckpointMetadata(
            archive_path=archive_path,
            archive_sha256=_sha256_bytes(archive_bytes),
            archive_bytes=len(archive_bytes),
            state_db_sha256=_sha256_bytes(state_bytes),
            state_db_bytes=len(state_bytes),
            included_files=tuple(sorted(name for name, _ in members)),
        )


def restore_archive(
    archive_path: Path,
    target_dir: Path,
    *,
    max_extracted_bytes: int = DEFAULT_MAX_EXTRACTED_BYTES,
) -> RestoreResult:
    """Validate and restore a Hermes checkpoint archive into target_dir."""
    archive_path = Path(archive_path)
    target_dir = Path(target_dir)
    if not archive_path.is_file():
        raise CheckpointError(f"checkpoint archive not found: {archive_path}")

    target_dir.mkdir(parents=True, exist_ok=True)
    extracted: dict[str, bytes] = {}
    total_bytes = 0

    try:
        with tarfile.open(archive_path, mode="r:gz") as tf:
            for member in tf.getmembers():
                raw_name = member.name
                clean_name = raw_name.removeprefix("./")
                if (
                    not member.isfile()
                    or member.issym()
                    or member.islnk()
                    or Path(clean_name).is_absolute()
                    or ".." in Path(clean_name).parts
                    or "/" in clean_name
                    or clean_name not in ALLOWED_ARCHIVE_FILES
                ):
                    raise CheckpointError(f"disallowed archive member: {raw_name!r}")
                if clean_name in extracted:
                    raise CheckpointError(f"duplicate archive member: {clean_name!r}")
                if member.size < 0 or total_bytes + member.size > max_extracted_bytes:
                    raise CheckpointError(
                        f"extracted size exceeds limit {max_extracted_bytes}"
                    )
                stream = tf.extractfile(member)
                if stream is None:
                    raise CheckpointError(f"unable to read member: {clean_name!r}")
                data = stream.read(max_extracted_bytes - total_bytes + 1)
                total_bytes += len(data)
                if total_bytes > max_extracted_bytes:
                    raise CheckpointError(
                        f"extracted size exceeds limit {max_extracted_bytes}"
                    )
                extracted[clean_name] = data
    except (tarfile.TarError, gzip.BadGzipFile, EOFError, OSError) as exc:
        raise CheckpointError(f"corrupt checkpoint archive: {exc}") from exc

    if "state.db" not in extracted:
        raise CheckpointError("checkpoint archive is missing required state.db")

    for name, data in sorted(extracted.items()):
        dest = target_dir / name
        dest.write_bytes(data)

    integrity = _verify_sqlite_integrity(target_dir / "state.db")
    return RestoreResult(
        target_dir=target_dir,
        restored_files=tuple(sorted(extracted)),
        state_db_integrity=integrity,
    )
