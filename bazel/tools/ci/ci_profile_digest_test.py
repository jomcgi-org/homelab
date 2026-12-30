import re
from pathlib import Path

import pytest

import ci_profile_digest

ROOT = Path(__file__).parents[3]
LIST = ci_profile_digest.PROFILE_LIST
EXAMPLE = {
    LIST: f"# Comment.\n\nscan.py\n{LIST}\n.github/workflows/pr-checks.yml\n",
    ".github/workflows/pr-checks.yml": "name: PR checks\n",
    "scan.py": "print('scan')\n",
}
# candidate_ci_test.go in projects/factory/v2/worker/review has the same value.
EXAMPLE_DIGEST = "ee86bef7fc5d2ba93c37fc76e09d2dda4a3582c07e40f953c69a397181e97e30"


def write(root, files):
    for path, content in files.items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(content)
    return root


def real_profile(root):
    """A copy of the real list, with a stand-in for each file that it names."""
    text = (ROOT / LIST).read_text()
    paths = [p for p in text.splitlines() if p and not p.startswith("#")]
    write(root, {path: f"content of {path}\n" for path in paths if path != LIST})
    write(root, {LIST: text})
    return paths


def test_same_files_give_the_same_digest(tmp_path):
    first = ci_profile_digest.profile_digest(write(tmp_path / "a", EXAMPLE))
    reverse = dict(reversed(EXAMPLE.items()))
    assert ci_profile_digest.profile_digest(write(tmp_path / "b", reverse)) == first
    assert first == EXAMPLE_DIGEST


def test_the_command_prints_the_digest(tmp_path, capsys):
    root = write(tmp_path, EXAMPLE)
    assert ci_profile_digest.main(["ci_profile_digest.py", str(root)]) == 0
    assert capsys.readouterr().out == EXAMPLE_DIGEST + "\n"


def test_a_change_of_any_profile_file_changes_the_digest(tmp_path):
    paths = real_profile(tmp_path)
    before = ci_profile_digest.profile_digest(tmp_path)
    digests = {before}
    for path in paths:
        original = (tmp_path / path).read_bytes()
        (tmp_path / path).write_bytes(original + b"# changed\n")
        digests.add(ci_profile_digest.profile_digest(tmp_path))
        (tmp_path / path).write_bytes(original)
    assert len(digests) == len(paths) + 1
    assert ci_profile_digest.profile_digest(tmp_path) == before


def test_a_file_outside_the_profile_does_not_count(tmp_path):
    before = ci_profile_digest.profile_digest(write(tmp_path, EXAMPLE))
    write(tmp_path, {"README.md": "text"})
    assert ci_profile_digest.profile_digest(tmp_path) == before


def test_a_missing_file_gives_no_digest(tmp_path, capsys):
    root = write(tmp_path, EXAMPLE)
    (root / "scan.py").unlink()
    assert ci_profile_digest.main(["ci_profile_digest.py", str(root)]) == 1
    printed = capsys.readouterr()
    assert printed.out == "" and "scan.py" in printed.err


@pytest.mark.parametrize(
    "text",
    [
        "",
        "scan.py\n",
        f"{LIST}\nscan.py\nscan.py\n",
        f"{LIST}\n/etc/passwd\n",
        f"{LIST}\n../scan.py\n",
        f"{LIST}\n./scan.py\n",
    ],
    ids=["empty", "not itself", "twice", "absolute", "parent", "not clean"],
)
def test_an_invalid_list_gives_no_digest(tmp_path, text):
    root = write(tmp_path, EXAMPLE | {LIST: text})
    assert ci_profile_digest.main(["ci_profile_digest.py", str(root)]) == 1


@pytest.mark.parametrize(
    "source", [".github/workflows/pr-checks.yml", "bazel/tools/ci/ratchets.sh"]
)
def test_the_list_names_each_script_that_the_checks_run(source):
    script = re.compile(
        r"(?<![\w/.-])(?:\./)?(bazel/[\w./-]+\.(?:sh|py)|bazel/sync/bazel-sync)\b"
    )
    scripts = set(script.findall((ROOT / source).read_text()))
    assert len(scripts) > 5
    listed = set(ci_profile_digest.profile_files(ROOT))
    assert scripts <= listed, f"add to {LIST}: {sorted(scripts - listed)}"
    assert {source, "projects/jomcgi-site/posts/public_content.py"} <= listed
