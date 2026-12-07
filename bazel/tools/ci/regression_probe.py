"""Run one changed Go or Python test against each implementation in PR CI."""

import ast
import json
import os
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path


def git(*args):
    return subprocess.check_output(["git", "--literal-pathspecs", *args])


def definitions(path, source):
    if path.endswith(".py"):
        return {
            node.name: (node.lineno, ast.dump(node))
            for node in ast.parse(source).body
            if isinstance(node, ast.FunctionDef) and node.name.startswith("test_")
        }
    return {
        match[1]: (source.count("\n", 0, match.start()) + 1, match[0])
        for match in re.finditer(
            r"^func (Test\w+)\([^\n]*\{.*?^\}", source, re.M | re.S
        )
    }


def select(base, head):
    paths = git("diff", "--name-only", "-z", base, head).decode().split("\0")
    behavior = [
        Path(p)
        for p in paths
        if p.endswith((".go", ".py", ".ts", ".tsx", ".js", ".sh", ".rs", ".svelte"))
        and not p.endswith(
            (
                "_test.go",
                "_test.py",
                "_test.sh",
                ".test.tsx",
                ".spec.tsx",
                ".test.jsx",
                ".spec.jsx",
                ".test.ts",
                ".test.js",
                ".spec.ts",
                ".spec.js",
            )
        )
        and not Path(p).name.startswith("test_")
        and not set(Path(p).parts)
        & {
            "chart",
            "charts",
            "docs",
            "test",
            "tests",
            "testdata",
            "fixtures",
            "__tests__",
        }
    ]
    if not behavior:
        return
    for path in sorted(
        paths, key=lambda p: (all(Path(p).parent != f.parent for f in behavior), p)
    ):
        file = Path(path)
        if not file.is_file() or file.is_symlink() or "chart" in file.parts:
            continue
        if not (
            path.endswith(("_test.go", "_test.py"))
            or file.name.startswith("test_")
            and path.endswith(".py")
        ):
            continue
        old = subprocess.run(["git", "show", f"{base}:{path}"], capture_output=True)
        before = definitions(path, old.stdout.decode())
        for name, (line, body) in definitions(path, file.read_text()).items():
            if before.get(name, (0, None))[1] != body:
                return path, name, line


def run(root, path, name, results):
    # Only the test container sees the source. It has no host credentials,
    # network, Docker socket, Actions command files or writable source mount.
    command = [
        "docker",
        "run",
        "--rm",
        "--network=none",
        "--cap-drop=ALL",
        "--security-opt=no-new-privileges",
        "--pids-limit=512",
        "--memory=5g",
        "-v",
        f"{root}:/src:ro",
        "-w",
        "/src",
    ]
    if path.endswith(".py"):
        xml = results / "report.xml"
        xml.unlink(missing_ok=True)
        proc = subprocess.run(
            command
            + [
                "-v",
                f"{results}:/results",
                "regression-pytest",
                "python",
                "-m",
                "pytest",
                "-q",
                path + "::" + name,
                "--rootdir=/src",
                "--junitxml=/results/report.xml",
            ],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        if not xml.is_file() or xml.is_symlink() or xml.stat().st_size > 2**20:
            return "unverified"
        try:
            cases = ET.parse(xml).findall(".//testcase")
        except ET.ParseError:
            return "unverified"
        if (
            len(cases) != 1
            or cases[0].get("classname") != path[:-3].replace("/", ".")
            or cases[0].get("name") != name
        ):
            return "unverified"
        if len(cases[0]) == 0 and proc.returncode == 0:
            return "pass"
        return (
            "fail"
            if proc.returncode == 1 and cases[0].find("failure") is not None
            else "unverified"
        )
    pkg = str(Path(path).parent)
    proc = subprocess.run(
        command
        + [
            "-e",
            "GOTOOLCHAIN=local",
            "regression-go",
            "go",
            "test",
            "-buildvcs=false",
            "-json",
            "-count=1",
            "-run",
            "^" + name + "$",
            "./" + pkg,
        ],
        capture_output=True,
    )
    if (root / "go.mod").is_symlink() or not (root / "go.mod").is_file():
        return "unverified"
    module = re.search(r"(?m)^module\s+(\S+)", (root / "go.mod").read_text())
    if not module:
        return "unverified"
    package = module[1] if pkg == "." else module[1] + "/" + pkg
    actions = []
    for line in proc.stdout.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if event.get("Package") == package and event.get("Test") == name:
            actions.append(event.get("Action"))
    if "run" in actions and actions[-1] == "pass" and proc.returncode == 0:
        return "pass"
    return (
        "fail"
        if "run" in actions and actions[-1] == "fail" and proc.returncode
        else "unverified"
    )


def main(base_tip, head):
    base = git("merge-base", base_tip, head).decode().strip()
    receipt = dict(base=base, head=head)
    # Worktrees hold Git links outside their roots. The container mounts only
    # a worktree and never the trusted workflow checkout or its object store.
    with tempfile.TemporaryDirectory() as tmp:
        tmp = Path(tmp)
        original = Path.cwd()
        for ref, tree in [(head, "head"), (base, "base")]:
            git("worktree", "add", "--detach", str(tmp / tree), ref)
        os.chdir(tmp / "head")
        try:
            selected = select(base, head)
            if selected:
                path, name, line = selected
                # Prepare dependencies from trusted main before mounting either
                # revision. Native node IDs also work for head-only BUILD targets.
                context = tmp / "image"
                context.mkdir()
                if path.endswith(".py"):
                    recipe = "FROM python:3.12-slim\nRUN pip install pytest==9.1.1 pyyaml==6.0.3\n"
                    image = "regression-pytest"
                else:
                    for filename in ["go.mod", "go.sum"]:
                        (context / filename).write_bytes(
                            (original / filename).read_bytes()
                        )
                    recipe = "FROM golang:1.26\nWORKDIR /deps\nCOPY go.mod go.sum ./\nRUN go mod download\n"
                    image = "regression-go"
                (context / "Dockerfile").write_text(recipe)
                subprocess.run(
                    ["docker", "build", "-t", image, str(context)], check=True
                )
                patch = git("diff", "--binary", base, head, "--", path)
                subprocess.run(
                    ["git", "apply", "-"], cwd=tmp / "base", input=patch, check=True
                )
                results = tmp / "results"
                results.mkdir()
                receipt.update(path=path, name=name, line=line)
                for tree in ["head", "base"]:
                    receipt[tree + "Result"] = run(tmp / tree, path, name, results)
        finally:
            os.chdir(original)
            for tree in ["head", "base"]:
                git("worktree", "remove", "--force", str(tmp / tree))
    return receipt


if __name__ == "__main__":
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        print(
            "receipt=" + json.dumps(main(*sys.argv[1:]), ensure_ascii=True), file=output
        )
