"""The worker inference helpers: embedding client, retry and output schema."""

from __future__ import annotations

import asyncio
import json

import httpx
import pytest

from grimoire import inference


def serve(monkeypatch, handler):
    """Route every httpx.AsyncClient in grimoire.inference to ``handler``."""
    real = httpx.AsyncClient

    def client(**kwargs):
        return real(transport=httpx.MockTransport(handler), **kwargs)

    monkeypatch.setattr(inference.httpx, "AsyncClient", client)


@pytest.fixture(autouse=True)
def clean_environment(monkeypatch):
    for name in ("EMBEDDING_URL", "EMBEDDING_MODEL", "EMBEDDING_API_KEY"):
        monkeypatch.delenv(name, raising=False)


def vectors(request: httpx.Request) -> httpx.Response:
    # Out of order, so the client must sort by index.
    count = len(json.loads(request.read())["input"])
    data = [{"index": i, "embedding": [i + 1.0]} for i in reversed(range(count))]
    return httpx.Response(200, json={"data": data})


def test_embed_batch_posts_the_model_and_sorts_by_index(monkeypatch):
    seen = []

    def handler(request):
        seen.append(request)
        return vectors(request)

    serve(monkeypatch, handler)
    monkeypatch.setenv("EMBEDDING_URL", "http://embed.example.test")
    client = inference.EmbeddingClient()
    assert asyncio.run(client.embed_batch(["a", "b"])) == [[1.0], [2.0]]
    assert str(seen[0].url) == "http://embed.example.test/v1/embeddings"
    assert seen[0].read() == b'{"input":["a","b"],"model":"voyage-4-nano"}'
    assert "authorization" not in seen[0].headers


def test_the_environment_sets_the_model_and_the_bearer_header(monkeypatch):
    seen = []

    def handler(request):
        seen.append(request)
        return vectors(request)

    serve(monkeypatch, handler)
    monkeypatch.setenv("EMBEDDING_URL", "http://embed.example.test")
    monkeypatch.setenv("EMBEDDING_MODEL", "other-model")
    monkeypatch.setenv("EMBEDDING_API_KEY", "from-the-environment")
    client = inference.EmbeddingClient()
    assert client.model == "other-model"
    asyncio.run(client.embed_batch(["a", "b"]))
    assert seen[0].headers["authorization"] == "Bearer from-the-environment"


def test_embed_batch_retries_a_server_error(monkeypatch):
    responses = [httpx.Response(503), None]
    delays = []

    def handler(request):
        return responses.pop(0) or vectors(request)

    async def no_sleep(delay):
        delays.append(delay)

    serve(monkeypatch, handler)
    monkeypatch.setattr(inference.asyncio, "sleep", no_sleep)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    assert asyncio.run(client.embed_batch(["a"])) == [[1.0]]
    assert delays == [inference.EMBED_RETRY_BASE_DELAY]


def test_embed_batch_does_not_retry_a_client_error(monkeypatch):
    calls = []

    def handler(request):
        calls.append(request)
        return httpx.Response(401)

    serve(monkeypatch, handler)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    with pytest.raises(httpx.HTTPStatusError):
        asyncio.run(client.embed_batch(["a"]))
    assert len(calls) == 1


def test_a_question_is_asked_once(monkeypatch):
    # Its reader waits, and the edge ends a request after 15 seconds.
    calls = []

    def handler(request):
        calls.append(request)
        return httpx.Response(503) if len(calls) == 1 else vectors(request)

    serve(monkeypatch, handler)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    with pytest.raises(httpx.HTTPStatusError):
        asyncio.run(client.embed("a"))
    assert asyncio.run(client.embed("a")) == [1.0]
    assert len(calls) == 2
    assert inference.EMBED_QUESTION_SECONDS <= 5


def test_a_question_goes_out_whole(monkeypatch):
    seen = []

    def handler(request):
        seen.extend(json.loads(request.read())["input"])
        return httpx.Response(200, json={"data": [{"index": 0, "embedding": [1.0]}]})

    serve(monkeypatch, handler)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    asyncio.run(client.embed("x" * 200))
    assert seen == ["x" * 200]


def test_a_question_does_not_wait_for_a_slow_server(monkeypatch):
    async def handler(request):
        await asyncio.sleep(1)
        return vectors(request)

    serve(monkeypatch, handler)
    monkeypatch.setattr(inference, "EMBED_QUESTION_SECONDS", 0.01)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    with pytest.raises(TimeoutError):
        asyncio.run(client.embed("a"))


def test_a_request_waits_for_the_configured_time(monkeypatch):
    seen = []

    def handler(request):
        seen.append(request.extensions["timeout"])
        return vectors(request)

    serve(monkeypatch, handler)
    monkeypatch.setenv("EMBED_BATCH_READ_TIMEOUT", "7")
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    asyncio.run(client.embed_batch(["a"]))
    assert [(wait["read"], wait["connect"]) for wait in seen] == [(7.0, 5.0)]


def test_the_client_waits_as_long_as_a_request_can_take(monkeypatch):
    # The slowest request of 60,000 characters took 375 seconds
    # (projects/inference/ARCHITECTURE.md, "Speed").
    monkeypatch.delenv("EMBED_BATCH_READ_TIMEOUT", raising=False)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    assert client.read_timeout >= 2 * inference.EMBED_MAX_CHARS * 375 / 60_000


@pytest.mark.parametrize(
    "final,statuses,calls",
    [
        (None, [500, 500, 500, 200], 4),
        (None, [429, 200], 1),
        (500, [500, 200], 1),
        (500, [503, 502, 504, 200], 4),
    ],
)
def test_embed_batch_retries_until_a_final_error(monkeypatch, final, statuses, calls):
    left = list(statuses)

    def handler(request):
        status = left.pop(0)
        return httpx.Response(status, json={"data": [{"index": 0, "embedding": [1.0]}]})

    async def no_sleep(delay):
        pass

    serve(monkeypatch, handler)
    monkeypatch.setattr(inference.asyncio, "sleep", no_sleep)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    options = (
        {}
        if final is None
        else {"final": lambda exc: exc.response.status_code == final}
    )
    if len(statuses) == calls:
        assert asyncio.run(client.embed_batch(["a"], **options)) == [[1.0]]
    else:
        with pytest.raises(httpx.HTTPStatusError):
            asyncio.run(client.embed_batch(["a"], **options))
    assert len(statuses) - len(left) == calls


def embed_texts(monkeypatch, texts, status_for):
    """Embed ``texts`` over a server that answers each request ``status_for(inputs)``.

    The vector of a text is its length. The key of a text is its place in the list.
    Returns the parts in their order and the inputs of each request.
    """
    parts, requests = [], []

    def handler(request):
        inputs = json.loads(request.read())["input"]
        requests.append(inputs)
        data = [{"index": i, "embedding": [len(t)]} for i, t in enumerate(inputs)]
        return httpx.Response(status_for(inputs), json={"data": data})

    async def no_sleep(delay):
        pass

    async def run():
        client = inference.EmbeddingClient(base_url="http://embed.example.test")
        async for part in inference.embed_texts(client, dict(enumerate(texts))):
            parts.append(part)

    serve(monkeypatch, handler)
    monkeypatch.setattr(inference.asyncio, "sleep", no_sleep)
    asyncio.run(run())
    return parts, requests


@pytest.mark.parametrize(
    "lengths,sizes",
    [
        ([10, 10, 10, 10, 10], [2, 2, 1]),
        ([12, 13, 1], [2, 1]),
        ([1] * 7, [3, 3, 1]),
        ([5, 100, 5], [1, 1, 1]),
        ([], []),
    ],
)
def test_embed_texts_limits_the_size_of_a_request(monkeypatch, lengths, sizes):
    monkeypatch.setattr(inference, "EMBED_MAX_CHARS", 25)
    monkeypatch.setattr(inference, "EMBED_MAX_TEXTS", 3)
    parts, requests = embed_texts(
        monkeypatch, ["x" * length for length in lengths], lambda inputs: 200
    )
    assert (
        [len(inputs) for inputs in requests] == [len(part) for part in parts] == sizes
    )
    found = [item for part in parts for item in part.items()]
    assert found == [(n, [min(length, 25)]) for n, length in enumerate(lengths)]


@pytest.mark.parametrize("status", [400, 413, 422, 500])
@pytest.mark.parametrize("refused", [0, 3, 6])
def test_embed_texts_leaves_out_only_the_refused_text(
    monkeypatch, caplog, status, refused
):
    texts = ["x" * length for length in range(1, 8)]
    parts, _ = embed_texts(
        monkeypatch, texts, lambda inputs: status if texts[refused] in inputs else 200
    )
    found = [item for part in parts for item in part.items()]
    assert found == [
        (n, None if n == refused else [len(text)]) for n, text in enumerate(texts)
    ]
    assert caplog.messages == [f"The embedder refused {refused}"]


def test_a_request_holds_at_most_64_texts_and_12000_characters(monkeypatch):
    # Two bytes make one of these characters.
    texts = ["x"] * 65 + ["\u00e9" * 4000] * 4
    parts, _ = embed_texts(monkeypatch, texts, lambda inputs: 200)
    assert [len(part) for part in parts] == [64, 3, 2]


def test_embed_texts_halves_a_refused_request(monkeypatch):
    texts = [str(number) for number in range(64)]
    parts, requests = embed_texts(
        monkeypatch, texts, lambda inputs: 500 if "63" in inputs else 200
    )
    # The caller can store each half that the server took.
    assert [len(part) for part in parts] == [32, 16, 8, 4, 2, 1, 1]
    # The server gets each refused part twice, with one word between.
    assert len(requests) == 6 + 7 * 3
    assert requests[-3:] == [["63"], ["Grimoire"], ["63"]]


def test_embed_texts_embeds_the_beginning_of_a_long_text(monkeypatch, caplog):
    long = "".join(f"{number:05}" for number in range(2500))
    _, requests = embed_texts(monkeypatch, ["a", long], lambda inputs: 200)
    assert requests == [["a"], [long[:12000]]]
    assert caplog.messages == ["Embedding 12000 of 12500 characters of 1"]


@pytest.mark.parametrize("faults", [1, 2, 12])
def test_embed_texts_asks_again_after_a_fault(monkeypatch, faults):
    # llama.cpp gives the same 500 to a fault and to a text that is too long.
    left = [500] * faults
    parts, _ = embed_texts(
        monkeypatch, ["xx", "a"], lambda inputs: left.pop() if left else 200
    )
    assert parts == [{0: [2], 1: [1]}]


@pytest.mark.parametrize("vector", [[None], [0.0], [], None])
def test_embed_texts_leaves_out_a_text_without_a_usable_vector(monkeypatch, vector):
    """The server answers 200, and the vector of one text is of no use."""
    parts = []

    def handler(request):
        inputs = json.loads(request.read())["input"]
        rows = [
            {"index": index, "embedding": vector if text == "bad" else [1.0]}
            for index, text in enumerate(inputs)
        ]
        return httpx.Response(200, json={"data": rows})

    async def run():
        client = inference.EmbeddingClient(base_url="http://embed.example.test")
        async for part in inference.embed_texts(client, dict(enumerate(texts))):
            parts.append(part)

    texts = ["a", "b", "bad", "c"]
    serve(monkeypatch, handler)
    asyncio.run(run())
    assert parts == [{0: [1.0], 1: [1.0]}, {2: None}, {3: [1.0]}]


def lost(inputs):
    raise httpx.ConnectError("lost")


def slow(inputs):
    raise httpx.ReadTimeout("slow")


def test_embed_texts_splits_a_slow_request_at_once(monkeypatch):
    # A second try takes as long, and the job has a time limit.
    parts, requests = embed_texts(
        monkeypatch,
        ["a", "b", "cc"],
        lambda inputs: slow(inputs) if "cc" in inputs else 200,
    )
    assert parts == [{0: [1]}, {1: [1]}, {2: None}]
    word = ["Grimoire"]
    assert requests == [
        ["a", "b", "cc"],
        word,
        ["a"],
        ["b", "cc"],
        word,
        ["b"],
        ["cc"],
        word,
    ]


@pytest.mark.parametrize(
    "faults,vector",
    [
        ([httpx.ConnectTimeout], [1]),
        ([httpx.RemoteProtocolError], [1]),
        ([500, 200, httpx.ConnectError], [1]),
        ([500, 200, httpx.ReadTimeout], None),
    ],
)
def test_embed_texts_sends_a_lost_request_again(monkeypatch, faults, vector):
    """A restart is no refusal, so the client embeds no word after it."""
    left = list(faults)

    def answer(inputs):
        fault = left.pop(0) if left else 200
        if isinstance(fault, int):
            return fault
        raise fault("fault")

    parts, requests = embed_texts(monkeypatch, ["a"], answer)
    assert parts == [{0: vector}]
    assert requests.count(["Grimoire"]) == faults.count(500)


def test_embed_texts_stops_when_the_server_refuses_everything(monkeypatch):
    requests = []

    def refuse(inputs):
        requests.append(inputs)
        return 400

    texts = ["x" * 100] * 64
    with pytest.raises(httpx.HTTPStatusError):
        embed_texts(monkeypatch, texts, refuse)
    assert requests == [texts, ["Grimoire"]]


@pytest.mark.parametrize("answer", [401, 404, 429, 502, 503, 504, lost])
@pytest.mark.parametrize("before", [[], [500], [500, 200]])
def test_embed_texts_stops_after_another_error(monkeypatch, answer, before):
    """At the first try, for the word after a refusal, and at the second try."""
    left, requests = list(before), []

    def fail(inputs):
        requests.append(inputs)
        if left:
            return left.pop(0)
        return answer if isinstance(answer, int) else answer(inputs)

    with pytest.raises(httpx.HTTPError):
        embed_texts(monkeypatch, ["a", "b"], fail)
    # The client repeats at most the request that failed.
    texts, word = ["a", "b"], ["Grimoire"]
    assert requests[: len(before)] == [texts, word][: len(before)]
    failed = word if len(before) == 1 else texts
    assert all(inputs == failed for inputs in requests[len(before) :])


@pytest.mark.parametrize(
    "data",
    [
        [],
        [(0, [1.0])],
        [(0, [1.0]), (0, [2.0])],
        [(0, [1.0]), (2, [2.0])],
        [(0, [1.0]), (1, [2.0]), (2, [3.0])],
        [(0, [1.0]), (1, [])],
        [(0, [1.0]), (1, None)],
        # llama.cpp writes a number that is not finite as null.
        [(0, [1.0]), (1, [2.0, None])],
        [(0, [1.0]), (1, [float("nan")])],
        # It answers with zeros when it has no vector.
        [(0, [1.0]), (1, [0.0, 0.0])],
        [(0, [1.0]), (None, [2.0])],
    ],
)
def test_an_answer_needs_one_usable_vector_for_each_text(monkeypatch, data):
    rows = [{"index": index, "embedding": vector} for index, vector in data]
    body = json.dumps({"data": rows})
    serve(monkeypatch, lambda request: httpx.Response(200, text=body))
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    with pytest.raises(ValueError, match="unexpected embedding response"):
        asyncio.run(client.embed_batch(["a", "b"]))


def test_an_unexpected_response_shape_is_a_value_error(monkeypatch):
    serve(monkeypatch, lambda request: httpx.Response(200, json={"rows": []}))
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    with pytest.raises(ValueError, match="unexpected embedding response shape"):
        asyncio.run(client.embed("a"))


def test_async_retry_stops_at_the_sleep_budget():
    attempts = []

    async def operation():
        attempts.append(1)
        raise httpx.ConnectError("down")

    async def no_sleep(delay):
        pass

    with pytest.raises(httpx.ConnectError):
        asyncio.run(
            inference.async_retry(
                operation,
                is_retryable=inference.is_retryable,
                max_attempts=10,
                base_delay=1.0,
                max_delay=4.0,
                sleep_budget=3.0,
                on_retry=lambda attempt, delay, exc: None,
                sleep=no_sleep,
            )
        )
    # Sleeps of 1 and 2 fit the budget of 3. The third proposed sleep does not.
    assert len(attempts) == 3


def test_structured_output_gives_both_engines_the_same_schema():
    schema = {"type": "object"}
    body = inference.structured_output(schema, name="sample")
    assert body["guided_json"] is schema
    assert body["response_format"]["json_schema"] == {
        "name": "sample",
        "strict": True,
        "schema": schema,
    }
