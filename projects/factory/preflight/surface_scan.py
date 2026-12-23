"""Rank stateful source files that no invariant or TLA+ model covers.

Deterministic structural heuristics give each candidate file a score and
named markers. A file that a `live` INVARIANTS.yaml row names as a mechanism,
or that a tla-manifest.toml anchors, is excluded. clef-flash can reorder the
top files. When the model is unavailable the deterministic rank stays and the
report says so.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tomllib
from pathlib import Path
from typing import Any, Callable

from preflight import invariants, workers_ai

VERSION = 1
# Raise this when a marker or weight changes. It invalidates the hash cache.
HEURISTICS_VERSION = 1
SOURCE_SUFFIXES = (".go", ".py", ".ts", ".tsx", ".js", ".mjs", ".rs")
_NOT_SOURCE = re.compile(
    r"(_test\.go|_test\.py|(^|/)test_[^/]*\.py|\.(test|spec)\.[jt]sx?|\.d\.ts"
    r"|\.pb\.go|_pb2(_grpc)?\.py|_gen\.go)$|(^|/)(testdata|node_modules|vendor)/"
)
MAX_FILE_BYTES = 1 << 20
MAX_HITS = 5
EXCERPT_BYTES = 2000
QUESTIONS = [
    "holds_shared_mutable_state",
    "has_protocol_or_state_machine",
    "worth_formal_model",
]

# (marker, weight, line patterns). A marker counts lines, to MAX_HITS.
_LINE_MARKERS: list[tuple[str, int, re.Pattern[str]]] = [
    (
        "lock",
        3,
        re.compile(
            r"sync\.(RW)?Mutex|\.(R?Lock|TryLock)\(\)|threading\.R?Lock|asyncio\.Lock"
            r"|\bMutex\b|\bRwLock\b|sync\.Once|atomic\.(Add|Store|CompareAndSwap)"
        ),
    ),
    (
        "lease",
        4,
        re.compile(
            r"(?i)\bleases?\b|lease(Until|Expir|Holder|d)|heartbeat|\bfenc(e|ed|ing)\b"
        ),
    ),
    (
        "fsm",
        4,
        re.compile(
            r"^\s*type\s+\w*(State|Status|Phase)\s+(u?int\w*|string)\b"
            r"|^\s*class\s+\w*(State|Status|Phase)\(.*Enum\)"
            r"|^\s*(export\s+)?(enum|type)\s+\w*(State|Status|Phase)\b"
            r"|^\s*switch\b.*\b\w*([Ss]tate|[Ss]tatus|[Pp]hase)\b"
            r"|^\s*match\b.*\b\w*(state|status|phase)\b"
        ),
    ),
    (
        "sql_conn",
        4,
        re.compile(
            r"\*?sql\.Conn\b|pg_(try_)?advisory(_xact)?_lock|(?i:for\s+update\b)"
            r"|\.BeginTx\(|(?i:skip\s+locked)"
        ),
    ),
    (
        "retry_timer",
        2,
        re.compile(
            r"time\.(After|AfterFunc|NewTimer|NewTicker|Sleep|Tick)\("
            r"|context\.With(Timeout|Deadline)\(|(?i:\bretr(y|ies)\b|backoff)"
            r"|\bset(Timeout|Interval)\(|(asyncio|time)\.sleep\("
        ),
    ),
]
_ERROR_PATH_WEIGHT = 3
_GO_ERR = re.compile(r"^\s*(\}\s*else\s+)?if\b.*\berr\s*!=\s*nil.*\{\s*$")
_PY_EXCEPT = re.compile(r"^(\s*)except\b.*:\s*$")
_JS_CATCH = re.compile(r"\bcatch\s*(\([^)]*\))?\s*\{\s*$")
_MUTATION = re.compile(
    r"^\s*(\w+(\[[^\]]*\])?\.)+\w+(\[[^\]]*\])?\s*(=[^=]|\+=|-=|\+\+|--)"
    r"|\.(Delete|Remove|Update|Set|Store|Release|Rollback|Reset|Mark|Put|Insert"
    r"|Cancel|Abort|Unlock|delete|remove|update|set|pop|clear|rollback|release"
    r"|append|add|put|cancel)\w*\("
)
WEIGHTS = {name: weight for name, weight, _ in _LINE_MARKERS} | {
    "error_path_mutation": _ERROR_PATH_WEIGHT
}

QueryRunner = Callable[[str], list[str]]


def is_candidate(path: str) -> bool:
    return path.endswith(SOURCE_SUFFIXES) and not _NOT_SOURCE.search(path)


def bazel_query_runner(
    bazel: str = "bazel", cwd: str | None = None, timeout: float = 300
) -> QueryRunner:
    def run(expression: str) -> list[str]:
        done = subprocess.run(
            [bazel, "query", "--output=label", expression],
            cwd=cwd,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=True,
        )
        return done.stdout.splitlines()

    return run


def candidates(scope: str, run_query: QueryRunner) -> list[str]:
    """Repository paths of the candidate source files in a Bazel scope."""
    paths = set()
    for label in run_query(f'kind("source file", {scope}:*)'):
        label = label.strip()
        if not label.startswith("//") or ":" not in label:
            continue
        package, _, name = label[2:].partition(":")
        path = f"{package}/{name}" if package else name
        if is_candidate(path):
            paths.add(path)
    return sorted(paths)


def _error_path_hits(lines: list[str], suffix: str) -> list[int]:
    """Line numbers of error branches that change state."""
    hits = []
    for index, line in enumerate(lines):
        block: list[str] = []
        if suffix == ".py":
            opened = _PY_EXCEPT.match(line)
            if opened:
                indent = len(opened[1])
                for following in lines[index + 1 : index + 16]:
                    if (
                        following.strip()
                        and len(following) - len(following.lstrip()) <= indent
                    ):
                        break
                    block.append(following)
        elif (suffix == ".go" and _GO_ERR.match(line)) or (
            suffix != ".go" and _JS_CATCH.search(line)
        ):
            depth = 1
            for following in lines[index + 1 : index + 16]:
                depth += following.count("{") - following.count("}")
                if depth <= 0:
                    break
                block.append(following)
        if any(_MUTATION.search(text) for text in block):
            hits.append(index + 1)
    return hits


def analyze(path: str, text: str) -> dict[str, Any]:
    """Score one file. Returns score, marker counts and the matched lines."""
    lines = text.splitlines()
    found: dict[str, list[int]] = {}
    for number, line in enumerate(lines, 1):
        if len(line) > 400:
            continue
        for marker, _, pattern in _LINE_MARKERS:
            if pattern.search(line):
                found.setdefault(marker, []).append(number)
    error_hits = _error_path_hits(lines, Path(path).suffix)
    if error_hits:
        found["error_path_mutation"] = error_hits
    markers = {name: len(found[name]) for name in sorted(found)}
    score = sum(WEIGHTS[name] * min(count, MAX_HITS) for name, count in markers.items())
    if markers:
        score += 2 * (len(markers) - 1)
    evidence = sorted({n for numbers in found.values() for n in numbers[:MAX_HITS]})
    return {
        "score": score,
        "markers": markers,
        "lines": [{"line": n, "text": lines[n - 1].strip()[:160]} for n in evidence],
    }


def manifest_anchors(root: Path) -> dict[str, str]:
    """Map each file a tla-manifest.toml anchors to "tla-manifest:<path>".

    Every string under a `file` key counts as an anchored repository path.
    A manifest that does not parse raises: silent loss of coverage would
    rank a modelled file as unmodelled.
    """
    covered: dict[str, str] = {}

    def walk(node: Any, source: str) -> None:
        if isinstance(node, dict):
            for key, value in node.items():
                if key == "file" and isinstance(value, str):
                    covered.setdefault(value, "tla-manifest:" + source)
                else:
                    walk(value, source)
        elif isinstance(node, list):
            for value in node:
                walk(value, source)

    for path in invariants.find_files(root, "tla-manifest.toml"):
        walk(tomllib.loads((root / path).read_text(encoding="utf-8")), path)
    return covered


def covered_by(path: str, coverage: dict[str, str]) -> str | None:
    if path in coverage:
        return coverage[path]
    for mechanism, owner in coverage.items():
        if path.startswith(mechanism + "/"):
            return owner
    return None


def load_cache(path: Path | None) -> dict[str, str]:
    if path is None or not path.is_file():
        return {}
    try:
        document = json.loads(path.read_text(encoding="utf-8"))
    except ValueError:
        return {}
    if (
        not isinstance(document, dict)
        or document.get("version") != VERSION
        or document.get("heuristics_version") != HEURISTICS_VERSION
        or not isinstance(document.get("files"), dict)
    ):
        return {}
    return {k: v for k, v in document["files"].items() if isinstance(v, str)}


def store_cache(path: Path, files: dict[str, str]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + ".tmp")
    document = {
        "version": VERSION,
        "heuristics_version": HEURISTICS_VERSION,
        "files": dict(sorted(files.items())),
    }
    temporary.write_text(json.dumps(document, indent=1) + "\n", encoding="utf-8")
    os.replace(temporary, path)


def scan(
    root: Path,
    paths: list[str],
    client: workers_ai.Client,
    *,
    coverage: dict[str, str] | None = None,
    cache_path: Path | None = None,
    top_n: int = 5,
    limit: int = 50,
) -> dict[str, Any]:
    """Build the surface scan report for `paths` under `root`."""
    if coverage is None:
        coverage = invariants.live_mechanisms(root) | manifest_anchors(root)
    cached = load_cache(cache_path)
    hashes: dict[str, str] = {}
    ranked, excluded, unchanged, unreadable = [], [], [], []
    unmarked = 0
    for path in sorted(set(paths)):
        owner = covered_by(path, coverage)
        if owner:
            excluded.append({"path": path, "covered_by": owner})
            continue
        try:
            data = (root / path).read_bytes()
        except OSError:
            unreadable.append(path)
            continue
        digest = hashlib.sha256(data).hexdigest()
        hashes[path] = digest
        if cached.get(path) == digest:
            unchanged.append(path)
            continue
        if len(data) > MAX_FILE_BYTES:
            unreadable.append(path)
            del hashes[path]
            continue
        result = analyze(path, data.decode("utf-8", errors="replace"))
        if result["score"] == 0:
            unmarked += 1
            continue
        ranked.append({"path": path, "sha256": digest, **result, "model": None})

    ranked.sort(key=lambda entry: (-entry["score"], entry["path"]))
    for position, entry in enumerate(ranked, 1):
        entry["deterministic_rank"] = position

    top = ranked[: max(top_n, 0)]
    yes: dict[str, int] = {}
    for entry in top:
        excerpt = "\n".join(f"{l['line']}: {l['text']}" for l in entry["lines"])
        state = {
            "path": entry["path"],
            "markers": entry["markers"],
            "excerpt": excerpt.encode()[:EXCERPT_BYTES].decode(
                "utf-8", errors="ignore"
            ),
        }
        try:
            answer = client.decide(state, QUESTIONS)
            votes = sum(answer.value.values()) if answer.ok else 0
        except Exception as error:  # the model tier never stops the report
            answer = client.failed("clef-flash", error)
        entry["model"] = answer.to_json()
        if answer.ok:
            entry["model"]["answers"] = answer.value
            yes[entry["path"]] = votes
        else:
            # An unanswered file is scanned again on the next run.
            hashes.pop(entry["path"], None)
    rank_source = "deterministic"
    if top and len(yes) == len(top):
        # Reorder only when the model answered for every file in the top set.
        top.sort(key=lambda entry: (-yes[entry["path"]], entry["deterministic_rank"]))
        ranked[: len(top)] = top
        rank_source = "model"
    for position, entry in enumerate(ranked, 1):
        entry["rank"] = position
        del entry["lines"]

    # A ranked file outside the report is scanned again on the next run.
    for entry in ranked[max(limit, 0) :]:
        hashes.pop(entry["path"], None)
    if cache_path is not None:
        store_cache(cache_path, hashes)
    return {
        "version": VERSION,
        "heuristics_version": HEURISTICS_VERSION,
        "candidates": len(set(paths)),
        "ranked": ranked[: max(limit, 0)],
        "ranked_total": len(ranked),
        "unmarked": unmarked,
        "excluded": excluded,
        "unchanged": unchanged,
        "unreadable": unreadable,
        "rank_source": rank_source,
        "model": client.status(),
        "model_usage": client.usage(),
    }


def main(argv: list[str] | None = None, run_query: QueryRunner | None = None) -> int:
    parser = argparse.ArgumentParser(prog="surface_scan", description=__doc__)
    parser.add_argument("--repo-root", default=".", help="repository checkout")
    parser.add_argument(
        "--scope", default="//projects/...", help="Bazel package pattern"
    )
    parser.add_argument(
        "--files-from",
        help="read candidate paths from this file, one per line, and skip bazel query",
    )
    parser.add_argument(
        "--bazel", default="bazel", help="bazel executable for the query"
    )
    parser.add_argument(
        "--cache", help="content-hash cache file; unchanged files are skipped"
    )
    parser.add_argument(
        "--top-n", type=int, default=5, help="files the model can reorder"
    )
    parser.add_argument(
        "--limit", type=int, default=50, help="ranked files in the report"
    )
    workers_ai.add_arguments(parser)
    args = parser.parse_args(argv)

    root = Path(args.repo_root).resolve()
    try:
        if args.files_from:
            listed = Path(args.files_from).read_text(encoding="utf-8").splitlines()
        else:
            runner = run_query or bazel_query_runner(args.bazel, str(root))
            listed = candidates(args.scope, runner)
        paths = [invariants.repo_path(root, p.strip()) for p in listed]
        report = scan(
            root,
            [p for p in paths if is_candidate(p)],
            workers_ai.from_args(args),
            cache_path=Path(args.cache) if args.cache else None,
            top_n=args.top_n,
            limit=args.limit,
        )
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"surface_scan: {error}", file=sys.stderr)
        return 2
    json.dump(report, sys.stdout, indent=1)
    sys.stdout.write("\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
