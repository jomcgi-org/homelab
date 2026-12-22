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


@pytest.mark.parametrize(
    "expected", ["pass", "fail", "unverified", "ambiguous", "unknown_data"]
)
def test_new_python_target_on_both_revisions(repo, monkeypatch, expected):
    # Replace only container launch. Use real Git worktrees and the same pytest
    # node ID and options as the workflow. Exit status is observable only here.
    execute = subprocess.run

    def native_pytest(args, **kwargs):
        if args[0] != "docker":
            return execute(args, **kwargs)
        if args[1] == "build":
            return subprocess.CompletedProcess(args, 0)
        root = next(v.removesuffix(":/src:ro") for v in args if v.endswith(":/src:ro"))
        options = args[args.index("python") + 1 :]
        result = execute([sys.executable, *options], cwd=root, **kwargs)
        observed.append(result.returncode)
        return result

    observed = []

    monkeypatch.setattr(subprocess, "run", native_pytest)
    base = commit(
        repo, {"service.py": "value = 1", "other_test.py": "def test_value(): pass"}
    )
    assertion = {
        "pass": "assert value > 0",
        "fail": "assert value == 2",
        "unknown_data": "assert open('assets/payload.json').read() == '{}'",
        "ambiguous": "from helper import check; assert check",
        "unverified": "pytest.skip() if value == 1 else None",
    }[expected]
    head = commit(
        repo,
        {
            "service.py": "value = 2",
            **(
                {
                    "assets/payload.json": "{}",
                    "assets/BUILD": 'filegroup(name="runtime", data=select({":enabled": ["payload.json"], "//conditions:default": []}))',
                }
                if expected == "unknown_data"
                else {}
            ),
            **({"helper.py": "check = True"} if expected == "ambiguous" else {}),
            "BUILD": 'py_library(name="service", srcs=["service.py"])\npy_test(name="new_target", data=["sample.txt"])',
            "sample.txt": "payload",
            "new_test.py": "import pytest\nfrom service import value\n@pytest.mark.parametrize('case', [1, 2])\ndef test_value(case):\n    assert open('sample.txt').read() == 'payload'\n    "
            + assertion,
        },
    )
    result = main(base, head)
    assert observed == [
        0,
        1 if expected in ("fail", "ambiguous", "unknown_data") else 0,
    ]
    assert result == dict(
        base=base,
        head=head,
        path="new_test.py",
        name="test_value",
        line=4,
        baseResult=(
            "unverified"
            if expected in ("unverified", "ambiguous", "unknown_data")
            else "reported-" + expected
        ),
        headResult="reported-pass",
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
    included = (
        b'{"ImportPath":"example.org/sample/pkg","TestGoFiles":["sample_test.go"]}'
    )

    def launch(args, **kwargs):
        go_args = args[args.index("go") + 1 :]
        if go_args[0] == "list":
            return subprocess.CompletedProcess(args, 0, included)
        assert go_args[0] == "test"
        assert go_args[-3:] == ["-run", "^TestSelected$", "./pkg"]
        return subprocess.CompletedProcess(args, 0, "\n".join(events).encode())

    monkeypatch.setattr(subprocess, "run", launch)
    assert run(tmp_path, "pkg/sample_test.go", "TestSelected") == "unverified"
    events.append(
        '{"Action":"pass","Package":"example.org/sample/pkg","Test":"TestSelected"}'
    )
    assert run(tmp_path, "pkg/sample_test.go", "TestSelected") == "reported-pass"
    included = b'{"ImportPath":"example.org/sample/pkg","TestGoFiles":["linux_test.go"],"IgnoredGoFiles":["sample_test.go"]}'
    assert run(tmp_path, "pkg/sample_test.go", "TestSelected") == "unverified"


@pytest.mark.parametrize("selected", ["sample_test.go", "external_test.go"])
def test_go_duplicate_name_skips_execution(tmp_path, monkeypatch, selected):
    from regression_probe import run

    pkg = tmp_path / "pkg"
    pkg.mkdir()
    for filename, package in [
        ("sample_test.go", "pkg"),
        ("external_test.go", "pkg_test"),
    ]:
        (pkg / filename).write_text(
            f'package {package}\nimport "testing"\nfunc TestSelected(t *testing.T) {{}}\n'
        )

    def list_package(args, **kwargs):
        assert args[-4:] == ["go", "list", "-json", "./pkg"]
        return subprocess.CompletedProcess(
            args,
            0,
            b'{"ImportPath":"example.org/pkg","TestGoFiles":["sample_test.go"],"XTestGoFiles":["external_test.go"]}',
        )

    monkeypatch.setattr(subprocess, "run", list_package)
    assert run(tmp_path, f"pkg/{selected}", "TestSelected") == "unverified"


def test_only_library_does_not_trigger_comparison(repo):
    build = 'go_library(name="helpers", testonly=True, srcs=["wire.go"])'
    base = commit(repo, {"sim/BUILD": build, "sim/wire.go": "package sim"})
    head = commit(
        repo,
        {
            "sim/wire.go": "package sim\nvar x int",
            "probe_test.go": "func TestProbe(t *testing.T) {\n}\n",
        },
    )
    assert select(base, head) is None


def test_production_ownership_removed_at_head(repo):
    prod = 'go_library(name="lib", srcs=["wire.go"])'
    helper = 'go_library(name="testing",testonly=True,srcs=glob(["*.go"]))'
    base = commit(
        repo, {"sim/BUILD": prod + "\n" + helper, "sim/wire.go": "package sim"}
    )
    head = commit(
        repo,
        {
            "sim/BUILD": helper,
            "sim/wire.go": "package sim\nvar x int",
            "probe_test.go": "func TestProbe(t *testing.T) {\n}\n",
        },
    )
    assert select(base, head)[1] == "TestProbe"
    later = commit(
        repo,
        {
            "sim/wire.go": "package sim\nvar y int",
            "probe_test.go": "func TestProbe(t *testing.T) {\n t.Log(1)\n}\n",
        },
    )
    assert select(head, later) is None


def test_go_definition_boundary(repo):
    first = "func TestFirst(t *testing.T) {}\n"
    base = commit(repo, {"svc.go": "package svc", "svc_test.go": first})
    head = commit(
        repo,
        {
            "svc.go": "package svc\nvar X int",
            "svc_test.go": first + "func TestSecond(t *testing.T) {\n}\n",
        },
    )
    assert select(base, head)[1] == "TestSecond"


def test_vitest_fixture_and_behavior(repo):
    build = """_TEST = ["fixtures.js", "*.test.js"]
js_library(name="src", srcs=glob(["*.js"], exclude=_TEST) + ["index.html"])
js_library(name="test_src", srcs=glob(_TEST) + ["config.js"])
vitest_bin.vitest_test(name="test", data=[":test_src"])
"""
    base = commit(repo, {"BUILD": build, "fixtures.js": "", "app.js": ""})
    test = 'it("renders a view", () => {\n  expect(view()).toBe(true);\n});'
    head = commit(repo, {"app.test.js": test, "fixtures.js": "changed"})
    assert select(base, head) is None
    prod = commit(repo, {"app.js": "export function view() {return true;}"})
    assert select(base, prod) == ("app.test.js", "renders a view", 1)


def test_vitest_result_names_selected_file_and_case(repo, monkeypatch):
    import json
    from regression_probe import run

    (repo / "package.json").write_text("{}")
    assertion = {"title": "renders a view", "status": "passed"}
    suite = {"name": "/tmp/project/app.test.js", "assertionResults": [assertion]}

    def launch(args, **kwargs):
        assert "--network=none" in args
        assert args[-2:] == ["app.test.js", r"renders\ a\ view$"]
        return subprocess.CompletedProcess(
            args, 0, json.dumps({"testResults": [suite]}).encode()
        )

    monkeypatch.setattr(subprocess, "run", launch)
    assert run(repo, "app.test.js", "renders a view") == "reported-pass"
    assertion["title"] = "another case"
    assert run(repo, "app.test.js", "renders a view") == "unverified"


def test_vitest_report_is_read_from_a_file(repo, monkeypatch, tmp_path_factory):
    """Vitest 5 prints a notice, not the JSON report, on stdout."""
    from regression_probe import run

    (repo / "package.json").write_text("{}")
    box = tmp_path_factory.mktemp("container")
    (box / "tmp").mkdir()
    vitest = box / "deps/node_modules/.bin/vitest"
    vitest.parent.mkdir(parents=True)
    vitest.write_text(
        """#!/bin/sh
report=default.json
for arg; do case $arg in --outputFile=*) report=${arg#*=} ;; esac; done
cat > "$report" <<'JSON'
{"testResults": [{"name": "/tmp/project/app.test.js", "assertionResults":
  [{"title": "renders a view", "status": "failed"}]}]}
JSON
echo "JSON report written to $report"
exit 1
"""
    )
    vitest.chmod(0o755)
    real_run = subprocess.run

    def launch(args, **kwargs):
        script = args[args.index("sh") :]
        for path, host in (("/tmp/", box / "tmp"), ("/deps/", box / "deps")):
            script[2] = script[2].replace(path, f"{host}/")
        script[2] = script[2].replace("/src/", f"{repo}/")
        return real_run(script, **kwargs)

    monkeypatch.setattr(subprocess, "run", launch)
    assert run(repo, "app.test.js", "renders a view") == "reported-fail"


def test_preview_config_used_only_by_fixture_build(repo):
    build = """js_library(name="preview_src", srcs=["vite.preview.config.ts"])
js_run_binary(name="preview", srcs=[":preview_src"])
build_test(name="preview_test", targets=[":preview"])
"""
    base = commit(repo, {"BUILD": build, "vite.preview.config.ts": "old"})
    head = commit(
        repo,
        {"vite.preview.config.ts": "new", "view.test.ts": 'it("renders", () => {});'},
    )
    assert select(base, head) is None


def test_fallback_entry_point_uses_workflow_at_base(repo):
    from pathlib import Path
    import regression_probe

    driver = str(Path(regression_probe.__file__).resolve())
    before = commit(repo, {"README.md": "before"})
    installed = commit(
        repo, {".github/workflows/regression-comparison.yml": "name: comparison"}
    )
    assert "Unattested PR CI comparison" in subprocess.check_output(
        [sys.executable, driver, before], text=True
    )
    assert subprocess.check_output([sys.executable, driver, installed]) == b""


def test_data_only_change_skips_comparison(repo):
    build = 'py_test(name="suite", data=["helper.py"])'
    base = commit(repo, {"BUILD": build, "helper.py": "old"})
    head = commit(
        repo, {"helper.py": "new", "suite_test.py": "def test_behavior(): pass"}
    )
    assert select(base, head) is None


def test_ambiguous_asset_prevents_base_attribution(repo):
    from regression_probe import comparison_inputs

    base = commit(repo, {"config.json": "1"})
    head = commit(repo, {"config.json": "2", "suite_test.py": "def test_it(): pass"})
    assert comparison_inputs(base, head, "suite_test.py") == (["suite_test.py"], False)
