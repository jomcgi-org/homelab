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
    # Bazel supplies the 12 catalogues that `data` names. A local pytest run
    # reads each catalogue of the checkout. The authentik and otel-collector
    # catalogues are not in `data`, because an export there would change a
    # chart directory.
    assert len(paths) >= 12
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


def test_fact_1_row_is_read():
    text = (ROOT / "projects/factory/INVARIANTS.yaml").read_text(encoding="utf-8")
    fact = {row.id: row for row in invariants.parse(text)}["FACT-1"]
    assert fact.mechanism == ("projects/factory/chart/templates/v2-workers.yaml",)
    assert fact.state in invariants.STATES


@pytest.mark.parametrize(
    "name",
    ["svc/a.go", "./svc/a.go", "svc/../svc//a.go", "svc/link.go", "{root}/svc/a.go"],
)
def test_each_name_of_a_file_gives_one_path(tmp_path, name):
    (tmp_path / "real/svc").mkdir(parents=True)
    (tmp_path / "real/svc/link.go").symlink_to("a.go")
    root = tmp_path / "root"
    root.symlink_to("real")
    for checkout in (root, root.resolve()):
        assert invariants.repo_path(checkout, name.format(root=root)) == "svc/a.go"


@pytest.mark.parametrize("path", ["..", "../a.go", "/a.go", "/repository/a.go"])
def test_a_path_outside_the_repository_is_an_error(path):
    with pytest.raises(ValueError, match="outside the repository"):
        invariants.repo_path(Path("/repo"), path)


def test_a_name_can_start_with_two_dots():
    assert invariants.repo_path(Path("/repo"), "..a/b.go") == "..a/b.go"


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
