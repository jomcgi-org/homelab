"""Assemble the amd64 explorer and its private glibc runtime in one OCI layer."""

import io
import json
import sys
import tarfile
from pathlib import Path


def build(output, release, ubuntu, bwrap, libcap, musl, launcher, offload):
    layout = Path(ubuntu)

    def blob(entry):
        return layout / "blobs" / entry["digest"].replace(":", "/")

    with tarfile.open(output, "w") as layer:

        def add(path, data, mode=0o755):
            member = tarfile.TarInfo(path)
            member.size = len(data)
            member.mode = mode
            layer.addfile(member, io.BytesIO(data))

        # Bun locates the appended application through /proc/self/exe.
        # Executing the loader directly would start Bun without the Pi payload.
        with tarfile.open(release) as archive:
            for member in archive:
                if member.isfile() and not member.name.startswith("pi/examples/"):
                    data = archive.extractfile(member).read()
                    if member.name == "pi/pi":
                        old = b"/lib64/ld-linux-x86-64.so.2\0"
                        new = b"/opt/pi/ld.so\0"
                        assert old in data[:4096]
                        data = data.replace(old, new.ljust(len(old), b"\0"), 1)
                    add("opt/" + member.name, data, member.mode)

        manifest = json.loads((layout / "index.json").read_text())
        while "manifests" in manifest:
            manifest = json.loads(blob(manifest["manifests"][0]).read_text())
        needed = {
            "libc.so.6",
            "libm.so.6",
            "libpthread.so.0",
            "libdl.so.2",
            "ld-linux-x86-64.so.2",
        }
        for entry in manifest["layers"]:
            with tarfile.open(blob(entry)) as archive:
                for member in archive:
                    name = Path(member.name).name
                    if member.isfile() and name in needed:
                        add(
                            "opt/pi/" + ("ld.so" if name.startswith("ld-") else name),
                            archive.extractfile(member).read(),
                        )
                        needed.remove(name)
        if needed:
            raise ValueError(f"Missing glibc files: {sorted(needed)}")

        for archive_path, source, target in [
            (musl, "lib/ld-musl-x86_64.so.1", "opt/explorer/musl"),
            (bwrap, "usr/bin/bwrap", "opt/explorer/bwrap"),
            (libcap, "usr/lib/libcap.so.2.78", "opt/explorer/libcap.so.2"),
        ]:
            with tarfile.open(archive_path, ignore_zeros=True) as archive:
                add(target, archive.extractfile(source).read())
        add("usr/local/bin/pi", Path(launcher).read_bytes())
        add("usr/local/bin/offload", Path(offload).read_bytes())


if __name__ == "__main__":
    build(*sys.argv[1:])
