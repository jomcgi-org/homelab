"""Exercise selection and run the native pytest comparison in a scratch repo."""

import subprocess
import sys

import pytest

from regression_probe import main, select


def commit(root, files):
    for name, content in files.items():
        path = root / name
        path.parent.mkdir(exist_ok=True, parents=True)
        path.write_text(content)
    subprocess.run(["git", "add", "."], check=True)
    subprocess.run(["git", "commit", "-qm", "fixture"], check=True)
    return subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()


@pytest.fixture
def repo(tmp_path, monkeypatch):
    root = tmp_path / "repo"
    root.mkdir()
    monkeypatch.chdir(root)
    subprocess.run(["git", "init", "-q"], check=True)
    subprocess.run(["git", "config", "user.name", "fixture"], check=True)
    subprocess.run(["git", "config", "user.email", "fixture@example.org"], check=True)
    return root


@pytest.mark.parametrize(
    "path", ["README.md", "projects/p/chart/render.py", "form.test.tsx"]
)
def test_skip(repo, path):
    base = commit(repo, {"README.md": "base"})
    head = commit(
        repo, {path: "changed", "extra_test.go": "func TestExtra(t *testing.T) {\n}\n"}
    )
    assert select(base, head) is None


@pytest.mark.parametrize("expected", ["pass", "fail", "unverified"])
def test_new_python_target_on_both_revisions(repo, monkeypatch, expected):
    # Replace only container launch. Use real Git worktrees and the same pytest
    # node ID, options and JUnit result reader as the workflow.
    execute = subprocess.run

    def native_pytest(args, **kwargs):
        if args[0] != "docker":
            return execute(args, **kwargs)
        if args[1] == "build":
            return subprocess.CompletedProcess(args, 0)
        root = next(v.removesuffix(":/src:ro") for v in args if v.endswith(":/src:ro"))
        results = next(
            v.removesuffix(":/results") for v in args if v.endswith(":/results")
        )
        options = [
            v.replace("--rootdir=/src", "--rootdir=" + root).replace(
                "/results/report.xml", results + "/report.xml"
            )
            for v in args[args.index("python") + 1 :]
        ]
        return execute([sys.executable, *options], cwd=root, **kwargs)

    monkeypatch.setattr(subprocess, "run", native_pytest)
    base = commit(
        repo, {"service.py": "value = 1", "other_test.py": "def test_value(): pass"}
    )
    assertion = {
        "pass": "assert value > 0",
        "fail": "assert value == 2",
        "unverified": "pytest.skip() if value == 1 else None",
    }[expected]
    head = commit(
        repo,
        {
            "service.py": "value = 2",
            "BUILD": 'py_test(name="new_target")',
            "new_test.py": "import pytest\nfrom service import value\ndef test_value():\n    print('test_value PASSED')\n    "
            + assertion,
        },
    )
    result = main(base, head)
    assert result == dict(
        base=base,
        head=head,
        path="new_test.py",
        name="test_value",
        line=3,
        baseResult=expected,
        headResult="pass",
    )


def test_go_output_from_other_test_cannot_supply_pass(tmp_path, monkeypatch):
    from regression_probe import run

    (tmp_path / "go.mod").write_text("module example.org/sample\n")
    events = [
        '{"Action":"run","Package":"example.org/sample/pkg","Test":"TestSelected"}',
        '{"Action":"output","Package":"example.org/sample/pkg","Test":"TestSelected","Output":"--- PASS: TestSelected"}',
        '{"Action":"pass","Package":"example.org/sample/other","Test":"TestSelected"}',
        '{"Action":"skip","Package":"example.org/sample/pkg","Test":"TestSelected"}',
    ]
    monkeypatch.setattr(
        subprocess,
        "run",
        lambda *args, **kwargs: subprocess.CompletedProcess(
            args, 0, "\n".join(events).encode()
        ),
    )
    assert run(tmp_path, "pkg/sample_test.go", "TestSelected", tmp_path) == "unverified"
    events.append(
        '{"Action":"pass","Package":"example.org/sample/pkg","Test":"TestSelected"}'
    )
    assert run(tmp_path, "pkg/sample_test.go", "TestSelected", tmp_path) == "pass"
