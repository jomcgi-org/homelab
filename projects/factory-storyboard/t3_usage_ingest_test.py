import http.client
import json
import logging
import socket
import threading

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
    assert json.loads(write.pop("Body")) == DOCUMENT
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


def test_a_chunked_body_is_refused(port, store):
    headers = {"Transfer-Encoding": "chunked"}
    status, _ = call(port, "PUT", "/v1/t3-usage", headers=headers)
    assert status == 411
    assert store.writes == []


def test_a_body_that_stops_early_is_refused(port, store):
    with socket.create_connection(("127.0.0.1", port), timeout=10) as raw:
        raw.sendall(b"PUT /v1/t3-usage HTTP/1.0\r\nContent-Length: 9\r\n\r\n{}")
        raw.shutdown(socket.SHUT_WR)
        assert raw.recv(4096).startswith(b"HTTP/1.0 400 ")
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
                "buckets": [{**DOCUMENT["buckets"][0], "model": "/private-words"}],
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
