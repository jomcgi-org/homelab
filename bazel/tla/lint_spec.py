"""Mechanical quality checks for one TLA+ spec package. No model checker runs.

`tla_spec_lint_test` (lint.bzl) runs this file over a spec, its modules, its
TLC configs and the `tlc_test` declarations of the package. Each finding
prints as `path:line: CODE message`, and any finding makes the exit status 1.

Checks

  TLA101  A bug toggle is read by no action. The toggle is tautological:
          only an invariant, or no definition, reads it.
  TLA102  A bug toggle is read only by terminal actions.
  TLA201  The package has no non-vacuity witness.
  TLA202  The package has no broken-protocol config.
  TLA203  A test names an invariant that its config does not check, or that
          the spec does not define.
  TLA204  No failing test's config sets a bug toggle.
  TLA300  The manifest is invalid, or names another spec.
  TLA301  An anchored file does not exist.
  TLA302  An anchored symbol is not defined in its file.
  TLA303  A spec comment cites a helper that no anchored file contains.
  TLA304  An `action` anchor names no operator of the spec.
  TLA001  The linter cannot read its input.

Model of the spec text. This is a line parser, not a TLA+ parser.

  - A definition starts at column 0 as `Name ==`, `Name(args) ==` or
    `Name[args] ==` and ends at the next column-0 definition or keyword.
    Definitions inside LET are part of the outer definition.
  - Modules passed with `--module` share one namespace with the spec, as
    EXTENDS does. `I!Op` reads as a reference to `Op`.
  - An action is a definition that primes a variable or uses UNCHANGED, and
    that the next-state relation reaches. The relation is the `[][N]_v` part
    of each config's SPECIFICATION, or its NEXT.
  - An invariant is a name under INVARIANT(S) or PROPERTY(IES) in a config.
  - A bug toggle is a string value of the bug constant (default `Bug`): each
    value a config assigns, and each string in a set named `*Bugs`. `"none"`
    is not a toggle. A definition reads a toggle when it names the constant
    and holds the string.
  - A definition reaches the definitions it names, transitively. A toggle in
    a helper counts for each action that reaches the helper.
  - A terminal action writes only variables that no other action reads. Only
    invariants can see its effect, as with a `Finish` step that records a
    verdict. A read inside UNCHANGED does not count, also through a named
    tuple as in `UNCHANGED vars`.

Limits

  - Names are matched as words. A bound variable or LET name that shadows a
    definition reads as a reference to it.
  - A toggle string that equals an ordinary state string in the same
    definition reads as a toggle.
  - A toggle in the next-state relation itself counts for every action the
    relation reaches. So does a toggle in a guard that the relation conjoins
    with an action, as in `Next == (Free /\\ Claim) \\/ Run`: the toggle counts
    for every action that the definition naming the guard reaches.
  - `Bug <- expr` substitutions in a config are not read.
  - Nested `<< >>` after UNCHANGED is cut at the first `>>`.

Tests. `--test cfg,expect,invariant,witness` repeats one `tlc_test`
declaration. A witness is a test with `expect = "fail"` and the `witness`
flag: TLC must reach a state that the named invariant denies, under the
correct protocol. A broken-protocol config is a test with `expect = "fail"`,
no `witness` flag and a named safety invariant. When the spec has bug
toggles, its config must also set the bug constant to a toggle, and each
toggle needs one such config.

Citations. With `--manifest`, each anchor's file must exist under `--root`
and define the anchor's symbol:

  Go          `func Name(`, `type Name`, `func (r *Type) Name(`, and a
              package-level `const Name` or `var Name`, alone or in
              a `const (` block
  Python      `def name(`, `class Name`, `def name(` inside `class Type`
  TS and JS   `function name(`, `const name = (...) =>`, `class Name`,
              a method `name(` inside `class Type`

A spec comment cites a helper when it writes an identifier before `(`, as in
`sweepOrphans()`, or inside backticks. Only an identifier of six or more
characters with an underscore or an inner capital is checked. It must occur
as a word in one anchored file. Names that the spec itself uses are never
flagged.
"""

from __future__ import annotations

import argparse
import pathlib
import re
import sys
from dataclasses import dataclass, field

import manifest as manifest_lib

TOGGLE_NOT_IN_ACTION = "TLA101"
TOGGLE_TERMINAL_ONLY = "TLA102"
NO_WITNESS = "TLA201"
NO_BROKEN_CONFIG = "TLA202"
TEST_INVARIANT_UNCHECKED = "TLA203"
TOGGLE_WITHOUT_CONFIG = "TLA204"
MANIFEST_INVALID = "TLA300"
ANCHOR_FILE_MISSING = "TLA301"
ANCHOR_SYMBOL_MISSING = "TLA302"
STALE_COMMENT_CITATION = "TLA303"
ANCHOR_NAME_UNKNOWN = "TLA304"
INPUT_ERROR = "TLA001"

_IDENT = r"[A-Za-z_]\w*"
_STRING = re.compile(r'"((?:[^"\\]|\\.)*)"')
_DEF = re.compile(rf"^(?:LOCAL\s+)?({_IDENT})\s*(?:\([^)]*\)|\[[^\]]*\])?\s*==(?!=)")
_BLOCK = re.compile(
    r"^(?:(VARIABLES?|CONSTANTS?)\b|"
    r"(?:ASSUME|ASSUMPTION|AXIOM|THEOREM|LEMMA|PROPOSITION|COROLLARY|EXTENDS|"
    r"INSTANCE|LOCAL|RECURSIVE|USE|HIDE)\b|-{4,}|={4,})"
)
_UNCHANGED = re.compile(rf"UNCHANGED\s*(?:<<.*?>>|{_IDENT})", re.S)
_STEP = re.compile(r"[\w)\]]\s*'|\bUNCHANGED\b")
_BOX = re.compile(rf"\[\]\s*\[\s*({_IDENT})\s*\]_")
_CFG_KEYWORDS = (
    "SPECIFICATION|INIT|NEXT|INVARIANTS?|PROPERTY|PROPERTIES|CONSTANTS?|"
    "SYMMETRY|VIEW|CHECK_DEADLOCK|CONSTRAINTS?|ACTION_CONSTRAINTS?|ALIAS|"
    "POSTCONDITION"
)
_CFG_SECTION = re.compile(rf"\b({_CFG_KEYWORDS})\b")


@dataclass(frozen=True)
class Finding:
    code: str
    path: str
    line: int
    message: str

    def __str__(self) -> str:
        return f"{self.path}:{self.line}: {self.code} {self.message}"


@dataclass(frozen=True)
class TlcTest:
    """One tlc_test declaration of the package."""

    cfg: str
    expect: str = "pass"
    invariant: str = ""
    witness: bool = False


@dataclass
class Definition:
    name: str
    path: str
    line: int
    body: str
    names: set[str] = field(default_factory=set)
    effect_names: set[str] = field(default_factory=set)
    strings: set[str] = field(default_factory=set)
    writes: set[str] = field(default_factory=set)
    reads: set[str] = field(default_factory=set)
    steps: bool = False


@dataclass
class Config:
    path: str
    invariants: list[str]
    roots: list[str]
    strings: dict[str, str]


def split_comments(text: str) -> tuple[str, str]:
    """Return (code, comments), each the length and line layout of text.

    Handles `\\*` line comments, nested `(* *)` comments and strings.
    """
    code: list[str] = []
    comments: list[str] = []
    depth = 0
    in_line = False
    in_string = False
    index = 0
    while index < len(text):
        char = text[index]
        pair = text[index : index + 2]
        if char == "\n":
            in_line = False
            in_string = False
            code.append(char)
            comments.append(char)
            index += 1
        elif in_line:
            code.append(" ")
            comments.append(char)
            index += 1
        elif depth:
            if pair == "(*":
                depth += 1
            elif pair == "*)":
                depth -= 1
            if pair in ("(*", "*)"):
                code.append("  ")
                comments.append("  ")
                index += 2
            else:
                code.append(" ")
                comments.append(char)
                index += 1
        elif in_string:
            if char == "\\" and index + 1 < len(text) and text[index + 1] != "\n":
                code.append(pair)
                comments.append("  ")
                index += 2
                continue
            in_string = char != '"'
            code.append(char)
            comments.append(" ")
            index += 1
        elif pair == "\\*":
            in_line = True
            code.append("  ")
            comments.append("  ")
            index += 2
        elif pair == "(*":
            depth = 1
            code.append("  ")
            comments.append("  ")
            index += 2
        else:
            in_string = char == '"'
            code.append(char)
            comments.append(" ")
            index += 1
    return "".join(code), "".join(comments)


def _names(text: str) -> set[str]:
    """Identifiers in code, without strings and backslash operators."""
    text = _STRING.sub('""', text)
    text = re.sub(r"\\[A-Za-z]+", " ", text)
    return set(re.findall(_IDENT, text)) - {"_"}


class Spec:
    """Definitions, variables and comments of a spec and its modules."""

    def __init__(self) -> None:
        self.definitions: dict[str, Definition] = {}
        self.variables: set[str] = set()
        self.constants: set[str] = set()
        self.names: set[str] = set()
        self.comments: list[tuple[str, int, str]] = []
        self._reach: dict[str, frozenset[str]] = {}

    def add_module(self, path: str, text: str) -> None:
        code, comments = split_comments(text)
        for number, line in enumerate(comments.splitlines(), 1):
            if line.strip():
                self.comments.append((path, number, line))
        self.names |= _names(code)
        blocks: list[tuple[str, int, str, list[str]]] = []
        for number, line in enumerate(code.splitlines(), 1):
            definition = _DEF.match(line)
            block = _BLOCK.match(line)
            if definition:
                rest = line[definition.end() :]
                blocks.append(("def", number, definition.group(1), [rest]))
            elif block:
                kind = (block.group(1) or "other")[:3]
                blocks.append((kind, number, "", [line[block.end() :]]))
            elif blocks:
                blocks[-1][3].append(line)
        for kind, number, name, lines in blocks:
            body = "\n".join(lines)
            if kind == "VAR":
                self.variables |= _names(body)
            elif kind == "CON":
                self.constants |= _names(body)
            elif kind == "def" and name not in self.definitions:
                # The first module is the spec, so its definitions win.
                self.definitions[name] = Definition(name, path, number, body)

    def analyse(self) -> None:
        for definition in self.definitions.values():
            body = definition.body
            definition.strings = set(_STRING.findall(body))
            definition.names = _names(body)
            definition.steps = bool(_STEP.search(_STRING.sub('""', body)))
            effect = _STRING.sub('""', _UNCHANGED.sub(" ", body))
            definition.effect_names = _names(effect)
            for variable in self.variables & definition.names:
                if re.search(rf"\b{variable}\b\s*'", effect):
                    definition.writes.add(variable)
                if re.search(rf"\b{variable}\b(?!\s*')", effect):
                    definition.reads.add(variable)

    def reach(self, name: str) -> frozenset[str]:
        """The definition and every definition it names, transitively."""
        if name not in self._reach:
            seen: set[str] = set()
            stack = [name]
            while stack:
                current = stack.pop()
                if current in seen or current not in self.definitions:
                    continue
                seen.add(current)
                stack.extend(self.definitions[current].names)
            self._reach[name] = frozenset(seen)
        return self._reach[name]

    def writes(self, name: str) -> set[str]:
        return set().union(*(self.definitions[d].writes for d in self.reach(name)))

    def reads(self, name: str) -> set[str]:
        """Variables the definition reads, without its UNCHANGED clauses.

        The walk follows only names outside UNCHANGED. `UNCHANGED vars` does
        not read the variables of the tuple `vars`.
        """
        read: set[str] = set()
        seen: set[str] = set()
        stack = [name]
        while stack:
            current = stack.pop()
            if current in seen or current not in self.definitions:
                continue
            seen.add(current)
            read |= self.definitions[current].reads
            stack.extend(self.definitions[current].effect_names)
        return read


def parse_cfg(path: str, text: str) -> Config:
    code, _ = split_comments(text)
    parts = _CFG_SECTION.split(code)
    invariants: list[str] = []
    roots: list[str] = []
    strings: dict[str, str] = {}
    for keyword, content in zip(parts[1::2], parts[2::2]):
        if keyword.startswith(("INVARIANT", "PROPERT")):
            invariants += re.findall(_IDENT, content)
        elif keyword in ("SPECIFICATION", "NEXT"):
            roots += re.findall(_IDENT, content)[:1]
        elif keyword.startswith("CONSTANT"):
            strings.update(re.findall(rf'\b({_IDENT})\s*=\s*"([^"]*)"', content))
    return Config(path, invariants, roots, strings)


def _next_roots(spec: Spec, configs: list[Config]) -> set[str]:
    """Names of the next-state relations that the configs select."""
    roots: set[str] = set()
    for config in configs:
        for root in config.roots:
            definition = spec.definitions.get(root)
            if definition is None:
                continue
            boxed = _BOX.findall(definition.body)
            roots.update(boxed or [root])
    if not roots and "Next" in spec.definitions:
        roots.add("Next")
    return roots


def find_toggles(
    spec: Spec, configs: list[Config], bug_constant: str
) -> dict[str, tuple[str, int]]:
    """Each bug toggle, with the path and line that declares it."""
    toggles: dict[str, tuple[str, int]] = {}
    for definition in spec.definitions.values():
        if definition.name.endswith("Bugs"):
            for value in sorted(definition.strings):
                toggles.setdefault(value, (definition.path, definition.line))
    for config in configs:
        if bug_constant in config.strings:
            toggles.setdefault(config.strings[bug_constant], (config.path, 1))
    toggles.pop("none", None)
    return toggles


def check_toggles(
    spec: Spec, configs: list[Config], spec_path: str, bug_constant: str
) -> list[Finding]:
    toggles = find_toggles(spec, configs, bug_constant)
    if not toggles:
        return []
    roots = _next_roots(spec, configs)
    if not roots:
        return [
            Finding(
                INPUT_ERROR,
                spec_path,
                1,
                "cannot find the next-state relation: no config names a "
                "SPECIFICATION or NEXT that the spec defines",
            )
        ]
    reachable = set().union(*(spec.reach(root) for root in roots))
    actions = sorted(name for name in reachable if spec.definitions[name].steps)
    invariants = {name for config in configs for name in config.invariants}

    def terminal(action: str) -> bool:
        written = spec.writes(action)
        for other in actions:
            if other in spec.reach(action) or action in spec.reach(other):
                continue
            if spec.reads(other) & written:
                return False
        return True

    findings = []
    for value, (path, line) in sorted(toggles.items()):
        holders = [
            definition.name
            for definition in spec.definitions.values()
            if value in definition.strings
            and bug_constant in definition.names
            and not definition.name.endswith("Bugs")
        ]
        live: set[str] = set()
        for holder in holders:
            using = {action for action in actions if holder in spec.reach(action)}
            if not using and holder in reachable:
                # The holder is the relation, or a guard beside the actions.
                carriers = {holder} | {
                    name
                    for name in reachable
                    if not spec.definitions[name].steps
                    and holder in spec.definitions[name].names
                }
                using = {
                    action
                    for action in actions
                    if any(action in spec.reach(carrier) for carrier in carriers)
                }
            live |= using
        if not live:
            readers = sorted(
                invariant
                for invariant in invariants
                if set(holders) & spec.reach(invariant)
            )
            where = (
                f"only invariant {', '.join(readers)} reads it"
                if readers
                else f"only {', '.join(sorted(holders))} reads it"
                if holders
                else "no definition reads it"
            )
            findings.append(
                Finding(
                    TOGGLE_NOT_IN_ACTION,
                    path,
                    line,
                    f'bug toggle "{value}" changes no action: {where}. A broken '
                    "protocol must change a transition.",
                )
            )
        elif all(terminal(action) for action in live):
            findings.append(
                Finding(
                    TOGGLE_TERMINAL_ONLY,
                    path,
                    line,
                    f'bug toggle "{value}" changes only terminal action '
                    f"{', '.join(sorted(live))}: no other action reads the "
                    "variables it writes.",
                )
            )
    return findings


def check_vacuity(
    spec: Spec,
    configs: dict[str, Config],
    tests: list[TlcTest],
    spec_path: str,
    bug_constant: str = "Bug",
) -> list[Finding]:
    findings = []
    failing = [test for test in tests if test.expect == "fail"]
    toggles = find_toggles(spec, list(configs.values()), bug_constant)

    def bug_of(test: TlcTest) -> str:
        config = configs.get(test.cfg)
        return config.strings.get(bug_constant, "none") if config else "none"

    broken = [
        test
        for test in failing
        if test.invariant
        and not test.witness
        and (not toggles or bug_of(test) != "none")
    ]
    if not any(test.witness for test in failing):
        findings.append(
            Finding(
                NO_WITNESS,
                spec_path,
                1,
                'no non-vacuity witness: add a tlc_test with expect = "fail" '
                "and witness = True whose invariant denies a state the correct "
                "protocol must reach.",
            )
        )
    if not broken:
        needs = (
            f", with a config that sets {bug_constant} to a toggle" if toggles else ""
        )
        findings.append(
            Finding(
                NO_BROKEN_CONFIG,
                spec_path,
                1,
                'no broken-protocol config: add a tlc_test with expect = "fail" '
                "that names the safety invariant a broken protocol must "
                f"violate{needs}.",
            )
        )
    covered = {bug_of(test) for test in broken}
    for value, (path, line) in sorted(toggles.items()):
        if broken and value not in covered:
            findings.append(
                Finding(
                    TOGGLE_WITHOUT_CONFIG,
                    path,
                    line,
                    f'bug toggle "{value}" has no broken-protocol config: no '
                    f'tlc_test with expect = "fail" and a named invariant sets '
                    f'{bug_constant} = "{value}".',
                )
            )
    for test in failing:
        if not test.invariant:
            continue
        config = configs.get(test.cfg)
        if test.invariant not in spec.definitions:
            findings.append(
                Finding(
                    TEST_INVARIANT_UNCHECKED,
                    test.cfg,
                    1,
                    f"the test expects a violation of {test.invariant}, which "
                    "the spec does not define.",
                )
            )
        elif config and test.invariant not in config.invariants:
            findings.append(
                Finding(
                    TEST_INVARIANT_UNCHECKED,
                    test.cfg,
                    1,
                    f"the test expects a violation of {test.invariant}, which "
                    "the config does not check.",
                )
            )
    return findings


def _class_body(text: str, owner: str, python: bool) -> str | None:
    """Text of `class owner`: to the next column-0 code (Python), else the rest."""
    header = re.search(
        rf"^(?:export\s+)?(?:abstract\s+)?class\s+{owner}\b.*$", text, re.M
    )
    if not header:
        return None
    rest = text[header.end() :]
    if python:
        end = re.search(r"^[^\s#]", rest, re.M)
        return rest[: end.start()] if end else rest
    return rest


def symbol_defined(symbol: str, path: str, text: str) -> bool | None:
    """True when the file defines symbol. None for a file type with no rule."""
    owner, _, name = symbol.rpartition(".")
    owner, name = re.escape(owner), re.escape(name)
    suffix = pathlib.PurePosixPath(path).suffix
    if suffix == ".go":
        if owner:
            pattern = rf"^func\s*\(\s*(?:\w+\s+)?\*?{owner}(?:\[[^\]]*\])?\s*\)\s*{name}\s*[(\[]"
        else:
            pattern = rf"^func\s+{name}\s*[(\[]|^(?:type|const|var)\s+{name}\b"
            if not re.search(pattern, text, re.M):
                # A name in a `const (` or `var (` block.
                blocks = re.findall(r"^(?:const|var)\s*\(\n(.*?)^\)", text, re.M | re.S)
                entry = rf"^[ \t]+(?:\w+\s*,\s*)*{name}\b"
                return any(re.search(entry, block, re.M) for block in blocks)
            return True
        return bool(re.search(pattern, text, re.M))
    if suffix == ".py":
        if owner:
            body = _class_body(text, owner, python=True)
            return bool(
                body and re.search(rf"^\s+(?:async\s+)?def\s+{name}\s*\(", body, re.M)
            )
        return bool(
            re.search(
                rf"^\s*(?:async\s+)?def\s+{name}\s*\(|^class\s+{name}\b", text, re.M
            )
        )
    if suffix in (".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".svelte"):
        if owner:
            body = _class_body(text, owner, python=False)
            method = (
                rf"^\s*(?:(?:public|private|protected|static|async|override|readonly|get|set)\s+)*"
                rf"#?{name}\s*(?:[<(]|=\s*(?:async\s*)?\()"
            )
            return bool(body and re.search(method, body, re.M))
        pattern = (
            rf"\bfunction\s*\*?\s*{name}\s*[<(]"
            rf"|\b(?:const|let|var)\s+{name}\b[^=\n]*=\s*(?:async\s*)?(?:function\b|\([^)]*\)[^=\n]*=>|\w+\s*=>)"
            rf"|\bclass\s+{name}\b"
        )
        return bool(re.search(pattern, text))
    return None


_CALL = re.compile(rf"({_IDENT})\(")
_TICKED = re.compile(r"`([^`\n]+)`")


def _helper_like(name: str) -> bool:
    return len(name) >= 6 and (
        "_" in name.strip("_") or bool(re.search(r"[a-z0-9][A-Z]", name))
    )


def cited_helpers(comment: str) -> list[str]:
    """Identifiers that a comment line cites as code."""
    cited = _CALL.findall(comment)
    for ticked in _TICKED.findall(comment):
        cited += re.findall(_IDENT, ticked)
    return [name for name in dict.fromkeys(cited) if _helper_like(name)]


def check_citations(
    spec: Spec, spec_path: str, manifest_path: str, root: pathlib.Path
) -> list[Finding]:
    try:
        manifest = manifest_lib.load(manifest_path)
    except (OSError, manifest_lib.ManifestError) as error:
        return [Finding(MANIFEST_INVALID, manifest_path, 1, str(error))]
    findings = []
    if manifest.spec != pathlib.PurePosixPath(spec_path).name:
        findings.append(
            Finding(
                MANIFEST_INVALID,
                manifest_path,
                1,
                f"the manifest names spec {manifest.spec}, not "
                f"{pathlib.PurePosixPath(spec_path).name}.",
            )
        )
    texts: dict[str, str] = {}
    for file in manifest.files():
        try:
            texts[file] = (root / file).read_text(encoding="utf-8", errors="replace")
        except OSError:
            findings.append(
                Finding(
                    ANCHOR_FILE_MISSING,
                    manifest_path,
                    1,
                    f"anchored file {file} does not exist. In Bazel, also list "
                    "it in `anchored_srcs`.",
                )
            )
    for anchor in manifest.anchors:
        if anchor.kind == "action" and anchor.name not in spec.definitions:
            findings.append(
                Finding(
                    ANCHOR_NAME_UNKNOWN,
                    manifest_path,
                    1,
                    f"anchor {anchor.name} is kind action, and the spec defines "
                    "no operator of that name.",
                )
            )
        if anchor.file not in texts:
            continue
        defined = symbol_defined(anchor.symbol, anchor.file, texts[anchor.file])
        if not defined:
            reason = (
                "this file type has no symbol rule"
                if defined is None
                else "the file does not define it"
            )
            findings.append(
                Finding(
                    ANCHOR_SYMBOL_MISSING,
                    manifest_path,
                    1,
                    f"anchor {anchor.name}: symbol {anchor.symbol} in "
                    f"{anchor.file}: {reason}.",
                )
            )
    for path, line, comment in spec.comments:
        for name in cited_helpers(comment):
            if name in spec.names:
                continue
            if any(
                re.search(rf"\b{re.escape(name)}\b", text) for text in texts.values()
            ):
                continue
            findings.append(
                Finding(
                    STALE_COMMENT_CITATION,
                    path,
                    line,
                    f"the comment cites {name}, which no anchored file contains.",
                )
            )
    return findings


def lint(
    spec_path: str,
    cfg_paths: list[str],
    tests: list[TlcTest],
    module_paths: list[str] | None = None,
    manifest_path: str | None = None,
    root: str | pathlib.Path = ".",
    bug_constant: str = "Bug",
) -> list[Finding]:
    """Run every check. Paths are relative to root, or absolute."""
    root = pathlib.Path(root)
    spec = Spec()
    configs: dict[str, Config] = {}
    try:
        for path in [spec_path, *(module_paths or [])]:
            spec.add_module(path, (root / path).read_text(encoding="utf-8"))
        for path in dict.fromkeys([*cfg_paths, *(test.cfg for test in tests)]):
            configs[path] = parse_cfg(path, (root / path).read_text(encoding="utf-8"))
    except OSError as error:
        return [
            Finding(
                INPUT_ERROR, str(error.filename), 1, f"cannot read: {error.strerror}"
            )
        ]
    spec.analyse()
    findings = check_toggles(spec, list(configs.values()), spec_path, bug_constant)
    findings += check_vacuity(spec, configs, tests, spec_path, bug_constant)
    if manifest_path:
        findings += check_citations(spec, spec_path, str(root / manifest_path), root)
    return findings


def parse_test(text: str) -> TlcTest:
    fields = text.split(",")
    if len(fields) != 4 or fields[1] not in ("pass", "fail"):
        raise argparse.ArgumentTypeError(
            f"want cfg,pass|fail,invariant|-,witness|-: {text!r}"
        )
    cfg, expect, invariant, witness = fields
    return TlcTest(
        cfg, expect, "" if invariant == "-" else invariant, witness == "witness"
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--spec", required=True, help="root .tla module")
    parser.add_argument(
        "--module", action="append", default=[], help="other .tla module"
    )
    parser.add_argument(
        "--cfg", action="append", default=[], help="TLC config with no test"
    )
    parser.add_argument("--test", action="append", default=[], type=parse_test,
                        help="cfg,pass|fail,invariant|-,witness|-")  # fmt: skip
    parser.add_argument("--manifest", help="tla-manifest.toml beside the spec")
    parser.add_argument("--root", default=".", help="repository root")
    parser.add_argument("--bug-constant", default="Bug")
    args = parser.parse_args(argv)
    findings = lint(
        args.spec,
        args.cfg,
        args.test,
        module_paths=args.module,
        manifest_path=args.manifest,
        root=args.root,
        bug_constant=args.bug_constant,
    )
    for finding in findings:
        print(finding)
    if findings:
        print(
            f"{len(findings)} finding(s). See the docstring of bazel/tla/lint_spec.py."
        )
        return 1
    print(f"{args.spec}: no findings")
    return 0


if __name__ == "__main__":
    sys.exit(main())
