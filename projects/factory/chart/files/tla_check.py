"""Run the tagged everystate tests from an anonymous checkout of main."""

import fcntl
from itertools import product
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import threading
import time
import xml.etree.ElementTree as ET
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


def discover(mode):
    rules = ET.fromstring(
        output(*BAZEL, "query", "--output=xml", f'attr(tags, "tla-{mode}", //...)')
    )
    targets = []
    for rule in rules.findall("rule"):
        tags = rule.findall("list[@name='tags']/string")
        [spec] = [
            tag.attrib["value"].split("=", 1)[1]
            for tag in tags
            if tag.attrib["value"].startswith("tla-spec=")
        ]
        targets.append((rule.attrib["name"], spec))
    return targets


def peak_bytes():
    return int(Path("/sys/fs/cgroup/memory.peak").read_text())


def run(commit, mode, checkpoint, progress=None):
    if mode == "hourly" and checkpoint.exists() and checkpoint.read_text() == commit:
        return None
    targets = discover(mode)
    if not targets:
        raise ValueError(f"No tla-{mode} targets")
    failures = []
    states = 0
    bounds = [None]
    if mode == "daily":
        bounds.append(os.environ["DAILY_SEEDS"])
    for (target, spec), bound in product(targets, bounds):
        args = ["test", "--nocache_test_results", "--nozip_undeclared_test_outputs"]
        if bound is not None:
            args.append("--test_env=TLA_SIMULATE_SEEDS=" + bound)
        args.append(target)
        if progress:
            replay = shlex.join(["bazel", *args])
            interrupted = {
                "commit": commit,
                "failures": [
                    *failures,
                    (
                        f"incomplete:{spec}",
                        f"Checker interrupted. Replay: git checkout {commit} && {replay}",
                    ),
                ],
                "states": states,
                "peak": peak_bytes(),
                "interrupted": True,
            }
            progress(interrupted)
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
    peak = peak_bytes()
    return {"commit": commit, "failures": failures, "states": states, "peak": peak}


def publish(result, mode, checkpoint):
    if result is None:
        return 0
    commit = result["commit"]
    failures = result["failures"]
    errors = []
    for fingerprint, body in failures:
        try:
            report(plan, fingerprint, body)
        except Exception as exc:
            errors.append(f"{fingerprint}: {exc}")
    interrupted = bool(result.get("interrupted"))
    lines = [
        f'factory_tla_commit_info{{commit="{commit or "unknown"}"}} 1',
        f"factory_tla_states {result['states']}",
        f"factory_tla_failures {len(failures)}",
        f"factory_tla_interrupted {int(interrupted)}",
    ]
    lines.append(f"factory_tla_memory_peak_bytes {result['peak']}")
    metrics = "\n".join(lines) + "\n"
    url = (
        os.environ["METRICS_URL"].rstrip("/") + "/metrics/job/factory-tla/mode/" + mode
    )
    try:
        with urlopen(Request(url, method="PUT", data=metrics.encode()), timeout=30):
            pass
    except Exception as exc:
        errors.append(f"metrics: {exc}")
    if errors:
        raise RuntimeError("\n".join(errors))
    if interrupted:
        return 1
    tmp = checkpoint.with_suffix(".tmp")
    tmp.write_text(commit)
    tmp.replace(checkpoint)
    return int(bool(failures))


def main(role, mode):
    result_path = Path("/results/check.json")
    checkpoint = Path("/state", mode)

    def save(result):
        tmp = result_path.with_suffix(".tmp")
        tmp.write_text(json.dumps(result))
        tmp.replace(result_path)

    # The checker holds this lock until exit, including SIGKILL or OOM.
    activity = result_path.with_suffix(".lock")
    ready = result_path.with_suffix(".ready")
    if role == "check":
        guard = activity.open("w")
        fcntl.flock(guard, fcntl.LOCK_EX)
        save(
            {
                "commit": None,
                "failures": [
                    (
                        "incomplete:checker",
                        "Checker stopped before it ran a target.",
                    )
                ],
                "states": 0,
                "peak": peak_bytes(),
                "interrupted": True,
            }
        )
        ready.touch()
        peak_path = result_path.with_suffix(".peak")

        def sample():
            while True:
                tmp = peak_path.with_suffix(".sample")
                tmp.write_text(str(peak_bytes()))
                tmp.replace(peak_path)
                time.sleep(0.25)

        threading.Thread(target=sample, daemon=True).start()
        lock = os.open("/state", os.O_RDONLY)
        try:
            fcntl.flock(lock, fcntl.LOCK_EX)
            command(
                ["git", "clone", "--depth=1", "--branch=main", REPO, "repo"], check=True
            )
            os.chdir("repo")
            result = run(output("git", "rev-parse", "HEAD"), mode, checkpoint, save)
            save(result)
        finally:
            os.close(lock)
            guard.close()
        return 0
    if role != "report":
        raise ValueError(role)
    for _ in range(300):
        if ready.exists():
            break
        time.sleep(1)
    else:
        raise RuntimeError("Checker did not start")
    with os.fdopen(os.open(activity, os.O_RDONLY | os.O_NOFOLLOW)) as guard:
        fcntl.flock(guard, fcntl.LOCK_SH)
    with Path("/state/lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if not result_path.exists():
            raise RuntimeError("Checker result missing after readiness")
        with os.fdopen(os.open(result_path, os.O_RDONLY | os.O_NOFOLLOW)) as stream:
            result = json.load(stream)
        if result and result.get("interrupted"):
            try:
                with os.fdopen(
                    os.open(
                        result_path.with_suffix(".peak"), os.O_RDONLY | os.O_NOFOLLOW
                    )
                ) as sample:
                    result["peak"] = max(result["peak"], int(sample.read()))
            except FileNotFoundError:
                pass
        return publish(result, mode, checkpoint)


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:]))
