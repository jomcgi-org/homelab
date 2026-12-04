"""Run the tagged everystate tests from an anonymous checkout of main."""

import fcntl
from itertools import product
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
from urllib.request import Request, urlopen

PROJECT = "/projects/HOME"
REPO = "https://github.com/jomcgi-org/homelab.git"
BAZEL = ["bazel", "--batch", "--output_user_root=/tmp/bazel"]


def command(args, **kwargs):
    env = {
        key: os.environ[key]
        for key in ("HOME", "PATH", "LANG", "TMPDIR")
        if key in os.environ
    }
    return subprocess.run(args, env=env, **kwargs)


def output(*args):
    return command(args, check=True, stdout=subprocess.PIPE, text=True).stdout.strip()


def plan(path, payload=None):
    request = Request(
        os.environ["PLAN_URL"] + path,
        data=None if payload is None else json.dumps(payload).encode(),
        headers={
            "x-api-key": os.environ["PLAN_KEY"],
            "Content-Type": "application/json",
        },
    )
    with urlopen(request, timeout=30) as response:
        return json.loads(response.read() or b"null")


def report(plan, fingerprint, body):
    columns = plan(PROJECT)["columns"]
    closed = {c["id"] for c in columns if c["stateType"] in ("completed", "canceled")}
    issues = plan(PROJECT + "/issues/board")["issues"]
    for issue in issues:
        if issue["title"] == fingerprint and issue["columnId"] not in closed:
            plan(f"/issues/{issue['id']}/comments", {"body": body})
            return
    backlog = next(c["id"] for c in columns if c["stateType"] == "backlog")
    plan(
        PROJECT + "/issues",
        {"title": fingerprint, "description": body, "columnId": backlog},
    )


def run(commit, mode, checkpoint):
    if mode == "hourly" and checkpoint.exists() and checkpoint.read_text() == commit:
        return None
    targets = output(*BAZEL, "query", f'attr(tags, "tla-{mode}", //...)').splitlines()
    if not targets:
        raise ValueError(f"No tla-{mode} targets")
    failures = []
    states = 0
    bounds = [None]
    if mode == "daily":
        bounds.append(os.environ["DAILY_SEEDS"])
    for target, bound in product(targets, bounds):
        args = ["test", "--nocache_test_results", "--nozip_undeclared_test_outputs"]
        if bound is not None:
            args.append("--test_env=TLA_SIMULATE_SEEDS=" + bound)
        args.append(target)
        rc = command(BAZEL + args).returncode
        if rc not in (0, 3):
            raise RuntimeError(f"Bazel exited {rc} running {target}")
        folder = Path("bazel-testlogs", target[2:].replace(":", "/"), "test.outputs")
        files = list(folder.glob("*.json"))
        result = {}
        if len(files) == 1:
            try:
                result = json.loads(files[0].read_text())
            except json.JSONDecodeError:
                pass  # A killed checker may leave partial JSON.
        count = "generated" if result.get("mode") == "simulate" else "distinct"
        states += result.get(count, 0)
        if rc or not result:
            spec_path = folder / "spec.txt"
            spec = spec_path.read_text().strip() if spec_path.exists() else target
            fingerprint = f"incomplete:{spec}"
            if (
                result.get("status") == "invariant"
                and result.get("name")
                and result.get("trace")
            ):
                fingerprint = f"invariant:{spec}:{result['name']}"
            replay = shlex.join(["bazel", *args])
            body = f"Commit {commit}\n\nReplay: git checkout {commit} && {replay}\n\n{json.dumps(result)}"
            failures.append((fingerprint, body))
    peak = int(Path("/sys/fs/cgroup/memory.peak").read_text())
    return {"commit": commit, "failures": failures, "states": states, "peak": peak}


def publish(result, mode, checkpoint):
    if result is None:
        return 0
    commit = result["commit"]
    failures = result["failures"]
    for fingerprint, body in failures:
        report(plan, fingerprint, body)
    states = result["states"]
    peak = result["peak"]
    metrics = f'factory_tla_commit_info{{commit="{commit}"}} 1\nfactory_tla_states {states}\nfactory_tla_failures {len(failures)}\nfactory_tla_memory_peak_bytes {peak}\n'
    url = (
        os.environ["METRICS_URL"].rstrip("/") + "/metrics/job/factory-tla/mode/" + mode
    )
    with urlopen(Request(url, method="PUT", data=metrics.encode()), timeout=30):
        pass
    tmp = checkpoint.with_suffix(".tmp")
    tmp.write_text(commit)
    tmp.replace(checkpoint)
    return int(bool(failures))


def main(role, mode):
    result_path = Path("/results/check.json")
    checkpoint = Path("/state", mode)
    if role == "check":
        lock = os.open("/state", os.O_RDONLY)
        try:
            fcntl.flock(lock, fcntl.LOCK_EX)
            command(
                ["git", "clone", "--depth=1", "--branch=main", REPO, "repo"], check=True
            )
            os.chdir("repo")
            result = run(output("git", "rev-parse", "HEAD"), mode, checkpoint)
            result_path.write_text(json.dumps(result))
        finally:
            os.close(lock)
        return 0
    if role != "report":
        raise ValueError(role)
    with Path("/state/lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        with os.fdopen(os.open(result_path, os.O_RDONLY | os.O_NOFOLLOW)) as stream:
            return publish(json.load(stream), mode, checkpoint)


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:]))
