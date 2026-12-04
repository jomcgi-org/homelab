"""Run the tagged everystate tests from an anonymous checkout of main."""

import fcntl
from itertools import product
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import time
from urllib.request import Request, urlopen

PROJECT = "/projects/HOME"
REPO = "https://github.com/jomcgi-org/homelab.git"
BAZEL = ["bazel", "--batch", "--output_user_root=/tmp/bazel"]


# The result of a checker that stopped before it ran a target.
STOPPED = {
    "commit": None,
    "failures": [("incomplete:checker", "Checker stopped before it ran a target.")],
    "states": 0,
    "peak": 0,
    "interrupted": True,
}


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


SAFE = re.compile(r"[A-Za-z0-9_./:@+-]{1,200}")


def safe(text):
    """Pass a repository-controlled name to the tracker only if it is plain."""
    return text if SAFE.fullmatch(text) else "unprintable"


def spec_of(target):
    """Return the spec path that everystate.sh writes to spec.txt."""
    rule = output(*BAZEL, "query", "--output=build", target)
    found = re.search(r'args = \[\s*"[^"]*",\s*"\$\(rootpath ([^)]+)\)"', rule)
    if not found or not target.startswith("//"):
        return target
    label = found.group(1)
    if label.startswith("//"):
        return label[2:].replace(":", "/")
    package = target[2:].split(":")[0]
    return f"{package}/{label.lstrip(':')}"


def registry(commit):
    """Check the state machine registry against the checkout (HOME-1385)."""
    check = "bazel/tools/ci/check_state_machines.py"
    # The diagnostic names registry entries, which the repository controls,
    # so it stays in the checker log and the ticket gets fixed text only.
    if command(["python3", "-I", check]).returncode == 0:
        return []
    body = f"Commit {commit}\n\nThe state machine registry check failed. Replay: git checkout {commit} && python3 {check}"
    return [("registry:projects/state-machines.json", body)]


def run(commit, mode, checkpoint, progress=None):
    if mode == "hourly" and checkpoint.exists() and checkpoint.read_text() == commit:
        return None
    # Query only the packages that use the TLA macros. A query of //... loads
    # every package and so fetches every language's dependencies.
    builds = output(
        "git", "grep", "-l", "//bazel/tla:defs.bzl", "--", "*BUILD", "*BUILD.bazel"
    ).splitlines()
    scope = " + ".join(f"//{Path(b).parent.as_posix()}:all" for b in sorted(builds))
    if not scope:
        raise ValueError("No packages load //bazel/tla:defs.bzl")
    targets = output(*BAZEL, "query", f'attr(tags, "tla-{mode}", {scope})').splitlines()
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
        if progress:
            replay = shlex.join(["bazel", *args[:-1], safe(target)])
            interrupted = {
                "commit": commit,
                "failures": [
                    *failures,
                    (
                        f"incomplete:{safe(spec_of(target))}",
                        f"Checker interrupted. Replay: git checkout {commit} && {replay}",
                    ),
                ],
                "states": states,
                "peak": int(Path("/sys/fs/cgroup/memory.peak").read_text()),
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
            spec_path = folder / "spec.txt"
            spec = spec_path.read_text().strip() if spec_path.exists() else target
            spec = safe(spec)
            fingerprint = f"incomplete:{spec}"
            if (
                result.get("status") == "invariant"
                and result.get("name")
                and result.get("trace")
            ):
                fingerprint = f"invariant:{spec}:{safe(str(result['name']))}"
            elif rc and result.get("status") == "ok" and result.get("queue") == 0:
                # A complete clean check failed its test: a mutant that must
                # violate an invariant no longer does.
                fingerprint = f"mutant:{spec}:{safe(files[0].stem)}"
            replay = shlex.join(["bazel", *args[:-1], safe(target)])
            # The verdict and trace come from the spec, so they stay in the
            # job log and the ticket carries only checked names.
            print(json.dumps({"target": target, "result": result}), file=sys.stderr)
            body = f"Commit {commit}\n\nReplay: git checkout {commit} && {replay}\n\nThe check job log has the verdict and trace."
            failures.append((fingerprint, body))
    if mode == "daily":
        failures.extend(registry(commit))
    seed = os.environ.get("SEED_FAILURE")
    if seed:
        # An operator-set synthetic failure that tests ticket filing live.
        failures.append((f"seed:{safe(seed)}", f"Commit {commit}\n\nSeeded failure."))
    peak = int(Path("/sys/fs/cgroup/memory.peak").read_text())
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
    # An interrupted run sampled its peak before the target that stopped it,
    # so that sample is only a lower bound.
    peak = "memory_peak_lower_bound_bytes" if interrupted else "memory_peak_bytes"
    lines.append(f"factory_tla_{peak} {result['peak']}")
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
        # Until a target starts, a stopped checker is still a failure.
        save(STOPPED)
        ready.touch()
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
        try:
            stream = os.fdopen(os.open(result_path, os.O_RDONLY | os.O_NOFOLLOW))
        except FileNotFoundError:
            return publish(STOPPED, mode, checkpoint)
        with stream:
            return publish(json.load(stream), mode, checkpoint)


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:]))
