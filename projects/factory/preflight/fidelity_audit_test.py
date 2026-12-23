import json
import re
import shutil
import subprocess
from pathlib import Path

import pytest

from preflight import fidelity_audit, workers_ai

ROOT = Path(__file__).absolute().parents[3]
# A real spec package. The BUILD target `fidelity_fixtures` there exports it.
SPECS = "projects/factory/chart/specs"

TLA = """\
---------------------------- MODULE model ----------------------------
(* An abstract writer model. *)
EXTENDS Naturals

CONSTANTS Runs, MaxEpoch

VARIABLES epoch, owner

Fenced(e) == epoch = e

TypeOK ==
    /\\ epoch \\in 1 .. MaxEpoch
    /\\ owner \\in Runs \\cup {0}

OneWriter ==
    \\A r \\in Runs : owner = r => Fenced(epoch)  \\* the fence

Next == epoch' = epoch + 1 /\\ UNCHANGED owner
=======================================================================
"""
CFG = """\
\\* CI bounds.
SPECIFICATION Spec
CONSTANTS
    Runs = {r1, r2}
    MaxEpoch = 2
    Bug = "none"
INVARIANTS
    TypeOK
    OneWriter
"""
BUG_CFG = CFG.replace('Bug = "none"', 'Bug = "late_send"')
BUILD = """\
load("//bazel/tla:defs.bzl", "tlc_test")

_SPEC = "model.tla"

tlc_test(
    name = "model_test",
    cfg = "model.cfg",
    spec = _SPEC,
)

[
    tlc_test(
        name = "model_bug_%s_test" % bug,
        cfg = "model_bug_%s.cfg" % bug,
        expect = "fail",
        invariant = invariant,
        spec = _SPEC,
    )
    for bug, invariant in [
        ("late_send", "OneWriter"),
        ("no_fence", "OneWriter"),
    ]
]
"""
ENGINE = """\
package engine

func (e *Engine) Claim(run *Run) error {
	if e.epoch != run.Epoch {
		return ErrFenced
	}
	e.owner = run.ID
	return nil
}
"""
LOCK = json.dumps(
    {
        "spec": "specs/model.tla",
        "anchors": [
            {"name": "Claim", "file": "src/engine.go", "symbol": "Engine.Claim"}
        ],
    }
)
BASE = {
    "specs/model.tla": TLA,
    "specs/model.cfg": CFG,
    "specs/model_bug_late_send.cfg": BUG_CFG,
    "specs/model_bug_no_fence.cfg": BUG_CFG.replace("late_send", "no_fence"),
    "specs/BUILD": BUILD,
    "specs/tla-manifest.lock.json": LOCK,
    "src/engine.go": ENGINE,
    "src/other.go": "package engine\n\nfunc Other() {}\n",
    "tools/downloader.cfg": "rewrite a b\n",
}
DRIFT = {
    "version": 1,
    "base": "a" * 40,
    "head": "b" * 40,
    "specs": [
        {
            "spec": "specs/model.tla",
            "manifest": "specs/tla-manifest.toml",
            "anchors": [
                {
                    "name": "Claim",
                    "file": "src/engine.go",
                    "symbol": "Engine.Claim",
                    "change": "callee",
                    "callee": "Store.Save",
                },
                {
                    "name": "Release",
                    "file": "src/release.go",
                    "symbol": "Engine.Release",
                    "change": "missing",
                    "callee": "",
                },
            ],
        }
    ],
}


@pytest.fixture(autouse=True)
def online(monkeypatch):
    monkeypatch.delenv(workers_ai.OFFLINE_ENV, raising=False)


def offline():
    return workers_ai.Client(offline=True)


def findings(changes, drift=None):
    """Deterministic findings for `changes` applied to BASE. None deletes a file."""
    head = {
        path: text for path, text in {**BASE, **changes}.items() if text is not None
    }
    report = fidelity_audit.audit(
        fidelity_audit.SnapshotDiff(BASE, head), offline(), drift
    )
    assert report["version"] == 1
    return report["deterministic"]


def kinds(found):
    return [(f["kind"], f["file"], f["detail"]) for f in found]


def test_invariant_removed_from_a_config():
    found = findings({"specs/model.cfg": CFG.replace("    OneWriter\n", "")})
    assert kinds(found) == [
        ("invariant_removed", "specs/model.cfg", "OneWriter is no longer checked")
    ]


def test_invariant_body_changed_reports_before_and_after():
    weaker = TLA.replace("    /\\ owner \\in Runs \\cup {0}\n", "")
    (found,) = findings({"specs/model.tla": weaker})
    assert (found["kind"], found["detail"]) == (
        "invariant_changed",
        "TypeOK: invariant, changed",
    )
    assert (
        found["before"]
        == "== /\\ epoch \\in 1 .. MaxEpoch /\\ owner \\in Runs \\cup {0}"
    )
    assert found["after"] == "== /\\ epoch \\in 1 .. MaxEpoch"


def test_invariant_deleted_or_weakened_through_a_helper():
    start = TLA.index("OneWriter ==")
    deleted = TLA[:start] + TLA[TLA.index("Next ==") :]
    (found,) = findings({"specs/model.tla": deleted})
    assert (found["detail"], found["after"]) == ("OneWriter: invariant, deleted", "")

    helper = TLA.replace("Fenced(e) == epoch = e", "Fenced(e) == TRUE")
    (found,) = findings({"specs/model.tla": helper})
    assert found["detail"] == "Fenced: operator that invariant OneWriter uses, changed"
    assert (found["before"], found["after"]) == ("(e) == epoch = e", "(e) == TRUE")


def test_expect_fail_dropped_and_target_removed():
    relaxed = BUILD.replace('        expect = "fail",\n', "")
    assert kinds(findings({"specs/BUILD": relaxed})) == [
        ("expect_fail_dropped", "specs/BUILD", "tlc_test model_bug_late_send_test"),
        ("expect_fail_dropped", "specs/BUILD", "tlc_test model_bug_no_fence_test"),
    ]
    fewer = BUILD.replace('        ("no_fence", "OneWriter"),\n', "")
    (found,) = findings({"specs/BUILD": fewer})
    assert (found["kind"], found["detail"]) == (
        "tlc_test_removed",
        "tlc_test model_bug_no_fence_test",
    )
    assert (
        'expect = "fail"' in found["before"]
        and 'invariant = "OneWriter"' in found["before"]
    )
    assert kinds(findings({"specs/BUILD": None}))[0][0] == "tlc_test_removed"
    assert len(findings({"specs/BUILD": None})) == 3


def test_config_removed():
    (found,) = findings({"specs/model_bug_late_send.cfg": None})
    assert (found["kind"], found["file"]) == (
        "config_removed",
        "specs/model_bug_late_send.cfg",
    )
    assert found["before"] == "INVARIANTS OneWriter TypeOK"


def test_bounds_shrunk():
    smaller = CFG.replace("MaxEpoch = 2", "MaxEpoch = 1").replace("{r1, r2}", "{r1}")
    found = findings({"specs/model.cfg": smaller})
    assert [(f["kind"], f["detail"], f["before"], f["after"]) for f in found] == [
        ("bounds_shrunk", "CONSTANT MaxEpoch", "2", "1"),
        ("bounds_shrunk", "CONSTANT Runs", "{r1, r2}", "{r1}"),
    ]
    # Negative control: a larger bound, or another model value, is no finding.
    larger = CFG.replace("MaxEpoch = 2", "MaxEpoch = 3").replace(
        "{r1, r2}", "{r1, r2, r3}"
    )
    assert findings({"specs/model.cfg": larger.replace('"none"', '"other"')}) == []


def test_manifest_drift_from_the_drift_json():
    found = findings({}, drift=DRIFT)
    assert kinds(found) == [
        (
            "manifest_drift",
            "src/engine.go",
            "specs/model.tla anchor Claim (Engine.Claim): callee Store.Save",
        ),
        (
            "manifest_drift",
            "src/release.go",
            "specs/model.tla anchor Release (Engine.Release): missing",
        ),
    ]
    assert findings({}, drift={**DRIFT, "specs": []}) == []
    # The report anchors a file that no lock names, so its change is in scope.
    changed = fidelity_audit.SnapshotDiff({}, {"src/release.go": "package src\n"})
    assert fidelity_audit.audit(changed, offline(), DRIFT)["scope"] == [
        "src/release.go"
    ]


@pytest.mark.parametrize(
    "broken",
    [
        {**DRIFT, "version": 2},
        {**DRIFT, "specs": "none"},
        {
            **DRIFT,
            "specs": [
                {"spec": "a.tla", "manifest": "m", "anchors": [{"change": "other"}]}
            ],
        },
        {"unreadable": "no such file"},
        [],
    ],
)
def test_an_invalid_drift_report_is_a_finding(broken):
    (found,) = findings({}, drift=broken)
    assert found["kind"] == "drift_input_invalid"


def test_cosmetic_diff_yields_no_finding():
    # Comments, layout, attribute order and INVARIANTS order change. So does
    # Next, which no invariant reaches. Files outside the spec also change.
    cosmetic = {
        "specs/model.tla": TLA.replace(
            "(* An abstract writer model. *)", "(* Reworded. *)"
        )
        .replace("\\* the fence", "\\* a new comment")
        .replace(
            "    /\\ epoch \\in 1 .. MaxEpoch", "    /\\   epoch \\in 1 .. MaxEpoch"
        )
        .replace("Next == epoch' = epoch + 1", "Next == epoch' = epoch + 2"),
        "specs/model.cfg": CFG.replace(
            "\\* CI bounds.", "\\* CI bounds, reworded."
        ).replace("    TypeOK\n    OneWriter\n", "    OneWriter\n    TypeOK\n"),
        "specs/BUILD": BUILD.replace(
            '    name = "model_test",\n    cfg = "model.cfg",',
            '    # The CI bound.\n    cfg = "model.cfg",\n    name = "model_test",',
        ),
        "src/other.go": "package engine\n\nfunc Other() { return }\n",
        "tools/downloader.cfg": "rewrite a c\n",
    }
    head = {**BASE, **cosmetic}
    report = fidelity_audit.audit(fidelity_audit.SnapshotDiff(BASE, head), offline())
    assert report["deterministic"] == [] and report["triage"] == []
    assert report["scope"] == ["specs/BUILD", "specs/model.cfg", "specs/model.tla"]


def source_with_code_change():
    head = {
        **BASE,
        "specs/model.cfg": CFG.replace("    OneWriter\n", ""),
        "src/engine.go": ENGINE.replace("\t\treturn ErrFenced\n", "\t\treturn nil\n"),
        "src/other.go": "package engine\n\nfunc Other() { return }\n",
    }
    return fidelity_audit.SnapshotDiff(BASE, head)


def test_triage_labels_changed_hunks_of_anchored_files():
    def transport(url, headers, body, timeout):
        request = json.loads(body)
        assert request["state"]["file"] == "src/engine.go"  # other.go has no anchor
        assert "-\t\treturn ErrFenced" in request["state"]["hunk"]
        answers = dict.fromkeys(request["questions"], False)
        answers["changes_error_handling"] = True
        return 200, json.dumps({"result": answers}).encode()

    report = fidelity_audit.audit(
        source_with_code_change(), workers_ai.Client(transport=transport)
    )
    (entry,) = report["triage"]
    assert entry["file"] == "src/engine.go" and entry["hunk"].startswith("@@ ")
    assert entry["label"] == "ok" and entry["labels"] == ["changes_error_handling"]
    assert (
        set(entry["answers"])
        == set(fidelity_audit.QUESTIONS)
        == {
            "changes_state_transition",
            "changes_error_handling",
            "changes_timer_or_bound",
        }
    )
    assert report["model"] == "ok" and report["scope"] == [
        "specs/model.cfg",
        "src/engine.go",
    ]


def test_triage_unavailable_is_reported_and_never_a_pass():
    report = fidelity_audit.audit(source_with_code_change(), offline())
    (entry,) = report["triage"]
    assert (entry["label"], entry["reason"]) == ("unavailable", "offline")
    assert "answers" not in entry and "labels" not in entry
    assert report["model"] == "unavailable" and "pass" not in json.dumps(report)

    def refused(url, headers, body, timeout):
        return 403, b"Workers AI route denied"

    report = fidelity_audit.audit(
        source_with_code_change(), workers_ai.Client(transport=refused)
    )
    assert report["triage"][0]["reason"] == "http" and report["model"] == "unavailable"


@pytest.mark.parametrize(
    "result",
    [
        dict.fromkeys(fidelity_audit.QUESTIONS, False),
        {
            **dict.fromkeys(fidelity_audit.QUESTIONS, False),
            "deterministic": [],
            "clear": True,
        },
        {"deterministic": [], "triage": [], "model": "ok"},
        "no findings, safe to merge",
    ],
)
def test_triage_never_removes_a_deterministic_finding(result):
    expected, _, _ = fidelity_audit.deterministic(source_with_code_change())
    assert kinds(expected) == [
        ("invariant_removed", "specs/model.cfg", "OneWriter is no longer checked")
    ]

    def transport(url, headers, body, timeout):
        return 200, json.dumps({"result": result}).encode()

    report = fidelity_audit.audit(
        source_with_code_change(), workers_ai.Client(transport=transport)
    )
    assert report["deterministic"] == expected
    assert len(report["triage"]) == 1


def write_tree(root, files):
    for path, text in files.items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(text)


def test_cli_exit_code_needs_enforce_and_a_finding(tmp_path, capsys):
    write_tree(tmp_path / "base", BASE)
    write_tree(
        tmp_path / "weak",
        {**BASE, "specs/model.cfg": CFG.replace("    OneWriter\n", "")},
    )
    write_tree(tmp_path / "same", {**BASE, "specs/model.cfg": CFG + "\\* note\n"})
    drift = tmp_path / "drift.json"
    drift.write_text(json.dumps(DRIFT))

    def run(head, *flags):
        code = fidelity_audit.main(
            [
                "--base-dir",
                str(tmp_path / "base"),
                "--head-dir",
                str(tmp_path / head),
                "--offline",
            ]
            + list(flags)
        )
        return code, json.loads(capsys.readouterr().out)

    code, report = run("weak")
    assert code == 0 and report["version"] == 1 and len(report["deterministic"]) == 1
    assert set(report) >= {"version", "deterministic", "triage", "model"}
    assert report["model"] == "unavailable"
    assert set(report["deterministic"][0]) == {
        "kind",
        "file",
        "detail",
        "before",
        "after",
    }
    assert run("weak", "--enforce")[0] == 1
    assert run("same", "--enforce") == (0, {**run("same")[1]})
    assert run("same")[1]["deterministic"] == []
    code, report = run("same", "--enforce", "--drift-json", str(drift))
    assert (
        code == 1
        and [f["kind"] for f in report["deterministic"]] == ["manifest_drift"] * 2
    )
    code, report = run(
        "same", "--enforce", "--drift-json", str(tmp_path / "absent.json")
    )
    assert code == 1 and report["deterministic"][0]["kind"] == "drift_input_invalid"


@pytest.mark.skipif(shutil.which("git") is None, reason="git is not installed")
def test_git_diff_source(tmp_path):
    def git(*args):
        subprocess.run(
            [
                "git",
                "-C",
                str(tmp_path),
                "-c",
                "user.name=t",
                "-c",
                "user.email=t@example.com",
                *args,
            ],
            check=True,
            capture_output=True,
        )

    git("init", "-q")
    write_tree(tmp_path, BASE)
    git("add", "-A")
    git("commit", "-q", "-m", "base")
    (tmp_path / "specs/model.cfg").write_text(
        CFG.replace("MaxEpoch = 2", "MaxEpoch = 1")
    )
    (tmp_path / "specs/model_bug_no_fence.cfg").unlink()
    git("add", "-A")
    git("commit", "-q", "-m", "head")
    source = fidelity_audit.GitDiff(tmp_path, "HEAD~1", "HEAD")
    assert source.changed() == ["specs/model.cfg", "specs/model_bug_no_fence.cfg"]
    assert source.read("head", "specs/model_bug_no_fence.cfg") is None
    found, scope, anchored = fidelity_audit.deterministic(source)
    assert [f["kind"] for f in found] == ["bounds_shrunk", "config_removed"]
    assert anchored == {"src/engine.go"}


def real_specs():
    directory = ROOT / SPECS
    return {
        f"{SPECS}/{path.name}": path.read_text(encoding="utf-8")
        for path in sorted(directory.iterdir())
        if path.name == "BUILD" or path.suffix in (".tla", ".cfg")
    }


def test_a_real_spec_package_parses():
    base = real_specs()
    targets = fidelity_audit.tlc_targets(base[f"{SPECS}/BUILD"])
    failing = {name for name, target in targets.items() if target["expect"] == "fail"}
    assert "semgrep_sync_bug_send_once_test" in failing and len(failing) >= 6
    assert (
        targets["semgrep_sync_bug_send_once_test"]["cfg"]
        == "semgrep_sync_bug_send_once.cfg"
    )
    config = fidelity_audit.parse_cfg(base[f"{SPECS}/semgrep_sync.cfg"])
    assert {"TypeOK", "AlertStaysOwed"} <= config["invariants"]
    assert config["constants"]["Bug"] == '"none"'
    operators = fidelity_audit.parse_operators(base[f"{SPECS}/semgrep_sync.tla"])
    assert config["invariants"] <= operators.keys()

    head = dict(base)
    head[f"{SPECS}/semgrep_sync.cfg"] = base[f"{SPECS}/semgrep_sync.cfg"].replace(
        "    NeverStuck\n", ""
    )
    head[f"{SPECS}/BUILD"] = re.sub(
        r'\n *\("send_once", "AlertStaysOwed"\),', "", base[f"{SPECS}/BUILD"]
    )
    assert head != base
    found, _, _ = fidelity_audit.deterministic(fidelity_audit.SnapshotDiff(base, head))
    assert kinds(found) == [
        (
            "tlc_test_removed",
            f"{SPECS}/BUILD",
            "tlc_test semgrep_sync_bug_send_once_test",
        ),
        (
            "invariant_removed",
            f"{SPECS}/semgrep_sync.cfg",
            "NeverStuck is no longer checked",
        ),
    ]
    assert (
        fidelity_audit.deterministic(fidelity_audit.SnapshotDiff(base, dict(base)))[0]
        == []
    )


def test_a_kept_target_that_checks_less_is_a_finding():
    weaker_cfg = BUILD.replace('cfg = "model.cfg"', 'cfg = "model_small.cfg"')
    (found,) = findings({"specs/BUILD": weaker_cfg})
    assert (found["kind"], found["detail"]) == (
        "tlc_test_changed",
        "tlc_test model_test",
    )
    assert (
        'cfg = "model.cfg"' in found["before"]
        and 'cfg = "model_small.cfg"' in found["after"]
    )

    other_invariant = BUILD.replace(
        '("late_send", "OneWriter")', '("late_send", "TypeOK")'
    )
    (found,) = findings({"specs/BUILD": other_invariant})
    assert (found["kind"], found["detail"]) == (
        "tlc_test_changed",
        "tlc_test model_bug_late_send_test",
    )
    assert (
        'invariant = "OneWriter"' in found["before"]
        and 'invariant = "TypeOK"' in found["after"]
    )

    manual = BUILD.replace(
        '    name = "model_test",', '    name = "model_test",\n    tags = ["manual"],'
    )
    (found,) = findings({"specs/BUILD": manual})
    assert found["kind"] == "tlc_test_changed" and 'tags = "manual"' in found["after"]


def test_constraint_added_to_a_config():
    constrained = CFG + "CONSTRAINT\n    SmallState\nACTION_CONSTRAINT NoRestart\n"
    assert kinds(findings({"specs/model.cfg": constrained})) == [
        ("constraint_added", "specs/model.cfg", "NoRestart is a new constraint"),
        ("constraint_added", "specs/model.cfg", "SmallState is a new constraint"),
    ]
    # Negative control: a constraint that base already had is no finding.
    base = {**BASE, "specs/model.cfg": constrained}
    report = fidelity_audit.audit(
        fidelity_audit.SnapshotDiff(base, dict(base)), offline()
    )
    assert report["deterministic"] == []


class Exploding(workers_ai.Client):
    def decide(self, state, questions):
        raise RuntimeError("boom")


def test_a_model_exception_keeps_the_deterministic_findings(
    tmp_path, capsys, monkeypatch
):
    expected, _, _ = fidelity_audit.deterministic(source_with_code_change())
    report = fidelity_audit.audit(source_with_code_change(), Exploding())
    assert report["deterministic"] == expected and len(expected) == 1
    (entry,) = report["triage"]
    assert (entry["label"], entry["reason"]) == ("unavailable", "error")
    assert report["model"] == "unavailable"

    def broken_triage(source, anchored, client):
        raise KeyError("boom")

    monkeypatch.setattr(fidelity_audit, "triage", broken_triage)
    monkeypatch.setattr(workers_ai, "from_args", lambda args: Exploding())
    write_tree(tmp_path / "base", BASE)
    write_tree(
        tmp_path / "weak",
        {**BASE, "specs/model.cfg": CFG.replace("    OneWriter\n", "")},
    )
    args = ["--base-dir", str(tmp_path / "base"), "--head-dir", str(tmp_path / "weak")]
    assert fidelity_audit.main(args) == 0
    printed = json.loads(capsys.readouterr().out)
    assert [f["kind"] for f in printed["deterministic"]] == ["invariant_removed"]
    assert (
        printed["triage"][0]["label"] == "unavailable"
        and printed["model"] == "unavailable"
    )
    # With --enforce the exit code follows the deterministic finding only.
    assert fidelity_audit.main(args + ["--enforce"]) == 1
    capsys.readouterr()
    same = ["--base-dir", str(tmp_path / "base"), "--head-dir", str(tmp_path / "base")]
    assert fidelity_audit.main(same + ["--enforce"]) == 0


# One package in both declaration forms: before and after #9361 moved the specs
# from tlc_test calls to tla_spec_tests.
DIRECT_FORM = """\
load("//bazel/tla:defs.bzl", "tlc_test")

_SPEC = "work_item_writer.tla"

tlc_test(
    name = "work_item_writer_test",
    cfg = "work_item_writer.cfg",
    spec = _SPEC,
)

tlc_test(
    name = "work_item_writer_edits_test",
    cfg = "work_item_writer_edits.cfg",
    spec = _SPEC,
)

# Non-vacuity: TLC must reach a reassigned turn after a takeover.
tlc_test(
    name = "work_item_writer_witness_test",
    cfg = "work_item_writer_witness.cfg",
    expect = "fail",
    invariant = "NoReassignedTurnAfterTakeover",
    spec = _SPEC,
)

# Each deliberately broken protocol must fail the invariant it targets.
[
    tlc_test(
        name = "work_item_writer_bug_%s_test" % bug,
        cfg = "work_item_writer_bug_%s.cfg" % bug,
        expect = "fail",
        invariant = invariant,
        spec = _SPEC,
    )
    for bug, invariant in [
        ("close_on_timeout", "ClosedMeansStopped"),
        ("expiry_without_scan", "ClosedMeansStopped"),
        ("no_cancel_fence", "OneActiveWriter"),
        ("rerender_retry", "RetransmitSameBytes"),
        ("late_send", "OneActiveWriter"),
    ]
]

# Scheduled bound. "manual" keeps it out of //...; name the target to run it.
tlc_test(
    name = "work_item_writer_large_test",
    size = "enormous",
    cfg = "work_item_writer_large.cfg",
    spec = _SPEC,
    stop_after = 1200,
    tags = ["manual"],
)
"""

MACRO_FORM = """\
load("//bazel/tla:lint.bzl", "tla_spec_tests")

tla_spec_tests(
    name = "work_item_writer_lint_test",
    manifest = "tla-manifest.toml",
    spec = "work_item_writer.tla",
    tests = [
        {
            "name": "work_item_writer_test",
            "cfg": "work_item_writer.cfg",
        },
        {
            "name": "work_item_writer_edits_test",
            "cfg": "work_item_writer_edits.cfg",
        },
        # Non-vacuity: TLC must reach a reassigned turn after a takeover.
        {
            "name": "work_item_writer_witness_test",
            "cfg": "work_item_writer_witness.cfg",
            "expect": "fail",
            "invariant": "NoReassignedTurnAfterTakeover",
            "witness": True,
        },
        # Scheduled bound. "manual" keeps it out of //...; name the target to
        # run it.
        {
            "name": "work_item_writer_large_test",
            "cfg": "work_item_writer_large.cfg",
            "size": "enormous",
            "stop_after": 1200,
            "tags": ["manual"],
        },
    ] + [
        # Each deliberately broken protocol must fail the invariant it targets.
        {
            "name": "work_item_writer_bug_%s_test" % bug,
            "cfg": "work_item_writer_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("close_on_timeout", "ClosedMeansStopped"),
            ("expiry_without_scan", "ClosedMeansStopped"),
            ("no_cancel_fence", "OneActiveWriter"),
            ("rerender_retry", "RetransmitSameBytes"),
            ("late_send", "OneActiveWriter"),
        ]
    ],
)
"""

MACRO_BUILD = """\
load("//bazel/tla:lint.bzl", "tla_spec_tests")

tla_spec_tests(
    name = "model_lint_test",
    spec = "model.tla",
    tests = [
        {
            "name": "model_test",
            "cfg": "model.cfg",
        },
    ] + [
        {
            "name": "model_bug_%s_test" % bug,
            "cfg": "model_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("late_send", "OneWriter"),
            ("no_fence", "OneWriter"),
        ]
    ],
)
"""


def test_a_move_between_declaration_forms_is_no_finding():
    old, new = (
        fidelity_audit.tlc_targets(DIRECT_FORM),
        fidelity_audit.tlc_targets(MACRO_FORM),
    )
    assert old == new and len(old) == 9
    assert new["work_item_writer_large_test"]["tags"] == "manual"
    for before, after in (
        (DIRECT_FORM, MACRO_FORM),
        (MACRO_FORM, DIRECT_FORM),
        (BUILD, MACRO_BUILD),
    ):
        base = {**BASE, "specs/BUILD": before}
        head = {**BASE, "specs/BUILD": after}
        report = fidelity_audit.audit(
            fidelity_audit.SnapshotDiff(base, head), offline()
        )
        assert report["deterministic"] == [] and report["scope"] == ["specs/BUILD"]


def test_each_build_finding_in_the_macro_form():
    def found(after):
        base = {**BASE, "specs/BUILD": MACRO_BUILD}
        head = {**BASE, "specs/BUILD": after}
        source = fidelity_audit.SnapshotDiff(base, head)
        return kinds(fidelity_audit.deterministic(source)[0])

    assert found(
        MACRO_BUILD.replace('            ("no_fence", "OneWriter"),\n', "")
    ) == [("tlc_test_removed", "specs/BUILD", "tlc_test model_bug_no_fence_test")]
    assert found(MACRO_BUILD.replace('            "expect": "fail",\n', "")) == [
        ("expect_fail_dropped", "specs/BUILD", "tlc_test model_bug_late_send_test"),
        ("expect_fail_dropped", "specs/BUILD", "tlc_test model_bug_no_fence_test"),
    ]
    manual = MACRO_BUILD.replace(
        '"cfg": "model.cfg",', '"cfg": "model.cfg",\n            "tags": ["manual"],'
    )
    assert found(manual) == [("tlc_test_changed", "specs/BUILD", "tlc_test model_test")]
    (changed,) = findings(
        {"specs/BUILD": BUILD.replace('cfg = "model.cfg"', 'cfg = "small.cfg"')}
    )
    assert (changed["before"], changed["after"]) == (
        'cfg = "model.cfg"',
        'cfg = "small.cfg"',
    )


UNREADABLE = {
    "tests_from_a_call": MACRO_BUILD.replace("tests = [", "tests = make_tests() + ["),
    "tests_from_a_name": MACRO_BUILD.replace("tests = [", "tests = TESTS + ["),
    "filtered_comprehension": MACRO_BUILD.replace(
        "        ]\n    ],", "        ] if bug\n    ],"
    ),
    "not_python": MACRO_BUILD + "def f(:\n",
    "over_16_kib": MACRO_BUILD + "# pad\n" * 4000,
    "huge_expansion": MACRO_BUILD.replace(
        "for bug, invariant in [",
        "for a in [1] * 9 for bug, invariant in [",
    ).replace("[1] * 9", "[" + "1, " * 3000 + "]"),
    "nested_expansion": 'X = ["x", "x", "x", "x", "x", "x", "x", "x", "x", "x"]\n'
    + MACRO_BUILD.replace(
        "for bug, invariant in [",
        "for a in X for b in X for c in X for d in X for bug, invariant in [",
    ),
    "string_doubling": "".join(f"S{i + 1} = S{i} + S{i}\n" for i in range(40)).replace(
        "S0 + S0", '"xxxxxxxx" + "xxxxxxxx"'
    )
    + MACRO_BUILD,
}


@pytest.mark.parametrize("name", sorted(UNREADABLE))
def test_an_unreadable_build_file_is_a_finding(name):
    assert fidelity_audit.tlc_targets(UNREADABLE[name]) is None
    assert kinds(findings({"specs/BUILD": UNREADABLE[name]})) == [
        ("build_unreadable", "specs/BUILD", "the head BUILD file cannot be read")
    ]
    # Unreadable on both sides is still a finding, never a clean package.
    base = {**BASE, "specs/BUILD": UNREADABLE[name]}
    head = {**base, "specs/BUILD": UNREADABLE[name] + "# edit\n"}
    found, _, _ = fidelity_audit.deterministic(fidelity_audit.SnapshotDiff(base, head))
    assert [f["kind"] for f in found] == ["build_unreadable", "build_unreadable"]


def test_negative_control_the_readable_macro_form_has_its_targets():
    assert sorted(fidelity_audit.tlc_targets(MACRO_BUILD)) == [
        "model_bug_late_send_test",
        "model_bug_no_fence_test",
        "model_test",
    ]
    assert fidelity_audit.tlc_targets(MACRO_BUILD)["model_test"]["spec"] == "model.tla"


@pytest.mark.parametrize("missing", ["base", "head"])
def test_a_missing_tree_is_a_tool_error(tmp_path, capsys, missing):
    for side in {"base", "head"} - {missing}:
        write_tree(tmp_path / side, BASE)
    sides = ["--base-dir", str(tmp_path / "base"), "--head-dir", str(tmp_path / "head")]
    assert fidelity_audit.main([*sides, "--offline", "--enforce"]) == 2
    assert capsys.readouterr().out == ""


def test_an_unreadable_file_is_a_tool_error(tmp_path, capsys):
    for side in ("base", "head"):
        write_tree(tmp_path / side, BASE)
    (tmp_path / "head/gone").symlink_to(tmp_path / "absent")
    sides = ["--base-dir", str(tmp_path / "base"), "--head-dir", str(tmp_path / "head")]
    # Exit 1 means a finding, so an unreadable tree needs another code.
    assert fidelity_audit.main([*sides, "--offline", "--enforce"]) == 2
    assert capsys.readouterr().out == ""


def test_a_null_drift_report_is_a_finding(tmp_path, capsys):
    write_tree(tmp_path / "base", BASE)
    (tmp_path / "drift.json").write_text("null")
    code = fidelity_audit.main(
        ["--base-dir", str(tmp_path / "base"), "--head-dir", str(tmp_path / "base")]
        + ["--drift-json", str(tmp_path / "drift.json"), "--offline", "--enforce"]
    )
    (found,) = json.loads(capsys.readouterr().out)["deterministic"]
    assert code == 1 and found["kind"] == "drift_input_invalid"


def test_each_change_of_the_drift_tool_is_a_manifest_drift():
    (spec,) = DRIFT["specs"]
    gone = dict.fromkeys(("name", "file", "symbol", "callee"), "")
    changes = ("body", "callee", "missing", "anchor-removed")
    anchors = [spec["anchors"][0] | {"change": change} for change in changes]
    found = findings(
        {},
        drift=DRIFT
        | {
            "specs": [
                spec | {"anchors": anchors},
                spec | {"anchors": [gone | {"change": "manifest-removed"}]},
            ]
        },
    )
    assert [f["kind"] for f in found] == ["manifest_drift"] * 5
    # The report is in path order.
    assert [f["file"] for f in found] == [spec["manifest"]] + ["src/engine.go"] * 4
    assert found[0]["detail"] == f"{spec['spec']}: manifest-removed"


@pytest.fixture
def checkout(tmp_path):
    """A git checkout of BASE on `main`, its git command, and a branch maker."""
    if shutil.which("git") is None:
        pytest.skip("git is not installed")

    def git(*args):
        identity = ("-c", "user.name=t", "-c", "user.email=t@example.com")
        command = ["git", "-C", str(tmp_path), *identity, *args]
        subprocess.run(command, check=True, capture_output=True)

    def commit(branch, changes):
        """Commit `changes` on `main`, or on a new branch of it. None deletes."""
        git("checkout", "-q", "main")
        if branch != "main":
            git("checkout", "-q", "-b", branch)
        for path in [path for path, text in changes.items() if text is None]:
            (tmp_path / path).unlink()
        write_tree(tmp_path, {p: t for p, t in changes.items() if t is not None})
        git("add", "-A")
        git("commit", "-q", "-m", branch)

    git("init", "-q", "-b", "main")
    git("commit", "-q", "--allow-empty", "-m", "root")
    commit("main", BASE)
    return tmp_path, git, commit


def run_git(root, base, head, capsys, *flags):
    revisions = ["--base", base, "--head", head, "--offline", "--enforce"]
    code = fidelity_audit.main(["--repo-root", str(root), *revisions, *flags])
    out, err = capsys.readouterr()
    return code, kinds(json.loads(out)["deterministic"]) if out else err


REMOVED = (
    "invariant_removed",
    "specs/model.cfg",
    "OneWriter is no longer checked",
)
NO_ONE_WRITER = {"specs/model.cfg": CFG.replace("    OneWriter\n", "")}


def test_only_the_change_of_the_branch_counts(checkout, capsys):
    root, _, commit = checkout
    late = TLA.replace("Next ==", "Late == epoch < 9\n\nNext ==")
    commit("main", {"specs/model.tla": late})
    commit("docs", {"docs/x.md": "x\n"})
    commit("weak", {"specs/model.tla": late.replace("epoch < 9", "TRUE")})
    # `main` gets a check of `Late` after both branches started.
    commit("main", {"specs/model.cfg": CFG + "    Late\n"})
    assert run_git(root, "main", "docs", capsys) == (0, [])
    assert run_git(root, "main", "weak", capsys) == (
        1,
        [("invariant_changed", "specs/model.tla", "Late: invariant, changed")],
    )


def test_a_directory_of_the_checkout_gives_the_same_findings(checkout, capsys):
    root, git, commit = checkout
    commit("weak", NO_ONE_WRITER)
    git("config", "diff.relative", "true")
    for directory in (root, root / "src"):
        assert run_git(directory, "main", "weak", capsys) == (1, [REMOVED])


def test_a_renamed_config_is_a_finding(checkout, capsys):
    root, _, commit = checkout
    commit("moved", {"specs/model.cfg": None, "specs/other.cfg": CFG})
    removed = ("config_removed", "specs/model.cfg", "TLC config deleted")
    assert run_git(root, "main", "moved", capsys) == (1, [removed])


def test_a_git_error_has_exit_2_and_names_its_cause(checkout, capsys):
    root, _, commit = checkout
    commit("weak", NO_ONE_WRITER)
    commit("main", {"specs/model.cfg": CFG.replace("OneWriter", "TwoWriters")})
    code, error = run_git(root, "main", "weak", capsys)
    assert code == 2 and "Merge conflict in specs/model.cfg" in error
    code, error = run_git(root, "main", "absent", capsys)
    assert code == 2 and "absent - not something we can merge" in error
    code, error = run_git(root, "main", "main", capsys, "--timeout", "0")
    assert code == 2 and "timeout" in error


def test_a_weaker_invariant_of_a_shared_module_is_a_finding():
    # The config of a spec in another directory checks `OneHolder`.
    lock = "---- MODULE Lock ----\nOneHolder == holders < 2\nUnused == 1\n====\n"
    lease = "---- MODULE lease ----\nEXTENDS Lock\nFenced == epoch = 1\n====\n"
    config = "SPECIFICATION Spec\nINVARIANTS OneHolder Fenced\n"
    base = {"packs/Lock.tla": lock, "svc/lease.tla": lease, "svc/lease.cfg": config}
    head = {
        "packs/Lock.tla": lock.replace("holders < 2", "TRUE").replace("== 1", "== 2"),
        "svc/lease.tla": lease.replace("epoch = 1", "TRUE"),
        "svc/lease.cfg": "SPECIFICATION Spec\n",
    }
    report = fidelity_audit.audit(fidelity_audit.SnapshotDiff(base, head), offline())
    assert kinds(report["deterministic"]) == [
        ("invariant_changed", "packs/Lock.tla", "OneHolder: invariant, changed"),
        ("invariant_removed", "svc/lease.cfg", "Fenced is no longer checked"),
        ("invariant_removed", "svc/lease.cfg", "OneHolder is no longer checked"),
        ("invariant_changed", "svc/lease.tla", "Fenced: invariant, changed"),
    ]


def test_a_property_and_an_invariant_of_a_target_are_checked_names():
    module = (
        "---- MODULE m ----\nLive == <>done\nBug == epoch = 1\nOther == n = 1\n====\n"
    )
    target = (
        'tlc_test(name = "bug", cfg = "m.cfg", invariant = "Bug", spec = "m.tla")\n'
    )
    base = {
        "svc/m.tla": module,
        "svc/m.cfg": "SPECIFICATION Spec\nPROPERTIES Live\n",
        "svc/BUILD": target,
    }
    head = base | {"svc/m.tla": module.replace("<>done", "TRUE").replace("= 1", "= 2")}
    report = fidelity_audit.audit(fidelity_audit.SnapshotDiff(base, head), offline())
    assert kinds(report["deterministic"]) == [
        ("invariant_changed", "svc/m.tla", "Bug: invariant, changed"),
        ("invariant_changed", "svc/m.tla", "Live: invariant, changed"),
    ]
