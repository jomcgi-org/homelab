#!/usr/bin/env python3
"""Reject new instances of patterns that have broken production here.

Usage:
    python3 bazel/tools/ci/source_ratchet.py BASE_REF [HEAD_REF]
    python3 bazel/tools/ci/source_ratchet.py --hook < claude-hook-json

Each rule below except the last two replaces a custom Semgrep rule removed in
#4777. The check is a ratchet: it collects findings from every file the PR
changes, at BASE and at HEAD, and fails only on findings HEAD adds. Existing
instances are grandfathered until someone removes them.

A finding is keyed by what it is, not by its line: the enclosing function and
the method for Python rules, the image, hostname, command or object for the
others.
So reformatting, re-wrapping, or moving code between changed files does not
create a "new" finding, while a genuinely new call does.

A line may opt out with a comment naming the rule and a reason, for example
`# ratchet-allow: svc-url (test fixture for the resolver)`. Reviewers see
every opt-out in the diff.

Rules:
  image-digest      `@sha256:` pinned on one of this repo's own images
                    (ghcr.io/jomcgi/...) in YAML. Build-time pinning replaces
                    tags; a hand pin goes stale into ImagePullBackOff.
                    Third-party digest pins and `digest:` placeholders are fine.
  svc-url           An in-cluster Service DNS name in Go, Python, JS or TS
                    source (not tests, not comments). Helm prepends the
                    release name, so a rename silently breaks it.
  sync-session      `session.execute|exec|scalars|commit|flush(...)` inside
                    `async def` and not under an `await`: it blocks the loop.
  session-to-thread `session` handed to `to_thread` or `run_in_executor`:
                    Sessions are not thread-safe.
  session-add-loop  `session.add(...)` inside a loop with no per-iteration
                    commit, flush or `begin_nested()`.
  kubectl-mutate    A kubectl or helm command that writes to the cluster, in a
                    shell script. The cluster is GitOps; change git instead.
  force-sync        `Force=true` in the Argo CD sync options of an object that
                    is not a hook. It recreates an object that cannot change in
                    place, such as a Job. With server-side apply, Argo CD first
                    compares with a dry run. The API server refuses the change,
                    and the Application stops syncing (HOME-2568). A kept Job
                    without the option stops it too, and passes this rule.
  job-deadline      A Job without `activeDeadlineSeconds`. When its pod cannot
                    pull the image, the Job never fails. A sync then waits
                    without end for a hook Job, and for each Job when it has a
                    second wave or phase. It ignores new commits.

`--hook` runs only the kubectl/helm check on a Claude Code PreToolUse payload
and exits 2 to block, so the hook and the script rule share one parser.
"""

from __future__ import annotations

import argparse
import ast
from collections import Counter
from dataclasses import dataclass
import json
import re
import shlex
import subprocess
import sys
from typing import Callable, Iterator, Sequence

ALLOW = re.compile(r"ratchet-allow:\s*([a-z-]+)")

EXPLAIN = {
    "image-digest": "hand-pinned digest on a repo-built image; remove it, the build pins tags",
    "svc-url": "hardcoded in-cluster URL; read it from an env var set in values.yaml",
    "sync-session": "sync Session I/O inside async def; move it into asyncio.to_thread with a fresh Session",
    "session-to-thread": "Session passed across threads; pass plain data and open a Session in the worker",
    "session-add-loop": "session.add in a loop; build the rows and session.add_all(...) once",
    "kubectl-mutate": "cluster write in a script; the cluster is GitOps, change git instead",
    "force-sync": "a kept object stops the Application's syncs when an immutable field changes, with or without Force=true; use a Sync hook with BeforeHookCreation, or allow the line if the Application sets ServerSideDiff=false (docs/runbooks/argocd-outofsync.md)",
    "job-deadline": "Job without activeDeadlineSeconds; a pod that cannot start can hold the sync without end (docs/runbooks/argocd-outofsync.md)",
}


@dataclass(frozen=True)
class Finding:
    rule: str
    line: int
    text: str
    ident: str

    @property
    def key(self) -> tuple[str, str]:
        return (self.rule, self.ident)


def _is_test_path(path: str) -> bool:
    name = path.rsplit("/", 1)[-1]
    return (
        "/tests/" in f"/{path}"
        or "/testdata/" in f"/{path}"
        or "/fixtures/" in f"/{path}"
        or name.startswith("test_")
        or name == "conftest.py"
        or re.search(r"(_test|\.test|\.spec)\.[a-z]+$", name) is not None
    )


def _finding(rule: str, lines: list[str], lineno: int, ident: str) -> Finding | None:
    text = lines[lineno - 1] if 0 < lineno <= len(lines) else ""
    if any(m.group(1) == rule for m in ALLOW.finditer(text)):
        return None
    return Finding(rule, lineno, text.strip(), ident)


# --- image-digest ---------------------------------------------------------

_OURS = "ghcr.io/jomcgi/"
_KEY = re.compile(r"^(\s*)(?:-\s+)?([A-Za-z_]+):\s*[\"']?([^\"'\s#]*)")


def _col(line: str) -> int:
    """Column where a YAML line's key starts, treating `- ` as indentation."""
    return len(line) - len(line.lstrip(" -"))


def _mapping_siblings(lines: list[str], i: int) -> dict[str, str]:
    """Keys and scalar values of the YAML mapping that line `i` belongs to."""
    col = _col(lines[i])
    out: dict[str, str] = {}
    for step in (-1, 1):
        j = i
        while 0 <= j < len(lines):
            line = lines[j]
            stripped = line.strip()
            if stripped and not stripped.startswith("#"):
                if _col(line) < col:
                    break
                starts_item = stripped.startswith("- ")
                # A new list item at this column is a different mapping.
                if j != i and step == 1 and starts_item and _col(line) == col:
                    break
                if _col(line) == col:
                    m = _KEY.match(line)
                    if m:
                        out.setdefault(m.group(2), m.group(3))
                if step == -1 and starts_item and _col(line) == col:
                    break
            j += step
    return out


def image_digest(path: str, text: str) -> Iterator[Finding]:
    if not path.endswith((".yaml", ".yml")) or "lock" in path.rsplit("/", 1)[-1]:
        return
    lines = text.splitlines()
    for i, line in enumerate(lines):
        if "@sha256:" not in line or line.lstrip().startswith("#"):
            continue
        ours = _OURS in line
        if not ours:
            sib = _mapping_siblings(lines, i)
            repo = sib.get("repository", "")
            registry = sib.get("registry", "")
            ours = repo.startswith(_OURS) or (
                registry.rstrip("/") == "ghcr.io" and repo.startswith("jomcgi/")
            )
        if ours:
            ident = re.sub(r"\s+|#.*$", "", line)
            f = _finding("image-digest", lines, i + 1, ident)
            if f:
                yield f


# --- svc-url --------------------------------------------------------------

# Split so this file does not match its own rule.
_SVC_SUFFIX = ".svc" + ".cluster.local"
_SVC_HOST = re.compile(r"[\w.-]*" + re.escape(_SVC_SUFFIX))
_SRC = (".go", ".py", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx", ".svelte")
_COMMENT = re.compile(r"^\s*(#|//|/\*|\*)")


def svc_url(path: str, text: str) -> Iterator[Finding]:
    if not path.endswith(_SRC) or _is_test_path(path):
        return
    lines = text.splitlines()
    for i, line in enumerate(lines):
        if _SVC_SUFFIX in line and not _COMMENT.match(line):
            for host in _SVC_HOST.findall(line):
                f = _finding("svc-url", lines, i + 1, host)
                if f:
                    yield f


# --- kubectl-mutate -------------------------------------------------------

_KUBECTL_WRITES = {
    "apply", "patch", "edit", "scale", "delete", "replace", "set", "label",
    "annotate", "cordon", "uncordon", "drain", "taint", "run", "expose",
    "autoscale", "cp", "certificate",
}  # fmt: skip
_ROLLOUT_WRITES = {"restart", "undo", "pause", "resume"}
_HELM_WRITES = {"install", "upgrade", "uninstall", "delete", "rollback"}
# Global flags that take a separate value, so the value is not read as a verb.
_VALUE_FLAGS = {
    "-n", "--namespace", "--context", "--kubeconfig", "--cluster", "--user",
    "-s", "--server", "--as", "--as-group", "--token", "--request-timeout",
    "--kube-context", "--kube-apiserver", "--kube-token",
}  # fmt: skip
_SEPARATORS = {";", "&&", "||", "|", "&", "(", ")", "\n", "|&"}
_HEREDOC = re.compile(r"<<-?\s*(['\"]?)(\w+)\1[^\n]*\n.*?\n\s*\2\s*(?=\n|$)", re.S)


def _segments(command: str) -> Iterator[list[str]]:
    """Split a shell command into simple commands, recursing into `sh -c`."""
    lexer = shlex.shlex(
        _HEREDOC.sub("", command), posix=True, punctuation_chars=";&|()"
    )
    lexer.whitespace = " \t\r"
    lexer.whitespace_split = True
    lexer.commenters = "#"
    try:
        tokens = list(lexer)
    except ValueError:
        return
    current: list[str] = []
    for tok in tokens + [";"]:
        # Newlines separate commands; they survive as part of tokens here.
        parts = tok.split("\n")
        for n, part in enumerate(parts):
            if n > 0 or part in _SEPARATORS:
                yield from _emit(current)
                current = []
            if part and part not in _SEPARATORS:
                current.append(part)
    yield from _emit(current)


def _emit(current: list[str]) -> Iterator[list[str]]:
    if not current:
        return
    if (
        len(current) >= 3
        and current[0].rsplit("/", 1)[-1] in {"sh", "bash", "zsh"}
        and current[1] == "-c"
    ):
        yield from _segments(current[2])
    else:
        yield current


def _verb_args(args: list[str]) -> list[str]:
    """Drop global flags (and their values) that precede the subcommand."""
    out: list[str] = []
    skip = False
    for i, arg in enumerate(args):
        if skip:
            skip = False
            continue
        if not out and arg.startswith("-"):
            if arg in _VALUE_FLAGS:
                skip = True
            continue
        out.append(arg)
    return out


def cluster_write(segment: list[str]) -> str | None:
    """The offending command if this simple command writes to the cluster."""
    while segment and (
        re.match(r"^\w+=", segment[0])
        or segment[0] in {"sudo", "env", "command", "exec", "time"}
    ):
        segment = segment[1:]
    if not segment:
        return None
    tool = segment[0].rsplit("/", 1)[-1]
    if any(a.startswith("--dry-run") for a in segment):
        return None
    rest = _verb_args(segment[1:])
    if not rest:
        return None
    verb = rest[0]
    if tool == "kubectl":
        if verb in _KUBECTL_WRITES:
            return f"kubectl {verb}"
        if verb == "rollout" and len(rest) > 1 and rest[1] in _ROLLOUT_WRITES:
            return f"kubectl rollout {rest[1]}"
        if verb == "create" and not (len(rest) > 1 and rest[1] == "token"):
            return "kubectl create"
    if tool == "helm" and verb in _HELM_WRITES:
        return f"helm {verb}"
    return None


def command_writes(command: str) -> list[str]:
    return [w for seg in _segments(command) if (w := cluster_write(seg))]


# The factory home cluster (#7817) is bootstrapped by hand before ArgoCD owns
# it, so the Claude hook lets writes through when the command names it
# explicitly. The hub stays read-only, and the CI ratchet is unchanged.
_FACTORY_KUBECONFIGS = {"~/.kube/factory.yaml", "$HOME/.kube/factory.yaml"}
# Any of these anywhere in the command could point it at another cluster, even
# as the value of an unrelated flag, so they forfeit the exemption.
_TARGET_FLAGS = (
    "--context", "--kube-context", "--kubeconfig", "-s", "--server",
    "--cluster", "--user", "--token", "--kube-apiserver", "--kube-token",
    "--as", "--as-group",
)  # fmt: skip


def targets_factory(segment: list[str]) -> bool:
    """True when this simple command can only reach the factory cluster.

    The one accepted form is an env prefix `KUBECONFIG=~/.kube/factory.yaml`
    (or `$HOME/...`) with no flag or env var that could redirect it.
    """
    kubeconfig = None
    i = 0
    while i < len(segment) and (
        ("=" in segment[i] and segment[i].split("=", 1)[0].isidentifier())
        or segment[i] in {"sudo", "env", "command", "exec", "time"}
    ):
        name, _, value = segment[i].partition("=")
        if name == "sudo":  # sudo drops KUBECONFIG and uses root's.
            return False
        if name == "KUBECONFIG":
            kubeconfig = value
        elif name.startswith("HELM_KUBE"):
            return False
        i += 1
    if kubeconfig not in _FACTORY_KUBECONFIGS:
        return False
    return not any(
        arg == flag
        or arg.startswith(flag + "=")
        # -s takes its value attached: -shttps://host.
        or (flag == "-s" and arg.startswith("-s") and not arg.startswith("--"))
        for arg in segment[i:]
        for flag in _TARGET_FLAGS
    )


def hook_writes(command: str) -> list[str]:
    # HELM_KUBE* exported anywhere in the command can redirect helm.
    exempt = "HELM_KUBE" not in command
    return [
        w
        for seg in _segments(command)
        if (w := cluster_write(seg)) and not (exempt and targets_factory(seg))
    ]


def kubectl_mutate(path: str, text: str) -> Iterator[Finding]:
    if not path.endswith((".sh", ".bash")) or _is_test_path(path):
        return
    lines = text.splitlines()
    # Blank out heredoc bodies but keep line numbering.
    stripped = _HEREDOC.sub(lambda m: "\n" * m.group(0).count("\n"), text)
    line_no = 1
    # One logical command per chunk: split on newlines not escaped by `\`.
    for chunk in re.split(r"(?<!\\)\n", stripped):
        flat = " ".join(chunk.replace("\\\n", " ").split())
        for write in command_writes(flat):
            f = _finding("kubectl-mutate", lines, line_no, f"{write}|{flat}")
            if f:
                yield f
        line_no += chunk.count("\n") + 1


# --- force-sync and job-deadline ------------------------------------------

# A Helm template can define two objects with no `---` between them.
_OBJECT = re.compile(r"^(---(\s|$)|\{\{-?\s*define\b)")
_HOOK = re.compile(r"[\"']?(argocd\.argoproj\.io|helm\.sh)/hook[\"']?\s*:")
_JOB = re.compile(r"^kind:\s*[\"']?Job\b")
_DEADLINE = re.compile(r"^  activeDeadlineSeconds:")
_NAME = re.compile(r"^  name:\s*(\S.*?)\s*$")
_REMARK = re.compile(r"\{\{-?\s*/\*.*?\*/\s*-?\}\}|(^|\s)#.*")
_OPEN, _CLOSE = {"if", "with", "range"}, {"end"}
_BRANCH = re.compile(r"\{\{-?\s*(if|with|range|else|end)\b(?!.*\{\{-?\s*end\b)")


def _beside_hook(lines: list[str], i: int) -> bool:
    """Whether a hook annotation is in the same mapping as line `i`, and in each
    Helm branch that renders line `i`."""
    if _HOOK.search(lines[i]):
        return True
    for step, enter, leave in ((-1, _CLOSE, _OPEN), (1, _OPEN, _CLOSE)):
        j, other_branches = i, 0
        while 0 <= j < len(lines):
            line, col = lines[j].strip(), _col(lines[j]) - _col(lines[i])
            if m := _BRANCH.match(line):
                word = m.group(1)
                if word in enter or (word == "else" and not other_branches):
                    other_branches += 1
                elif word in leave and other_branches:
                    other_branches -= 1
            elif line and not line.startswith("{{"):
                if col < 0:
                    break
                if col == 0 and not other_branches and _HOOK.match(line):
                    return True
            j += step
    return False


def argo_objects(path: str, text: str) -> Iterator[Finding]:
    if not path.endswith((".yaml", ".yml", ".tpl")) or _is_test_path(path):
        return
    lines = text.splitlines()
    starts = [0, *(i for i, line in enumerate(lines) if _OBJECT.match(line))]
    for start, end in zip(starts, [*starts[1:], len(lines)]):
        # Without comments, and with the same line numbers.
        code = [_REMARK.sub("", line) for line in lines[start:end]]
        name = next((m.group(1) for line in code if (m := _NAME.match(line))), "")
        # A Job that becomes a hook is new: from then on, each sync waits for it.
        ident = f"{name} hook" if any(map(_HOOK.search, code)) else name
        found = [
            ("force-sync", i)
            for i, line in enumerate(code)
            if "Force=true" in line and not _beside_hook(code, i)
        ]
        jobs = [i for i, line in enumerate(code) if _JOB.match(line)]
        # A whole Job names a restart policy or renders its pod. A Kustomize patch
        # does neither. A Job that gets its pod from `replacements` looks the same.
        whole = any("restartPolicy:" in line or "{{" in line for line in code)
        if jobs and whole and not any(map(_DEADLINE.match, code)):
            found.append(("job-deadline", jobs[0]))
        for rule, i in found:
            f = _finding(rule, lines, start + i + 1, ident)
            if f:
                yield f


# --- Python Session rules -------------------------------------------------

_SYNC_METHODS = {"execute", "exec", "scalars", "commit", "flush"}
_SESSION_NAMES = {"session", "db_session", "sess"}
_SCOPES = (ast.FunctionDef, ast.AsyncFunctionDef, ast.Lambda, ast.ClassDef)
# Calls whose arguments are coroutines being scheduled, not run synchronously.
_SCHEDULERS = {"gather", "create_task", "ensure_future", "wait_for", "shield", "wait"}


def _session_call(node: ast.AST, methods: set[str]) -> str | None:
    if (
        isinstance(node, ast.Call)
        and isinstance(node.func, ast.Attribute)
        and isinstance(node.func.value, ast.Name)
        and node.func.value.id in _SESSION_NAMES
        and node.func.attr in methods
    ):
        return node.func.attr
    return None


def _walk_same_scope(nodes: list[ast.AST]) -> Iterator[ast.AST]:
    """Walk statements without entering nested function or class scopes."""
    stack = [n for n in reversed(nodes) if not isinstance(n, _SCOPES)]
    while stack:
        node = stack.pop()
        yield node
        for child in reversed(list(ast.iter_child_nodes(node))):
            if not isinstance(child, _SCOPES):
                stack.append(child)


def _call_name(node: ast.Call) -> str:
    fn = node.func
    return fn.attr if isinstance(fn, ast.Attribute) else getattr(fn, "id", "")


def _qualnames(tree: ast.AST) -> dict[int, str]:
    out: dict[int, str] = {}

    def visit(node: ast.AST, prefix: str) -> None:
        for child in ast.iter_child_nodes(node):
            if isinstance(child, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                name = f"{prefix}{child.name}"
                out[id(child)] = name
                visit(child, name + ".")
            else:
                visit(child, prefix)

    visit(tree, "")
    return out


def python_session(path: str, text: str) -> Iterator[Finding]:
    if not path.endswith(".py") or _is_test_path(path):
        return
    try:
        tree = ast.parse(text)
    except SyntaxError:
        return
    lines = text.splitlines()
    names = _qualnames(tree)
    module = path.rsplit("/", 1)[-1].removesuffix(".py")

    # Anything under an `await`, or passed to a coroutine scheduler, is async.
    deferred: set[int] = set()
    for node in ast.walk(tree):
        roots: list[ast.AST] = []
        if isinstance(node, ast.Await):
            roots = [node.value]
        elif isinstance(node, ast.Call) and _call_name(node) in _SCHEDULERS:
            roots = list(node.args)
        for root in roots:
            deferred.update(id(n) for n in ast.walk(root))

    def scope_of(fn: ast.AST | None) -> str:
        return names.get(id(fn), module) if fn is not None else module

    functions = [
        n
        for n in ast.walk(tree)
        if isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef))
    ]
    owner: dict[int, ast.AST] = {}
    for fn in functions:
        for inner in _walk_same_scope(fn.body):
            owner[id(inner)] = fn

    for fn in functions:
        if not isinstance(fn, ast.AsyncFunctionDef):
            continue
        for inner in _walk_same_scope(fn.body):
            method = _session_call(inner, _SYNC_METHODS)
            if method and id(inner) not in deferred:
                f = _finding(
                    "sync-session", lines, inner.lineno, f"{scope_of(fn)}:{method}"
                )
                if f:
                    yield f

    for node in ast.walk(tree):
        if isinstance(node, ast.Call) and _call_name(node) in {
            "to_thread",
            "run_in_executor",
        }:
            values = list(node.args) + [k.value for k in node.keywords]
            if any(isinstance(v, ast.Name) and v.id == "session" for v in values):
                ident = f"{scope_of(owner.get(id(node)))}:{_call_name(node)}"
                f = _finding("session-to-thread", lines, node.lineno, ident)
                if f:
                    yield f

        if isinstance(node, (ast.For, ast.AsyncFor, ast.While)):
            body = list(_walk_same_scope(node.body))
            adds = [n for n in body if _session_call(n, {"add"})]
            if not adds:
                continue
            per_iteration = any(
                _session_call(n, {"commit", "flush", "begin_nested"}) for n in body
            ) or any(
                isinstance(n, ast.Call)
                and any(
                    isinstance(a, ast.Attribute) and a.attr == "commit" for a in n.args
                )
                for n in body
            )
            if not per_iteration:
                for add in adds:
                    ident = f"{scope_of(owner.get(id(add)))}:add"
                    f = _finding("session-add-loop", lines, add.lineno, ident)
                    if f:
                        yield f


SCANNED = (".yaml", ".yml", ".tpl", ".sh", ".bash") + _SRC

RULES: list[Callable[[str, str], Iterator[Finding]]] = [
    image_digest,
    svc_url,
    kubectl_mutate,
    argo_objects,
    python_session,
]


def scan(path: str, text: str | None) -> list[Finding]:
    if text is None:
        return []
    out: list[Finding] = []
    for rule in RULES:
        out.extend(rule(path, text))
    return out


def new_findings(
    before: Sequence[tuple[str, str | None]], after: Sequence[tuple[str, str | None]]
) -> list[tuple[str, Finding]]:
    """Findings across `after` files beyond those across `before` files."""
    budget = Counter(f.key for path, text in before for f in scan(path, text))
    out = []
    for path, text in after:
        for f in scan(path, text):
            if budget[f.key] > 0:
                budget[f.key] -= 1
            else:
                out.append((path, f))
    return out


def _git_read(ref: str, path: str) -> str | None:
    result = subprocess.run(["git", "show", f"{ref}:{path}"], capture_output=True)
    if result.returncode != 0:
        return None
    return result.stdout.decode("utf-8", errors="replace")


def discovery_key_problem(trusted_main: str, head: str) -> str | None:
    directory = "projects/factory/chart/files/"
    receipt = _git_read(head, directory + "push-discovery.json")
    if receipt is None:
        return None
    if "baseline" in json.loads(receipt):
        previous = _git_read(trusted_main, directory + "push-discovery.json")
        if previous is not None and "baseline" not in json.loads(previous):
            return "Returning to a previous binding requires a signed promotion receipt"
        return None
    # Bazel verifies the signature in isolated runfiles. Bind its PEM input
    # to a regular file in trusted history, including when the PR adds a key.
    key = directory + "push-discovery.pem"

    def entry(ref: str) -> bytes:
        return subprocess.check_output(["git", "ls-tree", ref, "--", key])

    trusted = entry(trusted_main)
    if not trusted.startswith(b"100644 blob ") or entry(head) != trusted:
        return "Discovery receipt requires the operator key already enrolled on main"
    return None


def _changes(base: str, head: str) -> list[tuple[str | None, str | None]]:
    result = subprocess.run(
        ["git", "diff", "--name-status", "-M", base, head],
        capture_output=True,
        text=True,
        check=True,
    )
    out: list[tuple[str | None, str | None]] = []
    for line in result.stdout.splitlines():
        parts = line.split("\t")
        status = parts[0][0]
        if status in "RC":
            out.append((parts[1], parts[2]))
        elif status == "A":
            out.append((None, parts[1]))
        elif status == "D":
            out.append((parts[1], None))
        else:
            out.append((parts[1], parts[1]))
    return out


def _hook() -> int:
    payload = json.load(sys.stdin)
    command = payload.get("tool_input", {}).get("command", "")
    writes = hook_writes(command)
    if not writes:
        return 0
    print(
        f"BLOCKED: {', '.join(sorted(set(writes)))}. kubectl and helm are read-only "
        "here: the cluster is GitOps.\n\nTo change something, edit "
        "projects/<service>/deploy/values.yaml (or the chart), commit, push, and "
        "let ArgoCD sync it. Read-only verbs and --dry-run are fine. Writes to the "
        "factory home cluster pass with a KUBECONFIG=~/.kube/factory.yaml "
        "prefix and no context, kubeconfig or server flag.",
        file=sys.stderr,
    )
    return 2


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("base", nargs="?")
    parser.add_argument("head", nargs="?", default="HEAD")
    parser.add_argument("--hook", action="store_true")
    args = parser.parse_args(argv)
    if args.hook:
        return _hook()
    if not args.base:
        parser.error("BASE_REF is required")

    problem = discovery_key_problem("refs/remotes/origin/main", args.head)
    if problem:
        print(problem, file=sys.stderr)
        return 1

    before, after = [], []
    for old, new in _changes(args.base, args.head):
        if old and old.endswith(SCANNED):
            before.append((old, _git_read(args.base, old)))
        if new and new.endswith(SCANNED):
            after.append((new, _git_read(args.head, new)))
    problems = new_findings(before, after)
    if not problems:
        return 0
    print(
        "New instances of patterns that have broken production (see AGENTS.md, "
        "Gotchas). Fix them, or add `ratchet-allow: <rule> (<reason>)` on the "
        "line if it is genuinely safe:",
        file=sys.stderr,
    )
    for path, f in problems:
        print(f"  {path}:{f.line}: [{f.rule}] {EXPLAIN[f.rule]}", file=sys.stderr)
        print(f"      {f.text}", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
