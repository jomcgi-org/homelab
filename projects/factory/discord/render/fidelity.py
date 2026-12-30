"""Run against the renderer with python3 fidelity.py [base URL].

fidelity_test.py runs the same cases in Bazel.
"""

from http.client import HTTPConnection
import os
from pathlib import Path
import sys
import unittest
from urllib.parse import urlsplit

BASE = urlsplit("http://localhost:8080")
GOLDENS = Path(__file__).with_name("goldens")
# How often a golden may meet the renderer's deadline (504) before it fails.
ATTEMPTS = 1
# Bazel keeps the files of this folder, so a changed image can be fetched.
OUTPUTS = os.environ.get("TEST_UNDECLARED_OUTPUTS_DIR")


def post(route, body):
    connection = HTTPConnection(BASE.hostname, BASE.port, timeout=10)
    try:
        connection.request("POST", route, body)
        response = connection.getresponse()
        return response.status, response.read()
    finally:
        connection.close()


def goldens():
    """Yields each golden's source and the route that draws it."""
    for path in sorted(GOLDENS.glob("*.mmd")) + sorted(GOLDENS.glob("*.json")):
        if path.name.endswith(".table.json"):
            yield path, "/table"
        else:
            yield path, "/vega-lite" if path.suffix == ".json" else "/mermaid"
    for path in sorted(GOLDENS.glob("*.html")):
        yield path, "/html"


def draw(route, spec):
    for _ in range(ATTEMPTS):
        status, result = post(route, spec)
        if status != 504:
            break
    return status, result


class Renderer(unittest.TestCase):
    def test_goldens(self):
        specs = list(goldens())
        self.assertGreater(len(specs), 0)
        failures = []
        for path, route in specs:
            png = path.with_suffix(".png")
            status, result = draw(route, path.read_bytes())
            if status != 200:
                failures.append(f"{png.name}: HTTP {status} {result[:80]}")
            elif not png.exists() or result != png.read_bytes():
                failures.append(f"{png.name} changed")
                if OUTPUTS:
                    Path(OUTPUTS, png.name).write_bytes(result)
        self.assertFalse(failures, "\n" + "\n".join(failures))

    def test_refusals(self):
        cases = [
            (
                "/vega-lite",
                b'{"layer":[{"data":{"url":"https://example.org/data.csv"}}]}',
                422,
            ),
            ("/mermaid", b'flowchart LR\nA-->B\nclick B "https://example.org"', 422),
            ("/mermaid", b"sequenceDiagram\nlink Alice: Dashboard @ /local", 422),
            ("/vega-lite", b" " * 65537, 413),
            ("/mermaid", b" " * 65537, 413),
            ("/vega-lite", b'{"width":4097,"height":10,"mark":"point"}', 422),
            ("/table", b'{"columns":["a"],"rows":[["1","2"]]}', 422),
            ("/mermaid", b"%%{init: {'theme': 'dark'}}%%\nflowchart LR\nA-->B", 422),
            ("/html", b" " * 65537, 413),
            ("/html", b"<script>document.write(1)</script>", 422),
            ("/html", b'<img src="https://example.org/a.png">', 422),
            ("/html", b'<p style="background:u\\72l(/etc/hostname)">x</p>', 422),
            # The engine refuses these. The check of the source does not.
            ("/html", b'<p style="font-family:Inter">x</p>', 422),
            ("/html", "<p>\u4f60</p>".encode(), 422),
            ("/html", b"<div>" * 600, 422),
            ("/html", b'<p style="height:1400px">x</p>', 422),
            ("/html", b'<p style="height:9999999px">x</p>', 422),
        ]
        for route, body, expected in cases:
            with self.subTest(route=route, size=len(body)):
                self.assertEqual(post(route, body)[0], expected)


if __name__ == "__main__":
    if len(sys.argv) > 1:
        BASE = urlsplit(sys.argv.pop(1))
    unittest.main()
