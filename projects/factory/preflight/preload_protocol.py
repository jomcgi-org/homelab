"""Collect the protocol context of one source file before an agent reads it.

The report holds the 1-hop callers and callees from a supplied Mandoline
result, a sentinel inventory of the file's package, the TLA+ packs whose
markers match, and the documented assumptions and deferred cases of the
nearest ARCHITECTURE.md and INVARIANTS.yaml. Model steps fall back to
deterministic output and carry the label "unavailable".
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from itertools import accumulate
from pathlib import Path
from typing import Any

from preflight import invariants, surface_scan, workers_ai

VERSION = 1
MAX_SYMBOLS = 40
MAX_ENTRIES = 100
SOURCE_BYTES = 6000
MODEL_STRING_CHARS = 300
MODEL_LIST_ITEMS = 50
SYMBOL_CHARS = 200
EXCERPT_CHARS = 400
# How much of that is before the phrase that selected the paragraph.
EXCERPT_LEAD = 160
EXTRACT_FIELDS = ["assumptions", "deferred_cases"]
DEFAULT_PACKS_DIR = "bazel/tla/packs"

# Symbols dropped when clef-flash is unavailable.
NOISE = re.compile(
    r"(?i)(^|[./:])(log|logs|logger|logging|slog|zap|logrus|klog|glog|metrics?"
    r"|prometheus|promauto|otel|opentelemetry|trace|tracer|tracing|telemetry"
    r"|statsd|sentry|console)([./:]|$)"
    r"|(^|[./:])(Debugf?|Infof?|Warnf?|Warningf?|Errorf|Printf|Println|Sprintf"
    r"|debug|info|warning|print)$"
)
_SYMBOL_KEYS = ("symbol", "name", "function", "qualified_name", "id")
_FILE_KEYS = ("file", "path")

_COMMENT = re.compile(r"^\s*(//|#|\*|/\*)")
_ERR_DEFINITION = re.compile(
    r"^\s*(?:var\s+)?(Err[A-Z]\w*)\s*(?:error\s*)?="
    r"|^\s*class\s+(\w*(?:Error|Exception))\("
    r"|^\s*(?:export\s+)?class\s+(\w*Error)\s+extends\b"
)
_ERR_CHECK = re.compile(r"errors\.(?:Is|As)\(\s*[\w.]+\s*,\s*&?([\w.]+)")
_ERR_NIL = re.compile(r"\berr\s*[!=]=\s*nil\b")
_NIL_BRANCH = re.compile(
    r"\b(if|elif|while|case|switch|when)\b.*("
    r"[!=]=\s*nil\b|\bis\s+(not\s+)?None\b|[!=]==?\s*(null|undefined)\b"
    r"|[!=]==?\s*(\"\"|''|0)(?![\w.])|\blen\([^)]*\)\s*(==|!=|>|<=)\s*0\b)"
)
_TIMEOUT = re.compile(
    r"(?i:timeout|deadline|\bttl\b|expir)|time\.(Nanosecond|Millisecond|Second|Minute|Hour)\b"
    r"|timedelta\(|\bset(Timeout|Interval)\("
)
_BOUND = re.compile(
    r"(?i)\b\w*(max|min|limit|cap|size|retries|attempts|threshold|bound|budget)\w*"
    r"\s*(:?=|:)\s*[\w.(]*\d"
    r"|[^-=<>](<=|>=|<|>)\s*(?![01]\b)\d+\b"
)
_DOC_KEYWORDS = re.compile(
    r"(?i)\bassum\w*|\bdefer\w*|\bnot yet\b|\bout of scope\b|\blater\b"
    r"|\bfuture work\b|\bknown gap\b|\bunsupported\b|\blimitation\w*|\baccepted risk\b"
)
_PACK_HEADER = re.compile(r"^\s*\\\*\s*preflight-markers:\s*(.+?)\s*$")


# --- call graph -----------------------------------------------------------


def _node(value: Any) -> tuple[str, str] | None:
    if isinstance(value, str) and value:
        return value, ""
    if not isinstance(value, dict):
        return None
    symbol = next((value[k] for k in _SYMBOL_KEYS if isinstance(value.get(k), str)), "")
    location = value.get("location") if isinstance(value.get("location"), dict) else {}
    file = next(
        (
            n[k]
            for n in (value, location)
            for k in _FILE_KEYS
            if isinstance(n.get(k), str)
        ),
        "",
    )
    return (symbol, file) if symbol else None


def _edges(node: Any, found: list[tuple[tuple[str, str], tuple[str, str]]]) -> None:
    if isinstance(node, list):
        for value in node:
            _edges(value, found)
        return
    if not isinstance(node, dict):
        return
    if "caller" in node and "callee" in node:
        caller, callee = _node(node["caller"]), _node(node["callee"])
        if caller and callee:
            found.append((caller, callee))
    own = _node(node)
    if own:
        for value in (
            node.get("callers") if isinstance(node.get("callers"), list) else []
        ):
            if other := _node(value):
                found.append((other, own))
        for value in (
            node.get("callees") if isinstance(node.get("callees"), list) else []
        ):
            if other := _node(value):
                found.append((own, other))
    for value in node.values():
        _edges(value, found)


def callgraph(document: Any, target: str, client: workers_ai.Client) -> dict[str, Any]:
    """1-hop callers and callees of `target` from a Mandoline result.

    `document` is the factory-mandoline envelope or its `result`. Edges are
    read from {"caller", "callee"} objects and from "callers" or "callees"
    lists on a symbol object. A document with no such edge gives the status
    "unrecognized" and empty lists.
    """
    empty = {"callers": [], "callees": [], "dropped": [], "filter": "none"}
    if document is None:
        return {"status": "absent", **empty}
    status = "complete"
    if isinstance(document, dict) and "status" in document and "result" in document:
        status = str(document["status"])
        if status not in ("complete", "partial") or document["result"] is None:
            return {"status": "unavailable", "reason": status, **empty}
        document = document["result"]
    found: list[tuple[tuple[str, str], tuple[str, str]]] = []
    _edges(document, found)
    if not found:
        return {"status": "unrecognized", **empty}

    callers, callees = {}, {}
    for caller, callee in found:
        if callee[1] == target and caller[1] != target:
            callers.setdefault(caller, callee[0])
        if caller[1] == target and callee[1] != target:
            callees.setdefault(callee, caller[0])
    symbols = sorted({node[0] for node in [*callers, *callees]})

    noise: dict[str, str] = {}
    model = None
    asked = symbols[:MAX_SYMBOLS]
    if asked:
        questions = ["is_logging_or_metrics_noise: " + symbol for symbol in asked]
        try:
            answer = client.decide({"target": target, "symbols": asked}, questions)
            if answer.ok:
                noise = {
                    s: "model" for s, q in zip(asked, questions) if answer.value[q]
                }
        except Exception as error:  # the model tier never stops the report
            answer, noise = client.failed("clef-flash", error), {}
        model = answer.to_json()
    for symbol in symbols:
        # The denylist covers every symbol that got no model answer.
        if (
            model is None or model["label"] != workers_ai.OK or symbol not in asked
        ) and (NOISE.search(symbol)):
            noise[symbol] = "denylist"

    def listed(nodes: dict[tuple[str, str], str]) -> list[dict[str, str]]:
        return [
            {
                "symbol": symbol[:SYMBOL_CHARS],
                "file": file[:SYMBOL_CHARS],
                "via": via[:SYMBOL_CHARS],
            }
            for (symbol, file), via in sorted(nodes.items())
            if symbol not in noise
        ]

    return {
        "status": status,
        "callers": listed(callers),
        "callees": listed(callees),
        "dropped": [
            {"symbol": s[:SYMBOL_CHARS], "by": by} for s, by in sorted(noise.items())
        ],
        "filter": "model" if model and model["label"] == workers_ai.OK else "denylist",
        "model": model,
    }


# --- sentinel inventory ---------------------------------------------------


def package_files(root: Path, target: str) -> list[str]:
    """The target and the other source files of its directory, tests left out."""
    directory = (root / target).parent
    files = {target}
    for path in sorted(directory.iterdir()):
        relative = path.relative_to(root).as_posix()
        if path.is_file() and surface_scan.is_candidate(relative):
            files.add(relative)
    return sorted(files)


def sentinels(root: Path, files: list[str]) -> dict[str, Any]:
    """Error values, nil and zero branches, timeouts and numeric bounds.

    The first file is read first, so its entries survive the entry limit.
    """
    found: dict[str, list[dict[str, Any]]] = {
        "errors": [],
        "nil_branches": [],
        "timeouts": [],
        "bounds": [],
    }
    error_checks = 0
    seen: set[tuple[str, str, str]] = set()
    for file in files:
        try:
            text = (root / file).read_text(encoding="utf-8", errors="replace")
        except OSError:
            continue
        for number, line in enumerate(text.splitlines(), 1):
            if _COMMENT.match(line) or len(line) > 400:
                continue
            where = {"file": file, "line": number}
            named = [(check[1], "check") for check in _ERR_CHECK.finditer(line)]
            if definition := _ERR_DEFINITION.match(line):
                named.insert(
                    0, (next(g for g in definition.groups() if g), "definition")
                )
            for name, kind in named:
                # One entry for each name and kind in a file: the first line.
                if (name, kind, file) not in seen:
                    seen.add((name, kind, file))
                    found["errors"].append({"name": name, "kind": kind, **where})
            error_checks += len(_ERR_NIL.findall(line))
            entry = {**where, "text": line.strip()[:160]}
            if _NIL_BRANCH.search(_ERR_NIL.sub("", line)):
                found["nil_branches"].append(entry)
            if _TIMEOUT.search(line) and re.search(r"\d", line):
                found["timeouts"].append(entry)
            elif _BOUND.search(line):
                found["bounds"].append(entry)
    truncated = sorted(
        kind for kind, entries in found.items() if len(entries) > MAX_ENTRIES
    )
    return {
        **{kind: entries[:MAX_ENTRIES] for kind, entries in found.items()},
        "error_checks": error_checks,
        "truncated": truncated,
    }


# --- TLA+ packs -----------------------------------------------------------


def _code_words(text: str) -> tuple[str, str]:
    lowered = text.lower()
    return lowered, lowered.replace("_", "")


def match_packs(root: Path, packs_dir: str, text: str) -> dict[str, Any]:
    """Packs whose marker words occur in the target's text.

    A pack declares its markers on one `\\* preflight-markers: a, b` comment
    line in its first 40 lines: the code words that call for the pack. A word
    matches without regard to case, and `head_sha` also matches `HeadSHA`.
    A pack is listed when two of its words match, or its only word. A missing
    directory gives no pack.
    """
    directory = root / packs_dir
    if not directory.is_dir():
        return {"packs": [], "packs_without_markers": []}
    lowered, joined = _code_words(text)
    packs, bare = [], []
    for path in sorted(directory.glob("*.tla")):
        declared: set[str] = set()
        head = path.read_text(encoding="utf-8", errors="replace").splitlines()[:40]
        for line in head:
            if header := _PACK_HEADER.match(line):
                declared |= {
                    w.strip().lower() for w in header[1].split(",") if w.strip()
                }
        relative = path.relative_to(root).as_posix()
        if not declared:
            bare.append(relative)
            continue
        matched = sorted(
            w for w in declared if w in lowered or w.replace("_", "") in joined
        )
        if len(matched) >= min(2, len(declared)):
            packs.append(
                {"pack": relative, "markers": sorted(declared), "matched": matched}
            )
    packs.sort(key=lambda pack: (-len(pack["matched"]), pack["pack"]))
    return {"packs": packs, "packs_without_markers": bare}


# --- documented assumptions and deferred cases ----------------------------


def _clip(text: str) -> str:
    return text.encode()[:SOURCE_BYTES].decode("utf-8", errors="ignore")


def _strings(value: Any) -> list[str] | None:
    if value is None:
        return []
    if isinstance(value, str):
        value = [value] if value.strip() else []
    if isinstance(value, list) and all(isinstance(item, str) for item in value):
        # Model text is untrusted: bound each string and the list.
        return [item[:MODEL_STRING_CHARS] for item in value[:MODEL_LIST_ITEMS]]
    return None


def documented(root: Path, target: str, client: workers_ai.Client) -> dict[str, Any]:
    """Assumptions and deferred cases that the nearest documents record."""
    start = Path(target).parent
    sources: list[tuple[str, str, str]] = []
    excerpts, open_rows = [], []

    architecture = invariants.nearest(root, start, "ARCHITECTURE.md")
    if architecture:
        selected = []
        paragraph: list[str] = []
        first = 0
        text = (root / architecture).read_text(encoding="utf-8")
        for number, line in enumerate([*text.splitlines(), ""], 1):
            if line.strip():
                first = first if paragraph else number
                paragraph.append(line)
                continue
            flat = " ".join(" ".join(paragraph).split())
            if hit := _DOC_KEYWORDS.search(flat):
                selected.append(flat)
                begin = min(hit.start() - EXCERPT_LEAD, len(flat) - EXCERPT_CHARS)
                begin = max(begin, 0)
                # In `flat`, each line ends with one blank.
                ends = accumulate(len(" ".join(t.split())) + 1 for t in paragraph)
                excerpts.append(
                    {
                        "file": architecture,
                        "line": first + sum(end <= hit.start() for end in ends),
                        "text": flat[begin : begin + EXCERPT_CHARS],
                    }
                )
            paragraph = []
        sources.append(("architecture", architecture, "\n\n".join(selected)))

    catalogue = invariants.nearest(root, start, "INVARIANTS.yaml")
    if catalogue:
        rows = invariants.parse(
            (root / catalogue).read_text(encoding="utf-8"), catalogue
        )
        open_rows = [
            {"id": row.id, "state": row.state, "statement": row.statement}
            for row in rows
            if row.state in ("designed", "unproven")
        ]
        listing = "\n".join(f"{row.id} ({row.state}): {row.statement}" for row in rows)
        sources.append(("invariants", catalogue, listing))

    directory = (root / start).resolve()
    while directory == root or root in directory.parents:
        logic = directory / "stpa" / "logic.json"
        if logic.is_file():
            relative = logic.relative_to(root).as_posix()
            sources.append(("stpa_logic", relative, logic.read_text(encoding="utf-8")))
            break
        if directory == root:
            break
        directory = directory.parent

    reports = []
    for kind, path, text in sources:
        report: dict[str, Any] = {
            "kind": kind,
            "path": path,
            "assumptions": [],
            "deferred": [],
        }
        if text.strip():
            try:
                answer = client.extract(_clip(text), EXTRACT_FIELDS)
                if answer.ok:
                    assumptions = _strings(answer.value.get("assumptions"))
                    deferred = _strings(answer.value.get("deferred_cases"))
                    if assumptions is None or deferred is None:
                        answer = client.reject(answer, "field types")
                    else:
                        report["assumptions"] = assumptions
                        report["deferred"] = deferred
            except Exception as error:  # the model tier never stops the report
                answer = client.failed("clairic", error)
                report["assumptions"], report["deferred"] = [], []
            report["model"] = answer.to_json()
            report["truncated"] = len(text.encode()) > SOURCE_BYTES
        else:
            report["model"] = None
        reports.append(report)
    return {
        "sources": reports,
        "open_rows": open_rows,
        "excerpts": excerpts[:MAX_ENTRIES],
    }


def preload(
    root: Path,
    target: str,
    client: workers_ai.Client,
    *,
    mandoline: Any = None,
    packs_dir: str = DEFAULT_PACKS_DIR,
) -> dict[str, Any]:
    """Build the preload report for `target`, a repository path."""
    root = root.resolve()
    target = invariants.repo_path(root, target)
    text = (root / target).read_text(encoding="utf-8", errors="replace")
    files = package_files(root, target)
    markers = surface_scan.analyze(target, text)["markers"]
    return {
        "version": VERSION,
        "target": target,
        "package_files": files,
        "markers": markers,
        "callgraph": callgraph(mandoline, target, client),
        "sentinels": sentinels(root, [target, *(f for f in files if f != target)]),
        **match_packs(root, packs_dir, text),
        "documented": documented(root, target, client),
        "model": client.status(),
        "model_usage": client.usage(),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(prog="preload_protocol", description=__doc__)
    parser.add_argument("--repo-root", default=".", help="repository checkout")
    parser.add_argument(
        "--target", required=True, help="source file, as a repository path"
    )
    parser.add_argument(
        "--mandoline-json",
        help="a factory-mandoline result file; this tool runs no analyzer",
    )
    parser.add_argument("--packs-dir", default=DEFAULT_PACKS_DIR)
    workers_ai.add_arguments(parser)
    args = parser.parse_args(argv)
    try:
        mandoline = None
        if args.mandoline_json:
            mandoline = json.loads(
                Path(args.mandoline_json).read_text(encoding="utf-8")
            )
        report = preload(
            Path(args.repo_root),
            args.target,
            workers_ai.from_args(args),
            mandoline=mandoline,
            packs_dir=args.packs_dir,
        )
    except (OSError, ValueError) as error:
        print(f"preload_protocol: {error}", file=sys.stderr)
        return 2
    json.dump(report, sys.stdout, indent=1)
    sys.stdout.write("\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
