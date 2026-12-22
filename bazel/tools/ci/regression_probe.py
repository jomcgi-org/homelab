"""Run one changed Go, Python or Vitest test against each implementation in PR CI."""

import fnmatch
from functools import lru_cache
import ast
import json
import os
import re
import subprocess
import sys
import tempfile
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
    # Balance declaration delimiters after masking literals and comments. Keep
    # offsets so the receipt can identify the declaration in the head blob.
    literals = re.compile(
        r"""//[^\n]*|/\*[\s\S]*?\*/|`(?:\\[\s\S]|[^`\\])*`|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'"""
    )
    masked = literals.sub(lambda m: re.sub(r"[^\n]", " ", m[0]), source)
    result = {}
    if path.endswith(".go"):
        declarations = re.finditer(r"(?m)^func\s+(Test\w+)\s*\([^)]*\)\s*\{", masked)
        opening, closing = "{", "}"
    else:
        declarations = re.finditer(
            r"""(?m)^[ \t]*(?:it|test)\((["'])([^\r\n]{1,200}?)\1,""", source
        )
        opening, closing = "(", ")"
    duplicates = set()
    for match in declarations:
        if not masked[match.start() : match.end()].strip():
            continue
        name = match[1] if path.endswith(".go") else match[2]
        depth = 1
        for delimiter in re.finditer(
            "[" + opening + closing + "]", masked[match.end() :]
        ):
            depth += 1 if delimiter[0] == opening else -1
            if depth == 0:
                if name in result:
                    duplicates.add(name)
                result[name] = (
                    source.count("\n", 0, match.start()) + 1,
                    source[match.start() : match.end() + delimiter.end()],
                )
                break
    for name in duplicates:
        del result[name]
    return result


JS_TEST = re.compile(r"\.(?:spec|test)\.[jt]sx?$")


@lru_cache(maxsize=256)
def build_rules(revision, directory):
    for filename in ("BUILD.bazel", "BUILD"):
        label = (directory / filename).as_posix()
        blob = subprocess.run(
            ["git", "show", f"{revision}:{label}"], capture_output=True
        )
        if blob.returncode == 0:
            try:
                return ast.parse(blob.stdout).body
            except (SyntaxError, ValueError):
                return []
    return None


@lru_cache(maxsize=1024)
def matches_glob(pattern, path):
    parts, _, tail = pattern.partition("/")
    if parts == "**":
        return (
            not tail
            or matches_glob(tail, path)
            or ("/" in path and matches_glob(pattern, path.split("/", 1)[1]))
        )
    first, _, rest = path.partition("/")
    return fnmatch.fnmatchcase(first, parts) and (
        matches_glob(tail, rest) if tail else not rest
    )


def owns(sources, relative, constants):
    if isinstance(sources, ast.BinOp) and isinstance(sources.op, ast.Add):
        sides = [owns(v, relative, constants) for v in (sources.left, sources.right)]
        return True if True in sides else None if None in sides else False

    def values(node):
        if isinstance(node, ast.Name):
            node = constants[node.id]
        return ast.literal_eval(node)

    if isinstance(sources, ast.List):
        if any(
            getattr(item, "value", None) in (relative, ":" + relative)
            for item in sources.elts
        ):
            return True
        return (
            False
            if all(isinstance(item, ast.Constant) for item in sources.elts)
            else None
        )
    if (
        isinstance(sources, ast.Call)
        and isinstance(sources.func, ast.Name)
        and sources.func.id == "glob"
        and len(sources.args) == 1
    ):
        try:
            include = values(sources.args[0])
            exclude = next(
                (values(k.value) for k in sources.keywords if k.arg == "exclude"),
                [],
            )
            return any(matches_glob(p, relative) for p in include) and not any(
                matches_glob(p, relative) for p in exclude
            )
        except (ValueError, KeyError, TypeError, AttributeError):
            return None
    return None


UNRESOLVED_OWNER = object()


def test_only_source(path, revision):
    if subprocess.run(
        ["git", "cat-file", "-e", f"{revision}:{path}"], stderr=subprocess.DEVNULL
    ).returncode:
        return True  # The file cannot have a production owner in this revision.
    for directory in path.parents:
        declarations = build_rules(revision, directory)
        if declarations is None:
            continue
        relative = path.relative_to(directory).as_posix()
        owners = []
        default = False
        constants = {
            stmt.targets[0].id: stmt.value
            for stmt in declarations
            if isinstance(stmt, ast.Assign) and isinstance(stmt.targets[0], ast.Name)
        }
        consumers = {}
        terminal_tests = set()
        private_targets = set()
        for stmt in declarations:
            if not isinstance(stmt, ast.Expr) or not isinstance(stmt.value, ast.Call):
                continue
            call = stmt.value
            attrs = {attr.arg: attr.value for attr in call.keywords}
            name = getattr(attrs.get("name"), "value", None)
            if not isinstance(name, str):
                continue
            label = ":" + name
            if ast.unparse(call.func).endswith("_test"):
                terminal_tests.add(label)
            if "visibility" not in attrs:
                private_targets.add(label)
            for attr in call.keywords:
                if attr.arg in ("srcs", "deps", "data", "targets", "tool"):
                    for item in ast.walk(attr.value):
                        value = getattr(item, "value", None)
                        if isinstance(value, str) and value.startswith(":"):
                            consumers.setdefault(value, set()).add(label)

        def only_test_consumers(label, seen):
            if label in terminal_tests:
                return True
            users = consumers.get(label)
            return bool(
                users
                and label in private_targets
                and label not in seen
                and all(only_test_consumers(user, seen | {label}) for user in users)
            )

        for stmt in declarations:
            if not isinstance(stmt, ast.Expr) or not isinstance(stmt.value, ast.Call):
                continue
            call = stmt.value
            rule = ast.unparse(call.func)
            attrs = {k.arg: k.value for k in call.keywords}
            if rule == "package":
                default = getattr(attrs.get("default_testonly"), "value", False)
            matches = [
                owns(attrs[attr], relative, constants)
                for attr in ("srcs", "data")
                if attr in attrs
            ]
            match = True if True in matches else None if None in matches else False
            if (
                match is None
                and not rule.endswith("_test")
                and not getattr(attrs.get("testonly"), "value", default)
            ):
                return UNRESOLVED_OWNER
            if match:
                label = ":" + str(getattr(attrs.get("name"), "value", ""))
                owners.append(
                    (
                        rule in ("js_library", "filegroup")
                        and only_test_consumers(label, set())
                    )
                    or rule.endswith("_test")
                    or getattr(attrs.get("testonly"), "value", default)
                )
        return all(owners) if owners else (True if default else None)
    return None


def changed_paths(base, head):
    return (
        git("diff", "--no-renames", "--name-only", "-z", base, head)
        .decode()
        .split("\0")[:-1]
    )


IMPLEMENTATION_SUFFIXES = (
    ".go",
    ".py",
    ".ts",
    ".tsx",
    ".js",
    ".jsx",
    ".sh",
    ".rs",
    ".svelte",
)


def comparison_inputs(base, head, selected):
    overlay = [selected]
    complete = True
    for path in changed_paths(base, head):
        if path == selected:
            continue
        file = Path(path)
        owners = [test_only_source(file, rev) for rev in (base, head)]
        conventional = (
            bool(
                set(file.parts)
                & {"testdata", "fixtures", "__fixtures__", "tests", "__tests__"}
            )
            or file.name == "conftest.py"
            or file.name.startswith("test_")
            or file.name.endswith(("_test.py", "_test.go"))
            or JS_TEST.search(path)
        )
        if UNRESOLVED_OWNER in owners:
            complete = False
            continue
        if all(owners) or (conventional and False not in owners):
            overlay.append(path)
        elif conventional or (
            file.name not in ("BUILD", "BUILD.bazel")
            and None in owners
            and False not in owners
        ):
            # A changed asset without exclusive test ownership could be
            # implementation data or an input to this test. Keep the base
            # intact and decline to attribute a result to it.
            complete = False
    return overlay, complete


def select(base, head):
    paths = changed_paths(base, head)
    behavior = [
        Path(p)
        for p in paths
        if p.endswith(IMPLEMENTATION_SUFFIXES)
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
        and Path(p).name != "conftest.py"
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
        and not all(test_only_source(Path(p), rev) is True for rev in (base, head))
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
            JS_TEST.search(path)
            or path.endswith(("_test.go", "_test.py"))
            or file.name.startswith("test_")
            and path.endswith(".py")
        ):
            continue
        old = subprocess.run(["git", "show", f"{base}:{path}"], capture_output=True)
        before = definitions(path, old.stdout.decode())
        for name, (line, body) in definitions(path, file.read_text()).items():
            if before.get(name, (0, None))[1] != body:
                return path, name, line


def run(root, path, name):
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
    if container := os.environ.get("REGRESSION_CONTAINER_NAME"):
        command.extend(["--name", container])
    if path.endswith(".py"):
        proc = subprocess.run(
            command
            + [
                "regression-pytest",
                "python",
                "-m",
                "pytest",
                "-v",
                "--color=no",
                "--rootdir=.",
                "./" + path + "::" + name,
            ],
            capture_output=True,
        )
        # Runner output can describe a pass, but cannot attest it.
        node = re.escape(path + "::" + name)
        outcomes = re.findall(
            r"(?m)^"
            + node
            + r"(?:\[[^\n]*\])? (PASSED|FAILED|SKIPPED|XFAIL|XPASS|ERROR)\b",
            proc.stdout.decode(errors="replace"),
        )
        if outcomes and set(outcomes) == {"PASSED"} and proc.returncode == 0:
            return "reported-pass"
        if "FAILED" in outcomes and proc.returncode == 1:
            return "reported-fail"
        return "unverified"
    if JS_TEST.search(path):
        package = next(
            (d for d in Path(path).parents if (root / d / "package.json").is_file()),
            None,
        )
        if package is None:
            return "unverified"
        relative = Path(path).relative_to(package)
        proc = subprocess.run(
            command
            + [
                "regression-vitest",
                "sh",
                "-ec",
                'mkdir /tmp/project; cp -R "/src/$1/." /tmp/project/; cd /tmp/project; ln -s /deps/node_modules node_modules; status=0; ./node_modules/.bin/vitest run "./$2" -t "$3" --reporter=json --outputFile=/tmp/report.json >&2 || status=$?; cat /tmp/report.json; exit "$status"',
                "vitest",
                str(package),
                str(relative),
                re.escape(name) + "$",
            ],
            capture_output=True,
        )
        try:
            suites = json.loads(proc.stdout)["testResults"]
            statuses = [
                a["status"]
                for suite in suites
                if suite["name"] == "/tmp/project/" + str(relative)
                for a in suite["assertionResults"]
                if a["title"] == name
            ]
        except (ValueError, KeyError, TypeError):
            return "unverified"
        if statuses == ["passed"] and proc.returncode == 0:
            return "reported-pass"
        if statuses == ["failed"] and proc.returncode == 1:
            return "reported-fail"
        return "unverified"
    pkg = str(Path(path).parent)
    driver = command + ["-e", "GOTOOLCHAIN=local", "regression-go", "go"]
    listed = subprocess.run(driver + ["list", "-json", "./" + pkg], capture_output=True)
    if listed.returncode:
        return "unverified"
    package_info = json.loads(listed.stdout)
    included = package_info.get("TestGoFiles", []) + package_info.get(
        "XTestGoFiles", []
    )
    if Path(path).name not in included:
        return "unverified"
    # Internal and external test packages can each define the same test name.
    for filename in included:
        if filename != Path(path).name:
            other = root / pkg / filename
            if other.is_symlink() or re.search(
                r"(?m)^\s*func\s+" + re.escape(name) + r"\s*\(", other.read_text()
            ):
                return "unverified"
    proc = subprocess.run(
        driver
        + [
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
    package = package_info["ImportPath"]
    actions = []
    for line in proc.stdout.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if event.get("Package") == package and event.get("Test") == name:
            actions.append(event.get("Action"))
    if "run" in actions and actions[-1] == "pass" and proc.returncode == 0:
        return "reported-pass"
    return (
        "reported-fail"
        if "run" in actions and actions[-1] == "fail" and proc.returncode
        else "unverified"
    )


# invariant: CI-REGRESSION-1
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
                elif JS_TEST.search(path):
                    # Resolve only a manifest from the trusted base tip for dependency setup.
                    for directory in Path(path).parents:
                        manifest = subprocess.run(
                            ["git", "show", f"{base_tip}:{directory / 'package.json'}"],
                            capture_output=True,
                        )
                        if manifest.returncode == 0:
                            break
                    if manifest.returncode or "vitest" not in json.loads(
                        manifest.stdout
                    ).get("devDependencies", {}):
                        return receipt
                    (context / "package.json").write_bytes(manifest.stdout)
                    recipe = "FROM node:22\nWORKDIR /deps\nCOPY package.json ./\nRUN npm install --ignore-scripts --legacy-peer-deps\n"
                    image = "regression-vitest"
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
                inputs, complete = comparison_inputs(base, head, path)
                patch = git(
                    "diff", "--no-renames", "--binary", base, head, "--", *inputs
                )
                subprocess.run(
                    ["git", "apply", "-"], cwd=tmp / "base", input=patch, check=True
                )
                receipt.update(path=path, name=name, line=line)
                for tree in ["head", "base"]:
                    outcome = run(tmp / tree, path, name)
                    receipt[tree + "Result"] = (
                        "unverified" if tree == "base" and not complete else outcome
                    )
        finally:
            os.chdir(original)
            for tree in ["head", "base"]:
                git("worktree", "remove", "--force", str(tmp / tree))
    return receipt


if __name__ == "__main__":
    if len(sys.argv) == 2:
        base = sys.argv[1]
        # Once installed, the base-controlled workflow owns the comparison.
        workflow = ".github/workflows/regression-comparison.yml"
        if subprocess.run(
            ["git", "cat-file", "-e", f"{base}:{workflow}"], stderr=subprocess.DEVNULL
        ).returncode:
            head = git("rev-parse", "HEAD").decode().strip()
            print("Unattested PR CI comparison: " + json.dumps(main(base, head)))
    else:
        with open(os.environ["GITHUB_OUTPUT"], "a") as output:
            print(
                "receipt=" + json.dumps(main(*sys.argv[1:]), ensure_ascii=True),
                file=output,
            )
