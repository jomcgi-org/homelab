import re
from pathlib import Path

import pytest
import yaml

from preflight import invariants

# The repository root: the checkout, or the runfiles tree under Bazel.
ROOT = Path(__file__).absolute().parents[3]


def test_parser_matches_pyyaml_on_the_real_files():
    paths = invariants.find_files(ROOT, "INVARIANTS.yaml")
    assert "projects/factory/INVARIANTS.yaml" in paths
    assert invariants.TEMPLATE in paths and "INVARIANTS.yaml" in paths
    # Bazel supplies 13 of the 15 catalogues of 2026-12-03. The authentik and
    # otel-collector chart catalogues are left out: an export there would
    # change a chart directory. A local pytest run reads all 15.
    assert len(paths) >= 13
    rows = 0
    for path in paths:
        text = (ROOT / path).read_text(encoding="utf-8")
        expected = yaml.safe_load(text)["invariants"]
        parsed = invariants.parse(text, path)
        assert [
            {
                "id": row.id,
                "statement": row.statement,
                "mechanism": list(row.mechanism),
                "state": row.state,
                **({"test": row.test} if row.test is not None else {}),
            }
            for row in parsed
        ] == expected, path
        rows += len(parsed)
    assert rows > 20


@pytest.mark.parametrize(
    ("ident", "name"),
    [
        ("HOME-1441-1", "OneActiveWriter"),
        ("HOME-1441-2", "SendJournaled"),
        ("HOME-1441-3", "RetransmitSameBytes"),
        ("HOME-1441-4", "ClosedMeansStopped"),
    ],
)
def test_writer_catalogue_link(ident, name):
    factory = ROOT / "projects/factory"
    catalogue = (factory / "INVARIANTS.yaml").read_text()
    rows = {row.id: row for row in invariants.parse(catalogue)}
    row = rows[ident]
    assert row.state == "live"
    assert row.test == "//projects/factory/connector/specs:work_item_writer_test"

    readme = (factory / "connector/specs/README.md").read_text()
    link = re.search(
        rf"^\| \[`{name}`\]\(\.\./\.\./INVARIANTS\.yaml#L([1-9][0-9]*)\) \| (.+?) \|$",
        readme,
        re.MULTILINE,
    )
    assert link, name
    lines = catalogue.splitlines()
    row_line = int(link[1]) - 1
    assert lines[row_line].strip() == f"- id: {ident}"
    # The replay proof is a YAML comment, so inspect the linked row's source.
    row_source = "\n".join(lines[row_line + 1 :]).partition("\n- id:")[0]
    assert "//projects/factory/connector/dispatch:dispatch_test" in row_source
    assert "TestWriterModelReplay" in row_source
    assert link[2] == row.statement


def test_fact_1_row_is_read():
    text = (ROOT / "projects/factory/INVARIANTS.yaml").read_text(encoding="utf-8")
    fact = {row.id: row for row in invariants.parse(text)}["FACT-1"]
    assert fact.mechanism == ("projects/factory/chart/templates/_binding.tpl",)
    assert fact.state in invariants.STATES


VALID = """\
# comment
invariants:
  - id: A-1
    statement: 'A quoted: statement with ''quotes''.'
    mechanism:
      - a/b.go
      - c/d.py
    test: //a:b_test
    state: live
  - id: A-2
    statement: A plain statement that
      continues on the next line.
    mechanism: []
    state: designed
"""


def test_quoted_folded_and_empty_values():
    first, second = invariants.parse(VALID)
    assert first.statement == "A quoted: statement with 'quotes'."
    assert first.mechanism == ("a/b.go", "c/d.py") and first.test == "//a:b_test"
    assert second.statement == "A plain statement that continues on the next line."
    assert second.mechanism == () and second.test is None
    assert yaml.safe_load(VALID)["invariants"][1]["statement"] == second.statement
    assert invariants.parse("invariants: []\n") == []


@pytest.mark.parametrize(
    "broken",
    [
        "rules:\n- id: A-1\n",
        VALID.replace("state: live", "state: proven"),
        VALID.replace("    test: //a:b_test\n", "    owner: joe\n"),
        VALID.replace("    state: designed\n", ""),
        VALID.replace("id: A-2", "id: A-1"),
        VALID.replace("mechanism: []", "mechanism: {a: b}"),
        VALID.replace("statement: A plain", "statement: &anchor A plain"),
        VALID.replace("statement: A plain", "statement: |\n      A plain"),
        VALID.replace("    test:", "\ttest:"),
        VALID.replace("  - id: A-2", "- id: A-2"),
        VALID + "other: 1\n",
    ],
)
def test_strict_parser_refuses_other_shapes(broken):
    with pytest.raises(invariants.ParseError):
        invariants.parse(broken)


def test_live_mechanisms_and_nearest(tmp_path):
    (tmp_path / "svc/sub").mkdir(parents=True)
    (tmp_path / "docs/templates").mkdir(parents=True)
    (tmp_path / "docs/templates/INVARIANTS.yaml").write_text(VALID)
    (tmp_path / "svc/INVARIANTS.yaml").write_text(
        VALID.replace("state: designed", "state: retired")
    )
    assert invariants.live_mechanisms(tmp_path) == {
        "a/b.go": "invariant:A-1",
        "c/d.py": "invariant:A-1",
    }
    assert (
        invariants.nearest(tmp_path, Path("svc/sub"), "INVARIANTS.yaml")
        == "svc/INVARIANTS.yaml"
    )
    assert invariants.nearest(tmp_path, Path("docs"), "INVARIANTS.yaml") is None
