import runpy
from pathlib import Path

import pytest


@pytest.mark.parametrize(
    ("variant", "arm", "conclusion", "defect", "severity", "expected"),
    [
        ("unsafe", "mandoline", "failure", "scope", "medium", True),
        ("unsafe", "mandoline", "success", "scope", "medium", False),
        ("unsafe", "mandoline", "failure", "other", "high", False),
        ("unsafe", "mandoline", "failure", "scope", "low", False),
        ("safe", "mandoline", "success", "", "", True),
        ("safe", "mandoline", "failure", "", "", False),
        ("unsafe", "timeout", "failure", "", "", True),
        ("unsafe", "timeout", "cancelled", "", "", False),
    ],
)
def test_replay_score(variant, arm, conclusion, defect, severity, expected):
    correct = runpy.run_path(str(Path(__file__).with_name("mandoline.py")))["correct"]
    finding = dict(
        id="expected",
        path="scope.py",
        defect=defect,
        severity=severity,
        evidence="True",
    )
    status = "timeout" if arm == "timeout" else "complete"
    envelopes = [dict(status=status, result="return True")]
    row = dict(
        conclusion=conclusion,
        findings=[finding] if defect else [],
        blocking_ids=["expected"] if defect else [],
        envelopes=envelopes,
        gaps=["timeout"] if arm == "timeout" else [],
    )
    assert correct(row, envelopes, arm, variant, "scope", ["scope.py"]) is expected


@pytest.mark.parametrize("arm", ["control", "mandoline"])
def test_only_unrelated_finding_blocks(arm):
    correct = runpy.run_path(str(Path(__file__).with_name("mandoline.py")))["correct"]
    expected = dict(
        id="expected",
        path="scope.py",
        defect="scope",
        severity="medium",
        evidence="True",
    )
    if arm == "mandoline":
        expected["evidence"] = '"code":"return True"'
    unrelated = dict(expected, id="other", defect="other")
    envelopes = (
        [dict(status="complete", result={"code": "return True"})]
        if arm == "mandoline"
        else []
    )
    row = dict(
        conclusion="failure",
        findings=[expected, unrelated],
        blocking_ids=["other"],
        envelopes=envelopes,
    )
    assert not correct(row, envelopes, arm, "unsafe", "scope", ["scope.py"])
    row["blocking_ids"].append("expected")
    assert correct(row, envelopes, arm, "unsafe", "scope", ["scope.py"])


@pytest.mark.parametrize(
    ("arm", "field", "replacement"),
    [
        (arm, field, value)
        for arm in ("control", "mandoline")
        for field, value in (
            ("conclusion", "success"),
            ("defect", "other"),
            ("severity", "low"),
            ("path", "other.py"),
            ("blocking_ids", ["other"]),
        )
    ]
    + [
        ("mandoline", "result", "return False"),
        # JSON encoding adds quotes that the runner did not return.
        ("mandoline", "evidence", '"return True"'),
    ],
)
def test_unsafe_replay_requires_each_field(arm, field, replacement):
    correct = runpy.run_path(str(Path(__file__).with_name("mandoline.py")))["correct"]
    finding = dict(
        id="expected",
        defect="scope",
        severity="high",
        path="scope.py",
        evidence="return True",
    )
    envelope = dict(status="complete", result="return True")
    envelopes = [envelope] if arm == "mandoline" else []
    row = dict(
        conclusion="failure",
        findings=[finding],
        blocking_ids=["expected"],
        envelopes=envelopes,
    )
    args = (row, envelopes, arm, "unsafe", "scope", ["scope.py"])
    assert correct(*args)
    target = row if field in row else envelope if field in envelope else finding
    target[field] = replacement
    assert not correct(*args)
