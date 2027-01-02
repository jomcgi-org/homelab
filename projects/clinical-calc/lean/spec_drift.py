"""Lock Rust tokens for the calculator and exact arithmetic, excluding tests."""

import hashlib
import json
from pathlib import Path
import re
import sys

FILES = ("rational.rs", "local_anaesthetic.rs")
# Treat literals as single tokens, even when they contain braces or comments.
TOKEN = re.compile(
    r'\s+|//[^\n]*|/\*|(?:b|c)?r(\#*)".*?"\1|(?:b|c)?"(?:\\.|[^"\\])*"|'
    r"b?'(?:\\.|[^'\\])'|\w+|::|->|=>|[<>!=]=|&&|\|\||\S",
    re.DOTALL,
)
COMMENT = re.compile(r"/\*|\*/")
PAIRS = {"(": ")", "[": "]", "{": "}"}
TEST = ["#", "[", "cfg", "(", "test", ")", "]"]


def tokenize(text):
    pos = 0
    while pos < len(text):
        match = TOKEN.match(text, pos)
        token, pos = match[0], match.end()
        if token == "/*":
            depth = 1
            for marker in COMMENT.finditer(text, pos):
                depth += 1 if marker[0] == "/*" else -1
                if not depth:
                    pos = marker.end()
                    break
            else:
                raise ValueError("unterminated block comment")
        elif not token.isspace() and not token.startswith("//"):
            yield token


def delimiters(tokens):
    """Map each opening delimiter to its matching closing delimiter."""
    stack, ends = [], {}
    for i, token in enumerate(tokens):
        if token in PAIRS:
            stack.append(i)
        elif token in PAIRS.values():
            if not stack or PAIRS[tokens[stack[-1]]] != token:
                raise ValueError(f"unexpected {token}")
            ends[stack.pop()] = i
    if stack:
        raise ValueError("unclosed Rust delimiter")
    return ends


def digest(tokens):
    return hashlib.sha256(
        json.dumps(tokens, separators=(",", ":")).encode()
    ).hexdigest()


def items(text):
    """Lock every production token in order and name the changed declarations."""
    tokens = list(tokenize(text))
    ends = delimiters(tokens)
    hashes = {}

    def record(key, part):
        if key in hashes:
            raise ValueError(f"duplicate Rust symbol {key}")
        hashes[key] = digest(part)

    def block(start, stop, owner=""):
        i = start
        while i < stop:
            first = i
            test = False
            while tokens[i : i + 2] == ["#", "["]:
                end = ends[i + 1] + 1
                test |= tokens[i:end] == TEST
                i = end
            if tokens[i] == "pub":
                i += 1
                if tokens[i] == "(":
                    i = ends[i] + 1
            if tokens[i : i + 2] == ["const", "fn"]:
                i += 1
            kind, name = tokens[i : i + 2]
            if kind not in {
                "impl",
                "fn",
                "struct",
                "enum",
                "const",
                "static",
                "use",
                "mod",
                "type",
            }:
                raise ValueError(
                    f"unrecognized Rust declaration at {tokens[i : i + 5]}"
                )
            header = i
            while i < stop:
                if tokens[i] == ";":
                    i += 1
                    break
                if tokens[i] == "{" and kind in {"impl", "fn", "struct", "enum", "mod"}:
                    body = i
                    i = ends[i] + 1
                    break
                i = ends.get(i, i) + 1
            else:
                raise ValueError(f"incomplete item {name}")
            if test:
                continue
            if kind == "impl":
                record(" ".join(tokens[header:body]), tokens[first:body])
                yield from tokens[first : body + 1]
                yield from block(body + 1, i - 1, tokens[body - 1] + "::")
                yield "}"
            else:
                if kind == "use":
                    name = " ".join(tokens[header : i - 1])
                record(owner + name, tokens[first:i])
                yield from tokens[first:i]

    record("<file>", list(block(0, len(tokens))))
    return hashes


def snapshot(root):
    return {name: items((root / "rust/src" / name).read_text()) for name in FILES}


def check(expected, actual):
    changes = [
        f"{file}: {name}"
        for file in FILES
        for name in sorted(expected[file].keys() | actual[file].keys())
        if expected[file].get(name) != actual[file].get(name)
    ]
    if changes:
        raise ValueError(
            "Review the Lean model before updating the lock. Changed Rust items:\n"
            + "\n".join(changes)
        )


if __name__ == "__main__":
    root = Path(__file__).absolute().parents[1]
    lock = root / "lean/spec-lock.json"
    if sys.argv[1:] == ["lock"]:
        lock.write_text(json.dumps(snapshot(root), indent=2, sort_keys=True) + "\n")
    else:
        check(json.loads(lock.read_text()), snapshot(root))
