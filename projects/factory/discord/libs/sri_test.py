"""A house-2 page loads the house files from /_lib/ with matching hashes."""

import base64
import hashlib
import os
import re
from pathlib import Path

LIBS = dict(
    zip(os.environ["LIB_NAMES"].split(), os.environ["LIB_FILES"].split(), strict=True)
)
PAGES = os.environ["PAGES"].split()
REF = re.compile(r'(?:src|href)="/_lib/([^"]+)"\s+integrity="([^"]+)"')
# What a house-2 page loads: the stylesheet, then the six scripts in order.
HOUSE = [
    "house-2.css",
    "lucide-1.72.0.min.js",
    "mermaid-12.3.0.min.js",
    "vega-6.4.0.min.js",
    "vega-lite-6.5.0.min.js",
    "vega-embed-7.3.0.min.js",
    "house-2.js",
]


# The bosun-libs Job never replaces a stored script, style or font, because
# published pages load it by name and pin the hash of each script and style.
# A change to one of these files goes in a new file (house-4, a new library
# version) with a new entry here.
FROZEN = {
    "mermaid-12.3.0.min.js": "sha384-HHW54r639fK42Ip0coGF3mz8oSiGn0eEoWNTLs75X7H63pLSDBa0Tqs0RwGmLlXE",
    "vega-6.4.0.min.js": "sha384-VKdcJr3ZaBIJMbVcopTAI/JEuUkSY6qnwVu9iLuw0DnQ9gQ1JjsfZJhXFQAgNi43",
    "vega-lite-6.5.0.min.js": "sha384-pV2l7nzmyxZh02knvUH7N8zvtyCYsYiGt+SsE/emG/dFiBI6G0YJZFZ2FzEX72P3",
    "vega-embed-7.3.0.min.js": "sha384-Muy1QRxYFeNrA1zShc1KtN4OfipkR/61gt+HWqN57c1Zxu3Oe16TsilsruVVjfKL",
    "lucide-1.72.0.min.js": "sha384-LJKEYnLhvei+XTxKjLahwKnS/kWFWfkb3n+v8n7YKWAAS3oamYHQyT4Bwch3XplL",
    "inter-5.3.0-latin-wght-normal.woff2": "sha384-l0ql7Q1zqvX5klAVRwYjcMVCkCxg5dMTdghsIlC3pYkX6wwEHerh2bP/4yAao3Im",
    "schibsted-grotesk-5.3.0-latin-wght-normal.woff2": "sha384-0V0mgU+ToSPPuG3MKsv1iCsK5wD2uAbpb2EdI03oiOwT4a0sWkkXLtA04rgH2gOv",
    "source-sans-3-5.3.2-latin-wght-normal.woff2": "sha384-oSdQfecwCUJ4p5xbT6BKEzBGwcVpEf9a7W2r31zm0wU0IXcWzTzXkEcWZEsvgf3+",
    "source-serif-4-5.3.2-latin-opsz-normal.woff2": "sha384-evn7x+azr6PYq3DOgeObuTOkVKceROkR3IcrDIFMJS5hIy3mOsEj1SfRA80PvQ+7",
    "source-serif-4-5.3.2-latin-400-italic.woff2": "sha384-X8/PN0NCJkZ/dVLPI+6jbrX75jDwysBJ/iuWUmedAoIkaLktFGSbG6krNZq6JJbR",
    "jetbrains-mono-5.3.1-latin-wght-normal.woff2": "sha384-g2p3DONsRgB71ryU0/Vwr5KWy0Mcp8CSPjzC+3EhRMPKkz5MLtwxpE6GK3i2I9E2",
    "house-1.css": "sha384-oWMsm4jALoVOD2EWe0AkXNEKEt+4L3gH2oWjZ4puAs/OZARfQJFLZBG+Tlezyhl1",
    "house-1.js": "sha384-9EOYVkdNo9W4GjxIL8cWRcTyJMNXZjkZn/PalibQakU5HfCPm2WvBFRQ6of/891+",
    "house-2.css": "sha384-a2fadyQmBhj6Aujn4v94i0XtFMp6Ab2iatksRuqSrURuIf26LE2KB0rBR5ouNLB2",
    "house-2.js": "sha384-QnBr/08aY6bzFwE+905otA0BI+TfSTDpsUrz/7FoJ5xlO9gNcC2ugi/gsjDa6H3E",
    "house-3.css": "sha384-umrzYOoiyKdiPgJbFHcPQkTugM9nM01I1NKK64WWzHN0BJOK1d2s7BCQMzS/1Qvr",
    "house-3.js": "sha384-ign6sJkxzQiKcr09uW8kthPmW9xdRGUw5Bu0cbzYV1mhVqfmIjbg01DXJDY/LJYx",
}
# The Job reads a stored file in one piece of at most this size to compare it.
MAX_READ = 8 << 20


def sri(name):
    digest = hashlib.sha384(Path(LIBS[name]).read_bytes()).digest()
    return "sha384-" + base64.b64encode(digest).decode()


def test_pages_load_the_house_files_with_their_hashes():
    for page in PAGES:
        refs = REF.findall(Path(page).read_text())
        assert [name for name, _ in refs] == HOUSE, page
        for name, integrity in refs:
            assert integrity == sri(name), (page, name)


def test_pages_load_nothing_else():
    for page in PAGES:
        html = Path(page).read_text()
        for value in re.findall(r"""(?:src|href)\s*=\s*["']([^"']*)""", html):
            assert value.startswith(("/_lib/", "#")), (page, value)
        assert "@import" not in html and "url(" not in html, page


def test_the_stylesheets_load_fonts_from_lib_only():
    for name in ("house-1.css", "house-2.css"):
        css = Path(LIBS[name]).read_text()
        for url in re.findall(r"url\(\"?([^\")]+)", css):
            assert url.startswith("/_lib/"), (name, url)
            assert url.removeprefix("/_lib/") in LIBS, (name, url)


def test_house_3_loads_its_fonts_from_its_own_folder():
    # A relative name is a file beside the stylesheet, so a file of /_lib/.
    css = Path(LIBS["house-3.css"]).read_text()
    urls = re.findall(r"url\(\s*[\"']?([^\"')]+)", css)
    files = [url for url in urls if not url.startswith("data:image/svg+xml,")]
    assert len(files) == css.count("@font-face") > 0
    for name in files:
        assert name in LIBS and name.endswith(".woff2"), name
    assert "@import" not in css


def test_each_script_style_and_font_is_frozen():
    # The Job treats every file but a page (.html) and a license text (.txt)
    # as one of these.
    files = {name for name in LIBS if not name.endswith((".html", ".txt"))}
    assert files == set(FROZEN)
    for name, integrity in FROZEN.items():
        assert sri(name) == integrity, f"{name} changed: add a new version instead"


def test_the_job_can_read_each_frozen_file():
    for name in FROZEN:
        assert Path(LIBS[name]).stat().st_size <= MAX_READ, name
