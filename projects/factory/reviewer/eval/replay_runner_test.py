# gazelle:ignore make_bundle,replay_runner,score
import hashlib
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

HERE = Path(__file__).parent
sys.path.insert(0, str(HERE))
import make_bundle  # noqa: E402
import replay_runner  # noqa: E402
from replay_runner import Incomplete  # noqa: E402

LABELS = {"answer", "escape", "fix", "control_for", "split", "caught_by"}
MODEL = "claude-sonnet-5-6"

# One blocking finding for each scored defect, by pull request.
DEFECTS = {
    7914: [
        {
            "id": "landing:pull-secret",
            "path": "projects/factory-landing/chart/templates/landing.yaml",
            "title": "The pod has no imagePullSecrets for its private GHCR image",
        }
    ],
    7894: [
        {
            "id": "registries:restart",
            "path": "projects/factory-cluster/nodes/registries.yaml",
            "title": "A rerun does not restart k3s, so the old mirror list stays active",
        }
    ],
    7970: [
        {
            "id": "install:npm-config",
            "path": "projects/factory/toolchain/install.py",
            "title": "npm rejects the same path for --userconfig and --globalconfig",
        }
    ],
    8280: [
        {
            "id": "client:cancel",
            "path": "projects/factory/connector/itsaplan/client.go",
            "title": "A cancelled request starts a cooldown for each caller of the shared key",
        }
    ],
    8318: [
        {
            "id": "status:break",
            "path": "projects/factory/connector/itsaplan/status.go",
            "title": "parseChoices keeps the paragraph open after a thematic break",
        }
    ],
    9056: [
        {
            "id": "warnings:garage",
            "path": "projects/scotland-connector/chart/templates/warnings-producer.yaml",
            "title": "The pod lacks the garage-client label that Garage's ingress policy needs",
        }
    ],
    8973: [
        {
            "id": "image:mtime",
            "path": "projects/scotland-connector/image/BUILD",
            "title": "The mtree entry omits time, so the layer digest is not reproducible",
        }
    ],
}

# It has the command line of `turn-agent replay-case` and logs what it sees.
ADAPTER = """
import json, os, sys
from pathlib import Path
workspace, root, model = Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]
plan = json.loads(Path(__file__).with_name("plan.json").read_text())
prompt = sys.stdin.read()
head = prompt.split()[-1]
files = sorted(str(p.relative_to(workspace)) for p in workspace.rglob("*") if p.is_file())
with open(Path(__file__).with_name("calls.jsonl"), "a") as log:
    log.write(json.dumps({"head": head, "model": model, "files": files, "root": os.listdir(root)}) + "\\n")
row = plan[head]
if "json" in row:
    print(json.dumps(row["json"]))
    sys.exit(0)
print(json.dumps({"type": "system", "subtype": "init"}))
reads = row.get("reads", [f"/workspace/{f}" for f in files if not f.startswith(".factory-review/")])
for path in reads:
    block = {"type": "tool_use", "name": row.get("tool", "Read"), "input": {"file_path": path}}
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "I read."}, block]}}))
if "raw" in row:
    print(row["raw"])
else:
    result = {"type": "result", "subtype": "success", "is_error": False, "result": row.get("text", "")}
    print(json.dumps(result | row.get("event", {})))
if "sleep" in row:
    sys.stdout.flush()
    import time
    time.sleep(row["sleep"])
sys.exit(row.get("code", 0))
"""


def report(rows, **fields):
    rows = [{"severity": "high", "line": 1, "detail": "It fails."} | f for f in rows]
    body = {"summary": "Done.", "findings": rows, "previous": []} | fields
    return "My report:\n```json\n" + json.dumps(body) + "\n```\n"


FINDING = {"id": "a.go:x", "path": "a.go", "title": "A guess"}


class Replay:
    def __init__(self, directory):
        self.directory = directory
        self.scored = replay_runner.scored_cases(HERE)
        self.fixtures = replay_runner.load_fixtures(HERE / "fixtures", self.scored)
        self.heads = {f["pr"]: head for head, f in self.fixtures.items()}
        self.plan = {
            head: {"text": report(DEFECTS.get(pr, []))}
            for pr, head in self.heads.items()
        }
        self.staged = {
            "schema": "reviewer_replay_prompts_v1",
            "cases": [
                {"pr": f["pr"], "base": f["base"], "head": h, "prompt": f"Review {h}"}
                for h, f in self.fixtures.items()
            ],
        }

    def run(self, *args):
        for name in ("work", "calls.jsonl"):
            path = self.directory / name
            shutil.rmtree(path) if path.is_dir() else path.unlink(missing_ok=True)
        (self.directory / "work").mkdir()
        (self.directory / "plan.json").write_text(json.dumps(self.plan))
        (self.directory / "prompts.json").write_text(json.dumps(self.staged))
        (self.directory / "adapter.py").write_text(ADAPTER)
        adapter = self.directory / "adapter"
        adapter.write_text(
            f'#!/bin/sh\nexec "{sys.executable}" "{self.directory}/adapter.py" "$@"\n'
        )
        adapter.chmod(0o755)
        return subprocess.run(
            [
                sys.executable,
                HERE / "replay_runner.py",
                "--mode=gate1",
                f"--prompts={self.directory}/prompts.json",
                f"--work={self.directory}/work",
                f"--adapter={adapter}",
                *args,
            ],
            env=os.environ | {"REPLAY_MODEL": MODEL},
            capture_output=True,
            text=True,
            stdin=subprocess.DEVNULL,
        )

    def calls(self):
        path = self.directory / "calls.jsonl"
        if not path.exists():
            return []
        return [json.loads(line) for line in path.read_text().splitlines()]


@pytest.fixture
def replay(tmp_path):
    return Replay(tmp_path)


def test_complete_replay_passes_and_reviews_each_pull_request_one_time(replay):
    result = replay.run()
    assert result.returncode == 0, result.stderr
    metrics = [x for x in result.stdout.splitlines() if x.startswith("METRIC")]
    assert metrics == [
        "METRIC false_accepts=0",
        "METRIC control_false_blocks=0",
        "METRIC control_false_block_rate=0.0000",
        "METRIC unique_prs=14",
        "METRIC replay_completed_prs=14",
    ]
    calls = replay.calls()
    assert sorted(c["head"] for c in calls) == sorted(replay.scored)
    assert {c["model"] for c in calls} == {MODEL}
    for call in calls:
        assert call["root"] == []
        assert ".factory-review/pr.patch" in call["files"]
        assert not [f for f in call["files"] if "cases.json" in f or "rubrics" in f]


def test_false_block_is_a_metric_and_no_rejection(replay):
    finding = {"id": "a:b", "path": "a", "title": "A guess"}
    replay.plan[replay.heads[8400]] = {"text": report([finding])}
    result = replay.run()
    assert result.returncode == 0, result.stderr
    assert "METRIC control_false_blocks=1\n" in result.stdout


@pytest.mark.parametrize(
    "change",
    [
        {"severity": "low"},
        {"defer": True},
        {"title": "The name of the job is long"},
        {"id": "warnings:human-gate"},
    ],
)
def test_missed_defect_rejects_the_candidate(replay, change):
    findings = [DEFECTS[9056][0] | change]
    replay.plan[replay.heads[9056]] = {"text": report(findings)}
    result = replay.run()
    assert result.returncode == 3, result.stderr
    assert "METRIC false_accepts=1\n" in result.stdout


@pytest.mark.parametrize(
    "row",
    [
        {"code": 1, "text": report([])},
        {"text": "No findings."},
        {"text": report([], summary="")},
        {"text": report([], findings=None)},
        {"text": report([]) + report([])},
        {"text": report([FINDING | {"severity": "urgent"}])},
        {"text": report([FINDING | {"line": "5"}])},
        {"text": report([FINDING | {"line": True}])},
        {"text": report([FINDING, FINDING | {"title": "Another defect"}])},
        {"text": report([])[:-8]},
        {"raw": "not JSON"},
        {"raw": json.dumps({"type": "assistant"})},
        {"text": report([]), "event": {"is_error": True, "api_error_status": 402}},
        {"text": report([]), "event": {"is_error": True, "api_error_status": 429}},
        {"text": report([]), "event": {"subtype": "error_max_turns"}},
    ],
)
def test_incomplete_review_gives_no_decision(replay, row):
    replay.plan[replay.heads[8508]] = row
    result = replay.run()
    assert result.returncode == 1, result.stderr
    assert "no decision: PR 8508" in result.stderr
    assert "METRIC" not in result.stdout
    if status := row.get("event", {}).get("api_error_status"):
        assert f"HTTP {status}" in result.stderr


def test_review_without_each_changed_file_gives_no_decision(replay):
    """FACT-10: a clean report of a reviewer that skipped a file says nothing."""
    head = replay.heads[8307]
    paths = [f"/workspace/{f['path']}" for f in replay.fixtures[head]["files"]]
    whole = json.loads(report([])[len("My report:\n```json\n") : -len("\n```\n")])
    assert len(paths) == 4
    skipped = {
        "no read": {"reads": []},
        "one file is missing": {"reads": paths[1:]},
        "only the patch": {"reads": ["/workspace/.factory-review/pr.patch"]},
        "another tool": {"tool": "Glob"},
        "a tool of an MCP server": {"tool": "mcp__x__Read"},
        "outside of the workspace": {"reads": [f"/work{p}" for p in paths]},
        "no list of an adapter": {"json": whole},
        "a short list of an adapter": {"json": whole | {"inspected_files": paths[1:]}},
        "no paths of an adapter": {"json": whole | {"inspected_files": [1]}},
    }
    for name, row in skipped.items():
        replay.plan[head] = {"text": report([])} | row
        result = replay.run()
        assert result.returncode == 1, (name, result.stderr)
        assert "no decision: PR 8307" in result.stderr, name
        if name != "no paths of an adapter":
            assert "did not read" in result.stderr, (name, result.stderr)
        assert "METRIC" not in result.stdout, name

    relative = [p.removeprefix("/workspace/") for p in paths]
    for row in (
        {"text": report([]), "reads": relative},
        {"json": whole | {"inspected_files": paths}},
    ):
        replay.plan[head] = row
        result = replay.run()
        assert result.returncode == 0, result.stderr


def test_coverage_ignores_a_removed_file():
    files = [{"path": "a.go", "status": "modified"}, {"path": "b", "status": "removed"}]
    replay_runner.check_coverage({"/workspace/x/../a.go"}, files)
    for paths in (set(), {"/workspace/b"}, {"/workspace/../a.go"}, {"/a.go"}):
        with pytest.raises(Incomplete, match="1 of 1 changed files, such as a.go"):
            replay_runner.check_coverage(paths, files)


def test_low_finding_cannot_use_the_id_of_a_blocking_one(replay):
    """The low finding names the defect, and another finding blocks."""
    named = DEFECTS[8280][0] | {"severity": "low"}
    other = FINDING | {"id": named["id"]}
    for findings in ([named, other], [other, named]):
        replay.plan[replay.heads[8280]] = {"text": report(findings)}
        result = replay.run()
        assert result.returncode == 1, result.stdout
        assert "same ID" in result.stderr
        assert "METRIC" not in result.stdout


def test_timeout_ends_the_replay(replay):
    replay.plan[replay.heads[8508]] |= {"sleep": 60}
    result = replay.run("--case-timeout=3")
    assert result.returncode == 1
    assert "no result after 3.0 s" in result.stderr


def test_first_failure_ends_the_other_reviews(replay):
    for row in replay.plan.values():
        row["sleep"] = 60
    first = next(iter(replay.fixtures))
    replay.plan[first] = {"code": 7}
    result = replay.run()
    assert result.returncode == 1
    assert "code 7" in result.stderr
    assert len(replay.calls()) <= replay_runner.PARALLEL


def test_wrong_prompts_reject_the_candidate_before_a_review(replay):
    good = replay.staged
    cases = good["cases"]
    other = "0" * 40
    changes = {
        "one is missing": good | {"cases": cases[1:]},
        "two for one head": good | {"cases": cases + cases[:1]},
        "empty": good | {"cases": [cases[0] | {"prompt": " \n"}, *cases[1:]]},
        "no text": good | {"cases": [cases[0] | {"prompt": 1}, *cases[1:]]},
        "another base": good | {"cases": [cases[0] | {"base": other}, *cases[1:]]},
        "another head": good | {"cases": [cases[0] | {"head": other}, *cases[1:]]},
        "head is a list": good | {"cases": [cases[0] | {"head": []}, *cases[1:]]},
        "schema": good | {"schema": "x"},
        "a list": [],
    }
    for name, staged in changes.items():
        replay.staged = staged
        result = replay.run()
        assert result.returncode == 3, (name, result.stderr)
        assert not replay.calls(), name


def test_model_is_required(replay, monkeypatch):
    monkeypatch.delenv("REPLAY_MODEL", raising=False)
    with pytest.raises(SystemExit) as stop:
        replay_runner.main(["--mode=gate1", "--prompts=x", "--work=y"])
    assert stop.value.code == 2


def test_fixtures_are_the_scored_pull_requests_without_labels():
    directory = HERE / "fixtures"
    scored = replay_runner.scored_cases(HERE)
    fixtures = replay_runner.load_fixtures(directory, scored)
    assert len(fixtures) == 14
    manifest = json.loads((directory / "manifest.json").read_text())
    listed = {c["file"] for c in manifest["cases"]}
    assert {p.name for p in directory.iterdir()} == listed | {"manifest.json"}
    answers = [
        c["answer"]
        for c in json.loads((HERE / "cases.json").read_text())
        if c["answer"]
    ]

    def keys(value):
        if isinstance(value, dict):
            yield from value
            for v in value.values():
                yield from keys(v)
        elif isinstance(value, list):
            for v in value:
                yield from keys(v)

    assert not LABELS & set(keys(manifest))
    for fixture in fixtures.values():
        assert set(fixture) == {
            "pr",
            "base",
            "head",
            "title",
            "body",
            "base_ref",
            "rules",
            "files",
        }
        assert fixture["files"] and fixture["title"]
        for file in fixture["files"]:
            assert set(file) == {
                "path",
                "previous_path",
                "status",
                "additions",
                "deletions",
                "sha",
                "patch",
            }
        # The rules are a map of paths, so only its values can hide a label.
        text = json.dumps(fixture)
        assert not [a for a in answers if a in text]


def test_garage_replay_includes_the_change_that_enables_uploads(replay):
    fixture = replay.fixtures[replay.heads[9056]]
    path = DEFECTS[9056][0]["path"]
    patch = next(f["patch"] for f in fixture["files"] if f["path"] == path)
    added = {line[1:].strip() for line in patch.splitlines() if line.startswith("+")}
    assert "args: [--collect, --publish]" in added
    assert '- port: "3900"' in added
    assert "factory.jomcgi.dev/garage-client" not in patch


def test_fixtures_of_another_manifest_are_refused(tmp_path):
    directory = tmp_path / "fixtures"
    # The inputs of a remote test are read-only, and copytree would keep that mode.
    shutil.copytree(HERE / "fixtures", directory, copy_function=shutil.copyfile)
    directory.chmod(0o755)
    scored = replay_runner.scored_cases(HERE)
    with (directory / "8280.json").open("a") as f:
        f.write("\n")
    with pytest.raises(Incomplete, match="8280.json"):
        replay_runner.load_fixtures(directory, scored)
    raw = (directory / "8280.json").read_bytes()
    manifest = json.loads((directory / "manifest.json").read_text())
    for case in manifest["cases"]:
        if case["file"] == "8280.json":
            case["sha256"] = hashlib.sha256(raw).hexdigest()
    (directory / "manifest.json").write_text(json.dumps(manifest))
    replay_runner.load_fixtures(directory, scored)
    with pytest.raises(Incomplete, match="cases.json"):
        replay_runner.load_fixtures(directory, scored | {"0" * 40: "1" * 40})


def test_post_image_keeps_the_line_numbers():
    patch = "\n".join(
        [
            "@@ -3,2 +3,3 @@ func a()",
            " three",
            "-old",
            "+four",
            "+five",
            "@@ -9 +10 @@",
            "-x",
            "\\ No newline at end of file",
            "+ten",
        ]
    )
    lines = replay_runner.post_image(patch, complete=False).split("\n")
    assert lines[2:5] == ["three", "four", "five"]
    assert lines[9] == "ten"
    assert "lines 1 to 2" in lines[0] and lines[1] == ""
    assert "lines 6 to 9" in lines[5]
    assert "rest of the file" in lines[10]
    assert replay_runner.post_image("@@ -0,0 +1,2 @@\n+a\n+", True) == "a\n\n"
    whole = "@@ -0,0 +1 @@\n+a\n\\ No newline at end of file"
    assert replay_runner.post_image(whole, True) == "a"


def test_unsafe_fixture_path_is_refused(tmp_path):
    for name in ("/etc/x", "../x", "a/../../x", ""):
        with pytest.raises(Incomplete):
            replay_runner.workspace_path(tmp_path, name)


@pytest.fixture
def history(tmp_path):
    source = tmp_path / "source"
    answers = source / replay_runner.ANSWERS
    answers.mkdir(parents=True)
    (answers / "cases.json").write_text("[]")
    (source / "policy.yaml").write_text("required: garage-client\n")
    (source / ".factory-review").symlink_to("..")

    def git(*args):
        identity = ["-c", "user.name=t", "-c", "user.email=t@example.org"]
        return subprocess.check_output(
            ["git", *identity, *args], cwd=source, text=True
        ).strip()

    git("init", "-q", "-b", "main")
    git("add", ".")
    git("commit", "-qm", "base")
    base = git("rev-parse", "HEAD")
    (source / "main.go").write_text("package main\n")
    git("add", ".")
    git("commit", "-qm", "one")
    head = git("rev-parse", "HEAD")
    (source / "main.go").write_text("package main\n// fixed\n")
    (source / "later.go").write_text("package main\n")
    git("add", ".")
    git("commit", "-qm", "two")
    later = git("rev-parse", "HEAD")
    git("commit", "--allow-empty", "-qm", "tuning")
    cases = [
        {"split": "scored", "head": head, "base": base},
        {"split": "scored", "head": later, "base": head},
        {"split": "tuning", "head": git("rev-parse", "HEAD")},
    ]
    return source, cases


def test_bundle_is_reproducible_and_contains_only_scored_heads(history, tmp_path):
    source, cases = history
    bundle = tmp_path / "replay.bundle"
    make_bundle.build(cases, bundle, source.as_uri())
    subprocess.run(["git", "repack", "-ad"], cwd=source, check=True)
    second = tmp_path / "second.bundle"
    make_bundle.build([*reversed(cases), cases[0]], second, source.as_uri())
    assert bundle.read_bytes() == second.read_bytes()

    repository = tmp_path / "replay.git"
    heads = {c["head"] for c in cases if c["split"] == "scored"}
    assert replay_runner.unbundle(bundle, repository) == heads
    objects = replay_runner.git(
        repository, "cat-file", "--batch-all-objects", "--batch-check"
    )
    assert {s.split()[0] for s in objects.splitlines() if " commit " in s} == heads


def test_bundle_gives_the_whole_tree_without_history_and_answers(
    history, tmp_path, monkeypatch
):
    source, cases = history
    bundle = tmp_path / "replay.bundle"
    make_bundle.build(cases, bundle, source.as_uri())
    head, later = (c["head"] for c in cases if c["split"] == "scored")
    changed = {
        "path": "main.go",
        "previous_path": "",
        "status": "added",
        "patch": "@@ -0,0 +1 @@\n+package main",
    }
    fixtures = {
        c["head"]: dict(c, pr=i, files=[changed]) for i, c in enumerate(cases[:2])
    }

    def review(self, case):
        workspace = case / "workspace"
        commit = (case / "prompt.md").read_text()
        files = {
            str(p.relative_to(workspace)) for p in workspace.rglob("*") if p.is_file()
        }
        expected = {"main.go", "policy.yaml", ".factory-review/pr.patch"}
        if commit == later:
            expected.add("later.go")
        assert files == expected
        assert not (workspace / ".git").exists()
        assert not (workspace / replay_runner.ANSWERS).exists()
        assert (workspace / "policy.yaml").read_text() == "required: garage-client\n"
        assert (workspace / "main.go").read_bytes() == subprocess.check_output(
            ["git", "show", f"{commit}:main.go"], cwd=source
        )
        patch = (workspace / ".factory-review/pr.patch").read_text()
        assert patch.startswith("diff --git a/main.go b/main.go\n--- /dev/null\n")
        return json.dumps(
            {"summary": "ok", "findings": [], "inspected_files": ["main.go"]}
        )

    monkeypatch.setattr(replay_runner.Reviews, "review", review)
    args = SimpleNamespace(
        work=tmp_path,
        bundle=bundle,
        adapter="test",
        model=MODEL,
        case_timeout=10,
        parallel=2,
    )
    results = replay_runner.replay(args, fixtures, {head: head, later: later})
    assert results.keys() == {head, later}


def test_live_replay_never_falls_back_to_hunks(replay, history, tmp_path):
    source, cases = history
    bundle = tmp_path / "other.bundle"
    make_bundle.build(cases, bundle, source.as_uri())
    for arg in ("--adapter=", "--bundle=missing", f"--bundle={bundle}"):
        result = replay.run(arg)
        assert result.returncode == 1
        assert "no decision" in result.stderr and "bundle" in result.stderr
        assert not replay.calls()


def test_report_agrees_with_the_go_parser():
    parse = replay_runner.parse_report
    raw = {"summary": "s", "findings": []}
    assert parse(json.dumps(raw)) == []
    assert parse("Text\n```JSON\n" + json.dumps(raw) + "\n```") == []
    example = '```json\n{"id": 1}\n```\n'
    assert parse(example + "```\n" + json.dumps(raw) + "\n```") == []
    finding = {"severity": "low", "detail": "It fails."} | FINDING

    def findings(*changes):
        return json.dumps(raw | {"findings": [finding | c for c in changes]})

    long = {"id": " " + "a" * 99 + "é", "severity": " HIGH ", "line": 7, "defer": True}
    found = parse(findings(long, {"cause": None}))
    assert (found[0]["id"], found[0]["severity"]) == ("a" * 99, "high")
    assert (found[0]["line"], found[0]["defer"]) == (7, True)
    assert (found[1]["line"], found[1]["defer"], found[1]["cause"]) == (0, False, "")
    account = {"id": "a", "status": "fixed"}
    for previous in (None, [], [account, account | {"note": "n"}]):
        assert parse(json.dumps(raw | {"previous": previous})) == []
    for bad in (
        json.dumps(raw) + " text",
        "```json\n" + json.dumps(raw) + " text\n```",
        json.dumps(raw | {"findings": {}}),
        json.dumps(raw | {"summary": 1}),
        json.dumps(raw | {"previous": {}}),
        json.dumps(raw | {"previous": ["a"]}),
        json.dumps(raw | {"previous": [account | {"status": 1}]}),
        json.dumps(raw | {"findings": ["a"]}),
        findings({}, {}),
        findings({"id": "a"}, {"id": " a "}),
        # The service cuts both IDs to the same 100 bytes.
        findings({"id": "a" * 100 + "b"}, {"id": "a" * 100 + "c"}),
        "",
    ):
        with pytest.raises((Incomplete, ValueError)):
            parse(bad)
    for field, values in {
        "id": (None, 1, "", " "),
        "path": (None, 1, "", " "),
        "title": (None, 1, "", " "),
        "detail": (None, 1, "", " "),
        "severity": (None, 1, "", "urgent"),
        "line": ("5", True, 5.0, -1, [5]),
        "start_line": ("5",),
        "defer": (1, "true"),
        "cause": (1, ["a"]),
        "kind": (1,),
    }.items():
        for value in values:
            with pytest.raises(Incomplete, match=f" {field} | severity"):
                parse(findings({field: value}))
        if values[0] is None:
            missing = {k: v for k, v in finding.items() if k != field}
            with pytest.raises(Incomplete, match=field):
                parse(json.dumps(raw | {"findings": [missing]}))


def test_answers_of_the_image_are_next_to_the_runner(tmp_path, replay):
    """The image keeps the answers beside the renamed runner."""
    oracle = tmp_path / "oracle"
    oracle.mkdir()
    for name in ("cases.json", "rubrics.json", "score.py"):
        shutil.copy(HERE / name, oracle)
    runner = shutil.copy(HERE / "replay_runner.py", oracle / "runner")
    assert replay.run().returncode == 0  # writes the adapter and the prompts
    work = tmp_path / "work2"
    work.mkdir()
    result = subprocess.run(
        [
            sys.executable,
            runner,
            "--mode=gate2",
            f"--prompts={tmp_path}/prompts.json",
            f"--work={work}",
            f"--adapter={tmp_path}/adapter",
            f"--fixtures={HERE}/fixtures",
        ],
        env=os.environ | {"REPLAY_MODEL": MODEL},
        capture_output=True,
        text=True,
    )
    assert result.returncode == 0, result.stderr
    assert result.stdout.count("METRIC control_false_blocks=0\n") == 1
