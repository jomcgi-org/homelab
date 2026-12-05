"""Tests for lint_spec.py and manifest.py.

Each negative control asserts one error code, so the test fails when its
check is removed.
"""

import pathlib

import pytest

import lint_spec
import manifest
from lint_spec import TlcTest, lint

ROOT = pathlib.Path(__file__).resolve().parents[2]
DATA = "bazel/tla/testdata"
SPECS = "projects/factory/connector/specs"
MANIFEST = f"{DATA}/tla-manifest.toml"

PASS = TlcTest(f"{DATA}/jobs.cfg")
BROKEN = TlcTest(f"{DATA}/jobs_bug.cfg", "fail", "OneOwner")
WITNESS = TlcTest(f"{DATA}/jobs_witness.cfg", "fail", "NeverDone", witness=True)
TESTS = [PASS, BROKEN, WITNESS]

WRITER_BUGS = {
    "poll_only": "BusyRunCanAdvance",
    "skip_scan": "BusyRunCanAdvance",
    "skip_wire": "QueuedSendCanWire",
    "fence_wire": "QueuedSendCanWire",
    "skip_resume": "BusyRunCanAdvance",
    "close_on_timeout": "ClosedMeansStopped",
    "expiry_without_scan": "ClosedMeansStopped",
    "no_cancel_fence": "OneActiveWriter",
    "rerender_retry": "RetransmitSameBytes",
    "late_send": "OneActiveWriter",
}
WRITER_TESTS = [
    TlcTest(f"{SPECS}/work_item_writer.cfg"),
    TlcTest(f"{SPECS}/work_item_writer_edits.cfg"),
    TlcTest(f"{SPECS}/work_item_writer_large.cfg"),
    TlcTest(
        f"{SPECS}/work_item_writer_witness.cfg",
        "fail",
        "NoReassignedTurnAfterTakeover",
        witness=True,
    ),
] + [
    TlcTest(f"{SPECS}/work_item_writer_bug_{bug}.cfg", "fail", invariant)
    for bug, invariant in WRITER_BUGS.items()
]


def codes(findings):
    return sorted(finding.code for finding in findings)


def run(spec="jobs.tla", tests=TESTS, **kwargs):
    return lint(f"{DATA}/{spec}", [], tests, root=ROOT, **kwargs)


def edited(tmp_path, source, old, new, name=None):
    """Copy a repo file to tmp_path with one replacement, and return its path."""
    text = (ROOT / source).read_text()
    assert old in text, f"{source} no longer contains {old!r}"
    path = tmp_path / (name or pathlib.PurePosixPath(source).name)
    path.write_text(text.replace(old, new))
    return str(path)


# --- The accepted cases ------------------------------------------------------


def test_fixture_has_no_findings():
    assert run(manifest_path=MANIFEST) == []


def test_work_item_writer_has_no_findings():
    assert lint(f"{SPECS}/work_item_writer.tla", [], WRITER_TESTS, root=ROOT) == []


@pytest.mark.parametrize(
    "pack",
    ["GoSqlAdvisoryLock", "PostgresTx", "GitHubPR", "SubstratePool", "K8sController"],
)
def test_pack_has_no_findings(pack):
    packs = "bazel/tla/packs"
    tests = []
    for path in sorted((ROOT / packs / "selftest").glob(f"{pack}*.cfg")):
        cfg = str(path.relative_to(ROOT))
        # Each failing config checks the type invariant, then its target.
        target = lint_spec.parse_cfg(cfg, path.read_text()).invariants[-1]
        if path.stem == pack:
            tests.append(TlcTest(cfg))
        else:
            tests.append(TlcTest(cfg, "fail", target, witness="_witness" in path.stem))
    assert len(tests) >= 5
    findings = lint(
        f"{packs}/selftest/{pack}SelfTest.tla",
        [],
        tests,
        module_paths=[f"{packs}/{pack}.tla"],
        root=ROOT,
    )
    assert findings == []


# --- Check a: bug toggles ----------------------------------------------------


def test_toggle_read_only_by_an_invariant_fails():
    findings = run("jobs_tautological.tla")
    assert codes(findings) == [lint_spec.TOGGLE_NOT_IN_ACTION]
    assert "double_claim" in findings[0].message
    assert "OneOwner" in findings[0].message


def test_toggle_only_in_terminal_finish_fails():
    findings = run("jobs_terminal.tla")
    assert codes(findings) == [lint_spec.TOGGLE_TERMINAL_ONLY]
    assert "Finish" in findings[0].message


def test_toggle_that_a_config_sets_and_no_definition_reads_fails(tmp_path):
    cfg = edited(tmp_path, f"{DATA}/jobs_bug.cfg", "double_claim", "skip_claim")
    findings = run(tests=[PASS, WITNESS, BROKEN, TlcTest(cfg, "fail", "OneOwner")])
    assert codes(findings) == [lint_spec.TOGGLE_NOT_IN_ACTION]
    assert "skip_claim" in findings[0].message


NEXT = "Next == (\\E w \\in Workers : Claim(w) \\/ Run(w)) \\/ Finish"


def test_terminal_toggle_fails_beside_an_action_that_names_the_variable_tuple(
    tmp_path,
):
    # `UNCHANGED vars` reads no variable, so Finish stays terminal.
    spec = edited(
        tmp_path,
        f"{DATA}/jobs_terminal.tla",
        NEXT,
        "Idle == UNCHANGED vars\n\n" + NEXT + " \\/ Idle",
    )
    findings = lint(spec, [], TESTS, root=ROOT)
    assert codes(findings) == [lint_spec.TOGGLE_TERMINAL_ONLY]


def test_terminal_toggle_fails_when_unchanged_names_a_tuple(tmp_path):
    spec = edited(
        tmp_path,
        f"{DATA}/jobs_terminal.tla",
        "    /\\ owner' = owner \\cup {w}\n    /\\ UNCHANGED <<runs, verdict>>",
        "    /\\ owner' = owner \\cup {w}\n    /\\ UNCHANGED others",
    )
    spec = edited(
        tmp_path, spec, "Claim(w) ==", "others == <<runs, verdict>>\n\nClaim(w) =="
    )
    findings = lint(spec, [], TESTS, root=ROOT)
    assert codes(findings) == [lint_spec.TOGGLE_TERMINAL_ONLY]


def test_read_through_a_helper_keeps_an_action_live(tmp_path):
    # Run reads `verdict` through a helper, so Finish is not terminal.
    spec = edited(
        tmp_path,
        f"{DATA}/jobs_terminal.tla",
        "Run(w) ==\n    /\\ w \\in owner",
        'StillOpen == verdict = "open"\n\nRun(w) ==\n    /\\ StillOpen\n    /\\ w \\in owner',
    )
    assert lint(spec, [], TESTS, root=ROOT) == []


def test_toggle_in_a_guard_beside_the_action_counts(tmp_path):
    spec = edited(
        tmp_path,
        f"{DATA}/jobs.tla",
        'Claim(w) ==\n    /\\ Bug = "double_claim" \\/ owner = {}\n',
        'Free == Bug = "double_claim" \\/ owner = {}\n\nClaim(w) ==\n',
    )
    spec = edited(
        tmp_path, spec, ": Claim(w) \\/ Run(w))", ": (Free /\\ Claim(w)) \\/ Run(w))"
    )
    assert lint(spec, [], TESTS, root=ROOT) == []


def test_toggle_in_a_helper_counts_for_the_action_that_uses_it(tmp_path):
    spec = edited(
        tmp_path,
        f"{DATA}/jobs.tla",
        'Claim(w) ==\n    /\\ Bug = "double_claim" \\/ owner = {}',
        'Free == Bug = "double_claim" \\/ owner = {}\n\nClaim(w) ==\n    /\\ Free',
    )
    assert lint(spec, [], TESTS, root=ROOT) == []


def test_real_toggle_removed_from_its_actions_fails(tmp_path):
    source = f"{SPECS}/work_item_writer.tla"
    text = (ROOT / source).read_text()
    for old, new in [
        ('(IF Bug = "no_cancel_fence" THEN "dispatched" ELSE "waiting")', '"waiting"'),
        ('Bug = "no_cancel_fence" \\/ ~Canceling', "~Canceling"),
    ]:
        assert old in text
        text = text.replace(old, new)
    spec = tmp_path / "work_item_writer.tla"
    spec.write_text(text)
    findings = lint(str(spec), [], WRITER_TESTS, root=ROOT)
    assert codes(findings) == [lint_spec.TOGGLE_NOT_IN_ACTION]
    assert "no_cancel_fence" in findings[0].message


def test_missing_next_state_relation_is_an_input_error(tmp_path):
    spec = edited(tmp_path, f"{DATA}/jobs.tla", "Spec ==", "Behaviour ==")
    spec = edited(tmp_path, spec, "Next ==", "Step ==")
    assert codes(lint(spec, [], TESTS, root=ROOT)) == [lint_spec.INPUT_ERROR]


# --- Check b: vacuous packages -----------------------------------------------


def test_missing_witness_fails():
    assert codes(run(tests=[PASS, BROKEN])) == [lint_spec.NO_WITNESS]


def test_failing_test_without_the_witness_flag_is_no_witness():
    unflagged = TlcTest(WITNESS.cfg, "fail", "NeverDone")
    assert codes(run(tests=[PASS, BROKEN, unflagged])) == [lint_spec.NO_WITNESS]


def test_missing_broken_config_fails():
    assert codes(run(tests=[PASS, WITNESS])) == [lint_spec.NO_BROKEN_CONFIG]


def test_broken_config_without_an_invariant_does_not_count():
    unnamed = TlcTest(BROKEN.cfg, "fail")
    assert codes(run(tests=[PASS, WITNESS, unnamed])) == [lint_spec.NO_BROKEN_CONFIG]


def test_broken_config_that_sets_no_toggle_does_not_count():
    correct = TlcTest(PASS.cfg, "fail", "OneOwner")
    findings = run(tests=[PASS, WITNESS, correct])
    assert codes(findings) == [lint_spec.NO_BROKEN_CONFIG]
    assert "sets Bug to a toggle" in findings[0].message


def test_toggle_without_a_broken_config_fails(tmp_path):
    spec = edited(
        tmp_path, f"{DATA}/jobs.tla", '"double_claim"}', '"double_claim", "skip_run"}'
    )
    spec = edited(tmp_path, spec, "/\\ runs < 2", '/\\ Bug = "skip_run" \\/ runs < 2')
    findings = lint(spec, [], TESTS, root=ROOT)
    assert codes(findings) == [lint_spec.TOGGLE_WITHOUT_CONFIG]
    assert "skip_run" in findings[0].message


def test_toggle_set_only_by_a_passing_or_witness_config_fails(tmp_path):
    passing = TlcTest(BROKEN.cfg)
    witness = TlcTest(BROKEN.cfg, "fail", "OneOwner", witness=True)
    findings = run(tests=[passing, witness])
    assert codes(findings) == [lint_spec.NO_BROKEN_CONFIG]


@pytest.mark.parametrize("invariant", ["NeverDone", "NoSuchInvariant"])
def test_expected_invariant_must_be_checked_by_the_config(invariant):
    wrong = TlcTest(BROKEN.cfg, "fail", invariant)
    assert codes(run(tests=[PASS, WITNESS, wrong])) == [
        lint_spec.TEST_INVARIANT_UNCHECKED
    ]


# --- Check c: citations ------------------------------------------------------


def test_stale_symbol_fails(tmp_path):
    stale = edited(tmp_path, MANIFEST, "Worker.ClaimJob", "Worker.ClaimTask")
    findings = run(manifest_path=stale)
    assert codes(findings) == [lint_spec.ANCHOR_SYMBOL_MISSING]
    assert "Worker.ClaimTask" in findings[0].message


def test_missing_file_fails(tmp_path):
    stale = edited(tmp_path, MANIFEST, "anchors/view.ts", "anchors/gone.ts")
    findings = run(manifest_path=stale)
    assert codes(findings) == [lint_spec.ANCHOR_FILE_MISSING]
    assert "gone.ts" in findings[0].message


@pytest.mark.parametrize(
    "citation",
    ["sweepOrphans() takes", "store.sweepOrphans() takes", "`prune_stale` takes"],
)
def test_stale_comment_citation_fails(tmp_path, citation):
    spec = edited(tmp_path, f"{DATA}/jobs.tla", "claimJob() takes", citation)
    findings = lint(spec, [], TESTS, manifest_path=MANIFEST, root=ROOT)
    assert codes(findings) == [lint_spec.STALE_COMMENT_CITATION]
    assert findings[0].line == 18


def test_block_comment_citation_fails(tmp_path):
    spec = edited(
        tmp_path, f"{DATA}/jobs.tla", "(* Lint fixture:", "(* sweepOrphans():"
    )
    findings = lint(spec, [], TESTS, manifest_path=MANIFEST, root=ROOT)
    assert codes(findings) == [lint_spec.STALE_COMMENT_CITATION]


def test_comment_may_name_spec_operators_and_plain_words(tmp_path):
    spec = edited(
        tmp_path,
        f"{DATA}/jobs.tla",
        "claimJob() takes",
        "`NeverDone`, OneOwner(), Claim(w), vars(), retry() and sweepOrphans take",
    )
    assert lint(spec, [], TESTS, manifest_path=MANIFEST, root=ROOT) == []


def test_comments_are_not_checked_without_a_manifest(tmp_path):
    spec = edited(
        tmp_path, f"{DATA}/jobs.tla", "claimJob() takes", "sweepOrphans() takes"
    )
    assert lint(spec, [], TESTS, root=ROOT) == []


def test_action_anchor_must_name_an_operator(tmp_path):
    stale = edited(tmp_path, MANIFEST, 'name = "Run"', 'name = "Execute"')
    assert codes(run(manifest_path=stale)) == [lint_spec.ANCHOR_NAME_UNKNOWN]


def test_manifest_for_another_spec_fails(tmp_path):
    other = edited(tmp_path, MANIFEST, "jobs.tla", "other.tla")
    assert codes(run(manifest_path=other)) == [lint_spec.MANIFEST_INVALID]


def test_invalid_manifest_fails(tmp_path):
    broken = edited(tmp_path, MANIFEST, 'kind = "assumption"', 'kind = "guess"')
    assert codes(run(manifest_path=broken)) == [lint_spec.MANIFEST_INVALID]


@pytest.mark.parametrize(
    ("symbol", "path", "text", "want"),
    [
        (
            "Engine.HandleClaim",
            "a.go",
            "func (e *Engine) HandleClaim(ctx context.Context) {",
            True,
        ),
        ("Engine.HandleClaim", "a.go", "func (e Engine) HandleClaim() {", True),
        ("Engine.HandleClaim", "a.go", "func (Engine) HandleClaim() {", True),
        ("Engine.HandleClaim", "a.go", "func (s *Store) HandleClaim() {", False),
        ("Engine.HandleClaim", "a.go", "// func (e *Engine) HandleClaim() {", False),
        ("Engine.HandleClaim", "a.go", "\te.HandleClaim(ctx)", False),
        ("Pool.Get", "a.go", "func (p *Pool[T]) Get() T {", True),
        ("MarkIssued", "a.go", "func MarkIssued(ctx context.Context) error {", True),
        ("MarkIssued", "a.go", "func MarkIssuedAt() {", False),
        ("Map", "a.go", "func Map[T any](in []T) []T {", True),
        ("Writer", "a.go", "type Writer struct {", True),
        ("Window", "a.go", "const Window = 90 * time.Second", True),
        ("errGone", "a.go", 'var errGone = errors.New("gone")', True),
        ("Window", "a.go", "const (\n\tLease = 1\n\tWindow = 2\n)\n", True),
        ("B", "a.go", "var (\n\tA, B = 1, 2\n)\n", True),
        ("Window", "a.go", "const (\n\tLease = Window\n)\n", False),
        ("Window", "a.go", "func f() {\n\tconst Window = 1\n}\n", False),
        ("Window", "a.go", "const WindowSize = 1", False),
        ("check", "a.py", "async def check(path):", True),
        ("check", "a.py", "    def check(self):", True),
        ("check", "a.py", "value = check(path)", False),
        ("Loader", "a.py", "class Loader(Base):", True),
        (
            "Loader.load",
            "a.py",
            "class Loader:\n    x = 1\n\n    def load(self):\n",
            True,
        ),
        ("Loader.load", "a.py", "class Loader:\n    pass\n\ndef load():\n", False),
        ("Loader.load", "a.py", "class Other:\n    def load(self):\n", False),
        ("render", "a.ts", "export function render(row: Row) {", True),
        ("render", "a.ts", "export const render = async (row: Row) => {", True),
        ("render", "a.ts", "const render: Render = row => row", True),
        ("render", "a.js", "const render = function () {", True),
        ("render", "a.ts", "const rendered = render(row)", False),
        (
            "Table.sort",
            "a.ts",
            "class Table {\n  private async sort<T>(rows: T[]) {",
            True,
        ),
        ("Table.sort", "a.ts", "class Table {\n  sort = (rows) => rows\n", True),
        ("Table.sort", "a.ts", "class Grid {\n  sort() {}\n", False),
        ("render", "a.rs", "fn render() {}", None),
    ],
)
def test_symbol_rules(symbol, path, text, want):
    assert lint_spec.symbol_defined(symbol, path, text) is want


# --- The line parser -----------------------------------------------------------


def test_comments_nest_and_strings_keep_comment_marks():
    text = 'A == "(* not a comment *)" (* outer (* inner *) still *) \\* tail\nB == 1\n'
    code, comments = lint_spec.split_comments(text)
    assert len(code) == len(comments) == len(text)
    assert '"(* not a comment *)"' in code
    assert "outer" not in code and "tail" not in code
    assert "outer" in comments and "inner" in comments and "tail" in comments
    assert code.splitlines()[1] == "B == 1"


def test_cfg_sections():
    config = lint_spec.parse_cfg(
        "x.cfg",
        '\\* INVARIANT Commented\nSPECIFICATION Spec\nCONSTANTS\n    Bug = "late"\n'
        "    N = 2\nINVARIANT A\nPROPERTIES B\nCHECK_DEADLOCK FALSE\n",
    )
    assert config.invariants == ["A", "B"]
    assert config.roots == ["Spec"]
    assert config.strings == {"Bug": "late"}


def test_main_prints_findings_and_fails(capsys):
    argv = [f"--root={ROOT}", f"--spec={DATA}/jobs_tautological.tla"]
    argv += [f"--test={DATA}/jobs.cfg,pass,-,-"]
    argv += [f"--test={DATA}/jobs_bug.cfg,fail,OneOwner,-"]
    assert (
        lint_spec.main(
            argv + [f"--test={DATA}/jobs_witness.cfg,fail,NeverDone,witness"]
        )
        == 1
    )
    out = capsys.readouterr().out
    assert f"{DATA}/jobs_tautological.tla:10: TLA101" in out
    assert lint_spec.main(argv) == 1
    assert "TLA201" in capsys.readouterr().out


def test_main_passes_the_fixture(capsys):
    argv = [f"--root={ROOT}", f"--spec={DATA}/jobs.tla", f"--manifest={MANIFEST}"]
    argv += [f"--test={DATA}/jobs.cfg,pass,-,-"]
    argv += [f"--test={DATA}/jobs_bug.cfg,fail,OneOwner,-"]
    argv += [f"--test={DATA}/jobs_witness.cfg,fail,NeverDone,witness"]
    assert lint_spec.main(argv) == 0
    assert "no findings" in capsys.readouterr().out


# --- manifest.py -------------------------------------------------------------

ANCHOR = '[[anchor]]\nname = "Claim"\nkind = "action"\nfile = "a/b.go"\nsymbol = "Engine.HandleClaim"\n'


def test_manifest_parses_several_anchors_for_one_name():
    parsed = manifest.load(ROOT / MANIFEST)
    assert parsed.spec == "jobs.tla"
    assert [anchor.symbol for anchor in parsed.anchors if anchor.name == "Claim"] == [
        "Worker.ClaimJob",
        "claimJob",
    ]
    assert {anchor.kind for anchor in parsed.anchors} == {"action", "assumption"}
    assert parsed.files() == [
        f"{DATA}/anchors/worker.go",
        f"{DATA}/anchors/tool.py",
        f"{DATA}/anchors/view.ts",
    ]


@pytest.mark.parametrize(
    ("text", "message"),
    [
        ("spec = [", "invalid TOML"),
        (ANCHOR, "`spec`"),
        ('spec = "a.txt"\n' + ANCHOR, "`spec`"),
        ('spec = "a.tla"\n', "at least one"),
        ('spec = "a.tla"\nowner = "x"\n' + ANCHOR, "unknown key owner"),
        ('spec = "a.tla"\n' + ANCHOR + 'line = "3"\n', "unknown key line"),
        ('spec = "a.tla"\n' + ANCHOR.replace('kind = "action"\n', ""), "`kind`"),
        ('spec = "a.tla"\n' + ANCHOR.replace('"action"', '"invariant"'), "`kind`"),
        ('spec = "a.tla"\n' + ANCHOR.replace('"Claim"', "7"), "`name`"),
        ('spec = "a.tla"\n' + ANCHOR.replace("a/b.go", "/a/b.go"), "repo-relative"),
        (
            'spec = "a.tla"\n' + ANCHOR.replace("a/b.go", "a/../../b.go"),
            "repo-relative",
        ),
        (
            'spec = "a.tla"\n' + ANCHOR.replace("Engine.HandleClaim", "a.b.c"),
            "`symbol`",
        ),
        (
            'spec = "a.tla"\n' + ANCHOR.replace("Engine.HandleClaim", "Handle Claim"),
            "`symbol`",
        ),
        ('spec = "a.tla"\n' + ANCHOR + ANCHOR, "repeats"),
    ],
)
def test_manifest_is_strict(text, message):
    with pytest.raises(manifest.ManifestError, match=message):
        manifest.parse(text)
