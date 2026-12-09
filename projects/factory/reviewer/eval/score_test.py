# gazelle:ignore score,score.check_cases
import json
import shutil
import subprocess
import sys
from pathlib import Path


def test_unrelated_block_does_not_earn_check_credit(tmp_path):
    directory = Path(__file__).parent
    shutil.copy(directory / "score.py", tmp_path)
    cases = [
        {"head": "escape", "base": "base", "split": "scored", "answer": "defect"},
        {"head": "control", "base": "base", "split": "scored", "answer": None},
    ]
    (tmp_path / "cases.json").write_text(json.dumps(cases))
    results = {
        case["head"]: {
            "base": case["base"],
            "findings": [{"id": "matching"}, {"id": "unrelated"}],
            "matched_id": "matching" if case["answer"] else None,
            "blocking_ids": ["unrelated"],
            "conclusion": "failure",
        }
        for case in cases
        if case["split"] == "scored"
    }
    path = tmp_path / "results.json"
    path.write_text(json.dumps(results))
    output = subprocess.check_output(
        [sys.executable, tmp_path / "score.py", path], text=True
    )
    assert "Agent finding recall: 100.0%" in output
    assert "Check conclusion recall: 0.0%" in output
    assert "Control false-block rate: 100.0% (1/1)" in output


def test_existing_evidence_stops_before_replay(tmp_path):
    output = tmp_path / "results.json"
    output.write_text("prior evidence")
    result = subprocess.run(
        [sys.executable, Path(__file__).with_name("score.py"), "--reviewer", "absent"],
        cwd=tmp_path,
        capture_output=True,
        text=True,
    )
    assert result.returncode == 2
    assert "evidence destination already exists" in result.stderr
    assert output.read_text() == "prior evidence"


def test_escape_cases_need_an_answer_and_one_case_each(tmp_path):
    sys.path.insert(0, str(Path(__file__).parent))
    from score import check_cases

    case = {"head": "h", "base": "b", "split": "scored", "answer": "defect"}
    assert check_cases([dict(case, escape="1-home-2")]) is None
    assert "second case" in check_cases(
        [dict(case, escape="1-home-2"), dict(case, head="h2", escape="1-home-2")]
    )
    assert "no answer" in check_cases([dict(case, escape="1-home-2", answer=None)])
    assert "blocking finding" in check_cases(
        [dict(case, escape="1-home-2", split="caught")]
    )
    assert (
        check_cases([dict(case, escape="1-home-2", split="caught", caught_by="x")])
        is None
    )
    # A duplicate escape stops score.py before any replay.
    shutil.copy(Path(__file__).parent / "score.py", tmp_path)
    (tmp_path / "cases.json").write_text(
        json.dumps([dict(case, escape="1-home-2"), dict(case, escape="1-home-2")])
    )
    result = subprocess.run(
        [sys.executable, tmp_path / "score.py", "--reviewer", "absent"],
        cwd=tmp_path,
        capture_output=True,
        text=True,
    )
    assert result.returncode == 2
    assert "second case for escape 1-home-2" in result.stderr


def test_committed_cases_pass_the_check():
    sys.path.insert(0, str(Path(__file__).parent))
    from score import check_cases

    cases = json.loads((Path(__file__).parent / "cases.json").read_text())
    assert check_cases(cases) is None


def test_saved_replay_distinguishes_warnings_image_from_garage(
    tmp_path, monkeypatch, capsys
):
    sys.path.insert(0, str(Path(__file__).parent))
    import score

    cases = json.loads(Path(score.__file__).with_name("cases.json").read_text())
    cases = [case for case in cases if case["pr"] == 8973]
    assert {case["escape"] for case in cases} == {"8973-home-1089", "8973-home-1518"}
    assert len({case["head"] for case in cases}) == 1
    (tmp_path / "cases.json").write_text(json.dumps(cases))
    monkeypatch.setattr(score, "__file__", str(tmp_path / "score.py"))

    def replay(_, case):
        return {
            "base": case["base"],
            "conclusion": "failure",
            "findings": [{"id": "mtime"}],
            "blocking_ids": ["mtime"],
            "matched_id": "mtime" if case["escape"] == "8973-home-1518" else None,
        }

    results = str(tmp_path / "results.json")
    monkeypatch.setattr(score, "replay", replay)
    monkeypatch.setattr(
        sys, "argv", ["score.py", "--reviewer", "fixture", "--output", results]
    )
    score.main()
    live = capsys.readouterr().out
    assert "Agent finding recall: 50.0% (1/2)" in live
    assert "Check conclusion recall: 50.0% (1/2)" in live
    monkeypatch.setattr(sys, "argv", ["score.py", results])
    score.main()
    assert capsys.readouterr().out == live


def test_legacy_head_row_requires_unique_escape_head(tmp_path):
    directory = Path(__file__).parent
    shutil.copy(directory / "score.py", tmp_path)
    manifest = tmp_path / "cases.json"
    case = {
        "base": "b",
        "head": "h",
        "split": "scored",
        "answer": "first",
        "escape": "first",
    }
    manifest.write_text(json.dumps([case]))
    evidence = tmp_path / "results.json"
    evidence.write_text(
        json.dumps(
            {
                "h": {
                    "base": "b",
                    "conclusion": "success",
                    "findings": [],
                    "blocking_ids": [],
                    "matched_id": None,
                }
            }
        )
    )
    command = [sys.executable, tmp_path / "score.py", evidence]
    assert "Agent finding recall: 0.0% (0/1)" in subprocess.check_output(
        command, text=True
    )
    manifest.write_text(
        json.dumps([case, dict(case, escape="second", answer="second")])
    )
    result = subprocess.run(command, capture_output=True, text=True)
    assert result.returncode == 2
    assert "missing case-specific replay for h/first" in result.stderr
