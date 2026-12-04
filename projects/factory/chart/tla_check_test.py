import os
from pathlib import Path
import runpy

check = runpy.run_path(
    os.getenv("SCRIPT", Path(__file__).parent / "files/tla_check.py")
)


def test_repeat_failure(tmp_path):
    writes = []
    issues = []

    def plan(path, payload=None):
        if payload is not None:
            writes.append((path, payload))
        elif path.endswith("/board"):
            return {"issues": issues}
        else:
            return {"columns": [{"id": 2, "stateType": "backlog"}]}

    key = "invariant:writer:OneActive"
    check["report"](plan, key, "commit A trace")
    issues.append({"id": 9, "title": key, "columnId": 2})
    check["report"](plan, key, "commit B trace")
    assert writes == [
        (
            "/projects/HOME/issues",
            {"title": key, "description": "commit A trace", "columnId": 2},
        ),
        ("/issues/9/comments", {"body": "commit B trace"}),
    ]


def test_unchanged(tmp_path):
    checkpoint = tmp_path / "hourly"
    checkpoint.write_text("abc")
    assert check["run"]("abc", "hourly", checkpoint) is None


def test_failed_checker_metrics_and_trace(tmp_path, monkeypatch):
    import json
    from contextlib import nullcontext
    from types import SimpleNamespace

    monkeypatch.chdir(tmp_path)
    target = "//spec:writer"
    folder = tmp_path / "bazel-testlogs/spec/writer/test.outputs"
    folder.mkdir(parents=True)
    verdict = {"status": "invariant", "name": "Safe", "trace": [1, 2], "distinct": 17}
    (folder / "writer.json").write_text(json.dumps(verdict))
    run = check["run"]
    sent = []
    requests = []
    monkeypatch.setitem(
        run.__globals__, "discover", lambda mode: [(target, "spec/writer.tla")]
    )
    monkeypatch.setitem(run.__globals__, "report", lambda *args: sent.append(args[1:]))
    monkeypatch.setitem(
        run.__globals__,
        "urlopen",
        lambda req, timeout: nullcontext(requests.append(req)),
    )
    monkeypatch.setattr(
        run.__globals__["subprocess"],
        "run",
        lambda args, **kwargs: SimpleNamespace(returncode=3),
    )
    monkeypatch.setenv("METRICS_URL", "http://metrics")
    peak = tmp_path / "peak"
    peak.write_text("512")
    monkeypatch.setitem(
        run.__globals__,
        "Path",
        lambda *args: peak if args == ("/sys/fs/cgroup/memory.peak",) else Path(*args),
    )
    checkpoint = tmp_path / "checkpoint"
    result = run("abc", "hourly", checkpoint)
    assert sent == [] and requests == [] and not checkpoint.exists()
    result = json.loads(json.dumps(result))
    assert check["publish"](result, "hourly", checkpoint) == 1
    [(key, body)] = sent
    assert key == "invariant:spec/writer.tla:Safe"
    assert "git checkout abc && bazel test" in body and json.dumps(verdict) in body
    assert requests[0].data.decode().splitlines() == [
        'factory_tla_commit_info{commit="abc"} 1',
        "factory_tla_states 17",
        "factory_tla_failures 1",
        "factory_tla_interrupted 0",
        "factory_tla_memory_peak_bytes 512",
    ]


def test_daily_simulation(tmp_path, monkeypatch):
    import subprocess
    from contextlib import nullcontext

    wrapper = Path(
        os.getenv(
            "WRAPPER", Path(__file__).resolve().parents[3] / "bazel/tla/everystate.sh"
        )
    ).resolve()
    monkeypatch.chdir(tmp_path)
    folder = tmp_path / "bazel-testlogs/spec/writer/test.outputs"
    folder.mkdir(parents=True)
    checker = tmp_path / "checker"
    checker.write_text("""#!/bin/bash
if [[ "$*" == "-workers 4 -json -config writer.cfg writer.tla" ]]; then
  echo '{"status":"ok","distinct":5,"queue":0}'
  exit 0
fi
[[ "$*" == "-simulate num=7 -seed 1 -workers 4 -json -config writer.cfg writer.tla" ]] || exit 2
echo '{"status":"ok","mode":"simulate","traces":7,"distinct":-1,"queue":-1,"generated":42}'
""")
    checker.chmod(0o755)
    for file in ("writer.tla", "writer.cfg"):
        Path(file).touch()
    invoke = subprocess.run

    monkeypatch.setenv("PLAN_KEY", "fixture")

    def bazel(args, env):
        assert "PLAN_KEY" not in env
        if "--test_env=TLA_SIMULATE_SEEDS=7" in args:
            env["TLA_SIMULATE_SEEDS"] = "7"
        return invoke(
            ["bash", wrapper, checker, "writer.tla", "writer.cfg", "pass", "-", "10"],
            env=dict(
                env,
                TEST_UNDECLARED_OUTPUTS_DIR=str(folder),
            ),
        )

    run = check["run"]
    metrics = []
    monkeypatch.setattr(subprocess, "run", bazel)
    monkeypatch.setitem(
        run.__globals__,
        "discover",
        lambda mode: [("//spec:writer", "spec/writer.tla")],
    )
    monkeypatch.setitem(
        run.__globals__,
        "urlopen",
        lambda req, timeout: nullcontext(metrics.append(req.data)),
    )
    monkeypatch.setenv("METRICS_URL", "http://metrics")
    monkeypatch.setenv("DAILY_SEEDS", "7")
    peak = tmp_path / "peak"
    peak.write_text("123")
    monkeypatch.setitem(
        run.__globals__,
        "Path",
        lambda *args: peak if args == ("/sys/fs/cgroup/memory.peak",) else Path(*args),
    )
    checkpoint = tmp_path / "checkpoint"
    result = run("abc", "daily", checkpoint)
    assert check["publish"](result, "daily", checkpoint) == 0
    assert b"factory_tla_states 47\nfactory_tla_failures 0\n" in metrics[0]


def test_output_excludes_tracker_key(monkeypatch):
    monkeypatch.setenv("PLAN_KEY", "fixture")
    assert (
        check["output"]("sh", "-c", 'test -z "${PLAN_KEY+x}" && echo clean') == "clean"
    )


def test_interrupted_report_continues(tmp_path, monkeypatch):
    from contextlib import nullcontext
    import pytest

    publish = check["publish"]
    attempts = []

    def report(_, fingerprint, body):
        attempts.append(fingerprint)
        if fingerprint == "first":
            raise ValueError("rejected")

    monkeypatch.setitem(publish.__globals__, "report", report)
    monkeypatch.setitem(
        publish.__globals__,
        "urlopen",
        lambda *a, **kw: nullcontext(attempts.append("metrics")),
    )
    monkeypatch.setenv("METRICS_URL", "http://metrics")
    result = dict(
        commit="abc",
        states=3,
        peak=4,
        interrupted=True,
        failures=[("first", ""), ("incomplete://spec:B", "")],
    )
    checkpoint = tmp_path / "hourly"
    with pytest.raises(RuntimeError, match="first: rejected"):
        publish(result, "hourly", checkpoint)
    assert attempts == ["first", "incomplete://spec:B", "metrics"]
    assert not checkpoint.exists()


def test_interrupted_metrics_include_observed_peak(tmp_path, monkeypatch):
    from contextlib import nullcontext

    publish = check["publish"]
    sent = []
    metrics = []
    monkeypatch.setitem(publish.__globals__, "report", lambda *a: sent.append(a[1]))
    monkeypatch.setitem(
        publish.__globals__,
        "urlopen",
        lambda req, timeout: nullcontext(metrics.append(req.data.decode())),
    )
    monkeypatch.setenv("METRICS_URL", "http://metrics")
    # The record the checker saves before it clones or queries.
    result = dict(
        commit=None,
        states=0,
        peak=123,
        interrupted=True,
        failures=[("incomplete:checker", "Checker stopped before it ran a target.")],
    )
    checkpoint = tmp_path / "hourly"
    assert publish(result, "hourly", checkpoint) == 1
    assert sent == ["incomplete:checker"]
    assert metrics[0].splitlines() == [
        'factory_tla_commit_info{commit="unknown"} 1',
        "factory_tla_states 0",
        "factory_tla_failures 1",
        "factory_tla_interrupted 1",
        "factory_tla_memory_peak_lower_bound_bytes 123",
    ]
    assert not checkpoint.exists()


def test_interruption_preserves_active_target(tmp_path, monkeypatch):
    import pytest

    run = check["run"]
    monkeypatch.setitem(
        run.__globals__,
        "output",
        lambda *args: (
            '<query><rule name="//spec:active"><list name="tags"><string value="tla-spec=spec/writer.tla"/></list></rule></query>'
        ),
    )
    peak = tmp_path / "peak"
    peak.write_text("42")
    monkeypatch.setitem(run.__globals__, "Path", lambda *args: peak)

    def killed(args):
        raise InterruptedError

    monkeypatch.setitem(run.__globals__, "command", killed)
    saved = []
    checkpoint = tmp_path / "hourly"
    with pytest.raises(InterruptedError):
        run("abc", "hourly", checkpoint, saved.append)
    discovery, result = saved
    assert discovery["commit"] == "abc"
    [(key, replay)] = result["failures"]
    assert result["interrupted"] and key == "incomplete:spec/writer.tla"
    assert "git checkout abc && bazel test" in replay
    assert not checkpoint.exists()
    from types import SimpleNamespace

    monkeypatch.setitem(
        run.__globals__, "command", lambda args: SimpleNamespace(returncode=3)
    )
    returned = run("def", "hourly", checkpoint)
    assert returned["failures"][0][0] == key


def test_metrics_retry_reuses_hourly_result(tmp_path, monkeypatch):
    from contextlib import nullcontext
    import pytest

    publish = check["publish"]
    writes = []
    monkeypatch.setitem(
        publish.__globals__, "report", lambda *args: writes.append(args)
    )

    def unavailable(*args, **kwargs):
        raise OSError("offline")

    monkeypatch.setitem(publish.__globals__, "urlopen", unavailable)
    monkeypatch.setenv("METRICS_URL", "http://metrics")
    result = dict(
        commit="abc", failures=[["incomplete:writer", "trace"]], peak=12, states=7
    )
    checkpoint = tmp_path / "hourly"
    with pytest.raises(RuntimeError, match="offline"):
        publish(result, "hourly", checkpoint)
    retry = check["run"]("abc", "hourly", checkpoint)
    assert retry == result
    monkeypatch.setitem(
        publish.__globals__, "urlopen", lambda *args, **kwargs: nullcontext()
    )
    assert publish(retry, "hourly", checkpoint) == 1
    assert len(writes) == 1
    assert check["run"]("abc", "hourly", checkpoint) is None


def test_clean_mutant_is_its_own_fingerprint(tmp_path, monkeypatch):
    import json
    from types import SimpleNamespace

    monkeypatch.chdir(tmp_path)
    target = "//spec:writer_bug_late_send_everystate"
    folder = (
        tmp_path / "bazel-testlogs/spec/writer_bug_late_send_everystate/test.outputs"
    )
    folder.mkdir(parents=True)
    (folder / "writer_bug_late_send.json").write_text(
        json.dumps({"status": "ok", "queue": 0, "distinct": 9})
    )
    (folder / "spec.txt").write_text("spec/writer.tla\n")
    run = check["run"]
    monkeypatch.setitem(
        run.__globals__, "discover", lambda mode: [(target, "spec/writer.tla")]
    )
    monkeypatch.setattr(
        run.__globals__["subprocess"],
        "run",
        lambda args, **kwargs: SimpleNamespace(returncode=3),
    )
    peak = tmp_path / "peak"
    peak.write_text("1")
    monkeypatch.setitem(
        run.__globals__,
        "Path",
        lambda *args: peak if args == ("/sys/fs/cgroup/memory.peak",) else Path(*args),
    )
    [(key, _)] = run("abc", "hourly", tmp_path / "checkpoint")["failures"]
    assert key == "mutant:spec/writer.tla:writer_bug_late_send"
