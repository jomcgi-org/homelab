"""Check mirror-chart.py against a fake upstream and an in-memory registry."""

import gzip
import hashlib
import importlib.util
import io
import json
import tarfile
import threading
import urllib.parse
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
    blobs, manifests, files, puts, scopes, fail_next = {}, {}, {}, [], [], []
    drop_next = []
    realm = ""

    def log_message(self, *args):
        pass

    def handle_one_request(self):
        # Every registry call needs the bearer token from /token. A queued
        # status fails the next call once, like a transient GHCR 5xx; a queued
        # drop closes the connection with no status line, like an EOF.
        self.raw_requestline = self.rfile.readline(65537)
        if not self.raw_requestline or not self.parse_request():
            return
        if Fake.drop_next:
            Fake.drop_next.pop()
            self.close_connection = True
            return
        if self.path.startswith("/token"):
            query = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query)
            Fake.scopes.append(query["scope"][0])
            return self.reply(200, json.dumps({"token": "t"}).encode())
        if self.headers.get("Authorization") != "Bearer t":
            self.drain()
            challenge = f'Bearer realm="{Fake.realm}/token",service="ghcr.io"'
            return self.reply(401, headers={"WWW-Authenticate": challenge})
        if Fake.fail_next:
            self.drain()
            return self.reply(Fake.fail_next.pop())
        getattr(self, "do_" + self.command)()

    def drain(self):
        # Read the body before an early reply so the client sees the reply.
        self.rfile.read(int(self.headers.get("Content-Length", 0)))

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
    for log in (Fake.puts, Fake.scopes, Fake.fail_next, Fake.drop_next):
        log.clear()
    httpd = ThreadingHTTPServer(("127.0.0.1", 0), Fake)
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    url = f"http://127.0.0.1:{httpd.server_port}"
    Fake.realm = url
    init = mirror.Registry.__init__

    def local(self, repository, actions="pull"):
        init(self, repository, actions)
        self.base = self.base.replace("https://ghcr.io", url)

    monkeypatch.setattr(mirror, "RETRY_DELAYS", (0, 0, 0))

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


def test_archive_out_writes_only_the_verified_archive(server, tmp_path):
    data = archive()
    path, _ = write_lock(tmp_path, server, data)
    output = tmp_path / "cilium.tgz"
    args = ["digest", "--archive-out", str(output), str(path)]
    assert mirror.main(args) == 0
    assert output.read_bytes() == data
    output.unlink()
    Fake.files["/demo-1.0.0.tgz"] = data + b"changed"
    assert mirror.main(args) == 1
    assert not output.exists()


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


def test_check_asks_for_pull_only_and_push_for_push(server, tmp_path):
    path, _ = write_lock(tmp_path, server, archive())
    assert mirror.main(["check", str(path)]) == 0
    assert Fake.scopes == ["repository:jomcgi/homelab/upstream-charts/demo:pull"]
    assert mirror.main(["push", str(path)]) == 0
    assert Fake.scopes[-1] == "repository:jomcgi/homelab/upstream-charts/demo:pull,push"


def test_transient_registry_error_is_retried(server, tmp_path):
    path, lock = write_lock(tmp_path, server, archive())
    assert mirror.main(["push", str(path)]) == 0
    Fake.fail_next.extend([503, 502])
    assert mirror.main(["check", str(path)]) == 0
    assert not Fake.fail_next


def test_persistent_registry_error_fails(server, tmp_path):
    path, _ = write_lock(tmp_path, server, archive())
    Fake.fail_next.extend([503] * 8)
    assert mirror.main(["check", str(path)]) == 1


def test_dropped_connection_is_retried(server, tmp_path):
    path, _ = write_lock(tmp_path, server, archive())
    assert mirror.main(["push", str(path)]) == 0
    Fake.drop_next.append(True)
    assert mirror.main(["check", str(path)]) == 0
    assert not Fake.drop_next


def test_failed_blob_put_starts_a_new_upload(server, tmp_path):
    path, lock = write_lock(tmp_path, server, archive())
    original = Fake.do_PUT

    def put_fails_once(self):
        if "/blobs/" not in self.path and "upload" in self.path and not Fake.puts:
            self.drain()
            Fake.puts.append("failed")
            return self.reply(404)
        return original(self)

    Fake.do_PUT = put_fails_once
    try:
        assert mirror.main(["push", str(path)]) == 0
    finally:
        Fake.do_PUT = original
    assert mirror.sha256(Fake.manifests["1.0.0"]) == lock["digest"]
