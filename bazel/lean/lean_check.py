"""Replay compiled Lean declarations and audit their axioms and theorem types."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

VERSION = "4.37.1"
ALLOWED = ["propext", "Classical.choice", "Quot.sound"]


class Rejected(Exception):
    """A proof gate failed, as distinct from a compiler or toolchain failure."""


def replay(checker, work, modules):
    result = subprocess.run(
        [checker, *modules], cwd=work, stderr=subprocess.PIPE, text=True, check=False
    )
    if result.returncode:
        # Only an actual declaration rejection can satisfy a negative control.
        if "while replaying declaration" in result.stderr:
            raise Rejected(result.stderr)
        raise RuntimeError(f"leanchecker failed ({result.returncode}): {result.stderr}")


def audit(lean, work, args, modules):
    symbols = args.theorem
    if not symbols or len(set(symbols)) != len(symbols):
        raise ValueError("supply at least one theorem and no duplicates")
    if args.root not in modules:
        raise ValueError(f"root module {args.root} missing from sources")
    for name in [*modules, *symbols]:
        if not re.fullmatch(r"[\w']+(?:\.[\w']+)*", name):
            raise ValueError(f"invalid Lean identifier {name}")
    metadata = (
        json.loads(args.metadata.read_text())
        if args.metadata
        else [{"symbol": symbol} for symbol in symbols]
    )
    if [row.get("symbol") for row in metadata] != symbols:
        raise ValueError("metadata must name every theorem in order")
    locked = json.loads(args.type_lock.read_text()) if args.type_lock else None
    if args.type_lock and (not isinstance(locked, dict) or set(locked) != set(symbols)):
        raise ValueError("type lock must cover exactly the requested theorems")

    # Resolve the auditor's own imports from the distribution alone. It adds
    # the work directory to the search path only after elaboration.
    output = subprocess.check_output(
        [lean, "--run", args.auditor.absolute(), *modules, "--", *symbols],
        cwd=work,
        env={k: v for k, v in os.environ.items() if k != "LEAN_PATH"},
        text=True,
    )
    reports = json.loads(output)
    if isinstance(reports, dict) and "error" in reports:
        raise Rejected(reports["error"])
    if [report["symbol"] for report in reports] != symbols:
        raise ValueError("incomplete theorem audit")
    rows = []
    for symbol, report, meta in zip(symbols, reports, metadata):
        if set(report["axioms"]).difference(ALLOWED):
            raise Rejected(f"{symbol} uses forbidden axioms: {report['axioms']}")
        if locked is not None and report["lean_type"] != locked[symbol]:
            raise Rejected(f"theorem type changed for {symbol}: {report['lean_type']}")
        rows.append({"id": symbol.split(".")[-1], **meta, **report, "passed": True})
    return rows


def check(args, work):
    lean = args.lean.absolute()
    version = subprocess.check_output([lean, "--version"], text=True)
    if not version.startswith(f"Lean (version {VERSION},"):
        raise ValueError(version)
    os.environ["LEAN_PATH"] = str(work)
    os.environ["PATH"] = str(lean.parent) + os.pathsep + os.environ["PATH"]
    modules = []
    names = []
    for path in args.src:
        source = path.relative_to(args.package)
        (work / source).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(path, work / source)
        modules.append(
            {
                "path": str(source),
                "sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
            }
        )
        names.append(".".join(source.with_suffix("").parts))
        subprocess.run(
            [lean, "-o", source.with_suffix(".olean"), source], cwd=work, check=True
        )
    replay(args.checker.absolute(), work, names)
    if args.run:
        # A harness can send a corpus to the compiled oracle in one process.
        command = [lean, "--run", work / args.run]
        subprocess.run(args.driver + command, check=True)
        return
    rows = audit(lean, work, args, names)
    if args.out:
        certificate = dict(
            prover="Lean 4",
            prover_version=VERSION,
            sorry_free=True,
            allowed_axioms=ALLOWED,
            modules=sorted(modules, key=lambda m: m["path"]),
            theorems=rows,
        )
        args.out.write_text(
            json.dumps(certificate, ensure_ascii=False, indent=2) + "\n"
        )


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--lean", type=Path, required=True)
    parser.add_argument("--checker", type=Path, required=True)
    parser.add_argument("--auditor", type=Path, required=True)
    parser.add_argument("--type-lock", type=Path)
    parser.add_argument("--package", type=Path, required=True)
    parser.add_argument("--src", type=Path, action="append", required=True)
    parser.add_argument("--root")
    parser.add_argument("--theorem", action="append")
    parser.add_argument("--metadata", type=Path)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--expect", choices=["pass", "fail"], default="pass")
    parser.add_argument("--run")
    parser.add_argument("driver", nargs="*")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(dir=os.getenv("TEST_TMPDIR")) as tmp:
        try:
            check(args, Path(tmp))
        except Rejected as error:
            if args.expect != "fail":
                raise
            print("Expected rejection:", error)
            return
        if args.expect == "fail":
            raise ValueError("invalid proof passed the audit")


if __name__ == "__main__":
    main()
