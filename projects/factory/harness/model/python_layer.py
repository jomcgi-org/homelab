"""Write a python-build-standalone archive as an image layer at /opt/python.

The layer also adds /usr/local/bin/python3, the interpreter that the
`#!/usr/bin/env python3` shebangs of model-server and factory-model find.
"""

import sys
import tarfile


def build(output, archive):
    with tarfile.open(archive) as source, tarfile.open(output, "w") as layer:
        for member in source:
            if not member.name.startswith("python/"):
                raise SystemExit(f"unexpected archive path: {member.name}")
            # Byte code is not written at run time (read-only root), so the
            # shipped .pyc files are the only cache. Keep them.
            data = source.extractfile(member) if member.isfile() else None
            member.name = "opt/" + member.name
            if member.islnk():
                member.linkname = "opt/" + member.linkname
            member.uid = member.gid = 0
            member.uname = member.gname = ""
            member.mtime = 0
            layer.addfile(member, data)
        link = tarfile.TarInfo("usr/local/bin/python3")
        link.type = tarfile.SYMTYPE
        link.linkname = "/opt/python/bin/python3"
        link.mode = 0o777
        layer.addfile(link)


if __name__ == "__main__":
    build(*sys.argv[1:])
