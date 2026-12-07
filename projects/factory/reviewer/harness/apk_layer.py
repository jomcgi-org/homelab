"""Write the files of pinned Alpine apks as one image layer.

An apk is a gzip stream of a signature, the package metadata and the data
tar. The layer keeps only the data files, owned by root with mtime 0.
"""

import sys
import tarfile
from pathlib import Path

import yaml


def build(output, *apks):
    seen = set()
    with tarfile.open(output, "w", format=tarfile.PAX_FORMAT) as layer:
        for apk in apks:
            with tarfile.open(apk, "r:gz", ignore_zeros=True) as source:
                for member in source:
                    if member.name.startswith(".") or member.name in seen:
                        continue
                    if not (member.isdir() or member.isfile() or member.issym()):
                        raise SystemExit(f"{apk}: unexpected member {member.name}")
                    seen.add(member.name)
                    data = source.extractfile(member) if member.isfile() else None
                    member.uid = member.gid = 0
                    member.uname = member.gname = ""
                    member.mtime = 0
                    member.pax_headers = {}
                    layer.addfile(member, data)

        # Use the target interpreter's standard library directory. Package
        # only PyYAML's pure Python implementation across architectures.
        (stdlib,) = [
            name.rsplit("/", 1)[0]
            for name in seen
            if name.startswith("usr/lib/python") and name.endswith("/os.py")
        ]
        for module in sorted(Path(yaml.__file__).parent.glob("*.py")):
            entry = tarfile.TarInfo(f"{stdlib}/site-packages/yaml/{module.name}")
            entry.size = module.stat().st_size
            with module.open("rb") as stream:
                layer.addfile(entry, stream)


if __name__ == "__main__":
    build(*sys.argv[1:])
