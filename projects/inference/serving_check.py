"""Run the chart's embedding server in Docker and test its contract.

A render test cannot see a wrong vector or an out-of-memory kill. This check
starts the rendered container under its own limits and sends it the inputs that
broke earlier settings. README.md says how to run it.
"""

from __future__ import annotations

import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
import json
import math
import os
from pathlib import Path
import random
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

import yaml

HERE = Path(__file__).parent
GOLDEN = HERE / "golden.json"
NETWORK = "serving-check"
DIMENSIONS = 1024
# The longest input that the server accepts.
MAX_TOKENS = 8192
MIN_COSINE = 0.999
# Kubernetes sends SIGKILL after this many seconds.
GRACE_SECONDS = 30
MIB = 2**20


def run(*command: str) -> str:
    result = subprocess.run(command, capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(f"{' '.join(command[:3])} failed: {result.stderr.strip()}")
    return result.stdout.strip()


def pod_spec(chart: Path) -> dict:
    # The template holds no Helm action, so the file is the manifest.
    deployment = yaml.safe_load((chart / "templates/deployment.yaml").read_text())
    return deployment["spec"]["template"]["spec"]


def limit_bytes(quantity: str) -> int:
    units = {"Mi": 2**20, "Gi": 2**30}
    return int(quantity[:-2]) * units[quantity[-2:]]


def cosine(left: list[float], right: list[float]) -> float:
    return math.sumprod(left, right) / (math.hypot(*left) * math.hypot(*right))


def encode(vector: list[float]) -> str:
    """Pack a vector into half precision. This moves a cosine by less than 1e-6."""
    return base64.b64encode(struct.pack(f"<{len(vector)}e", *vector)).decode()


def decode(text: str) -> tuple[float, ...]:
    return struct.unpack(f"<{DIMENSIONS}e", base64.b64decode(text))


def token_ids(count: int, seed: int) -> list[int]:
    """Return an input with an exact length in tokens."""
    return [random.Random(f"{seed}/{i}").randrange(1000, 100000) for i in range(count)]


class Server:
    """The rendered container, with no route out, as in the cluster."""

    def __init__(self, pod: dict, model_dir: str):
        (container,) = pod["containers"]
        user = pod["securityContext"]
        self.limit = limit_bytes(container["resources"]["limits"]["memory"])
        entrypoint, *command = container["command"]
        self.id = run(
            *("docker", "run", "--detach", "--network", NETWORK),
            *("--read-only", "--cap-drop", "ALL"),
            *("--security-opt", "no-new-privileges"),
            *("--user", f"{user['runAsUser']}:{user['runAsGroup']}"),
            *("--memory", str(self.limit), "--memory-swap", str(self.limit)),
            *("--volume", f"{model_dir}:/model-image:ro"),
            *("--entrypoint", entrypoint, container["image"]),
            *(*command, *container["args"]),
        )
        address = "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}"
        self.url = f"http://{self.inspect(address)}:8080"
        start = time.monotonic()
        while not self.healthy():
            assert time.monotonic() - start < 60, f"no start in 60 s: {self.log_tail()}"
            time.sleep(0.1)
        self.startup_seconds = time.monotonic() - start

    def inspect(self, template: str) -> str:
        return run("docker", "inspect", "--format", template, self.id)

    def log_tail(self) -> str:
        logs = ["docker", "logs", "--tail", "5", self.id]
        return subprocess.run(logs, capture_output=True, text=True).stderr

    def healthy(self) -> bool:
        try:
            with urllib.request.urlopen(f"{self.url}/health", timeout=2) as response:
                return response.status == 200
        except OSError:
            return False

    def embed(self, inputs: list) -> list[list[float]]:
        request = urllib.request.Request(
            f"{self.url}/v1/embeddings",
            json.dumps({"input": inputs, "model": "voyage-4-nano"}).encode(),
            {"Content-Type": "application/json"},
        )
        with urllib.request.urlopen(request, timeout=600) as response:
            rows = json.load(response)["data"]
        vectors = [row["embedding"] for row in sorted(rows, key=lambda r: r["index"])]
        # JSON has no NaN, so the server writes null for it.
        finite = all(isinstance(x, float) for vector in vectors for x in vector)
        assert finite, "a vector holds a value that is not a number"
        return vectors


def check_golden_vectors(server: Server) -> str:
    """Another model file, attention mode or pooling gives other vectors."""
    golden = json.loads(GOLDEN.read_text())
    vectors = server.embed(list(golden))
    assert {len(vector) for vector in vectors} == {DIMENSIONS}
    worst = min(
        cosine(vector, decode(expected))
        for vector, expected in zip(vectors, golden.values(), strict=True)
    )
    assert worst >= MIN_COSINE, f"cosine {worst:.5f} to golden.json"
    return f"cosine {worst:.5f} or better on {len(golden)} texts"


def check_longest_input(server: Server) -> str:
    start = time.monotonic()
    (vector,) = server.embed([token_ids(MAX_TOKENS, 0)])
    assert len(vector) == DIMENSIONS
    return f"{MAX_TOKENS} tokens in {time.monotonic() - start:.0f} s"


def check_too_long_input(server: Server) -> str:
    try:
        server.embed([token_ids(MAX_TOKENS + 1, 0)])
    except urllib.error.HTTPError as error:
        assert server.healthy(), "the server died"
        return f"HTTP {error.code}, and the server still answers"
    raise AssertionError("the server accepted an input that it cannot pool")


def check_load(server: Server) -> str:
    """Four requests at once hold more tokens than the context."""
    requests = [
        [token_ids(2400 + 100 * (3 * i + j), 3 * i + j) for j in range(3)]
        for i in range(4)
    ]
    alone = [server.embed([text])[0] for request in requests for text in request]
    with ThreadPoolExecutor(len(requests)) as pool:
        loaded = [
            vector for vectors in pool.map(server.embed, requests) for vector in vectors
        ]
    worst = min(map(cosine, alone, loaded))
    assert worst >= MIN_COSINE, f"cosine {worst:.5f} to the same input sent alone"
    return f"cosine {worst:.5f} or better to the same input sent alone"


def check_memory(server: Server) -> str:
    peak = int(run("docker", "exec", server.id, "cat", "/sys/fs/cgroup/memory.peak"))
    detail = f"peak {peak / MIB:.0f} of {server.limit / MIB:.0f} MiB"
    assert peak <= 0.8 * server.limit, detail
    return detail


def check_stop(server: Server) -> str:
    """This check runs last: it stops the server while it works on a batch."""
    with ThreadPoolExecutor(1) as pool:
        batch = pool.submit(server.embed, [token_ids(300, i) for i in range(64)])
        time.sleep(2)
        assert not batch.done(), "the batch ended before the stop"
        start = time.monotonic()
        run("docker", "stop", "--time", str(GRACE_SECONDS), server.id)
        seconds = time.monotonic() - start
        # The server may drop the batch or finish it.
        batch.exception()
    code = server.inspect("{{.State.ExitCode}}")
    assert code == "0", f"exit code {code} after {seconds:.1f} s"
    return f"exit code 0 after {seconds:.1f} s"


CHECKS = [
    check_golden_vectors,
    check_longest_input,
    check_too_long_input,
    check_load,
    check_memory,
    check_stop,
]


def fetch_model(pod: dict, directory: str) -> None:
    (model,) = [volume for volume in pod["volumes"] if volume["name"] == "model"]
    # The image has files and no command, and Docker does not start it.
    holder = run("docker", "create", model["image"]["reference"], "none")
    run("docker", "cp", f"{holder}:/.", directory)
    run("docker", "rm", holder)
    # Open the directory only. The pod's user must be able to read the file as it
    # is in the image.
    os.chmod(directory, 0o755)
    for path in Path(directory).glob("*.gguf"):
        with path.open("rb") as file:
            # Drop the file from the page cache. The server then reads it again,
            # and its memory peak includes the file, as on a new node.
            os.fsync(file.fileno())
            os.posix_fadvise(file.fileno(), 0, 0, os.POSIX_FADV_DONTNEED)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--chart", type=Path, default=HERE / "chart")
    parser.add_argument(
        "--print-golden",
        action="store_true",
        help="print the vectors for golden.json and run no check",
    )
    options = parser.parse_args()
    pod = pod_spec(options.chart)
    failed = 0
    run("docker", "network", "create", "--internal", NETWORK)
    try:
        with tempfile.TemporaryDirectory() as directory:
            fetch_model(pod, directory)
            server = Server(pod, directory)
            if options.print_golden:
                texts = list(json.loads(GOLDEN.read_text()))
                vectors = map(encode, server.embed(texts))
                golden = dict(zip(texts, vectors))
                print(json.dumps(golden, indent=2, ensure_ascii=False))
                return 0
            print(f"PASS start: healthy after {server.startup_seconds:.1f} s")
            for check in CHECKS:
                if not server.healthy():
                    # One dead server must not hide the later results.
                    run("docker", "rm", "--force", server.id)
                    server = Server(pod, directory)
                try:
                    print(f"PASS {check.__name__}: {check(server)}", flush=True)
                except (AssertionError, OSError, RuntimeError) as error:
                    failed += 1
                    oom = server.inspect("{{.State.OOMKilled}}") == "true"
                    reason = "the kernel killed the server (OOM)" if oom else error
                    print(f"FAIL {check.__name__}: {reason!s}", flush=True)
    finally:
        servers = run("docker", "ps", "-aq", "--filter", f"network={NETWORK}")
        for server_id in servers.split():
            run("docker", "rm", "--force", server_id)
        run("docker", "network", "rm", NETWORK)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
