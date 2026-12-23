"""Run the startup probe against servers that give right and wrong vectors."""

import base64
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import math
from pathlib import Path
import struct
import subprocess
import sys
from threading import Thread

import pytest

CHART = Path(__file__).parent
GOLDEN = (CHART / "golden.json").read_text()
VECTORS = {
    text: struct.unpack("<1024e", base64.b64decode(vector))
    for text, vector in json.loads(GOLDEN).items()
}
TEXTS = list(VECTORS)


def check(url):
    script = (CHART / "golden_check.py").read_text()
    command = [sys.executable, "-I", "-c", script, url, GOLDEN]
    return subprocess.run(command, capture_output=True, text=True, timeout=60)


def probe(vectors, status=200):
    """Run the check against a server that answers with these vectors."""

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert self.path == "/v1/embeddings"
            rows = [
                {"index": i, "embedding": vectors[text]}
                for i, text in enumerate(request["input"])
                if text in vectors
            ]
            self.send_response(status)
            self.end_headers()
            # The order of the rows is free, because each row has an index.
            self.wfile.write(json.dumps({"data": rows[::-1]}).encode())

    server = HTTPServer(("127.0.0.1", 0), Handler)
    Thread(target=server.serve_forever, daemon=True).start()
    try:
        return check(f"http://127.0.0.1:{server.server_port}")
    finally:
        server.shutdown()
        server.server_close()


def turned(text, cosine):
    """Return a vector with this cosine to the golden vector of a text."""
    vector = VECTORS[text]
    other = VECTORS[TEXTS[TEXTS.index(text) - 1]]
    along = math.sumprod(vector, other) / math.sumprod(vector, vector)
    across = [o - along * v for v, o in zip(vector, other)]
    turn = math.tan(math.acos(cosine)) * math.hypot(*vector) / math.hypot(*across)
    return [v + turn * a for v, a in zip(vector, across)]


def test_the_golden_vectors_pass():
    result = probe(VECTORS)
    assert (result.returncode, result.stderr) == (0, "")


@pytest.mark.parametrize("text", TEXTS)
def test_one_wrong_vector_fails(text):
    result = probe(VECTORS | {text: turned(text, 0.998)})
    assert result.returncode == 1
    reason = f"cosine 0.99800 to the golden vector of {text[:40]!r}"
    assert result.stderr.strip() == reason


def test_another_version_of_the_server_passes():
    # llama.cpp b8643 and v1.2.0 differ by up to 0.0003.
    assert probe({text: turned(text, 0.9997) for text in TEXTS}).returncode == 0


@pytest.mark.parametrize(
    "vector",
    [
        # JSON has no NaN. The server writes null for it, and Python reads both.
        (None, *VECTORS[TEXTS[0]][1:]),
        (math.nan, *VECTORS[TEXTS[0]][1:]),
        (0.0,) * 1024,
        VECTORS[TEXTS[0]][:512],
    ],
    ids=["null", "nan", "zeros", "short"],
)
def test_a_broken_vector_fails(vector):
    assert probe(VECTORS | {TEXTS[0]: vector}).returncode == 1


def test_a_missing_vector_fails():
    assert probe({text: VECTORS[text] for text in TEXTS[:-1]}).returncode == 1


def test_a_server_that_does_not_answer_fails():
    loading = probe(VECTORS, status=503)
    assert loading.returncode == 1
    assert loading.stderr.startswith("no vectors: HTTP Error 503")
    assert check("http://127.0.0.1:1").returncode == 1
