"""Run the fidelity suite against the files of the renderer's image."""

import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from urllib.parse import urlsplit

import fidelity
from fidelity import Renderer  # noqa: F401 (the cases of this test)

SHIM = """#!/bin/sh
exec "{root}/lib/ld-linux-x86-64.so.2" --library-path "{root}/lib:{root}/usr/lib" \
    "{root}/usr/local/bin/{engine}" "$@"
"""


def unpack(layout, root):
    def blob(entry):
        return layout / "blobs" / entry["digest"].replace(":", "/")

    def files(member, path):  # Only root can make the devices in /dev.
        return None if member.isdev() else tarfile.tar_filter(member, path)

    (image,) = json.loads((layout / "index.json").read_text())["manifests"]
    for layer in json.loads(blob(image).read_text())["layers"]:
        with tarfile.open(blob(layer)) as tar:
            tar.extractall(root, filter=files)


def setUpModule():
    scratch = tempfile.TemporaryDirectory()
    unittest.addModuleCleanup(scratch.cleanup)
    root, shims, tmp = (Path(scratch.name, name) for name in ("root", "bin", "tmp"))
    unpack(Path(os.environ["IMAGE_LAYOUT"]), root)
    tmp.mkdir()
    shims.mkdir()
    # The engines run with the C library of the image: vl-convert needs a newer
    # one than an executor can have.
    for engine in ("mmdr", "vl-convert"):
        shim = shims / engine
        shim.write_text(SHIM.format(root=root, engine=engine))
        shim.chmod(0o755)
    # This is the whole environment. Without HOME, the engines find no font or
    # font cache of the executor.
    server = subprocess.Popen(
        [root / "usr/local/bin/factory-discord-render", "127.0.0.1:0"],
        env={
            "FONTCONFIG_FILE": str(root / "etc/fonts/fonts.conf"),
            "PATH": f"{shims}:/usr/bin:/bin",
            "TMPDIR": str(tmp),
        },
        stdout=subprocess.PIPE,
        text=True,
    )
    unittest.addModuleCleanup(server.stdout.close)
    unittest.addModuleCleanup(server.wait)
    unittest.addModuleCleanup(server.kill)
    address = server.stdout.readline().removeprefix("listening on ").strip()
    fidelity.BASE = urlsplit(f"http://{address}")
    # A busy executor can pass the deadlines of the renderer.
    fidelity.ATTEMPTS = 5


def tearDownModule():
    unittest.doModuleCleanups()  # pytest does not run them itself.
