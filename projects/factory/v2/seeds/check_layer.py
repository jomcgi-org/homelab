"""Pack the coder checks from Bazel inputs. No installer runs in a turn."""

from __future__ import annotations

import gzip
import io
import json
import re
import sys
import tarfile
import zipfile
from pathlib import Path

LIB = "usr/lib/factory-checks"
SITE = "opt/python/lib/python3.13/site-packages"
LIBSTDCXX_SONAME = re.compile(r"libstdc\+\+\.so\.6\.\d+(?:\.\d+)*")


def runtime(layout: Path) -> dict[str, bytes]:
    """Get the GNU loader and libraries for Ruff and Node from pinned Ubuntu."""
    manifest = json.loads((layout / "index.json").read_text())

    def blob(entry):
        return layout / "blobs" / entry["digest"].replace(":", "/")

    while "manifests" in manifest:
        (entry,) = manifest["manifests"]
        manifest = json.loads(blob(entry).read_text())
    needed = {
        "ld-linux-x86-64.so.2",
        "libc.so.6",
        "libdl.so.2",
        "libgcc_s.so.1",
        "libm.so.6",
        "libpthread.so.0",
        "librt.so.1",
        "libstdc++.so.6",
    }
    libraries = {}
    for entry in manifest["layers"]:
        with tarfile.open(blob(entry)) as archive:
            for member in archive:
                if not member.isfile():
                    continue
                name = Path(member.name).name
                if LIBSTDCXX_SONAME.fullmatch(name):
                    name = "libstdc++.so.6"
                if name in needed:
                    data = archive.extractfile(member).read()
                    if not data.startswith(b"\x7fELF"):
                        continue
                    libraries[name] = data
    missing = needed - libraries.keys()
    if missing:
        raise ValueError(f"Missing runtime libraries: {sorted(missing)}")
    return libraries


def build(output, native, ubuntu, node, ci, musl, *wheels):
    with (
        open(output, "wb") as raw,
        gzip.GzipFile(
            filename="", mode="wb", fileobj=raw, compresslevel=6, mtime=0
        ) as compressed,
        tarfile.open(fileobj=compressed, mode="w|") as layer,
    ):

        def add(path, data, mode=0o755):
            member = tarfile.TarInfo(path)
            member.size = len(data)
            member.mode = mode
            layer.addfile(member, io.BytesIO(data))

        def executable(name, data):
            # The Codex harness uses musl. Keep glibc private to the GNU
            # binaries so their children still use the harness libraries.
            if b"/lib64/ld-linux-x86-64.so.2\0" in data:
                add(f"{LIB}/{name}", data)
                data = f"""#!/bin/sh
lib="${{0%/*}}/../lib/factory-checks"
exec "$lib/ld-linux-x86-64.so.2" --library-path "$lib" "$lib/{name}" "$@"
""".encode()
            add(f"usr/bin/{name}", data)

        for name, data in sorted(runtime(Path(ubuntu)).items()):
            add(f"{LIB}/{name}", data)
        with tarfile.open(native) as archive:
            for member in archive:
                if member.isfile():
                    executable(
                        Path(member.name).name, archive.extractfile(member).read()
                    )
        executable("node", Path(node).read_bytes())
        add("usr/bin/ci", Path(ci).read_bytes())
        # Use the seed's CPython even if the base has no musl loader.
        with tarfile.open(musl, ignore_zeros=True) as archive:
            add(f"{LIB}/musl", archive.extractfile("lib/ld-musl-x86_64.so.1").read())
        add(
            "usr/bin/pytest",
            b"""#!/bin/sh
root="${0%/*}/../.."
exec "$root/usr/lib/factory-checks/musl" "$root/opt/python/bin/python3" -m pytest "$@"
""",
        )
        for wheel in sorted(wheels, key=lambda path: Path(path).name):
            with zipfile.ZipFile(wheel) as archive:
                for path in sorted(archive.namelist()):
                    # Use PyYAML's pure Python reader on musl. The optional C
                    # extension in the Linux wheel links against glibc.
                    if path.endswith(("/", ".so")):
                        continue
                    if Path(path).is_absolute() or ".." in Path(path).parts:
                        raise ValueError(f"Invalid wheel path: {path}")
                    add(f"{SITE}/{path}", archive.read(path), 0o644)


if __name__ == "__main__":
    build(*sys.argv[1:])
