import http.client
import json
import logging
import socket
import threading
import time

import pytest

import t3_usage_ingest as ingest
import t3_usage_source

DOCUMENT = {
    "version": 1,
    "updatedAt": "2026-12-26T11:00:00Z",
    "buckets": [
        {
            "day": "2026-12-16",
            "model": "claude-opus-5-6",
            "input_tokens": 12345,
            "cached_input_tokens": 10000,
            "output_tokens": 678,
            "sessions": 3,
        }
    ],
}


class Store:
    def __init__(self):
        self.writes = []
        self.fault = None

    def put_object(self, **options):
        if self.fault:
            raise self.fault
        self.writes.append(options)


@pytest.fixture
def store():
    return Store()


@pytest.fixture
def port(store):
    with ingest.server(store, "private", 0) as server:
        # The caller reaches the server through the loopback of the pod only.
        assert server.server_address[0] == "127.0.0.1"
        thread = threading.Thread(
            target=server.serve_forever, args=(0.02,), daemon=True
        )
        thread.start()
        yield server.server_address[1]
        server.shutdown()
        thread.join()


def call(port, method, path, body=None, headers=None):
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
    try:
        connection.request(method, path, body, headers or {})
        response = connection.getresponse()
        return response.status, response.read()
    finally:
        connection.close()


def send(port, body):
    return call(port, "PUT", "/v1/t3-usage", body)


def test_health(port):
    assert call(port, "GET", "/healthz") == (200, b"ok")


def test_an_upload_writes_one_key(port, store, caplog):
    with caplog.at_level(logging.INFO, logger=ingest.__name__):
        status, body = send(port, json.dumps(DOCUMENT, indent=2).encode())
    assert status == 200
    assert json.loads(body) == {"buckets": 1, "updatedAt": "2026-12-26T11:00:00Z"}
    (write,) = store.writes
    body = write.pop("Body")
    assert json.loads(body) == DOCUMENT
    assert b" " not in body
    assert write == {
        "Bucket": "private",
        "Key": "t3-usage.json",
        "ContentType": "application/json",
    }
    assert caplog.messages == ["T3 usage: wrote 1 buckets of 2026-12-26T11:00:00Z"]


@pytest.mark.parametrize(
    "method, path, status",
    [
        ("GET", "/", 404),
        ("GET", "/healthz/", 404),
        ("GET", "/healthz?x=1", 404),
        ("PUT", "/", 404),
        ("PUT", "/v1/t3-usage/other", 404),
        ("PUT", "/v1/../v1/t3-usage", 404),
        ("GET", "/v1/t3-usage", 405),
        ("PUT", "/healthz", 405),
        ("POST", "/v1/t3-usage", 405),
        ("PATCH", "/v1/t3-usage", 405),
        ("DELETE", "/v1/t3-usage", 405),
        # A browser page asks first, and this answer stops it.
        ("OPTIONS", "/v1/t3-usage", 405),
        ("PRIVATE", "/v1/t3-usage", 405),
    ],
)
def test_another_method_or_path_writes_nothing(port, store, method, path, status):
    assert call(port, method, path)[0] == status
    assert store.writes == []


@pytest.mark.parametrize(
    "length, status",
    [
        (str(t3_usage_source.MAX_BYTES + 1), 413),
        ("-1", 411),
        ("1_0", 411),
        ("ten", 411),
        ("", 411),
    ],
)
def test_a_wrong_length_is_refused_before_the_body(port, store, length, status):
    answer = call(port, "PUT", "/v1/t3-usage", headers={"Content-Length": length})
    assert answer[0] == status
    assert store.writes == []


def raw(port, *parts, pause=0):
    """Send the parts of a request as they are, and return the full answer."""
    with socket.create_connection(("127.0.0.1", port), timeout=10) as connection:
        for part in parts:
            try:
                connection.sendall(part)
            except OSError:
                break
            time.sleep(pause)
        answer = b""
        try:
            while more := connection.recv(4096):
                answer += more
        except ConnectionResetError:
            pass
        return answer


@pytest.mark.parametrize(
    "headers, status",
    [
        (["Transfer-Encoding: chunked"], 400),
        (["Transfer-Encoding: identity", "Content-Length: 2"], 400),
        (["Content-Length: 2", "Content-Length: 2"], 400),
        (["Content-Length: 2", "content-length: 9"], 400),
        ([], 411),
    ],
)
def test_a_request_without_one_clear_length_is_refused(port, store, headers, status):
    lines = ["PUT /v1/t3-usage HTTP/1.1", *headers, "", ""]
    answer = raw(port, "\r\n".join(lines).encode())
    assert answer.startswith(b"HTTP/1.0 %d " % status)
    assert store.writes == []


LINE = b"PUT /v1/t3-usage HTTP/1.1\r\n"


@pytest.mark.parametrize(
    "start, drip",
    [
        (b"", b"P"),
        (LINE, b"X-A: b\r\n"),
        (LINE + b"Content-Length: 9999\r\n\r\n", b"{"),
    ],
)
def test_a_slow_request_ends_at_one_moment(port, store, monkeypatch, start, drip):
    # Each byte comes in time, but the request does not.
    monkeypatch.setattr(ingest, "READ_SECONDS", 0.4)
    began = time.monotonic()
    answer = raw(port, start, *[drip] * 40, pause=0.05)
    assert answer.startswith(b"HTTP/1.0 408 ")
    assert time.monotonic() - began < 5
    assert store.writes == []


def test_a_third_request_at_one_time_is_refused(port, store):
    address = ("127.0.0.1", port)
    with (
        socket.create_connection(address, timeout=10) as first,
        socket.create_connection(address, timeout=10) as second,
    ):
        status, answer = call(port, "GET", "/healthz")
        assert (status, json.loads(answer)) == (503, {"error": "Service Unavailable"})
        # The two others still get an answer.
        for held in (first, second):
            held.sendall(b"GET /healthz HTTP/1.0\r\n\r\n")
            assert held.recv(4096).startswith(b"HTTP/1.0 200 ")
    # A slot comes back after its connection closed.
    for _ in range(100):
        if (last := call(port, "GET", "/healthz")[0]) == 200:
            break
        time.sleep(0.02)
    assert last == 200
    assert store.writes == []


def test_a_document_above_the_limit_of_the_reader_is_not_written(
    port, store, monkeypatch
):
    def encode(document):
        raise t3_usage_source.TooLarge("more than 1 bytes")

    monkeypatch.setattr(t3_usage_source, "encode", encode)
    assert send(port, json.dumps(DOCUMENT).encode())[0] == 413
    assert store.writes == []


def test_a_body_that_stops_early_is_refused(port, store):
    with socket.create_connection(("127.0.0.1", port), timeout=10) as caller:
        caller.sendall(b"PUT /v1/t3-usage HTTP/1.0\r\nContent-Length: 9\r\n\r\n{}")
        caller.shutdown(socket.SHUT_WR)
        assert caller.recv(4096).startswith(b"HTTP/1.0 400 ")
    assert store.writes == []


@pytest.mark.parametrize(
    "body",
    [
        b"private-words",
        json.dumps({**DOCUMENT, "private-words": 1}).encode(),
        json.dumps({**DOCUMENT, "updatedAt": "private-words"}).encode(),
        json.dumps(
            {
                **DOCUMENT,
                "buckets": [{**DOCUMENT["buckets"][0], "model": "private-words"}],
            }
        ).encode(),
    ],
)
def test_no_answer_and_no_log_line_repeats_a_request(port, store, caplog, capfd, body):
    with caplog.at_level(logging.DEBUG):
        status, answer = send(port, body)
        assert status == 400
        call(port, "PUT", "/private-words")
        call(port, "PRIVATE-WORDS", "/v1/t3-usage")
    output = "".join(capfd.readouterr())
    for text in (answer.decode(), caplog.text, output):
        assert "private-words" not in text.lower()
    assert store.writes == []


def test_a_fault_of_the_store_is_no_success(port, store, caplog):
    store.fault = OSError("address of the store")
    status, answer = send(port, json.dumps(DOCUMENT).encode())
    assert status == 502
    assert "address" not in answer.decode() + caplog.text
    assert "OSError" in caplog.text
