import http.server
import json
import threading
import urllib.error

import pytest

from preflight import workers_ai

QUESTIONS = ["a", "b"]


class Recorder:
    """A transport that records each request and returns a fixed response."""

    def __init__(self, result=None, status=200, raw=None, error=None):
        self.calls = []
        self.status = status
        self.raw = raw if raw is not None else json.dumps({"result": result}).encode()
        self.error = error

    def __call__(self, url, headers, body, timeout):
        self.calls.append(
            {"url": url, "headers": headers, "body": body, "timeout": timeout}
        )
        if self.error:
            raise self.error
        return self.status, self.raw


@pytest.fixture(autouse=True)
def online(monkeypatch):
    monkeypatch.delenv(workers_ai.OFFLINE_ENV, raising=False)


def sends_authorization(headers) -> bool:
    return any(
        name.lower() in ("authorization", "proxy-authorization") for name in headers
    )


def test_decide_and_extract_use_the_fork_runner_request_shape():
    transport = Recorder(result={"a": True, "b": False})
    client = workers_ai.Client(transport=transport, timeout=7)
    answer = client.decide({"k": 1}, QUESTIONS)
    assert (answer.label, answer.value) == ("ok", {"a": True, "b": False})
    call = transport.calls[0]
    assert call["url"] == (
        "https://api.cloudflare.com/client/v4/accounts/"
        "7c56b458cd657d96b095c63d181c051f/ai/run/@cf/cloudflare/clef-flash"
    )
    assert json.loads(call["body"]) == {"state": {"k": 1}, "questions": QUESTIONS}
    assert call["headers"] == {"content-type": "application/json"}
    assert call["timeout"] == 7

    transport = Recorder(result={"owner": "connector"})
    answer = workers_ai.Client(transport=transport).extract("some text", ["owner"])
    assert (answer.label, answer.value) == ("ok", {"owner": "connector"})
    assert transport.calls[0]["url"].endswith("/@cf/cloudflare/clairic")
    assert json.loads(transport.calls[0]["body"]) == {
        "text": "some text",
        "fields": ["owner"],
    }


def test_no_authorization_header_and_no_token_from_the_environment(monkeypatch):
    secrets = {
        "CLOUDFLARE_API_TOKEN": "tok-cloudflare-1",
        "CF_API_TOKEN": "tok-cloudflare-2",
        "WORKERS_AI_TOKEN": "tok-cloudflare-3",
        "AUTHORIZATION": "Bearer tok-cloudflare-4",
    }
    for name, value in secrets.items():
        monkeypatch.setenv(name, value)
    transport = Recorder(result={"a": True, "b": True})
    client = workers_ai.Client(transport=transport)
    client.decide("state", QUESTIONS)
    client.extract("text", ["f"])
    client.run("clef", {"prompt": "x"})
    assert len(transport.calls) == 3
    for call in transport.calls:
        assert not sends_authorization(call["headers"])
        sent = repr(call["headers"]).encode() + call["body"] + call["url"].encode()
        assert not any(value.encode() in sent for value in secrets.values())


def test_negative_control_an_added_authorization_header_is_caught():
    class Leaky(workers_ai.Client):
        def _headers(self):
            return {**super()._headers(), "Authorization": "Bearer placeholder"}

    transport = Recorder(result={"a": True, "b": True})
    Leaky(transport=transport).decide("state", QUESTIONS)
    assert sends_authorization(transport.calls[0]["headers"])


def test_urllib_transport_sends_no_authorization_on_the_wire(monkeypatch):
    monkeypatch.setenv("CLOUDFLARE_API_TOKEN", "tok-cloudflare-1")
    for name in ("http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "all_proxy"):
        monkeypatch.delenv(name, raising=False)
    seen = {}

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_POST(self):
            seen["headers"] = dict(self.headers.items())
            seen["body"] = self.rfile.read(int(self.headers["Content-Length"]))
            if self.path == "/redirect":
                self.send_response(302)
                self.send_header("Location", "/elsewhere")
                self.end_headers()
                return
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'{"result": 1}')

        def log_message(self, *args):
            pass

    server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        base = f"http://127.0.0.1:{server.server_port}"
        headers = workers_ai.Client()._headers()
        status, raw = workers_ai.urllib_transport(base + "/run", headers, b"{}", 5)
        assert (status, raw) == (200, b'{"result": 1}')
        assert seen["body"] == b"{}"
        assert not sends_authorization(seen["headers"])
        assert "tok-cloudflare-1" not in repr(seen["headers"])
        # A redirect is an HTTP error. The client never follows one.
        assert (
            workers_ai.urllib_transport(base + "/redirect", headers, b"{}", 5)[0] == 302
        )
    finally:
        server.shutdown()
        server.server_close()


@pytest.mark.parametrize(
    "model", ["clef-omni", "llama-3", "clef-flash/extra", "../clef", ""]
)
def test_model_allowlist_refuses_before_any_request(model):
    transport = Recorder(result={})
    client = workers_ai.Client(transport=transport)
    with pytest.raises(ValueError):
        client.run(model, {})
    assert transport.calls == [] and client.requests == 0


def test_allowlist_is_the_three_models():
    assert workers_ai.MODELS == ("clef-flash", "clef", "clairic")
    transport = Recorder(result={"ok": 1})
    client = workers_ai.Client(transport=transport)
    for model in workers_ai.MODELS:
        assert client.run(model, {}).ok


def test_offline_mode_makes_no_request(monkeypatch):
    transport = Recorder(result={"a": True, "b": True})
    client = workers_ai.Client(offline=True, transport=transport)
    answers = [
        client.decide("s", QUESTIONS),
        client.extract("t", ["f"]),
        client.run("clef", {}),
    ]
    assert [(a.label, a.reason, a.value) for a in answers] == [
        ("unavailable", "offline", None)
    ] * 3
    assert transport.calls == [] and client.status() == "unavailable"

    monkeypatch.setenv(workers_ai.OFFLINE_ENV, "1")
    client = workers_ai.Client(offline=False, transport=transport)
    assert client.offline and client.decide("s", QUESTIONS).reason == "offline"
    assert transport.calls == []


FAILURES = {
    "transport": Recorder(error=urllib.error.URLError("refused")),
    "transport_os": Recorder(error=ConnectionResetError()),
    "timeout": Recorder(error=TimeoutError()),
    "http_403": Recorder(status=403, raw=b"Workers AI route denied"),
    "http_500": Recorder(status=500),
    "http_302": Recorder(status=302),
    "not_json": Recorder(raw=b"<html>"),
    "not_object": Recorder(raw=b"[1]"),
    "no_result": Recorder(raw=b'{"success": true}'),
    "null_result": Recorder(raw=b'{"result": null}'),
    "null_response": Recorder(raw=b'{"result": {"response": null}}'),
    "null_response_text": Recorder(raw=b'{"result": {"response": "null"}}'),
    "unexpected_exception": Recorder(error=RuntimeError("boom")),
    "not_success": Recorder(
        raw=b'{"success": false, "result": {"a": true, "b": true}}'
    ),
    "oversized": Recorder(raw=b" " * (workers_ai.MAX_RESPONSE_BYTES + 1)),
    "bad_contract": Recorder(raw="text"),
    "decide_missing_answer": Recorder(result={"a": True}),
    "decide_not_bool": Recorder(result={"a": "maybe", "b": True}),
    "decide_wrong_length": Recorder(result=[True]),
    "decide_text": Recorder(result="pass"),
}


@pytest.mark.parametrize("name", sorted(FAILURES))
def test_every_failure_class_is_unavailable_and_never_an_answer(name):
    client = workers_ai.Client(transport=FAILURES[name])
    answer = client.decide("state", QUESTIONS)
    assert answer.label == "unavailable" != "pass"
    assert answer.value is None and not answer.ok
    assert answer.reason in workers_ai.REASONS
    assert answer.to_json()["label"] == "unavailable"
    assert client.status() == "unavailable"


def test_failure_reasons_name_their_class():
    def reason(name):
        return workers_ai.Client(transport=FAILURES[name]).decide("s", QUESTIONS).reason

    assert reason("transport") == "transport"
    assert reason("timeout") == "timeout"
    assert reason("http_403") == "http"
    assert reason("not_json") == "malformed"
    assert reason("decide_missing_answer") == "malformed"
    extract = workers_ai.Client(transport=Recorder(result=["a"])).extract("t", ["f"])
    assert (extract.label, extract.reason) == ("unavailable", "malformed")


def test_negative_control_a_real_answer_is_ok():
    client = workers_ai.Client(transport=Recorder(result={"answers": ["yes", "no"]}))
    answer = client.decide("state", QUESTIONS)
    assert (answer.label, answer.value) == ("ok", {"a": True, "b": False})
    assert client.status() == "ok"
    wrapped = Recorder(result={"response": '{"a": true, "b": false}'})
    assert workers_ai.Client(transport=wrapped).decide("s", QUESTIONS).value == {
        "a": True,
        "b": False,
    }


def test_request_cap():
    transport = Recorder(result={"a": True, "b": True})
    client = workers_ai.Client(transport=transport, max_requests=2)
    labels = [client.decide("s", QUESTIONS) for _ in range(4)]
    assert [a.label for a in labels] == ["ok", "ok", "unavailable", "unavailable"]
    assert [a.reason for a in labels[2:]] == ["cap", "cap"]
    assert len(transport.calls) == 2 and client.usage()["requests"] == 2


def test_input_byte_cap_counts_the_run_total():
    transport = Recorder(result={"a": True, "b": True})
    body = len(json.dumps({"state": "x" * 100, "questions": QUESTIONS}).encode())
    client = workers_ai.Client(transport=transport, max_input_bytes=2 * body)
    labels = [client.decide("x" * 100, QUESTIONS) for _ in range(3)]
    assert [a.label for a in labels] == ["ok", "ok", "unavailable"]
    assert labels[2].reason == "cap" and len(transport.calls) == 2
    assert client.usage()["input_bytes"] == 2 * body
    # One request over the whole budget is refused before any I/O.
    big = workers_ai.Client(transport=transport, max_input_bytes=50)
    assert big.decide("x" * 100, QUESTIONS).reason == "cap" and big.requests == 0


def test_default_caps_are_low():
    client = workers_ai.Client(offline=True)
    assert client.max_requests == 8 and client.max_input_bytes == 32 * 1024
    assert client.usage()["approx_input_tokens"] == 0 and workers_ai.TOKEN_BYTES == 4


def test_result_cannot_mix_labels():
    with pytest.raises(ValueError):
        workers_ai.Result("pass", "clef")
    with pytest.raises(ValueError):
        workers_ai.Result("unavailable", "clef", value={"a": True}, reason="offline")
    with pytest.raises(ValueError):
        workers_ai.Result("ok", "clef", value=None)


@pytest.mark.parametrize("name", ["null_response", "null_response_text"])
def test_a_null_response_is_malformed_for_every_primitive(name):
    client = workers_ai.Client(transport=FAILURES[name])
    answers = [
        client.run("clef", {}),
        client.extract("t", ["f"]),
        client.decide("s", QUESTIONS),
    ]
    assert [(a.label, a.reason) for a in answers] == [("unavailable", "malformed")] * 3
