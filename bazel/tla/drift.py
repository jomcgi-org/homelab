"""Detect drift between a TLA+ spec's manifest and the code it anchors.

A spec's `tla-manifest.toml` (manifest.py) names the code symbols that the
model stands for. `tla-manifest.lock.json`, beside it, records two hashes for
each anchor. When an anchored symbol or a function it calls changes, the
hashes change, and the model needs a new read.

    drift.py lock [MANIFEST...]       write the lock of each manifest
    drift.py check [MANIFEST...]      exit 1 when a lock does not match the tree
    drift.py pr-drift --base SHA --head SHA
                                      JSON: specs whose anchors changed

Without a manifest argument, `lock` and `check` use every manifest in the
repository. `check --observe` prints the report and exits 0. An input that
cannot be read exits 2 in each mode: a manifest, a lock, or an anchored file
that is not in the tree. In Bazel, such a file is missing from the test's
`srcs`.

`pr-drift` prints one JSON object:

    {"version":1,"base":"<sha>","head":"<sha>","specs":[
      {"spec":"<repo path .tla>","manifest":"<repo path>","anchors":[
        {"name":"Claim","file":"<path>","symbol":"Engine.HandleClaim",
         "change":"body","callee":""}]}]}

It lists a spec only when it has a change. `change` is one of:

  body              the symbol's body changed, or the symbol is new
  callee            the 1-hop callee named in `callee` changed
  missing           the head commit does not define the symbol
  anchor-removed    the base manifest has the anchor, the head one does not
  manifest-removed  the head commit has no manifest at this path. The entry
                    has one anchor with empty `name`, `file` and `symbol`.

A manifest that only the head commit has is a new spec, and is not listed.

Lock (`"version": 1`, `"hasher": "source-v1"`). Each anchor has:

  body          hash of the anchored symbol's normalized source
  callees       name and body hash of each 1-hop callee
  callee_slice  hash over the `callees` entries, sorted by name

Normalization, so that a cosmetic edit does not drift:

  * Comments are removed. String literals stay as written.
  * Go, TypeScript and JavaScript: each run of white space is removed, or
    is one space when it separates two word characters.
  * Python: the same on each line. Empty lines are removed. Line breaks and
    indentation relative to the first line stay, because they carry meaning.
  * The doc comment above a symbol and Python decorators are not part of
    the body.

Symbol bodies come from the source text, with no compiler:

  * Go: a column-0 `func` up to the first later line that is only `}`, as
    gofmt writes it, or the one line of a one-line function. A `type`, or a
    package-level `const` or `var` (alone or in a `const (` block), up to
    the end of its declaration. A constant in a block is its own lines only:
    an edit to the `iota` line above it does not change its hash.
  * Python: a `def` or `class` and each following line with a deeper
    indent.
  * TypeScript and JavaScript (best effort): a function, an arrow function
    constant, a class or a class method, up to its closing brace or `;`.

1-hop callees, `source-v1`. The package is the directory of the anchored
file: its files of the same language, in name order, without test files
(`_test.go`, `test_*.py`, `*_test.py`, `*.test.*`, `*.spec.*`).

  * A bare call `name(`, or the Go generic call `name[T](`, is the package
    function `name`, when the package defines it. A package type, class or
    function variable `name` counts too.
  * A call on the receiver (the Go receiver name, Python `self` or `cls`,
    TypeScript `this`) is the method `Type.name` of the same type, when the
    package defines it.
  * Not resolved: a call on another value (`e.st.Load()`), a function used
    as a value, an interface method, a function of another directory, a
    constant that the body reads. The hasher needs a type checker for
    these. Anchor such a symbol itself.
  * A symbol that two package files define hashes each definition, in file
    order.

`"hasher"` names these rules. A hasher with other rules, such as one that
reads Mandoline's call graph, takes a new name, and `check` refuses a lock
whose hasher it does not know.
"""

from __future__ import annotations

import argparse
import functools
import hashlib
import json
import os
import pathlib
import re
import subprocess
import sys
from dataclasses import dataclass

import lint_spec
import manifest as manifest_lib

VERSION = 1
HASHER = "source-v1"
LOCK_FILENAME = "tla-manifest.lock.json"

BODY = "body"
CALLEE = "callee"
MISSING = "missing"
ANCHOR_REMOVED = "anchor-removed"
MANIFEST_REMOVED = "manifest-removed"
STALE = "stale"  # the lock and the manifest list different anchors

_SCRIPT = (".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs")
_GO_KEYWORDS = frozenset(
    "break case chan const continue default defer else fallthrough for func go "
    "goto if import interface map package range return select struct switch "
    "type var".split()
)
_PY_KEYWORDS = frozenset(
    "and as assert async await class def del elif else except finally for from "
    "global if import in is lambda nonlocal not or pass raise return try while "
    "with yield".split()
)
_SCRIPT_KEYWORDS = frozenset(
    "await case catch do else for function if in instanceof new of return "
    "super switch throw try typeof void while with yield".split()
)


class DriftError(Exception):
    """An input cannot be read, or the tool cannot run."""


# --- Trees --------------------------------------------------------------------


class FsTree:
    """The files under a directory."""

    def __init__(self, root: str | pathlib.Path):
        self.root = pathlib.Path(root)

    def read(self, path: str) -> str | None:
        try:
            return (self.root / path).read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError):
            return None

    def list_dir(self, directory: str) -> list[str]:
        try:
            return sorted(
                entry.name
                for entry in (self.root / directory).iterdir()
                if entry.is_file()
            )
        except OSError:
            return []

    def manifests(self) -> list[str]:
        found = []
        for current, dirs, files in os.walk(self.root):
            dirs[:] = sorted(
                name
                for name in dirs
                if not name.startswith((".", "bazel-")) and name != "node_modules"
            )
            if manifest_lib.FILENAME in files:
                path = pathlib.Path(current, manifest_lib.FILENAME)
                found.append(path.relative_to(self.root).as_posix())
        return sorted(found)


def run_git(root: str | pathlib.Path, *args: str) -> str | None:
    """Output of one git command, or None when git reports a failure."""
    try:
        done = subprocess.run(
            ["git", "-C", str(root), *args], capture_output=True, check=False
        )
    except OSError as error:
        raise DriftError(f"cannot run git: {error}") from error
    if done.returncode != 0:
        return None
    return done.stdout.decode("utf-8", errors="replace")


class GitTree:
    """The files of one commit. `git` is injectable for tests."""

    def __init__(self, sha: str, git=None, root: str | pathlib.Path = "."):
        self.sha = sha
        self._git = git or (lambda *args: run_git(root, *args))

    def read(self, path: str) -> str | None:
        return self._git("show", f"{self.sha}:{path}")

    def list_dir(self, directory: str) -> list[str]:
        out = self._git("ls-tree", "--name-only", self.sha, f"{directory}/")
        return sorted(
            pathlib.PurePosixPath(line).name for line in (out or "").splitlines()
        )

    def manifests(self) -> list[str]:
        out = self._git("ls-tree", "-r", "--name-only", self.sha)
        if out is None:
            raise DriftError(f"cannot list the files of commit {self.sha}")
        return sorted(
            line
            for line in out.splitlines()
            if pathlib.PurePosixPath(line).name == manifest_lib.FILENAME
        )


# --- Source text --------------------------------------------------------------


def language(path: str) -> str | None:
    suffix = pathlib.PurePosixPath(path).suffix
    if suffix == ".go":
        return "go"
    if suffix == ".py":
        return "py"
    if suffix in _SCRIPT:
        return "script"
    return None


def _is_test_file(name: str) -> bool:
    stem = name.rsplit(".", 1)[0]
    return (
        name.endswith("_test.go")
        or (
            name.endswith(".py")
            and (stem.startswith("test_") or stem.endswith("_test"))
        )
        or ".test." in name
        or ".spec." in name
    )


# What opens a comment or a string.
_PY_OPENS = re.compile(r"[#\"']")
_OPENS = re.compile(r"//|/\*|[`\"']")


def segments(text: str, lang: str) -> list[tuple[str, str]]:
    """Split source into ("code" | "string" | "comment", text) pieces."""
    out: list[tuple[str, str]] = []
    opens = _PY_OPENS if lang == "py" else _OPENS
    done = 0
    while found := opens.search(text, done):
        begin, mark = found.start(), found.group()
        kind = "string"
        if mark in ("#", "//"):
            kind, end = "comment", _line_end(text, begin)
        elif mark == "/*":
            close = text.find("*/", begin + 2)
            kind, end = "comment", len(text) if close < 0 else close + 2
        elif lang == "py":
            quote = text[begin : begin + 3]
            quote = quote if quote in ('"""', "'''") else mark
            end = _string_end(text, begin, quote, len(quote) == 3)
        elif mark == "`":
            # A Go raw string has no escapes. A template literal has.
            end = _string_end(text, begin, mark, True, lang != "go")
        else:
            end = _string_end(text, begin, mark, False)
        if begin > done:
            out.append(("code", text[done:begin]))
        out.append((kind, text[begin:end]))
        done = end
    if len(text) > done:
        out.append(("code", text[done:]))
    return out


@functools.cache
def _string_stop(quote: str, multiline: bool, escapes: bool) -> re.Pattern:
    """The closing quote, and what else needs a look inside a string."""
    stops = [re.escape(quote)]
    if escapes:
        stops.append(r"\\")
    if not multiline:
        stops.append(r"\n")
    return re.compile("|".join(stops))


def _string_end(
    text: str, begin: int, quote: str, multiline: bool, escapes: bool = True
) -> int:
    stop = _string_stop(quote, multiline, escapes)
    index = begin + len(quote)
    while found := stop.search(text, index):
        if found.group() == "\\":
            index = found.end() + 1  # the escaped character closes nothing
        elif found.group() == "\n":
            return found.start()
        else:
            return found.end()
    return len(text)


def mask(text: str, lang: str) -> str:
    """The text with comments and string contents blanked, at the same offsets."""
    parts = []
    for kind, piece in segments(text, lang):
        parts.append(piece if kind == "code" else re.sub(r"[^\n]", " ", piece))
    return "".join(parts)


def normalize(text: str, lang: str) -> str:
    """The text without comments and cosmetic white space (see the file doc)."""
    out: list[str] = []
    last_word = False  # the last piece written was a word character
    gap = False
    line_start = True
    indent = 0
    base: int | None = None

    def emit(piece: str, word: bool) -> None:
        nonlocal last_word, gap, line_start, base
        if lang == "py" and line_start:
            if base is None:
                base = indent
            if out:
                out.append("\n" + " " * max(indent - base, 0))
        elif gap and word and last_word:
            out.append(" ")
        gap = line_start = False
        out.append(piece)
        last_word = word

    for kind, piece in segments(text, lang):
        if kind == "comment":
            gap = True
            continue
        if kind == "string":
            emit(piece, False)
            continue
        for char in piece:
            if char == "\n":
                gap, line_start, indent = True, True, 0
            elif char.isspace():
                gap = True
                if line_start:
                    indent += 1
            else:
                emit(char, char.isalnum() or char == "_")
    return "".join(out)


def digest(text: str) -> str:
    return "sha256:" + hashlib.sha256(text.encode("utf-8")).hexdigest()


# --- Symbol bodies ------------------------------------------------------------


@dataclass(frozen=True)
class Body:
    start: int
    end: int
    inner: int  # calls are read from here, after the symbol's own name
    receiver: str = ""  # the name a Go method uses for its own value


def _line_end(text: str, index: int) -> int:
    end = text.find("\n", index)
    return len(text) if end < 0 else end


def _close(masked: str, index: int) -> int:
    """Offset after the bracket that closes the one at index."""
    pairs = {"{": "}", "(": ")", "[": "]"}
    depth = 0
    for position in range(index, len(masked)):
        char = masked[position]
        if char in pairs:
            depth += 1
        elif char in pairs.values():
            depth -= 1
            if depth == 0:
                return position + 1
    return len(masked)


def _go_body(masked: str, owner: str, name: str) -> Body | None:
    if owner:
        header = re.search(
            rf"^func\s*\(\s*(?:(\w+)\s+)?\*?{owner}(?:\[[^\]]*\])?\s*\)\s*{name}\s*[(\[]",
            masked,
            re.M,
        )
    else:
        header = re.search(rf"^func\s+{name}\s*[(\[]", masked, re.M)
    if header:
        first = _line_end(masked, header.start())
        line = masked[header.start() : first].rstrip()
        if line.endswith("}") and line.count("{") == line.count("}"):
            end = first
        else:
            close = re.compile(r"^\}[ \t]*$", re.M).search(masked, first)
            # A declaration with no body ends at its own line.
            end = close.end() if close else first
        receiver = (header.group(1) or "") if owner else ""
        return Body(header.start(), end, header.end(), receiver)
    if owner:
        return None
    header = re.search(rf"^(?:type|const|var)\s+{name}\b", masked, re.M)
    if header:
        end = _declaration_end(masked, header.start())
        return Body(header.start(), end, header.end())
    # A name in a `const (` or `var (` block.
    for block in re.finditer(r"^(?:const|var)\s*\(", masked, re.M):
        limit = _close(masked, block.end() - 1)
        entry = re.compile(rf"^[ \t]+((?:\w+\s*,\s*)*{name}\b)", re.M)
        found = entry.search(masked, block.end(), limit)
        if found:
            end = min(_declaration_end(masked, found.start(1)), limit - 1)
            return Body(found.start(1), end, found.end())
    return None


def _declaration_end(masked: str, index: int) -> int:
    """End of the declaration at index: the first line end outside brackets."""
    depth = 0
    for position in range(index, len(masked)):
        char = masked[position]
        if char in "([{":
            depth += 1
        elif char in ")]}":
            depth -= 1
        elif char == "\n" and depth <= 0:
            return position
    return len(masked)


def _py_block(masked: str, header: re.Match) -> int:
    """End offset of the block that the `def` or `class` at header opens."""
    width = len(header.group(1))
    depth = 1 if masked[header.end() - 1] == "(" else 0
    index = header.end()
    while index < len(masked):
        char = masked[index]
        if char in "([{":
            depth += 1
        elif char in ")]}":
            depth -= 1
        elif char == ":" and depth == 0:
            break
        index += 1
    end = _line_end(masked, index)
    position = end + 1
    while position < len(masked):
        stop = _line_end(masked, position)
        line = masked[position:stop]
        if line.strip():
            if len(line) - len(line.lstrip()) <= width:
                break
            end = stop
        position = stop + 1
    return end


def _py_body(masked: str, owner: str, name: str) -> Body | None:
    if owner:
        outer = re.search(rf"^([ \t]*)class\s+{owner}\b", masked, re.M)
        if not outer:
            return None
        limit = _py_block(masked, outer)
        inner = re.compile(rf"^([ \t]+)(?:async\s+)?def\s+{name}\s*\(", re.M)
        header = inner.search(masked, outer.end(), limit)
        if not header:
            return None
        start = header.start() + len(header.group(1))
        return Body(start, _py_block(masked, header), header.end())
    header = re.search(
        rf"^([ \t]*)(?:(?:async\s+)?def\s+{name}\s*\(|class\s+{name}\b)", masked, re.M
    )
    if not header:
        return None
    start = header.start() + len(header.group(1))
    return Body(start, _py_block(masked, header), header.end())


def _script_end(masked: str, index: int) -> int:
    """End of the declaration at index: its closing brace, or its `;`."""
    depth = 0
    arrow = False
    position = index
    while position < len(masked):
        char = masked[position]
        if char == "{" and depth == 0:
            return _close(masked, position)
        if char in "([{":
            depth += 1
        elif char in ")]}":
            if depth == 0:
                return position
            depth -= 1
        elif depth == 0 and char == ";":
            return position + 1
        elif depth == 0 and masked.startswith("=>", position):
            arrow = True
            position += 1
        elif depth == 0 and char == "\n" and arrow:
            if masked[index:position].rstrip()[-2:] != "=>":
                return position
        position += 1
    return len(masked)


def _script_body(masked: str, owner: str, name: str) -> Body | None:
    if owner:
        outer = re.search(
            rf"^(?:export\s+)?(?:abstract\s+)?class\s+{owner}\b[^{{]*", masked, re.M
        )
        if not outer or outer.end() >= len(masked):
            return None
        limit = _close(masked, outer.end())
        method = re.compile(
            rf"^[ \t]*((?:(?:public|private|protected|static|async|override|readonly|get|set)\s+)*"
            rf"#?{name}\s*(?:[<(]|=\s*(?:async\s*)?\())",
            re.M,
        )
        header = method.search(masked, outer.end(), limit)
        if not header:
            return None
        end = _script_end(masked, header.end() - 1)
        return Body(header.start(1), end, header.end())
    header = re.search(
        rf"\bfunction\s*\*?\s*{name}\s*[<(]"
        rf"|\b(?:const|let|var)\s+{name}\b[^=\n]*="
        rf"|\bclass\s+{name}\b",
        masked,
    )
    if not header:
        return None
    return Body(header.start(), _script_end(masked, header.end() - 1), header.end())


_FINDERS = {"go": _go_body, "py": _py_body, "script": _script_body}
_RECEIVERS = {"py": ("self", "cls"), "script": ("this",)}
_KEYWORDS = {"go": _GO_KEYWORDS, "py": _PY_KEYWORDS, "script": _SCRIPT_KEYWORDS}


class Source:
    """One source file: its text, and the text with comments blanked."""

    def __init__(self, path: str, text: str):
        self.path = path
        self.text = text
        self.lang = language(path)
        self.masked = mask(text, self.lang) if self.lang else text

    def body(self, symbol: str) -> Body | None:
        owner, _, name = symbol.rpartition(".")
        # The substring test is cheap, and most sources do not have the name.
        if not self.lang or name not in self.masked:
            return None
        return _FINDERS[self.lang](self.masked, re.escape(owner), re.escape(name))

    def body_hash(self, body: Body) -> str:
        return digest(normalize(self.text[body.start : body.end], self.lang))

    def calls(self, symbol: str, body: Body) -> list[str]:
        """Candidate package symbols that the body calls, in name order."""
        owner = symbol.rpartition(".")[0]
        code = self.masked[body.inner : body.end]
        # Go: `name[T](` is a generic call.
        generic = r"(?:\[[^\]\n]*\])?" if self.lang == "go" else ""
        call = rf"\s*{generic}\s*\("
        names = set(re.findall(rf"(?<![\w.])([A-Za-z_]\w*){call}", code))
        found = names - _KEYWORDS[self.lang]
        receivers = _RECEIVERS.get(self.lang, (body.receiver,))
        for receiver in receivers if owner else ():
            if receiver:
                pattern = rf"(?<![\w.]){re.escape(receiver)}\.([A-Za-z_]\w*){call}"
                found |= {f"{owner}.{name}" for name in re.findall(pattern, code)}
        found.discard(symbol)
        return sorted(found)


class Package:
    """The source files of one directory. Files and symbols are read once."""

    def __init__(self, tree, directory: str, lang: str, source):
        """source: the function that returns the Source of a path, or None."""
        self.tree = tree
        self.directory = directory
        self.lang = lang
        self._source = source
        self._sources: list[Source] | None = None
        self._hashes: dict[str, str | None] = {}

    def sources(self) -> list[Source]:
        if self._sources is None:
            self._sources = []
            for name in self.tree.list_dir(self.directory):
                path = f"{self.directory}/{name}" if self.directory else name
                if language(path) != self.lang or _is_test_file(name):
                    continue
                source = self._source(path)
                if source is not None:
                    self._sources.append(source)
        return self._sources

    def symbol_hash(self, symbol: str) -> str | None:
        """Hash of each definition of symbol in the package, or None."""
        if symbol not in self._hashes:
            self._hashes[symbol] = self._symbol_hash(symbol)
        return self._hashes[symbol]

    def _symbol_hash(self, symbol: str) -> str | None:
        hashes = []
        for source in self.sources():
            body = source.body(symbol)
            if body:
                hashes.append(source.body_hash(body))
        if not hashes:
            return None
        return hashes[0] if len(hashes) == 1 else digest("\n".join(hashes))


# --- Anchor state -------------------------------------------------------------


@dataclass(frozen=True)
class State:
    """The hashes of one anchor in one tree. body is None for a missing symbol."""

    body: str | None
    callees: dict[str, str]

    @property
    def callee_slice(self) -> str:
        return slice_hash(self.callees)


def slice_hash(callees: dict[str, str]) -> str:
    return digest("".join(f"{name} {callees[name]}\n" for name in sorted(callees)))


class Hasher:
    """Compute anchor states over one tree. Files are read once.

    Use one Hasher for all manifests of a tree: most of them anchor the same
    packages, and the reading of a package is most of the work.
    """

    def __init__(self, tree, need_files: bool = False):
        """need_files: an anchored file that the tree lacks is an error."""
        self.tree = tree
        self.need_files = need_files
        self._sources: dict[str, Source | None] = {}
        self._packages: dict[tuple[str, str], Package] = {}

    def _source(self, path: str) -> Source | None:
        if path not in self._sources:
            text = self.tree.read(path)
            self._sources[path] = None if text is None else Source(path, text)
        return self._sources[path]

    def state(self, anchor: manifest_lib.Anchor) -> State:
        source = self._source(anchor.file)
        if source is None and self.need_files:
            raise DriftError(
                f"anchor {anchor.name}: file {anchor.file} is not in the tree. "
                "In Bazel, list it in the `srcs` of the tla_drift_test."
            )
        if source is None or not source.lang:
            return State(None, {})
        if not lint_spec.symbol_defined(anchor.symbol, anchor.file, source.text):
            return State(None, {})
        body = source.body(anchor.symbol)
        if body is None:
            return State(None, {})
        directory = pathlib.PurePosixPath(anchor.file).parent.as_posix()
        directory = "" if directory == "." else directory
        key = (directory, source.lang)
        if key not in self._packages:
            self._packages[key] = Package(
                self.tree, directory, source.lang, self._source
            )
        callees = {}
        for name in source.calls(anchor.symbol, body):
            found = self._packages[key].symbol_hash(name)
            if found:
                callees[name] = found
        return State(source.body_hash(body), callees)


@dataclass(frozen=True)
class Change:
    anchor: manifest_lib.Anchor
    change: str  # BODY, CALLEE, MISSING or STALE
    callee: str = ""

    def __str__(self) -> str:
        where = f"{self.anchor.name}: {self.anchor.symbol} in {self.anchor.file}"
        if self.change == CALLEE:
            return f"{where}: callee {self.callee} changed"
        if self.change == MISSING:
            return f"{where}: the symbol is missing"
        if self.change == STALE:
            return f"{where}: the lock and the manifest list different anchors"
        return f"{where}: the body changed"


def compare(anchor: manifest_lib.Anchor, old: State, new: State) -> list[Change]:
    """Changes of one anchor from old to new. Both hashes are compared."""
    if new.body is None:
        return [Change(anchor, MISSING)]
    if old.body is None:  # the symbol is new: its callees are new with it
        return [Change(anchor, BODY)]
    changes = []
    if old.body != new.body:
        changes.append(Change(anchor, BODY))
    if old.callee_slice != new.callee_slice:
        changes += [
            Change(anchor, CALLEE, name)
            for name in sorted(set(old.callees) | set(new.callees))
            if old.callees.get(name) != new.callees.get(name)
        ]
    return changes


# --- Lock ---------------------------------------------------------------------


def _load_manifest(tree, path: str) -> manifest_lib.Manifest:
    text = tree.read(path)
    if text is None:
        raise DriftError(f"{path}: cannot read the manifest")
    try:
        return manifest_lib.parse(text)
    except manifest_lib.ManifestError as error:
        raise DriftError(f"{path}: {error}") from error


def lock_path(manifest_path: str) -> str:
    return (pathlib.PurePosixPath(manifest_path).parent / LOCK_FILENAME).as_posix()


def build_lock(tree, manifest_path: str, hasher: Hasher | None = None) -> dict:
    """The lock document of one manifest. A missing symbol is an error."""
    manifest = _load_manifest(tree, manifest_path)
    hasher = hasher or Hasher(tree, need_files=True)
    anchors = []
    for anchor in manifest.anchors:
        state = hasher.state(anchor)
        if state.body is None:
            raise DriftError(
                f"{manifest_path}: anchor {anchor.name}: symbol {anchor.symbol} "
                f"is not in {anchor.file}"
            )
        anchors.append(
            {
                "name": anchor.name,
                "kind": anchor.kind,
                "file": anchor.file,
                "symbol": anchor.symbol,
                "body": state.body,
                "callee_slice": state.callee_slice,
                "callees": dict(sorted(state.callees.items())),
            }
        )
    return {
        "version": VERSION,
        "hasher": HASHER,
        "spec": manifest.spec,
        "anchors": anchors,
    }


def render_lock(lock: dict) -> str:
    return json.dumps(lock, indent=2) + "\n"


def _locked_states(lock: object, path: str) -> dict[manifest_lib.Anchor, State]:
    if not isinstance(lock, dict) or lock.get("version") != VERSION:
        raise DriftError(f"{path}: expected a lock with version {VERSION}")
    if lock.get("hasher") != HASHER:
        raise DriftError(
            f"{path}: hasher {lock.get('hasher')!r} is not {HASHER!r}. "
            "Write the lock again with `drift.py lock`."
        )
    states = {}
    try:
        for entry in lock["anchors"]:
            anchor = manifest_lib.Anchor(
                entry["name"], entry["kind"], entry["file"], entry["symbol"]
            )
            callees = dict(entry["callees"])
            if entry["callee_slice"] != slice_hash(callees):
                raise DriftError(f"{path}: anchor {anchor.name}: callee_slice is wrong")
            states[anchor] = State(entry["body"], callees)
    except (KeyError, TypeError, ValueError) as error:
        raise DriftError(f"{path}: malformed lock: {error!r}") from error
    return states


def check_manifest(
    tree,
    manifest_path: str,
    lock_file: str | None = None,
    anchored_files: list[str] | None = None,
    hasher: Hasher | None = None,
) -> list[Change]:
    """Changes between the lock of one manifest and the tree."""
    manifest = _load_manifest(tree, manifest_path)
    if anchored_files is not None:
        expected = set(manifest.files())
        actual = set(anchored_files)
        if actual != expected:
            raise DriftError(
                f"{manifest_path}: BUILD anchor list differs: "
                f"missing {sorted(expected - actual)}, extra {sorted(actual - expected)}"
            )
    lock_file = lock_file or lock_path(manifest_path)
    text = tree.read(lock_file)
    if text is None:
        raise DriftError(f"{lock_file}: no lock. Write it with `drift.py lock`.")
    try:
        locked = _locked_states(json.loads(text), lock_file)
    except json.JSONDecodeError as error:
        raise DriftError(f"{lock_file}: invalid JSON: {error}") from error
    hasher = hasher or Hasher(tree, need_files=True)
    changes = []
    for anchor in manifest.anchors:
        if anchor not in locked:
            changes.append(Change(anchor, STALE))
            continue
        old = locked[anchor]
        new = hasher.state(anchor)
        if anchored_files is not None:
            # Bazel supplies only manifest files. The full-tree check and
            # pr-drift also cover helpers defined in other package files.
            old = State(
                old.body, {k: v for k, v in old.callees.items() if k in new.callees}
            )
        changes += compare(anchor, old, new)
    changes += [
        Change(anchor, STALE) for anchor in locked if anchor not in manifest.anchors
    ]
    return changes


# --- pr-drift -----------------------------------------------------------------


def pr_drift(base_tree, head_tree, base: str, head: str) -> dict:
    """Specs whose anchors changed between two commits (see the file doc)."""

    def entry(anchor, change: str, callee: str = "") -> dict:
        return {
            "name": anchor.name if anchor else "",
            "file": anchor.file if anchor else "",
            "symbol": anchor.symbol if anchor else "",
            "change": change,
            "callee": callee,
        }

    specs = []
    head_manifests = set(head_tree.manifests())
    old, new = Hasher(base_tree), Hasher(head_tree)
    for path in base_tree.manifests():
        before = _load_manifest(base_tree, path)
        manifest = before
        if path not in head_manifests:
            anchors = [entry(None, MANIFEST_REMOVED)]
        else:
            manifest = _load_manifest(head_tree, path)
            anchors = [
                entry(change.anchor, change.change, change.callee)
                for anchor in manifest.anchors
                for change in compare(anchor, old.state(anchor), new.state(anchor))
            ]
            anchors += [
                entry(anchor, ANCHOR_REMOVED)
                for anchor in before.anchors
                if anchor not in manifest.anchors
            ]
        if anchors:
            directory = pathlib.PurePosixPath(path).parent
            specs.append(
                {
                    "spec": (directory / manifest.spec).as_posix(),
                    "manifest": path,
                    "anchors": anchors,
                }
            )
    return {"version": 1, "base": base, "head": head, "specs": specs}


# --- CLI ----------------------------------------------------------------------


def _manifests(tree: FsTree, named: list[str]) -> list[str]:
    paths = named or tree.manifests()
    if not paths:
        raise DriftError(f"no {manifest_lib.FILENAME} under {tree.root}")
    return paths


def _lock(args: argparse.Namespace) -> int:
    tree = FsTree(args.root)
    hasher = Hasher(tree, need_files=True)
    for path in _manifests(tree, args.manifest):
        target = tree.root / lock_path(path)
        text = render_lock(build_lock(tree, path, hasher))
        if tree.read(lock_path(path)) == text:
            print(f"{lock_path(path)}: no change")
            continue
        target.write_text(text, encoding="utf-8")
        print(f"{lock_path(path)}: written")
    return 0


def _check(args: argparse.Namespace) -> int:
    tree = FsTree(args.root)
    paths = _manifests(tree, args.manifest)
    if args.lock and len(paths) != 1:
        raise DriftError("--lock needs one manifest")
    drifted = 0
    hasher = Hasher(tree, need_files=True)
    for path in paths:
        changes = check_manifest(tree, path, args.lock, args.anchored_files, hasher)
        if not changes:
            scope = (
                "supplied anchor files" if args.anchored_files is not None else "tree"
            )
            print(f"{path}: the lock matches the {scope}")
            continue
        drifted += len(changes)
        print(f"{path}: drift")
        for change in changes:
            print(f"  {change}")
    if not drifted:
        return 0
    print(
        f"{drifted} anchor change(s). Read the spec against the changed code, "
        "then write the lock again: bazel run //bazel/tla:drift -- lock"
    )
    if args.observe:
        print("observe mode: the drift is reported and the check passes.")
        return 0
    return 1


def _pr_drift(args: argparse.Namespace) -> int:
    for sha in (args.base, args.head):
        commit = f"{sha}^{{commit}}"
        if run_git(args.root, "rev-parse", "--verify", "--quiet", commit) is None:
            raise DriftError(f"{sha} is not a commit in this repository")
    report = pr_drift(
        GitTree(args.base, root=args.root),
        GitTree(args.head, root=args.root),
        args.base,
        args.head,
    )
    print(json.dumps(report, separators=(",", ":")))
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    root = os.environ.get("BUILD_WORKSPACE_DIRECTORY", ".")
    parser.add_argument("--root", default=root, help="repository root")
    commands = parser.add_subparsers(dest="command", required=True)
    lock = commands.add_parser("lock", help="write the lock of each manifest")
    lock.add_argument("manifest", nargs="*", help="repo-relative manifest path")
    lock.set_defaults(run=_lock)
    check = commands.add_parser("check", help="compare each lock with the tree")
    check.add_argument("manifest", nargs="*", help="repo-relative manifest path")
    check.add_argument("--lock", help="lock path, for one manifest")
    check.add_argument("--observe", action="store_true", help="report, and exit 0")
    check.add_argument(
        "--anchored-files", nargs="*", help="source paths supplied by Bazel"
    )
    check.set_defaults(run=_check)
    pr = commands.add_parser("pr-drift", help="JSON report between two commits")
    pr.add_argument("--base", required=True)
    pr.add_argument("--head", required=True)
    pr.set_defaults(run=_pr_drift)
    args = parser.parse_args(argv)
    try:
        return args.run(args)
    except DriftError as error:
        print(f"drift: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
