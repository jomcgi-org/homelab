"""Audit a change to a TLA+ spec, its configs, its BUILD file or its anchors.

The deterministic tier is the authority. It compares base and head and
reports weaker models: removed or changed invariants, dropped tlc_test
targets, dropped expect = "fail" checks, smaller model bounds and manifest
drift. The clef-flash tier adds a triage label to changed hunks of anchored
source files. It reads no deterministic finding and removes none.
"""

from __future__ import annotations

import argparse
import ast
import difflib
import json
import os
import re
import subprocess
import sys
from pathlib import Path
from typing import Any

from preflight import workers_ai

VERSION = 1
QUESTIONS = [
    "changes_state_transition",
    "changes_error_handling",
    "changes_timer_or_bound",
]
TRIAGE_SUFFIXES = (".go", ".py", ".ts", ".tsx")
HUNK_BYTES = 6000
TEXT_LIMIT = 2000
LOCK_NAME = "tla-manifest.lock.json"
# The `change` values of `bazel/tla/drift.py pr-drift`.
DRIFT_CHANGES = ("body", "callee", "missing", "anchor-removed", "manifest-removed")

_CFG_SECTIONS = {
    "SPECIFICATION", "INIT", "NEXT", "INVARIANT", "INVARIANTS", "PROPERTY",
    "PROPERTIES", "CONSTANT", "CONSTANTS", "CONSTRAINT", "CONSTRAINTS",
    "ACTION_CONSTRAINT", "ACTION_CONSTRAINTS", "SYMMETRY", "VIEW",
    "CHECK_DEADLOCK", "ALIAS", "POSTCONDITION",
}  # fmt: skip
_CFG_PLURALS = {
    "INVARIANTS": "INVARIANT",
    "PROPERTIES": "PROPERTY",
    "CONSTANTS": "CONSTANT",
    "CONSTRAINTS": "CONSTRAINT",
    "ACTION_CONSTRAINT": "CONSTRAINT",
    "ACTION_CONSTRAINTS": "CONSTRAINT",
}
_TLA_DEF = re.compile(r"^(?:LOCAL\s+)?([A-Za-z_]\w*)\s*(\([^)]*\))?\s*==")
_TLA_STOP = re.compile(
    r"^(={4,}|-{4,}|(VARIABLES?|CONSTANTS?|ASSUME|ASSUMPTION|AXIOM|THEOREM|LEMMA"
    r"|INSTANCE|RECURSIVE|EXTENDS|USE|HIDE)\b)"
)


# --- diff sources ---------------------------------------------------------


class SnapshotDiff:
    """Base and head as two {path: text} snapshots. Tests inject this."""

    def __init__(self, base: dict[str, str], head: dict[str, str]) -> None:
        self._sides = {"base": base, "head": head}

    def paths(self, side: str) -> list[str]:
        return sorted(self._sides[side])

    def read(self, side: str, path: str) -> str | None:
        return self._sides[side].get(path)

    def changed(self) -> list[str]:
        base, head = self._sides["base"], self._sides["head"]
        return sorted(
            p for p in base.keys() | head.keys() if base.get(p) != head.get(p)
        )


def directory_diff(base: Path, head: Path) -> SnapshotDiff:
    """Two directory trees as a SnapshotDiff."""

    def fail(error: OSError) -> None:
        raise error

    def load(root: Path) -> dict[str, str]:
        files = {}
        for directory, subdirs, names in os.walk(root, onerror=fail):
            subdirs[:] = [d for d in subdirs if d != ".git"]
            for name in names:
                path = Path(directory) / name
                files[path.relative_to(root).as_posix()] = path.read_text(
                    encoding="utf-8", errors="replace"
                )
        return files

    return SnapshotDiff(load(base), load(head))


class GitDiff:
    """What a merge of `head` into `base` changes.

    Work that only `base` has is no removal, and its new checks count.
    """

    def __init__(self, repo: Path, base: str, head: str) -> None:
        self._repo = repo
        # The exit code is 1 for a conflict, and the output names the files.
        merged = self._git("merge-tree", "--write-tree", "--name-only", base, head)
        self._revs = {"base": base, "head": merged.decode().split()[0]}
        self._paths: dict[str, list[str]] = {}
        self._known: dict[str, set[str]] = {}

    def _git(self, *args: str) -> bytes:
        return subprocess.run(
            ["git", "-C", str(self._repo), *args],
            capture_output=True,
            check=True,
            timeout=120,
        ).stdout

    def paths(self, side: str) -> list[str]:
        if side not in self._paths:
            # `git diff` prints paths from the root, and `git ls-tree` does not.
            out = self._git(
                "ls-tree", "-r", "--full-tree", "--name-only", "-z", self._revs[side]
            )
            self._paths[side] = sorted(os.fsdecode(p) for p in out.split(b"\0") if p)
            self._known[side] = set(self._paths[side])
        return self._paths[side]

    def read(self, side: str, path: str) -> str | None:
        self.paths(side)
        if path not in self._known[side]:
            return None
        return self._git("show", f"{self._revs[side]}:{path}").decode(
            "utf-8", errors="replace"
        )

    def changed(self) -> list[str]:
        out = self._git(
            "diff",
            "--name-only",
            "--no-relative",
            "--no-renames",
            "-z",
            self._revs["base"],
            self._revs["head"],
        )
        return sorted(os.fsdecode(p) for p in out.split(b"\0") if p)


# --- TLC config -----------------------------------------------------------


def _strip_tla_comments(text: str) -> str:
    text = re.sub(r"\(\*.*?\*\)", lambda m: "\n" * m[0].count("\n"), text, flags=re.S)
    return re.sub(r"\\\*.*", "", text)


def is_tlc_cfg(text: str | None) -> bool:
    return bool(text) and any(
        line.split()[0] in _CFG_SECTIONS
        for line in _strip_tla_comments(text).splitlines()
        if line.strip() and not line[0].isspace()
    )


def parse_cfg(text: str) -> dict[str, Any]:
    """Invariant names, property names and constant values of a TLC config."""
    sections: dict[str, list[str]] = {}
    current = None
    for line in _strip_tla_comments(text).splitlines():
        words = line.split()
        if not words:
            continue
        if words[0] in _CFG_SECTIONS:
            current = _CFG_PLURALS.get(words[0], words[0])
            words = words[1:]
        if current:
            sections.setdefault(current, []).extend(words)
    body = " ".join(sections.get("CONSTANT", []))
    marks = list(re.finditer(r"([A-Za-z_]\w*)\s*(<-|=)\s*", body))
    constants = {}
    for index, mark in enumerate(marks):
        end = marks[index + 1].start() if index + 1 < len(marks) else len(body)
        constants[mark[1]] = body[mark.end() : end].strip()
    return {
        "invariants": set(sections.get("INVARIANT", [])),
        "properties": set(sections.get("PROPERTY", [])),
        "constraints": set(sections.get("CONSTRAINT", [])),
        "constants": constants,
    }


def _bound(value: str) -> int | None:
    """The size of a numeric, set or range constant. None for other values."""
    value = value.strip()
    if re.fullmatch(r"-?\d+", value):
        return int(value)
    if value.startswith("{") and value.endswith("}"):
        inner = value[1:-1].strip()
        return len([item for item in inner.split(",") if item.strip()]) if inner else 0
    span = re.fullmatch(r"(-?\d+)\s*\.\.\s*(-?\d+)", value)
    if span:
        return max(int(span[2]) - int(span[1]) + 1, 0)
    return None


# --- TLA+ operators -------------------------------------------------------


def parse_operators(text: str) -> dict[str, str]:
    """Top-level operator definitions, with comments and layout removed."""
    operators: dict[str, list[str]] = {}
    current = None
    for line in _strip_tla_comments(text).splitlines():
        definition = _TLA_DEF.match(line)
        if definition:
            current = definition[1]
            operators[current] = [
                (definition[2] or "") + " == " + line[definition.end() :]
            ]
        elif _TLA_STOP.match(line):
            current = None
        elif current:
            operators[current].append(line)
    return {name: " ".join(" ".join(body).split()) for name, body in operators.items()}


def _closure(names: set[str], operators: dict[str, str]) -> dict[str, str]:
    """Each operator an invariant reaches, mapped to the invariant that reaches it."""
    reached: dict[str, str] = {}
    queue = [(name, name) for name in sorted(names) if name in operators]
    while queue:
        name, origin = queue.pop(0)
        if name in reached:
            continue
        reached[name] = origin
        for token in sorted(set(re.findall(r"[A-Za-z_]\w*", operators[name]))):
            if token in operators and token not in reached:
                queue.append((token, origin))
    return reached


# --- tlc_test targets -----------------------------------------------------

# Bounds for a BUILD file that may be hostile. Over a bound, the file is
# unreadable, which is a finding.
BUILD_BYTES = 16 * 1024
EXPANSION_ITEMS = 4000
STRING_CHARS = 4096
_ATTRS = ("name", "expect", "cfg", "invariant", "spec", "tags")
_DECLARES = ("tlc_test", "tla_spec_tests")
_UNKNOWN = object()


class _Unreadable(Exception):
    pass


class _Reader:
    """Reads tlc_test targets from the literal subset of Starlark.

    It reads direct tlc_test(...) calls and the `tests` list of dicts of
    tla_spec_tests(...) (//bazel/tla:lint.bzl). It evaluates constants,
    names bound at the top level, lists, dicts, `+`, `%` with %s and %d, and
    list comprehensions over literal lists. It runs no code.
    """

    def __init__(self) -> None:
        self.budget = EXPANSION_ITEMS
        self.targets: dict[str, dict[str, str]] = {}

    def spend(self, count: int = 1) -> None:
        self.budget -= count
        if self.budget < 0:
            raise _Unreadable("expansion limit")

    def value(self, node: ast.AST, env: dict[str, Any]) -> Any:
        if isinstance(node, ast.Constant):
            return node.value
        if isinstance(node, ast.Name):
            return env.get(node.id, _UNKNOWN)
        if isinstance(node, (ast.Tuple, ast.List)):
            self.spend(len(node.elts))
            items = [self.value(item, env) for item in node.elts]
            return _UNKNOWN if any(item is _UNKNOWN for item in items) else items
        if isinstance(node, ast.Dict):
            self.spend(len(node.keys))
            out = {}
            for key, item in zip(node.keys, node.values):
                name = self.value(key, env) if key is not None else _UNKNOWN
                if not isinstance(name, str):
                    return _UNKNOWN
                found = self.value(item, env)
                out[name] = (
                    "<expr> " + ast.unparse(item)[:200] if found is _UNKNOWN else found
                )
            return out
        if isinstance(node, ast.ListComp):
            if any(generator.ifs for generator in node.generators):
                return _UNKNOWN
            scopes = self.scopes(node.generators, env)
            if scopes is None:
                return _UNKNOWN
            items = [self.value(node.elt, scope) for scope in scopes]
            return _UNKNOWN if any(item is _UNKNOWN for item in items) else items
        if isinstance(node, ast.BinOp) and isinstance(node.op, (ast.Mod, ast.Add)):
            left, right = self.value(node.left, env), self.value(node.right, env)
            if isinstance(node.op, ast.Add):
                if isinstance(left, list) and isinstance(right, list):
                    self.spend(len(left) + len(right))
                    return left + right
                if isinstance(left, str) and isinstance(right, str):
                    self.short(left, right)
                    return left + right
                return _UNKNOWN
            parts = right if isinstance(right, list) else [right]
            if (
                not isinstance(left, str)
                or re.sub(r"%[sd%]", "", left).count("%")
                or not all(isinstance(part, (str, int)) for part in parts)
                or not self.short(left, *(str(part) for part in parts))
            ):
                return _UNKNOWN
            try:
                return left % tuple(parts)
            except (TypeError, ValueError):
                return _UNKNOWN
        return _UNKNOWN

    @staticmethod
    def short(*parts: str) -> bool:
        if sum(len(part) for part in parts) > STRING_CHARS:
            raise _Unreadable("string limit")
        return True

    def scopes(
        self, generators: list[ast.comprehension], env: dict[str, Any]
    ) -> list[dict[str, Any]] | None:
        """One environment for each item of the comprehension. None when an
        iterable is not a literal list."""
        scopes = [env]
        for generator in generators:
            bound = []
            for scope in scopes:
                items = self.value(generator.iter, scope)
                if not isinstance(items, list):
                    return None
                self.spend(len(items))
                bound.extend(_bind(generator.target, item, scope) for item in items)
            scopes = bound
        return scopes

    def record(self, attrs: dict[str, Any]) -> None:
        target = {}
        for key in _ATTRS:
            if key not in attrs:
                continue
            value = attrs[key]
            if isinstance(value, list) and all(isinstance(v, str) for v in value):
                value = ", ".join(sorted(value))
            target[key] = value if isinstance(value, str) else f"<expr> {value!r}"[:200]
        target.setdefault("expect", "pass")
        self.targets[target.get("name", "<unnamed>")] = target

    def collect(self, node: ast.AST, env: dict[str, Any]) -> None:
        if isinstance(node, (ast.ListComp, ast.GeneratorExp)):
            # A comprehension of tlc_test(...) calls. An unknown iterable
            # leaves the names unresolved, so each target still has an entry.
            for scope in self.scopes(node.generators, env) or [env]:
                self.collect(node.elt, scope)
            return
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Name):
            keywords = {k.arg: k.value for k in node.keywords if k.arg}
            if node.func.id == "tlc_test":
                attrs = {}
                for key, item in keywords.items():
                    found = self.value(item, env)
                    attrs[key] = (
                        "<expr> " + ast.unparse(item)[:200]
                        if found is _UNKNOWN
                        else found
                    )
                self.record(attrs)
            elif node.func.id == "tla_spec_tests":
                tests = (
                    self.value(keywords["tests"], env) if "tests" in keywords else None
                )
                if not isinstance(tests, list) or not all(
                    isinstance(test, dict) and isinstance(test.get("name"), str)
                    for test in tests
                ):
                    raise _Unreadable("tests is not a list of literal dicts")
                spec = self.value(keywords["spec"], env) if "spec" in keywords else None
                for test in tests:
                    self.record(
                        {**test, "spec": spec} if isinstance(spec, str) else test
                    )
        for child in ast.iter_child_nodes(node):
            self.collect(child, env)


def _bind(target: ast.AST, item: Any, env: dict[str, Any]) -> dict[str, Any]:
    env = dict(env)
    if isinstance(target, ast.Name):
        env[target.id] = item
    elif (
        isinstance(target, ast.Tuple)
        and isinstance(item, list)
        and len(item) == len(target.elts)
    ):
        for name, value in zip(target.elts, item):
            env = _bind(name, value, env)
    return env


def declares_targets(text: str | None) -> bool:
    return any(word in (text or "") for word in _DECLARES)


def tlc_targets(text: str) -> dict[str, dict[str, str]] | None:
    """The tlc_test targets of a BUILD file, from both declaration forms.

    None when the file cannot be read: over BUILD_BYTES, not parseable, over
    the expansion limit, or a tla_spec_tests `tests` list that is not literal.
    """
    if len(text.encode()) > BUILD_BYTES:
        return None
    reader = _Reader()
    try:
        module = ast.parse(text)
        env: dict[str, Any] = {}
        for statement in module.body:
            if (
                isinstance(statement, ast.Assign)
                and len(statement.targets) == 1
                and isinstance(statement.targets[0], ast.Name)
            ):
                env[statement.targets[0].id] = reader.value(statement.value, env)
            else:
                reader.collect(statement, env)
    except (SyntaxError, ValueError, RecursionError, MemoryError, _Unreadable):
        return None
    return reader.targets


# --- deterministic tier ---------------------------------------------------


def _finding(
    kind: str, file: str, detail: str, before: Any = "", after: Any = ""
) -> dict[str, str]:
    return {
        "kind": kind,
        "file": file,
        "detail": detail,
        "before": str(before)[:TEXT_LIMIT],
        "after": str(after)[:TEXT_LIMIT],
    }


def _is_build(path: str) -> bool:
    return os.path.basename(path) in ("BUILD", "BUILD.bazel")


def _audit_cfg(
    path: str, before: str | None, after: str | None
) -> list[dict[str, str]]:
    old = parse_cfg(before or "")
    if after is None:
        return [
            _finding(
                "config_removed",
                path,
                "TLC config deleted",
                "INVARIANTS " + " ".join(sorted(old["invariants"])),
            )
        ]
    new = parse_cfg(after)
    findings = []
    for kind, key in (
        ("invariant_removed", "invariants"),
        ("property_removed", "properties"),
    ):
        for name in sorted(old[key] - new[key]):
            findings.append(_finding(kind, path, f"{name} is no longer checked", name))
    for name in sorted(new["constraints"] - old["constraints"]):
        findings.append(
            _finding("constraint_added", path, f"{name} is a new constraint", "", name)
        )
    for name, value in sorted(old["constants"].items()):
        size, now = _bound(value), _bound(new["constants"].get(name, ""))
        if size is not None and now is not None and now < size:
            findings.append(
                _finding(
                    "bounds_shrunk",
                    path,
                    f"CONSTANT {name}",
                    value,
                    new["constants"][name],
                )
            )
    return findings


def _invariant_names(source: Any, side: str, directory: str) -> set[str]:
    names: set[str] = set()
    for path in source.paths(side):
        if os.path.dirname(path) != directory:
            continue
        text = source.read(side, path) or ""
        if path.endswith(".cfg") and is_tlc_cfg(text):
            config = parse_cfg(text)
            names |= config["invariants"] | config["properties"]
        elif _is_build(path):
            for target in (tlc_targets(text) or {}).values():
                if "invariant" in target and not target["invariant"].startswith(
                    "<expr>"
                ):
                    names.add(target["invariant"])
    return names


def _checked_names(source: Any) -> set[str]:
    """Names that a config or a tlc_test of any spec checks on the base side.

    A spec in another directory can check an invariant of a shared module.
    """
    names: set[str] = set()
    for directory in {
        os.path.dirname(p) for p in source.paths("base") if p.endswith(".tla")
    }:
        names |= _invariant_names(source, "base", directory)
    return names


def _audit_tla(
    path: str, before: str, after: str | None, checked: set[str]
) -> list[dict[str, str]]:
    if after is None:
        return [_finding("spec_removed", path, "TLA+ module deleted")]
    old, new = parse_operators(before), parse_operators(after)
    findings = []
    for name, origin in sorted(_closure(checked, old).items()):
        if old[name] == new.get(name):
            continue
        reach = (
            "invariant" if name == origin else f"operator that invariant {origin} uses"
        )
        state = "changed" if name in new else "deleted"
        findings.append(
            _finding(
                "invariant_changed",
                path,
                f"{name}: {reach}, {state}",
                old[name],
                new.get(name, ""),
            )
        )
    return findings


def _audit_build(path: str, before: str, after: str | None) -> list[dict[str, str]]:
    old, new = tlc_targets(before), tlc_targets(after or "")
    # An unreadable package is a finding. It never reads as "no targets".
    unreadable = [
        _finding("build_unreadable", path, f"the {side} BUILD file cannot be read")
        for side, targets in (("base", old), ("head", new))
        if targets is None
    ]
    if old is None or new is None:
        return unreadable
    findings = []
    for name, target in sorted(old.items()):
        described = ", ".join(
            f'{k} = "{v}"' for k, v in sorted(target.items()) if k != "name"
        )
        if name not in new:
            findings.append(
                _finding("tlc_test_removed", path, f"tlc_test {name}", described)
            )
            continue
        if target["expect"] == "fail" and new[name]["expect"] != "fail":
            findings.append(
                _finding(
                    "expect_fail_dropped",
                    path,
                    f"tlc_test {name}",
                    'expect = "fail"',
                    f'expect = "{new[name]["expect"]}"',
                )
            )
        # A kept target that checks a different config, invariant or spec, or
        # that left CI through its tags. Only the differing attributes show.
        keys = [
            key
            for key in ("cfg", "invariant", "spec", "tags")
            if target.get(key, "") != new[name].get(key, "")
        ]
        if keys:
            was = ", ".join(f'{key} = "{target.get(key, "")}"' for key in keys)
            now = ", ".join(f'{key} = "{new[name].get(key, "")}"' for key in keys)
            findings.append(
                _finding("tlc_test_changed", path, f"tlc_test {name}", was, now)
            )
    return findings


def drift_findings(document: Any) -> tuple[list[dict[str, str]], set[str]]:
    """Findings and anchored files from a --drift-json document.

    Raises ValueError when the document does not match the version 1 schema.
    """

    def text(node: dict[str, Any], key: str) -> str:
        if not isinstance(node.get(key), str):
            raise ValueError(f"drift JSON: {key} must be a string")
        return node[key]

    if not isinstance(document, dict) or document.get("version") != 1:
        raise ValueError("drift JSON: expected an object with version 1")
    text(document, "base"), text(document, "head")
    if not isinstance(document.get("specs"), list):
        raise ValueError("drift JSON: specs must be a list")
    findings, anchored = [], set()
    for spec in document["specs"]:
        if not isinstance(spec, dict) or not isinstance(spec.get("anchors"), list):
            raise ValueError("drift JSON: each spec needs an anchors list")
        for anchor in spec["anchors"]:
            if (
                not isinstance(anchor, dict)
                or anchor.get("change") not in DRIFT_CHANGES
            ):
                raise ValueError(f"drift JSON: change must be one of {DRIFT_CHANGES}")
            callee = anchor.get("callee", "")
            if not isinstance(callee, str):
                raise ValueError("drift JSON: callee must be a string")
            manifest, file = text(spec, "manifest"), text(anchor, "file")
            symbol = f" anchor {text(anchor, 'name')} ({text(anchor, 'symbol')})"
            # The anchor of a removed manifest has no name, file or symbol.
            detail = f"{text(spec, 'spec')}{symbol if file else ''}: {anchor['change']}"
            if callee:
                detail += f" {callee}"
            findings.append(_finding("manifest_drift", file or manifest, detail))
            anchored.add(file)
    return findings, anchored


def _lock_anchors(source: Any) -> set[str]:
    """Files under a `file` key of any tla-manifest.lock.json, base or head."""
    anchored: set[str] = set()

    def walk(node: Any) -> None:
        if isinstance(node, dict):
            for key, value in node.items():
                if key == "file" and isinstance(value, str):
                    anchored.add(value)
                else:
                    walk(value)
        elif isinstance(node, list):
            for value in node:
                walk(value)

    for side in ("base", "head"):
        for path in source.paths(side):
            if os.path.basename(path) == LOCK_NAME:
                try:
                    walk(json.loads(source.read(side, path) or ""))
                except ValueError:
                    continue
    return anchored


def deterministic(
    source: Any, drift: Any = None
) -> tuple[list[dict[str, str]], list[str], set[str]]:
    """Findings, the files in scope, and the anchored files."""
    findings: list[dict[str, str]] = []
    anchored = _lock_anchors(source)
    if drift is not None:
        try:
            drifted, files = drift_findings(drift)
            findings += drifted
            anchored |= files
        except ValueError as error:
            findings.append(_finding("drift_input_invalid", "", str(error)))
    scope, checked = [], None
    for path in source.changed():
        before, after = source.read("base", path), source.read("head", path)
        in_scope = path in anchored
        if path.endswith(".tla"):
            in_scope = True
            if before is not None:
                if checked is None:
                    checked = _checked_names(source)
                findings += _audit_tla(path, before, after, checked)
        elif path.endswith(".cfg") and (is_tlc_cfg(before) or is_tlc_cfg(after)):
            in_scope = True
            if before is not None:
                findings += _audit_cfg(path, before, after)
        elif _is_build(path) and (declares_targets(before) or declares_targets(after)):
            in_scope = True
            if before is not None:
                findings += _audit_build(path, before, after)
        if in_scope:
            scope.append(path)
    findings.sort(key=lambda f: (f["file"], f["kind"], f["detail"]))
    return findings, scope, anchored


# --- triage tier ----------------------------------------------------------


def hunks(before: str, after: str) -> list[tuple[str, str]]:
    """(header, text) for each changed hunk between two file contents."""
    found: list[tuple[str, list[str]]] = []
    diff = difflib.unified_diff(
        before.splitlines(), after.splitlines(), lineterm="", n=3
    )
    for line in diff:
        if line.startswith("@@"):
            found.append((line, []))
        elif found:
            found[-1][1].append(line)
    return [(header, "\n".join(lines)) for header, lines in found]


def triage(
    source: Any, anchored: set[str], client: workers_ai.Client
) -> list[dict[str, Any]]:
    """A model label for each changed hunk of an anchored source file."""
    entries = []
    for path in source.changed():
        if path not in anchored or not path.endswith(TRIAGE_SUFFIXES):
            continue
        before, after = source.read("base", path) or "", source.read("head", path) or ""
        for header, text in hunks(before, after):
            clipped = text.encode()[:HUNK_BYTES].decode("utf-8", errors="ignore")
            entry = {"file": path, "hunk": header, "truncated": clipped != text}
            try:
                answer = client.decide({"file": path, "hunk": clipped}, QUESTIONS)
                labels = [q for q in QUESTIONS if answer.ok and answer.value[q]]
            except Exception as error:  # the model tier never stops the report
                answer = client.failed("clef-flash", error)
            entry.update(answer.to_json())
            if answer.ok:
                entry["answers"] = answer.value
                entry["labels"] = labels
            entries.append(entry)
    return entries


def audit(source: Any, client: workers_ai.Client, drift: Any = None) -> dict[str, Any]:
    findings, scope, anchored = deterministic(source, drift)
    # The triage tier gets no finding and returns a separate list.
    try:
        labels = triage(source, anchored, client)
    except Exception as error:  # the deterministic findings are still reported
        labels = [
            {"file": "", "hunk": "", **client.failed("clef-flash", error).to_json()}
        ]
    return {
        "version": VERSION,
        "deterministic": findings,
        "triage": labels,
        "model": client.status(),
        "scope": scope,
        "model_usage": client.usage(),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(prog="fidelity_audit", description=__doc__)
    parser.add_argument(
        "--repo-root", default=".", help="git checkout for --base and --head"
    )
    parser.add_argument("--base", help="revision that --head merges into")
    parser.add_argument("--head", help="revision to audit")
    parser.add_argument("--base-dir", help="base tree on disk, in place of git")
    parser.add_argument("--head-dir", help="head tree on disk, in place of git")
    parser.add_argument("--drift-json", help="manifest drift report, schema version 1")
    parser.add_argument(
        "--enforce",
        action="store_true",
        help="exit 1 when the deterministic tier has a finding",
    )
    workers_ai.add_arguments(parser)
    args = parser.parse_args(argv)

    directories = args.base_dir and args.head_dir
    if not directories and not (args.base and args.head):
        parser.error("give --base and --head, or --base-dir and --head-dir")
    drift = None
    if args.drift_json:
        try:
            # A null report is an invalid one. It must not read as "no report".
            drift = json.loads(Path(args.drift_json).read_text(encoding="utf-8")) or {}
        except (OSError, ValueError) as error:
            # An unreadable report is a finding, so it cannot look like "no drift".
            drift = {"unreadable": str(error)}
    try:
        source: Any = (
            directory_diff(Path(args.base_dir), Path(args.head_dir))
            if directories
            else GitDiff(Path(args.repo_root), args.base, args.head)
        )
        report = audit(source, workers_ai.from_args(args), drift)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"fidelity_audit: {error}", file=sys.stderr)
        for output in (getattr(error, "stdout", None), getattr(error, "stderr", None)):
            sys.stderr.write((output or b"").decode(errors="replace"))
        return 2
    json.dump(report, sys.stdout, indent=1)
    sys.stdout.write("\n")
    return 1 if args.enforce and report["deterministic"] else 0


if __name__ == "__main__":
    sys.exit(main())
