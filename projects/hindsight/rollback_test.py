"""Prove the way from OpenRouter's models to the image's local ones, and back.

The remote embedding model stores 1,024 dimensions, the image's
bge-small-en-v1.5 stores 384, and Hindsight refuses to start on stored vectors
of another dimension. So a change of the settings alone cannot restore service.
This test runs the steps of README.md "Models and rollback" inside the deployed
image with no network:

1. Start Hindsight on an OpenAI-compatible stub that returns 1,024-dimensional
   vectors, with the settings of resources/patches/local-ranking.yaml. The
   openrouter provider uses the same client class. Retain memories without an
   LLM (chunks mode) and recall one. The preflight refuses
   resources/patches/local-embeddings.yaml. Stop the server.
2. Run the recovery Job's command with its settings.
3. Add the settings of local-embeddings.yaml and start Hindsight. The preflight
   passes. Recall an old memory. Retain and recall a new one.
4. Run `hindsight-admin reembed --all-schemas --finish`.
5. Go back. The preflight refuses the remote model's dimension until a re-embed
   beside the running server, which then answers a recall with 503. Start
   Hindsight on the remote model.
6. Without step 4 after the way back, run the recovery Job's command again.
"""

import hashlib
import json
import math
import re
import socket
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parent
BIN = Path("/app/api/.venv/bin")
REMOTE_DIMENSIONS = 1024
BANK = "rollback"
MEMORIES = [
    "To recover a frozen agent session, delete the worker pod and revert the session.",
    "Factory nodes run zram swap with GOGC set to 50 for Go services.",
    "The merge queue cannot rebase a branch that carries a merge commit.",
]
NEW_MEMORY = "The backup mirror copies each snapshot to the second site at night."
QUESTION = "How do I recover a frozen agent session?"


def vector(text):
    """A unit vector that counts words, so texts with the same words are near."""
    out = [0.0] * REMOTE_DIMENSIONS
    for word in re.findall(r"\w+", text.lower()) or [""]:
        digest = hashlib.sha256(word.encode()).digest()
        out[int.from_bytes(digest[:4], "big") % REMOTE_DIMENSIONS] += 1
    norm = math.sqrt(sum(x * x for x in out))
    return [x / norm for x in out]


class Stub(BaseHTTPRequestHandler):
    """POST /v1/embeddings in the OpenAI shape, with float vectors."""

    def do_POST(self):  # noqa: N802
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        texts = body["input"] if isinstance(body["input"], list) else [body["input"]]
        reply = json.dumps(
            {
                "object": "list",
                "model": body.get("model", "stub"),
                "data": [
                    {"object": "embedding", "index": i, "embedding": vector(str(t))}
                    for i, t in enumerate(texts)
                ],
                "usage": {"prompt_tokens": len(texts), "total_tokens": len(texts)},
            }
        ).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(reply)))
        self.end_headers()
        self.wfile.write(reply)

    def log_message(self, *args):
        pass


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def request(base, method, path, body=None):
    req = urllib.request.Request(
        base + path,
        method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            return resp.status, json.loads(resp.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()


class Server:
    """One Hindsight API process; all phases share HOME, so the embedded Postgres."""

    def __init__(self, env, log):
        self.port = free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        self.log = log
        env = {
            **env,
            "HINDSIGHT_API_HOST": "127.0.0.1",
            "HINDSIGHT_API_PORT": str(self.port),
        }
        with log.open("a") as out:
            self.proc = subprocess.Popen(
                [str(BIN / "hindsight-api")], env=env, stdout=out, stderr=out
            )
        deadline = time.monotonic() + 600
        while True:
            if self.proc.poll() is not None:
                pytest.fail(f"hindsight exited {self.proc.returncode}:\n{self.tail()}")
            try:
                if request(self.base, "GET", "/health")[0] == 200:
                    return
            except OSError:
                pass
            if time.monotonic() > deadline:
                self.stop()
                pytest.fail(f"hindsight did not start:\n{self.tail()}")
            time.sleep(2)

    def tail(self):
        return self.log.read_text()[-4000:]

    def retain(self, memories):
        path = f"/v1/default/banks/{BANK}/memories"
        items = [{"content": m} for m in memories]
        status, body = request(
            self.base, "POST", path, {"items": items, "async": False}
        )
        assert status == 200, (status, body, self.tail())

    def recall(self, query):
        path = f"/v1/default/banks/{BANK}/memories/recall"
        return request(self.base, "POST", path, {"query": query})

    def assert_recalls(self, query, memory):
        """The vector search for ``query`` finds ``memory``; chunk text may differ."""
        status, body = self.recall(query)
        assert status == 200, (status, body, self.tail())
        # A memory that only the keyword search finds has no semantic score.
        found = [r["scores"] for r in body["results"] if memory[:60] in r["text"]]
        assert found and found[0]["semantic"], (body, self.tail())

    def stop(self):
        self.proc.terminate()
        try:
            self.proc.wait(timeout=60)
        except subprocess.TimeoutExpired:
            self.proc.kill()


def run(command, env, log):
    """The output of ``command``, which must succeed."""
    done = subprocess.run(
        command,
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        timeout=600,
    )
    with log.open("a") as out:
        out.write(f"\n$ {' '.join(command)}\n{done.stdout}")
    assert done.returncode == 0, log.read_text()[-4000:]
    return done.stdout


def admin(env, log, *args):
    return run([str(BIN / "hindsight-admin"), *args], env, log)


def containers(path):
    """{name: container} of every pod template in a manifest."""
    out = {}
    for doc in yaml.safe_load_all((ROOT / path).read_text()):
        (container,) = doc["spec"]["template"]["spec"]["containers"]
        out[container["name"]] = container
    return out


def patch(name):
    return containers(f"resources/patches/{name}.yaml")


def settings(container):
    """The container's variables, without those that come from a Secret."""
    return {e["name"]: e["value"] for e in container.get("env", []) if "value" in e}


def refusal(url, *patches):
    """Why the preflight stops a sync with these patches; empty when it passes."""
    args = []
    env = {"DATABASE_URL": url, "EMBEDDINGS_DIMENSIONS": str(REMOTE_DIMENSIONS)}
    for name in patches:
        container = patch(name)["preflight"]
        args += container.get("args", [])
        env |= settings(container)
    script = str(ROOT / "resources/preflight.py")
    done = subprocess.run(
        [str(BIN / "python"), "-I", "-B", script, *args],
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    return done.stderr if done.returncode else ""


def image_env(home):
    return {
        "PATH": f"{BIN}:/usr/local/bin:/usr/bin:/bin",
        "HOME": str(home),
        "TMPDIR": str(home),
        # The image's model cache, under the image user's home.
        "HF_HOME": "/home/hindsight/.cache/huggingface",
    }


def test_reembed_moves_stored_memories_to_the_local_models_and_back():
    for name in ("hindsight-api", "hindsight-admin"):
        assert (BIN / name).exists(), (
            f"{name}: runs only in the Hindsight image (BUILD exec_properties)"
        )
    home = tempfile.mkdtemp(prefix="hindsight-rollback-")
    log = Path(home) / "hindsight.log"
    # The embedded Postgres, on a known port for the preflight.
    port = free_port()
    database = {"HINDSIGHT_API_DATABASE_URL": f"pg0://rollback:{port}"}
    url = f"postgresql://hindsight:hindsight@127.0.0.1:{port}/hindsight"
    base_env = {
        **image_env(home),
        **database,
        "HF_HUB_OFFLINE": "1",
        "TRANSFORMERS_OFFLINE": "1",
        # No LLM: retain stores chunks, and nothing here needs extraction.
        "HINDSIGHT_API_LLM_PROVIDER": "none",
    }
    stub = ThreadingHTTPServer(("127.0.0.1", free_port()), Stub)
    threading.Thread(target=stub.serve_forever, daemon=True).start()
    stub_url = f"http://127.0.0.1:{stub.server_port}/v1"
    remote_model = {
        "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai",
        "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": stub_url,
        "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "stub",
        "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL": "stub-1024",
    }
    remote_env = {
        **base_env,
        **remote_model,
        "HINDSIGHT_API_RERANKER_PROVIDER": "rrf",
    }
    job = containers("recovery/reembed-local.yaml")["reembed"]
    job_env = {**image_env(home), **settings(job), **database}
    ranking_env = {**remote_env, **settings(patch("local-ranking")["api"])}
    local_env = {**ranking_env, **settings(patch("local-embeddings")["api"])}
    try:
        remote = Server(ranking_env, log)
        try:
            bank = request(remote.base, "PUT", f"/v1/default/banks/{BANK}", {})
            assert bank[0] in (200, 201), (bank, remote.tail())
            remote.retain(MEMORIES)
            remote.assert_recalls(MEMORIES[0], MEMORIES[0])
            assert refusal(url, "local-ranking") == ""
            early = refusal(url, "local-ranking", "local-embeddings")
            assert "memory_units stores vector(1024)" in early, early
        finally:
            remote.stop()

        assert "public: swapped" in run(job["command"], job_env, log)

        local = Server(local_env, log)
        try:
            local.assert_recalls(QUESTION, MEMORIES[0])
            local.retain([NEW_MEMORY])
            local.assert_recalls(NEW_MEMORY, NEW_MEMORY)
            assert refusal(url, "local-ranking", "local-embeddings") == ""
            admin(local_env, log, "reembed", "--all-schemas", "--finish")

            early = refusal(url, "local-ranking")
            assert "memory_units stores vector(384)" in early, early
            admin({**local_env, **remote_model}, log, "reembed", "--all-schemas")
            assert refusal(url, "local-ranking") == ""
            assert local.recall(QUESTION)[0] == 503, local.tail()
        finally:
            local.stop()

        remote = Server(remote_env, log)
        try:
            remote.assert_recalls(MEMORIES[0], MEMORIES[0])
            remote.assert_recalls(NEW_MEMORY, NEW_MEMORY)
        finally:
            remote.stop()

        assert "public: swapped" in run(job["command"], job_env, log)
    finally:
        stub.shutdown()


def test_a_failed_recovery_job_prints_no_setting(tmp_path):
    job = containers("recovery/reembed-local.yaml")["reembed"]
    password = "unique-password"
    url = f"postgresql://hindsight:{password}@127.0.0.1:{free_port()}/hindsight"
    env = {**image_env(tmp_path), **settings(job), "HINDSIGHT_API_DATABASE_URL": url}
    done = subprocess.run(
        job["command"], env=env, capture_output=True, text=True, timeout=600
    )
    output = done.stdout + done.stderr
    assert done.returncode != 0 and "Traceback" in output, output
    assert password not in output
