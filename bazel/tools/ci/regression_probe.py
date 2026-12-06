"""Run one changed Go or Python test against each implementation in PR CI."""

import ast
import json
import os
import re
import subprocess
import sys
import tempfile
import urllib.request
from pathlib import Path


def git(*args):
    return subprocess.check_output(["git", *args])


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


def select(base):
    paths = git("diff", "--name-only", "-z", base, "HEAD").decode().split("\0")
    behavior = [
        Path(p)
        for p in paths
        if p.endswith((".go", ".py", ".ts", ".tsx", ".js", ".sh", ".rs", ".svelte"))
        and not p.endswith(
            (
                "_test.go",
                "_test.py",
                "_test.sh",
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


def run(root, path, name, target):
    go = path.endswith(".go")
    args = ["-test.run=^" + name + "$", "-test.v"] if go else ["-k", name, "-v"]
    proc = subprocess.run(
        [
            "bazel",
            "test",
            "--config=ci",
            "--test_output=all",
            "--test_sharding_strategy=disabled",
            *["--test_arg=" + arg for arg in args],
            target,
        ],
        cwd=root,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    )
    output = proc.stdout.decode(errors="replace")
    for marker, result in (
        [("--- PASS: ", "pass"), ("--- FAIL: ", "fail")]
        if go
        else [(" PASSED", "pass"), (" FAILED", "fail")]
    ):
        pattern = (
            re.escape(marker + name) + r"\s"
            if go
            else "::" + re.escape(name) + re.escape(marker) + r"\b"
        )
        if re.search(pattern, output) and (result != "pass" or proc.returncode == 0):
            return result
    return "unverified"


def main(base):
    selected = select(base)
    if not selected:
        return
    path, name, line = selected
    if not re.fullmatch(r"[\w./-]+", path):
        return
    package = Path(path).parent
    source = "//" + str(package) + ":" + Path(path).name
    targets = subprocess.check_output(
        ["bazel", "query", f'kind(".*_test rule", rdeps(//{package}:*, {source}, 1))'],
        text=True,
    ).splitlines()
    if not targets:
        return
    head = git("rev-parse", "HEAD").decode().strip()
    head_result = run(".", path, name, targets[0])
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp) / "base"
        git("worktree", "add", "--detach", str(root), base)
        try:
            patch = git("diff", "--binary", base, head, "--", path)
            subprocess.run(["git", "apply", "-"], cwd=root, input=patch, check=True)
            if path.endswith(".go"):
                subprocess.run(
                    [
                        "bazel",
                        "run",
                        "--config=ci",
                        "//:gazelle",
                        "--",
                        "-lang=go",
                        str(package),
                    ],
                    cwd=root,
                    check=True,
                )
            base_result = run(root, path, name, targets[0])
        finally:
            git("worktree", "remove", "--force", str(root))
    repo = "jomcgi-org/homelab"
    receipt = dict(
        context="pr-checks/regression",
        state="success",
        description=f"base {base} {base_result}, head {head_result}: {name}"[:140],
        target_url=f"https://github.com/{repo}/blob/{head}/{path}#L{line}",
    )
    print(json.dumps(receipt), flush=True)
    request = urllib.request.Request(
        f"https://api.github.com/repos/{repo}/statuses/{head}",
        data=json.dumps(receipt).encode(),
        headers={
            "Authorization": "Bearer " + os.environ["GHCR_TOKEN"],
            "Content-Type": "application/json",
        },
    )
    with urllib.request.urlopen(request, timeout=30):
        pass


if __name__ == "__main__":
    main(sys.argv[1])
