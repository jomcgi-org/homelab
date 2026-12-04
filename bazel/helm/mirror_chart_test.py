"""Check mirror-chart.py against a fake upstream and an in-memory registry."""

import gzip
import hashlib
import importlib.util
import io
import json
import tarfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

HERE = Path(__file__).parent
SPEC = importlib.util.spec_from_file_location("mirror", HERE / "mirror-chart.py")
mirror = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(mirror)


def archive(version="1.0.0"):
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode="w") as tar:
        data = f"apiVersion: v2\nname: demo\nversion: {version}\n".encode()
        info = tarfile.TarInfo("demo/Chart.yaml")
        info.size, info.mtime = len(data), 0
        tar.addfile(info, io.BytesIO(data))
    return gzip.compress(out.getvalue(), mtime=0)


SOURCE = "https://upstream.test"


class Fake(BaseHTTPRequestHandler):
    blobs, manifests, files, puts = {}, {}, {}, []

    def log_message(self, *args):
        pass

    def reply(self, code, body=b"", headers=None):
        self.send_response(code)
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def do_GET(self):
        tag = self.path.rsplit("/manifests/", 1)[-1]
        if "/manifests/" in self.path and tag in self.manifests:
            return self.reply(200, self.manifests[tag])
        self.reply(404)

    def do_HEAD(self):
        digest = self.path.rsplit("/", 1)[-1]
        self.reply(200 if digest in self.blobs else 404)

    def do_POST(self):
        self.reply(202, headers={"Location": "/v2/upload/1"})

    def do_PUT(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        Fake.puts.append(self.path)
        if "/manifests/" in self.path:
            self.manifests[self.path.rsplit("/", 1)[-1]] = body
        else:
            self.blobs[self.path.split("digest=")[1]] = body
        self.reply(201)


@pytest.fixture
def server(monkeypatch):
    for store in (Fake.blobs, Fake.manifests, Fake.files):
        store.clear()
    Fake.puts.clear()
    httpd = ThreadingHTTPServer(("127.0.0.1", 0), Fake)
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    url = f"http://127.0.0.1:{httpd.server_port}"
    init = mirror.Registry.__init__

    def local(self, repository):
        init(self, repository)
        self.base = self.base.replace("https://ghcr.io", url)

    monkeypatch.setattr(mirror.Registry, "__init__", local)
    monkeypatch.setattr(
        mirror, "download", lambda u: Fake.files[u.removeprefix(SOURCE)]
    )
    yield url
    httpd.shutdown()


def write_lock(tmp_path, url, data, digest=None):
    Fake.files["/demo-1.0.0.tgz"] = data
    _, manifest = mirror.build(
        data,
        {
            "source": f"{SOURCE}/demo-1.0.0.tgz",
            "sha256": hashlib.sha256(data).hexdigest(),
            "chart": "demo",
            "version": "1.0.0",
        },
    )
    lock = {
        "source": f"{SOURCE}/demo-1.0.0.tgz",
        "sha256": hashlib.sha256(data).hexdigest(),
        "repository": "ghcr.io/jomcgi/homelab/upstream-charts",
        "chart": "demo",
        "version": "1.0.0",
        "digest": digest or mirror.sha256(manifest),
    }
    path = tmp_path / "chart-mirror.json"
    path.write_text(json.dumps(lock))
    return path, lock


def test_push_then_rerun_is_a_no_op(server, tmp_path):
    path, lock = write_lock(tmp_path, server, archive())
    assert mirror.main(["check", str(path)]) == 0
    assert Fake.puts == []
    assert mirror.main(["push", str(path)]) == 0
    assert mirror.sha256(Fake.manifests["1.0.0"]) == lock["digest"]
    pushed = len(Fake.puts)
    assert mirror.main(["push", str(path)]) == 0
    assert len(Fake.puts) == pushed
    assert mirror.main(["check", "--source", str(path)]) == 0


def test_changed_upstream_archive_fails_before_any_push(server, tmp_path):
    path, _ = write_lock(tmp_path, server, archive())
    Fake.files["/demo-1.0.0.tgz"] = archive("1.0.0") + b"\0"
    assert mirror.main(["push", str(path)]) == 1
    assert mirror.main(["check", "--source", str(path)]) == 1
    assert mirror.main(["digest", str(path)]) == 1
    assert Fake.puts == []


def test_published_tag_needs_no_upstream(server, tmp_path):
    path, _ = write_lock(tmp_path, server, archive())
    assert mirror.main(["push", str(path)]) == 0
    Fake.files.clear()
    pushed = len(Fake.puts)
    assert mirror.main(["push", str(path)]) == 0
    assert mirror.main(["check", str(path)]) == 0
    assert len(Fake.puts) == pushed


def test_wrong_recorded_digest_fails(server, tmp_path):
    path, _ = write_lock(tmp_path, server, archive(), digest="sha256:" + "0" * 64)
    assert mirror.main(["digest", str(path)]) == 1
    assert mirror.main(["push", str(path)]) == 1
    assert Fake.puts == []


def test_tag_serving_other_content_fails(server, tmp_path):
    path, _ = write_lock(tmp_path, server, archive())
    Fake.manifests["1.0.0"] = b'{"layers":[]}'
    assert mirror.main(["check", str(path)]) == 1
    assert mirror.main(["push", str(path)]) == 1
    assert Fake.puts == []


def test_archive_for_another_version_fails(server, tmp_path):
    data = archive("2.0.0")
    Fake.files["/demo-1.0.0.tgz"] = data
    lock = {
        "source": f"{SOURCE}/demo-1.0.0.tgz",
        "sha256": hashlib.sha256(data).hexdigest(),
        "chart": "demo",
        "version": "1.0.0",
    }
    with pytest.raises(mirror.MirrorError, match="lock says demo 1.0.0"):
        mirror.build(data, lock)
