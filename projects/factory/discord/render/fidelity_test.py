"""Run the fidelity suite and the theme checks against the renderer's image."""

import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import unittest
from urllib.parse import urlsplit
from xml.etree import ElementTree

import fidelity
from fidelity import Renderer  # noqa: F401 (the cases of this test)

SHIM = """#!/bin/sh
exec "{root}/lib/ld-linux-x86-64.so.2" --library-path "{root}/lib:{root}/usr/lib" \
    "{root}/usr/local/bin/{engine}" "$@"
"""
ROOT = None  # The unpacked image.


class HouseTheme(unittest.TestCase):
    def setUp(self):
        files = map(Path, os.environ["HOUSE_THEME"].split())
        self.theme = {file.name: json.loads(file.read_text()) for file in files}

    def test_sources_hold_no_colour(self):
        sources = list(Path(__file__).with_name("src").glob("*.rs"))
        self.assertTrue(sources)
        for path in sources:
            code = path.read_text().split("#[cfg(test)]")[0]
            self.assertEqual(re.findall(r"#[0-9a-fA-F]{3,8}\b", code), [], path.name)

    def test_image_ships_the_theme_fonts(self):
        chart = self.theme["vega-lite.json"]
        lists = [self.theme["mermaid.json"]["themeVariables"]["fontFamily"]]
        for block in (chart, *chart.values()):
            if isinstance(block, dict):
                lists += [v for k, v in block.items() if k.lower().endswith("font")]
        named = {name.strip(' "') for names in lists for name in names.split(",")}
        fonts = (ROOT / "usr/share/fonts").rglob("*.ttf")
        shipped = {path.stem.split("-")[0] for path in fonts}
        self.assertLessEqual(
            {name.replace(" ", "") for name in named - {"sans-serif"}}, shipped
        )
        # The generic names of src/theme.rs mean the families of the theme.
        aliases = {
            alias.findtext("family"): alias.findtext("prefer/family")
            for alias in ElementTree.parse(ROOT / "etc/fonts/fonts.conf").iter("alias")
        }
        for generic, names in (
            ("cursive", chart["font"]),
            ("fantasy", chart["title"]["font"]),
        ):
            self.assertEqual(aliases[generic], names.split(",")[0].strip('"'))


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
    global ROOT
    scratch = tempfile.TemporaryDirectory()
    unittest.addModuleCleanup(scratch.cleanup)
    root, shims, tmp = (Path(scratch.name, name) for name in ("root", "bin", "tmp"))
    unpack(Path(os.environ["IMAGE_LAYOUT"]), root)
    ROOT = root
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
