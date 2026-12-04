#!/usr/bin/env python3
"""Check emitted names against Next and replay observations with the pinned checker."""

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile


def check_actions(spec, emitted, unobservable):
    source = spec.read_text()
    next_body = source.split("Next ==", 1)[1].split("Spec ==", 1)[0]
    definitions = set(re.findall(r"^(\w+)(?:\([^\n]*?\))? ==", source, re.M))
    actions = definitions.intersection(re.findall(r"(?:\\/|:)\s*(\w+)", next_body))
    assert emitted == actions - unobservable, emitted ^ (actions - unobservable)


def main(checker):
    connector = Path(__file__).absolute().parents[1]
    if "TEST_SRCDIR" in os.environ:
        connector = (
            Path(os.environ["TEST_SRCDIR"])
            / os.environ["TEST_WORKSPACE"]
            / "projects/factory/connector"
        )
    reaper = connector / "internal/reaper"
    specs = reaper / "specs"
    names = set(re.findall(r'\bl\.trace\("([^"]+)"', (reaper / "lease.go").read_text()))
    check_actions(specs / "reaper_lease.tla", names, set())

    migration = (connector / "migrations/HOME-1526_spec_trace.sql").read_text()
    names = set()
    for assignment in re.findall(r"action_name := ([^;]+);", migration):
        names.update(re.findall(r"(?:^|THEN |ELSE )'([^']+)'", assignment))
    engine = (connector / "dispatch/engine.go").read_text()
    names.update(re.findall(r'e\.traceSend\(ctx, "([^"]+)"', engine))
    for file in ("engine.go", "recovery.go"):
        code = (connector / "dispatch" / file).read_text()
        names.update(re.findall(r'e\.attach\([^\n]+?, "([^"]+)"\)', code))
    check_actions(
        connector / "specs/work_item_writer.tla",
        names,
        {"Deliver", "Finish", "LoseReply", "WindowElapse", "Crash", "EditIssue"},
    )

    checker = Path(checker).resolve()
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        for src in [
            specs / "reaper_lease.tla",
            specs / "reaper_lease.cfg",
            connector.parents[2] / "bazel/tla/packs/GoSqlAdvisoryLock.tla",
        ]:
            shutil.copy(src, directory)
        fixture = specs / "lease_trace.jsonl"
        events = [json.loads(line) for line in fixture.read_text().splitlines()]
        assert [e["action"] for e in events] == [
            "Checkout",
            "Acquire",
            "Unlock",
            "Close",
        ]
        replay(checker, directory, "reaper_lease", events, 0)
        # Close the pooled connection while the advisory lock is held.
        events[2]["action"] = "Close"
        replay(checker, directory, "reaper_lease", events, 20)

        writer = connector / "specs"
        shutil.copy(writer / "work_item_writer.tla", directory)
        config = (writer / "work_item_writer.cfg").read_text()
        config = config.replace("Runs = {r1, r2}", "Runs = {1, 2}").replace(
            "SYMMETRY Symmetry\n", ""
        )
        (directory / "work_item_writer.cfg").write_text(config)
        events = [
            json.loads(line)
            for line in (writer / "writer_trace.jsonl").read_text().splitlines()
        ]
        replay(checker, directory, "work_item_writer", events, 0)
        events[-1] = {**events[-2], "time": events[-1]["time"]}  # duplicate RecordNext
        replay(checker, directory, "work_item_writer", events, 20)


def replay(checker, directory, spec, events, expected):
    trace = directory / "trace.jsonl"
    trace.write_text("\n".join(map(json.dumps, events)))
    run = subprocess.run(
        [checker, "conform", "-json", "-trace", trace, spec + ".tla"],
        cwd=directory,
        capture_output=True,
        text=True,
    )
    assert run.returncode == expected, (run.stdout, run.stderr)
    if not expected:
        assert json.loads(run.stdout)["matched"] == len(events)


if __name__ == "__main__":
    main(sys.argv[1])
