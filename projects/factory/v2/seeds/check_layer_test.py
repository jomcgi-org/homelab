"""Unit tests for check_layer runtime library extraction."""

from __future__ import annotations

import hashlib
import io
import json
import tarfile
from pathlib import Path

import check_layer

ELF_HEADER = b"\x7fELF\x02\x01\x01\x00"


def _write_oci_layout(layout: Path, files: dict[str, bytes]) -> None:
    blobs = layout / "blobs/sha256"
    blobs.mkdir(parents=True)

    layer_buf = io.BytesIO()
    with tarfile.open(fileobj=layer_buf, mode="w") as archive:
        for name, data in files.items():
            info = tarfile.TarInfo(name)
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))
    layer_bytes = layer_buf.getvalue()
    layer_digest = hashlib.sha256(layer_bytes).hexdigest()
    (blobs / layer_digest).write_bytes(layer_bytes)

    manifest = json.dumps({"layers": [{"digest": f"sha256:{layer_digest}"}]}).encode()
    manifest_digest = hashlib.sha256(manifest).hexdigest()
    (blobs / manifest_digest).write_bytes(manifest)

    (layout / "index.json").write_text(
        json.dumps({"manifests": [{"digest": f"sha256:{manifest_digest}"}]})
    )


def test_runtime_ignores_libstdcxx_gdb_script_and_non_elf(tmp_path: Path) -> None:
    elf_libstdcxx = ELF_HEADER + b"real-libstdcxx"
    files = {
        "lib/x86_64-linux-gnu/ld-linux-x86-64.so.2": ELF_HEADER + b"ld",
        "lib/x86_64-linux-gnu/libc.so.6": ELF_HEADER + b"libc",
        "lib/x86_64-linux-gnu/libdl.so.2": ELF_HEADER + b"libdl",
        "lib/x86_64-linux-gnu/libgcc_s.so.1": ELF_HEADER + b"libgcc",
        "lib/x86_64-linux-gnu/libm.so.6": ELF_HEADER + b"libm",
        "lib/x86_64-linux-gnu/libpthread.so.0": ELF_HEADER + b"libpthread",
        "lib/x86_64-linux-gnu/librt.so.1": ELF_HEADER + b"librt",
        "usr/lib/x86_64-linux-gnu/libstdc++.so.6.0.33": elf_libstdcxx,
        # Arrives after libstdc++.so.6.0.33 in Ubuntu layers; must not overwrite it.
        "usr/lib/x86_64-linux-gnu/libstdc++.so.6.0.33-gdb.py": b"# gdb pretty-printers\n",
        # A non-ELF file sharing a needed basename must also be ignored.
        "usr/share/doc/libc.so.6": b"not an elf",
    }
    _write_oci_layout(tmp_path, files)

    libs = check_layer.runtime(tmp_path)

    assert libs["libstdc++.so.6"] == elf_libstdcxx
    assert libs["libc.so.6"] == ELF_HEADER + b"libc"
