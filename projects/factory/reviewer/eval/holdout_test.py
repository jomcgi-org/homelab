# gazelle:ignore make_bundle
"""Synthetic Git histories for the public and private replay splits."""

import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).parent
sys.path.insert(0, str(HERE))
import make_bundle  # noqa: E402

ADAPTER = """
import json, os, sys
from pathlib import Path
workspace = Path(sys.argv[1])
pr = int(sys.stdin.read())
# Each head branches from the same base. Only its own patch and tree are here.
files = {str(p.relative_to(workspace)) for p in workspace.rglob("*") if p.is_file()}
assert files == {"base", "change", ".factory-review/pr.patch"}
for name in ("change", ".factory-review/pr.patch"):
    text = (workspace / name).read_text()
    assert "fixture-marker-" + str(pr) in text
    assert "answer-marker" not in text and "rubric-marker" not in text
    for other in {1, 2, 3, 4} - {pr}:
        assert "fixture-marker-" + str(other) not in text
if os.environ.get("BAD_REVIEW"):
    sys.exit("review-marker")
finding = {"id": "id", "path": "change", "severity": "high",
           "title": "missing guard", "detail": "finding-marker"}
block = pr in json.loads(os.environ["BLOCK"])
print(json.dumps({"summary": "done", "findings": [finding] if block else [],
                  "inspected_files": ["change"]}))
"""


def write(path, value):
    path.write_text(json.dumps(value), encoding="utf-8")


class HoldoutTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.repo = self.root / "clone"
        self.repo.mkdir()
        self.oracle = self.repo / "projects/factory/reviewer/eval"
        self.source = self.root / "private"
        self.source.mkdir()
        self.package = self.root / "extracted"
        self.archive = self.root / "holdout.tar"
        self.adapter = self.root / "adapter"
        script = self.root / "adapter.py"
        script.write_text(ADAPTER)
        self.adapter.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{script}" "$@"\n')
        self.adapter.chmod(0o700)

        def git(*args):
            return subprocess.check_output(
                ["git", "-c", "user.name=t", "-c", "user.email=t@example.org", *args],
                cwd=self.repo,
                text=True,
            ).strip()

        git("init", "-q")
        (self.repo / "base").write_text("base")
        git("add", ".")
        git("commit", "-qm", "base")
        base = git("rev-parse", "HEAD")
        cases = []
        for pr in range(1, 5):
            git("checkout", "-q", "--detach", base)
            (self.repo / "change").write_text(f"fixture-marker-{pr}\n")
            git("add", ".")
            git("commit", "-qm", f"change {pr}")
            cases.append(
                dict(
                    pr=pr,
                    head=git("rev-parse", "HEAD"),
                    base=base,
                    split="scored" if pr < 3 else "holdout",
                    answer="answer-marker" if pr % 2 else None,
                )
            )
        self.visible, self.hidden = cases[:2], cases[2:]
        self.oracle.mkdir(parents=True)
        for name in (
            "make_holdout",
            "make_bundle",
            "make_fixtures",
            "score",
            "replay_runner",
        ):
            shutil.copyfile(HERE / f"{name}.py", self.oracle / f"{name}.py")
        for directory, rows in ((self.oracle, self.visible), (self.source, self.hidden)):
            write(directory / "cases.json", rows)
            rubric = {
                "path_patterns": ["change"],
                "concept_groups": [["missing", "rubric-marker"], ["guard"]],
            }
            write(directory / "rubrics.json", {rows[0]["head"]: rubric})
        write(self.source / "package.json", {"max_control_false_blocks": 0})

    def build(self, output=None):
        return subprocess.run(
            [
                sys.executable,
                self.oracle / "make_holdout.py",
                self.source,
                output or self.archive,
            ],
            text=True,
            capture_output=True,
        )

    def extract(self):
        result = self.build()
        self.assertEqual(result.returncode, 0, result.stderr)
        with tarfile.open(self.archive) as tar:
            tar.extractall(self.package, filter="data")
        self.assertLessEqual(self.archive.stat().st_size, 64 << 20)
        for path in (self.package / "fixtures").iterdir():
            text = path.read_text()
            self.assertNotIn("answer-marker", text)
            self.assertNotIn("rubric-marker", text)
            self.assertNotIn('"split"', text)

    def review(self, block, *args, private=True, bad=False):
        prompts = self.root / "prompts.json"
        write(
            prompts,
            {
                "schema": "reviewer_replay_prompts_v1",
                "cases": [
                    {"base": c["base"], "head": c["head"], "prompt": str(c["pr"])}
                    for c in (self.hidden if private else self.visible)
                ],
            },
        )
        work = Path(tempfile.mkdtemp(dir=self.root))
        cmd = [
            sys.executable,
            self.oracle / "replay_runner.py",
            "--mode=gate1",
            f"--work={work}",
            "--model=claude-test",
            f"--adapter={self.adapter}",
            f"--prompts={prompts}",
        ]
        if private:
            cmd.extend(
                ["--split", "holdout", f"--holdout-dir={self.package}", "--max-prs=2"]
            )
        else:
            subprocess.run(
                [sys.executable, self.oracle / "make_fixtures.py"], check=True
            )
            bundle = self.root / "visible.bundle"
            make_bundle.build(self.visible, bundle, self.repo.as_uri())
            cmd.extend(["--bundle", bundle])
        result = subprocess.run(
            [*cmd, *args],
            env=os.environ
            | {"BLOCK": json.dumps(block), "BAD_REVIEW": "bad" if bad else ""},
            capture_output=True,
            text=True,
        )
        if private:
            expected = {0: "passed", 1: "incomplete", 3: "rejected"}
            self.assertEqual(result.stderr, "")
            self.assertEqual(result.stdout, f"holdout {expected[result.returncode]}\n")
        return result.returncode

    def test_private_decision_after_visible_pass(self):
        self.extract()
        self.assertEqual(self.review([1], private=False), 0)
        self.assertEqual(self.review([1]), 3)
        self.assertEqual(self.review([3]), 0)
        self.assertEqual(self.review([3, 4]), 3)
        write(
            self.package / "package.json",
            {"schema": "reviewer_replay_holdout_v1", "max_control_false_blocks": 1},
        )
        self.assertEqual(self.review([3, 4]), 0)

    def test_no_decision_or_diagnostic_for_invalid_inputs(self):
        self.assertEqual(self.review([3]), 1)
        self.extract()
        self.assertEqual(self.review([3], "--max-prs=1"), 1)
        self.assertEqual(self.review([3], "--max-prs=private-marker"), 1)
        self.assertEqual(self.review([3], bad=True), 1)
        public = self.oracle / "cases.json"
        write(public, self.visible + [self.hidden[0] | {"split": "tuning"}])
        self.assertEqual(self.review([3]), 1)
        write(public, self.visible)
        for name in (
            "cases.json",
            "rubrics.json",
            "package.json",
            "fixtures/3.json",
            "replay-cases.bundle",
        ):
            path = self.package / name
            old = path.read_bytes()
            path.write_bytes(b"private-marker")
            self.assertEqual(self.review([3]), 1)
            path.write_bytes(old)

    def test_builder_refuses_shared_heads_missing_classes_and_checkout(self):
        self.assertNotEqual(self.build(self.repo / "out.tar").returncode, 0)
        self.assertFalse((self.repo / "out.tar").exists())
        write(self.oracle / "cases.json", [self.hidden[1] | {"split": "caught"}])
        self.assertNotEqual(self.build().returncode, 0)
        write(self.oracle / "cases.json", self.visible)
        for case in self.hidden:
            write(self.source / "cases.json", [case])
            self.assertNotEqual(self.build().returncode, 0)
        self.assertFalse(self.archive.exists())

    def test_public_cases_never_allow_holdout(self):
        write(self.oracle / "cases.json", self.hidden)
        for split in ("scored", "holdout"):
            result = subprocess.run(
                [sys.executable, self.oracle / "score.py", "--split", split, "absent"],
                capture_output=True,
                text=True,
            )
            self.assertEqual(result.returncode, 2)
            self.assertIn("holdout", result.stderr)
