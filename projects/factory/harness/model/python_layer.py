"""Write the Bazel toolchain's CPython as an image layer at /opt/python.

Standard input names the toolchain's files. The layer takes the library from
that list and never from a directory. Outside a sandbox, the directory also
holds what the toolchain leaves out, such as two copies of libpython.

The layer also adds /usr/local/bin/python3, the interpreter that the
`#!/usr/bin/env python3` shebangs of model-server and factory-model find.
"""

import sys
import tarfile
from pathlib import Path


def build(output, interpreter, files):
    interpreter = Path(interpreter)  # <runtime>/bin/python3
    runtime = interpreter.parent.parent
    library = sorted(path for path in files if runtime / "lib" in path.parents)
    with tarfile.open(output, "w") as layer:
        for path in [interpreter, *library]:
            # A remote build host gets copies in place of links, and its own
            # file modes. Set both here, so every host writes the same layer.
            member = tarfile.TarInfo(f"opt/python/{path.relative_to(runtime)}")
            member.size = path.stat().st_size
            member.mode = 0o755 if path == interpreter else 0o644
            with path.open("rb") as data:
                layer.addfile(member, data)
        link = tarfile.TarInfo("usr/local/bin/python3")
        link.type = tarfile.SYMTYPE
        link.linkname = "/opt/python/bin/python3"
        link.mode = 0o777
        layer.addfile(link)


if __name__ == "__main__":
    build(*sys.argv[1:], map(Path, sys.stdin.read().split()))
