"""Tests for drift.py.

Each negative control edits one thing in a copy of the fixture, so the test
fails when its comparison is removed.
"""

import collections
import json
import pathlib
import shutil
import subprocess

import pytest

import drift
import lint_spec
import manifest as manifest_lib
from drift import BODY, CALLEE, MISSING, STALE, Change, FsTree, State

ROOT = pathlib.Path(__file__).resolve().parents[2]
DATA = "bazel/tla/testdata"
MANIFEST = f"{DATA}/tla-manifest.toml"
LOCK = f"{DATA}/tla-manifest.lock.json"
GO = f"{DATA}/anchors/worker.go"
PY = f"{DATA}/anchors/tool.py"
TS = f"{DATA}/anchors/view.ts"
FILES = [MANIFEST, LOCK, GO, PY, TS]


@pytest.fixture
def tree(tmp_path):
    """A copy of the fixture, with its committed lock."""
    for path in FILES:
        target = tmp_path / path
        target.parent.mkdir(parents=True, exist_ok=True)
        # Not the mode: remote inputs can be read-only, and tests edit this copy.
        shutil.copyfile(ROOT / path, target)
    return FsTree(tmp_path)


def edit(tree, path, old, new):
    text = tree.read(path)
    assert old in text, f"{path} no longer contains {old!r}"
    (tree.root / path).write_text(text.replace(old, new))


def found(changes):
    return sorted((c.anchor.symbol, c.change, c.callee) for c in changes)


def run(tree, *args):
    return drift.main(["--root", str(tree.root), *args])


# --- The accepted cases -------------------------------------------------------


def test_committed_fixture_lock_matches():
    assert drift.check_manifest(FsTree(ROOT), MANIFEST) == []


@pytest.mark.parametrize("files", [[GO, PY], [GO, PY, TS, "extra.go"]])
def test_declared_files_must_match_even_in_observe_mode(tree, files, capsys):
    assert run(tree, "check", "--observe", MANIFEST, "--anchored-files", *files) == 2
    assert "BUILD anchor list differs" in capsys.readouterr().err


def test_lock_is_stable(tree):
    before = tree.read(LOCK)
    assert run(tree, "lock", MANIFEST) == 0
    assert tree.read(LOCK) == before
    assert json.loads(before)["hasher"] == "source-v1"


def test_a_run_reads_each_file_once(tree, monkeypatch, capsys):
    """Many manifests anchor one package, and each CI run does this check."""
    (tree.root / "other").mkdir()
    for path in (MANIFEST, LOCK):
        shutil.copy(tree.root / path, tree.root / "other")
    reads = collections.Counter()
    read = FsTree.read

    def counted(self, path):
        reads[path] += 1
        return read(self, path)

    monkeypatch.setattr(FsTree, "read", counted)
    assert run(tree, "check") == 0
    assert capsys.readouterr().out.count("the lock matches the tree") == 2
    assert {GO, PY, TS} < set(reads) and set(reads.values()) == {1}


def test_each_fixture_symbol_has_a_body(tree):
    """drift.py and lint_spec.symbol_defined agree on the fixture."""
    for anchor in manifest_lib.parse(tree.read(MANIFEST)).anchors:
        text = tree.read(anchor.file)
        assert lint_spec.symbol_defined(anchor.symbol, anchor.file, text)
        assert drift.Source(anchor.file, text).body(anchor.symbol)


def test_cosmetic_edits_do_not_drift(tree):
    edit(
        tree,
        GO,
        "\treturn claimJob(id)\n",
        "\t// A new comment.\n\n\treturn   claimJob( id ) /* inline */\n",
    )
    edit(tree, GO, "func claimJob(id string) bool {", "func claimJob(id string) bool { // why")  # fmt: skip
    edit(
        tree,
        PY,
        "def wait_for(seconds):\n    return seconds\n",
        "def wait_for( seconds ):  # a comment\n\n    # another\n    return  seconds\n",
    )
    edit(tree, TS, "return [...rows].sort();", "// sorted copy\n    return [ ...rows ].sort( );")  # fmt: skip
    assert drift.check_manifest(tree, MANIFEST) == []


# --- Negative controls --------------------------------------------------------


def test_body_edit_drifts(tree):
    edit(tree, GO, "return claimJob(id)", "return claimJob(id + id)")
    assert found(drift.check_manifest(tree, MANIFEST)) == [
        ("Worker.ClaimJob", BODY, "")
    ]


def test_string_literal_edit_drifts(tree):
    edit(tree, GO, 'id != ""', 'id != " "')
    assert ("claimJob", BODY, "") in found(drift.check_manifest(tree, MANIFEST))


def test_python_and_typescript_body_edits_drift(tree):
    edit(tree, PY, "return wait_for(1)", "return wait_for(2)")
    edit(tree, TS, "row.trim()", "row.trimEnd()")
    assert found(drift.check_manifest(tree, MANIFEST)) == [
        ("Runner.run_once", BODY, ""),
        ("renderRow", BODY, ""),
    ]


def test_python_body_ends_with_its_block():
    text = "class A:\n    def f(\n        self,\n    ):\n        return g()\n\n\ndef g():\n    return 1\n"
    source = drift.Source("p/a.py", text)
    body = source.body("A.f")
    assert text[body.start : body.end].endswith("return g()")
    assert source.calls("A.f", body) == ["g"]


def test_python_indentation_edit_drifts():
    flat = "def f(a):\n    if a:\n        g()\n    h()\n"
    nested = "def f(a):\n    if a:\n        g()\n        h()\n"
    assert drift.normalize(flat, "py") != drift.normalize(nested, "py")


def test_callee_edit_reports_the_callee(tree):
    edit(tree, GO, 'return id != ""', "return len(id) > 1")
    assert found(drift.check_manifest(tree, MANIFEST)) == [
        ("Worker.ClaimJob", CALLEE, "claimJob"),
        ("claimJob", BODY, ""),
    ]


def test_python_callee_edit_reports_the_callee(tree):
    edit(tree, PY, "    return seconds\n", "    return seconds + 1\n")
    assert found(drift.check_manifest(tree, MANIFEST)) == [
        ("Runner.run_once", CALLEE, "wait_for"),
        ("wait_for", BODY, ""),
    ]


def test_callee_in_another_package_file_is_read(tree):
    edit(tree, GO, '\nfunc claimJob(id string) bool {\n\treturn id != ""\n}\n', "")
    moved = 'package anchors\n\nfunc claimJob(id string) bool {\n\treturn id != ""\n}\n'
    (tree.root / DATA / "anchors/claim.go").write_text(moved)
    state = drift.Hasher(tree).state(
        manifest_lib.Anchor("Claim", "action", GO, "Worker.ClaimJob")
    )
    assert (
        state
        == drift._locked_states(json.loads(tree.read(LOCK)), LOCK)[
            manifest_lib.Anchor("Claim", "action", GO, "Worker.ClaimJob")
        ]
    )


def test_a_method_and_a_function_of_one_name_are_two_callees(tree):
    (tree.root / "p").mkdir()
    (tree.root / "p/p.go").write_text(
        "package p\n\n"
        "func (s *S) run() { s.load(); load() }\n\n"
        "func (s *S) load() { first() }\n\n"
        "func load() { second() }\n"
    )
    anchor = manifest_lib.Anchor("Run", "action", "p/p.go", "S.run")
    callees = drift.Hasher(tree).state(anchor).callees
    assert sorted(callees) == ["S.load", "load"]
    assert callees["S.load"] != callees["load"]


@pytest.mark.parametrize("replacement", ["return false", ""])
def test_full_tree_observe_reports_unanchored_helper_drift(tree, replacement, capsys):
    helper = tree.root / DATA / "anchors/helper.go"
    helper.write_text("package anchors\nfunc enabled() bool { return true }\n")
    edit(tree, GO, 'return id != ""', 'return enabled() && id != ""')
    assert run(tree, "lock", MANIFEST) == 0

    if replacement:
        helper.write_text(f"package anchors\nfunc enabled() bool {{ {replacement} }}\n")
    else:
        helper.unlink()
    assert run(tree, "check", "--observe", MANIFEST) == 0
    assert "callee enabled changed" in capsys.readouterr().out


def test_test_files_are_not_callees(tree):
    edit(tree, GO, '\nfunc claimJob(id string) bool {\n\treturn id != ""\n}\n', "")
    moved = 'package anchors\n\nfunc claimJob(id string) bool {\n\treturn id != ""\n}\n'
    (tree.root / DATA / "anchors/claim_test.go").write_text(moved)
    state = drift.Hasher(tree).state(
        manifest_lib.Anchor("Claim", "action", GO, "Worker.ClaimJob")
    )
    assert state.callees == {}


def test_deleted_symbol_is_missing(tree):
    edit(
        tree,
        GO,
        "// ClaimJob takes the job for this worker.\n"
        "func (w *Worker) ClaimJob(id string) bool {\n\treturn claimJob(id)\n}\n",
        "",
    )
    assert found(drift.check_manifest(tree, MANIFEST)) == [
        ("Worker.ClaimJob", MISSING, "")
    ]


@pytest.mark.parametrize("mode", [[], ["--observe"]])
def test_absent_anchored_file_is_an_input_error(tree, capsys, mode):
    """A file that the test's srcs do not list must not read as drift."""
    (tree.root / TS).unlink()
    assert run(tree, "check", *mode, MANIFEST) == 2
    err = capsys.readouterr().err
    assert f"file {TS} is not in the tree" in err and "srcs" in err
    assert run(tree, "lock", MANIFEST) == 2


def test_lock_refuses_a_missing_symbol(tree, capsys):
    edit(tree, TS, "renderRow", "renderLine")
    assert run(tree, "lock", MANIFEST) == 2
    assert "renderRow is not in" in capsys.readouterr().err


CONSTS = (
    "package p\n\n"
    "// Window is the send deadline.\n"
    "const Window = 90 * time.Second\n\n"
    "const (\n"
    "\t// lease is long.\n"
    "\tlease = time.Hour\n"
    "\tgrace = 2 * lease // twice\n"
    ")\n\n"
    'var table = map[string]int{\n\t"a": 1,\n}\n'
)


def const_tree(tmp_path, text=CONSTS):
    anchors = "".join(
        f'\n[[anchor]]\nname = "T1"\nkind = "assumption"\nfile = "p/p.go"\nsymbol = "{name}"\n'
        for name in ("Window", "lease", "grace", "table")
    )
    (tmp_path / "p").mkdir(exist_ok=True)
    (tmp_path / "p/p.go").write_text(text)
    (tmp_path / "p/tla-manifest.toml").write_text('spec = "p.tla"\n' + anchors)
    return FsTree(tmp_path)


def test_go_constants_and_variables_have_bodies():
    source = drift.Source("p/p.go", CONSTS)
    bodies = {}
    for name in ("Window", "lease", "grace", "table"):
        assert lint_spec.symbol_defined(name, "p/p.go", CONSTS)
        body = source.body(name)
        bodies[name] = CONSTS[body.start : body.end]
    assert bodies == {
        "Window": "const Window = 90 * time.Second",
        "lease": "lease = time.Hour",
        "grace": "grace = 2 * lease // twice",
        "table": 'var table = map[string]int{\n\t"a": 1,\n}',
    }
    assert source.body("time") is None


@pytest.mark.parametrize(
    "old,new,symbol",
    [
        ("90 * time.Second", "30 * time.Second", "Window"),
        ("lease = time.Hour", "lease = time.Minute", "lease"),
        ('"a": 1', '"a": 2', "table"),
    ],
)
def test_constant_edit_drifts(tmp_path, old, new, symbol):
    tree = const_tree(tmp_path)
    assert run(tree, "lock") == 0
    assert drift.check_manifest(tree, "p/tla-manifest.toml") == []
    edit(tree, "p/p.go", "// twice", "// two times")
    assert drift.check_manifest(tree, "p/tla-manifest.toml") == []
    edit(tree, "p/p.go", old, new)
    assert found(drift.check_manifest(tree, "p/tla-manifest.toml")) == [
        (symbol, BODY, "")
    ]


def test_compare_reads_the_body_hash():
    """Fails when `compare` stops reading `body`: the callees are equal."""
    anchor = manifest_lib.Anchor("Claim", "action", GO, "claimJob")
    callees = {"helper": "sha256:1"}
    assert drift.compare(anchor, State("sha256:a", callees), State("sha256:b", callees)) == [
        Change(anchor, BODY)
    ]  # fmt: skip
    assert drift.compare(anchor, State("sha256:a", callees), State("sha256:a", callees)) == []  # fmt: skip


def test_compare_reads_the_callee_hash():
    anchor = manifest_lib.Anchor("Claim", "action", GO, "claimJob")
    old = State("sha256:a", {"kept": "sha256:1", "gone": "sha256:2"})
    new = State("sha256:a", {"kept": "sha256:9", "added": "sha256:3"})
    assert drift.compare(anchor, old, new) == [
        Change(anchor, CALLEE, "added"),
        Change(anchor, CALLEE, "gone"),
        Change(anchor, CALLEE, "kept"),
    ]


@pytest.mark.parametrize("field,change", [("body", BODY), ("callees", CALLEE)])
def test_check_reads_each_locked_hash(tree, field, change):
    """A lock with one wrong hash, over an unchanged tree, must drift."""
    lock = json.loads(tree.read(LOCK))
    entry = lock["anchors"][0]
    assert entry["symbol"] == "Worker.ClaimJob"
    if field == "body":
        entry["body"] = "sha256:0"
    else:
        entry["callees"]["claimJob"] = "sha256:0"
        entry["callee_slice"] = drift.slice_hash(entry["callees"])
    (tree.root / LOCK).write_text(drift.render_lock(lock))
    callee = "claimJob" if change == CALLEE else ""
    assert found(drift.check_manifest(tree, MANIFEST)) == [
        ("Worker.ClaimJob", change, callee)
    ]


def test_anchor_missing_from_the_lock_is_stale(tree):
    lock = json.loads(tree.read(LOCK))
    dropped = lock["anchors"].pop()
    (tree.root / LOCK).write_text(drift.render_lock(lock))
    assert found(drift.check_manifest(tree, MANIFEST)) == [
        (dropped["symbol"], STALE, "")
    ]


# --- CLI ----------------------------------------------------------------------


def test_check_fails_on_a_stale_lock_and_passes_after_lock(tree, capsys):
    assert run(tree, "check", MANIFEST) == 0
    edit(tree, GO, "return claimJob(id)", "return !claimJob(id)")
    assert run(tree, "check", MANIFEST) == 1
    out = capsys.readouterr().out
    assert "Claim: Worker.ClaimJob in bazel/tla/testdata/anchors/worker.go" in out
    assert run(tree, "lock", MANIFEST) == 0
    assert run(tree, "check", MANIFEST) == 0


def test_lock_and_check_find_each_manifest(tree, capsys):
    edit(tree, GO, "return claimJob(id)", "return !claimJob(id)")
    assert run(tree, "check") == 1
    assert run(tree, "lock") == 0
    assert f"{LOCK}: written" in capsys.readouterr().out
    assert run(tree, "check", "--lock", LOCK, MANIFEST) == 0


def test_observe_mode_passes_and_prints(tree, capsys):
    edit(tree, GO, "return claimJob(id)", "return !claimJob(id)")
    assert run(tree, "check", "--observe", MANIFEST) == 0
    out = capsys.readouterr().out
    assert "Worker.ClaimJob" in out and "the body changed" in out
    assert "observe mode" in out
    assert run(tree, "check", MANIFEST) == 1


def test_observe_mode_still_fails_without_a_lock(tree, capsys):
    (tree.root / LOCK).unlink()
    assert run(tree, "check", "--observe", MANIFEST) == 2
    assert "no lock" in capsys.readouterr().err


def test_check_refuses_an_unknown_hasher(tree, capsys):
    lock = json.loads(tree.read(LOCK))
    lock["hasher"] = "mandoline-v1"
    (tree.root / LOCK).write_text(drift.render_lock(lock))
    assert run(tree, "check", MANIFEST) == 2
    assert "hasher 'mandoline-v1'" in capsys.readouterr().err


def test_check_refuses_a_wrong_callee_slice(tree):
    lock = json.loads(tree.read(LOCK))
    lock["anchors"][0]["callee_slice"] = "sha256:0"
    (tree.root / LOCK).write_text(drift.render_lock(lock))
    assert run(tree, "check", MANIFEST) == 2


# --- pr-drift -----------------------------------------------------------------


def fake_git(commits):
    """A git stand-in over {sha: {path: text}}."""

    def git(command, *args):
        if command == "show":
            sha, _, path = args[0].partition(":")
            return commits[sha].get(path)
        assert command == "ls-tree"
        if "-r" in args:
            return "".join(f"{path}\n" for path in sorted(commits[args[-1]]))
        sha, directory = args[-2], args[-1]
        return "".join(
            f"{path}\n"
            for path in sorted(commits[sha])
            if path.startswith(directory) and "/" not in path[len(directory) :]
        )

    return git


def commit(**edits):
    files = {path: (ROOT / path).read_text() for path in FILES if path != LOCK}
    for path, (old, new) in edits.items():
        assert old in files[path]
        files[path] = files[path].replace(old, new)
    return files


def report(base, head):
    git = fake_git({"b" * 40: base, "h" * 40: head})
    return drift.pr_drift(
        drift.GitTree("b" * 40, git), drift.GitTree("h" * 40, git), "b" * 40, "h" * 40
    )


def test_pr_drift_schema():
    head = commit(**{GO: ('return id != ""', "return len(id) > 1")})
    del head[TS]
    assert report(commit(), head) == {
        "version": 1,
        "base": "b" * 40,
        "head": "h" * 40,
        "specs": [
            {
                "spec": f"{DATA}/jobs.tla",
                "manifest": MANIFEST,
                "anchors": [
                    {
                        "name": "Claim",
                        "file": GO,
                        "symbol": "Worker.ClaimJob",
                        "change": "callee",
                        "callee": "claimJob",
                    },
                    {
                        "name": "Claim",
                        "file": GO,
                        "symbol": "claimJob",
                        "change": "body",
                        "callee": "",
                    },
                    {
                        "name": "Finish",
                        "file": TS,
                        "symbol": "renderRow",
                        "change": "missing",
                        "callee": "",
                    },
                    {
                        "name": "Finish",
                        "file": TS,
                        "symbol": "Table.sortRows",
                        "change": "missing",
                        "callee": "",
                    },
                ],
            }
        ],
    }


def test_pr_drift_lists_no_unchanged_spec():
    cosmetic = commit(**{GO: ("\treturn claimJob(id)", "\t// same\n\treturn claimJob(id)")})  # fmt: skip
    assert report(commit(), cosmetic)["specs"] == []


def test_pr_drift_reports_a_removed_manifest():
    """A moved or deleted manifest must not read as "no drift"."""
    head = commit()
    head["moved/tla-manifest.toml"] = head.pop(MANIFEST)
    assert report(commit(), head)["specs"] == [
        {
            "spec": f"{DATA}/jobs.tla",
            "manifest": MANIFEST,
            "anchors": [
                {
                    "name": "",
                    "file": "",
                    "symbol": "",
                    "change": "manifest-removed",
                    "callee": "",
                }
            ],
        }
    ]


def test_pr_drift_reports_a_removed_anchor():
    """An anchor removed with its body change must still be listed."""
    removed = '\n[[anchor]]\nname = "T1"\nkind = "assumption"\nfile = "bazel/tla/testdata/anchors/tool.py"\nsymbol = "wait_for"\n'
    head = commit(
        **{
            MANIFEST: (removed, ""),
            PY: ("    return seconds\n", "    return seconds * 2\n"),
        }
    )
    anchors = report(commit(), head)["specs"][0]["anchors"]
    assert [(a["symbol"], a["change"], a["callee"]) for a in anchors] == [
        ("Runner.run_once", "callee", "wait_for"),
        ("wait_for", "anchor-removed", ""),
    ]


def test_pr_drift_skips_a_new_manifest():
    base = commit()
    del base[MANIFEST]
    assert report(base, commit())["specs"] == []


def test_pr_drift_reports_a_new_symbol_as_body():
    base = commit(**{PY: ("def wait_for(seconds):\n    return seconds\n", "")})
    anchors = report(base, commit())["specs"][0]["anchors"]
    assert [(a["symbol"], a["change"], a["callee"]) for a in anchors] == [
        ("Runner.run_once", "callee", "wait_for"),
        ("wait_for", "body", ""),
    ]


@pytest.mark.skipif(shutil.which("git") is None, reason="needs git")
def test_pr_drift_cli_reads_two_commits(tree, capsys):
    def git(*args):
        identity = ["-c", "user.name=t", "-c", "user.email=t@example.com"]
        subprocess.run(["git", "-C", str(tree.root), *identity, *args], check=True)
        return (drift.run_git(tree.root, "rev-parse", "HEAD") or "").strip()

    git("init", "-q")
    git("add", "-A")
    base = git("commit", "-q", "-m", "base")
    edit(tree, GO, "return claimJob(id)", "return !claimJob(id)")
    head = git("commit", "-q", "-am", "head")
    capsys.readouterr()
    assert run(tree, "pr-drift", "--base", base, "--head", head) == 0
    out = capsys.readouterr().out
    assert out.startswith('{"version":1,"base":"' + base + '","head":"' + head + '","specs":[{"spec":')  # fmt: skip
    anchors = json.loads(out)["specs"][0]["anchors"]
    assert anchors == [
        {
            "name": "Claim",
            "file": GO,
            "symbol": "Worker.ClaimJob",
            "change": "body",
            "callee": "",
        }
    ]
    assert run(tree, "pr-drift", "--base", "0" * 40, "--head", head) == 2


# --- Source text --------------------------------------------------------------

CODE, STRING, COMMENT = "code", "string", "comment"


@pytest.mark.parametrize(
    "lang, pieces",
    [
        ("go", []),
        ("go", [(CODE, "a / b * c")]),
        ("go", [(CODE, "a "), (COMMENT, "// 'b' /* c"), (CODE, "\nd")]),
        ("go", [(COMMENT, '/* " // \n */'), (CODE, "a"), (COMMENT, "/*/ b")]),
        ("go", [(STRING, r'"a\"b"'), (STRING, "'c'"), (CODE, ";")]),
        ("go", [(STRING, r'"a\\"'), (CODE, "b"), (STRING, '"c')]),
        # A string without its quote ends with the line, unless the line end
        # is escaped. A backslash can be the last character.
        ("go", [(STRING, "'a"), (CODE, "\nb")]),
        ("go", [(STRING, '"a\\\nb"'), (CODE, "c")]),
        ("go", [(CODE, "a"), (STRING, '"b\\')]),
        # Only a template literal has escapes. Both span lines.
        ("go", [(STRING, "`a\n\\`"), (CODE, "b"), (STRING, "`c")]),
        ("script", [(STRING, "`a\n\\`b`"), (CODE, "c")]),
        ("py", [(CODE, "a // b "), (COMMENT, "# 'c"), (CODE, "\n")]),
        ("py", [(STRING, '"""a"\n\\""""'), (CODE, "b")]),
        ("py", [(STRING, "'''a\n\"'''"), (STRING, "''"), (CODE, "b")]),
        ("py", [(STRING, '""""""'), (CODE, "b")]),
        ("py", [(STRING, "'a"), (CODE, "\nb")]),
        ("py", [(STRING, '"""a\n"" # b')]),
    ],
)
def test_segments(lang, pieces):
    assert drift.segments("".join(text for _, text in pieces), lang) == pieces


def test_go_body_ends_at_its_closing_brace():
    text = (
        "package p\n\n"
        "func one() int { return 1 }\n\n"
        "// two has a closure and an interface{} result.\n"
        "func (s *S) two(v interface{}) interface{} {\n"
        "\tf := func() {\n\t\tone()\n\t}\n"
        '\ts.three("}")\n'
        "\treturn f\n"
        "}\n\n"
        "func (s *S) three(x string) {}\n"
    )
    source = drift.Source("p/p.go", text)
    one = source.body("one")
    assert text[one.start : one.end] == "func one() int { return 1 }"
    two = source.body("S.two")
    assert text[two.start : two.end].endswith("\treturn f\n}")
    assert source.calls("S.two", two) == ["S.three", "one"]
    assert source.body("S.four") is None


def test_go_generic_call_is_a_callee():
    text = (
        "package p\n\n"
        "func use(x int) int {\n\treturn Gen[int](x) + items[0](x)\n}\n\n"
        "func Gen[U any](x U) U {\n\treturn x\n}\n"
    )
    source = drift.Source("p/p.go", text)
    assert source.calls("use", source.body("use")) == ["Gen", "items"]
    assert source.body("Gen") is not None and source.body("items") is None


def test_go_type_body_passes_a_constraint_brace():
    text = (
        "package p\n\n"
        "type C[T interface{ M() }] struct {\n\tvalue T\n}\n\n"
        "type P struct{ a struct{ b int } }\n\n"
        "type ID int\n"
    )
    source = drift.Source("p/p.go", text)

    def body(name):
        found = source.body(name)
        return text[found.start : found.end]

    assert body("C") == "type C[T interface{ M() }] struct {\n\tvalue T\n}"
    assert body("P") == "type P struct{ a struct{ b int } }"
    assert body("ID") == "type ID int"


def test_normalize_keeps_word_boundaries_and_strings():
    assert drift.normalize("return  x // c\n", "go") == "return x"
    assert drift.normalize("returnx", "go") != drift.normalize("return x", "go")
    assert drift.normalize('f( "a  b" )', "go") == 'f("a  b")'
    assert drift.normalize("x = `// not a comment`", "go") == "x=`// not a comment`"
    assert drift.normalize('x = "# text"  # note\n', "py") == 'x="# text"'
