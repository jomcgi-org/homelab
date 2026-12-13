"""Fail on secrets and private markers in PR additions and PR commit messages."""

# invariant: ROOT-5
import codecs
import difflib
import os
import re
import subprocess
import sys

from public_content import INTERNAL_MARKERS

RULES = (
    (
        "GitHub token",
        re.compile(r"(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{40,})"),
    ),
    ("AWS access key", re.compile(r"(?:AKIA|ASIA)[A-Z0-9]{16}")),
    ("private key header", re.compile(r"-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----")),
    *INTERNAL_MARKERS,
)


# Accept complete variable expansions and the Renovate mounted-token read.
# Literal prefixes, suffixes and nonempty fallback values still need review.
VARIABLE = r"[a-zA-Z_][a-zA-Z_0-9]*"
EXPANSION = rf"\$(?:{VARIABLE}|\{{{VARIABLE}(?::-)?\}})"
RENOVATE_TOKEN_READ = r'"\$\(cat /var/run/renovate-token/token\)"'
RUNTIME_VALUE = re.compile(
    rf'(?:{EXPANSION}|"{EXPANSION}"|{RENOVATE_TOKEN_READ})(?=\s|$)'
)


def matches(label, pattern, content):
    if label != "secret env var assignment":
        return pattern.search(content)
    # The shared assignment regex consumes the first character of the value.
    position = 0
    while match := pattern.search(content, position):
        reference = RUNTIME_VALUE.match(content, match.end() - 1)
        if reference is None:
            return True
        position = reference.end()
    return False


def git(*args):
    return subprocess.check_output(["git", *args])


def report(path, content, allowed=frozenset()):
    labels = [
        label
        for label, pattern in RULES
        if label not in allowed and matches(label, pattern, content)
    ]
    if labels:
        if any(pattern.search(path) for _, pattern in RULES):
            path = "[redacted path]"
        for label in labels:
            print(f"error: {ascii(path)}: {label}")
    return bool(labels)


def blob_lines(mode, oid):
    if mode in (b"000000", b"160000"):
        return []
    data = git("cat-file", "blob", oid)
    if data.startswith((codecs.BOM_UTF16_LE, codecs.BOM_UTF16_BE)):
        return data.decode("utf-16", errors="replace").splitlines()
    if b"\0" in data:
        # BOM-less UTF-16 configuration text commonly has an ASCII first line.
        sample = data[:256]
        for offset, encoding in ((1, "utf-16-le"), (0, "utf-16-be")):
            lane = sample[offset::2]
            if (
                lane
                and lane.count(0) > len(lane) // 2
                and 0 not in sample[1 - offset :: 2]
            ):
                return data.decode(encoding, errors="replace").splitlines()
        return []
    return data.decode("utf-8-sig", errors="replace").splitlines()


# Vendored upstream renders, each with the test that pins its bytes to a
# checksummed release archive. Their upstream documentation text (an
# example key header, storage and secret-reference URIs) is not ours, and a
# changed byte fails that test, so their additions are not scanned
# (HOME-814).
VENDORED_RENDERS = {
    "projects/home-cluster/platform/barman-cloud/resources/upstream/barman-install.yaml": (
        "//projects/home-cluster/platform/barman-cloud:render_test"
    ),
    "projects/home-cluster/platform/cloudnative-pg/resources/upstream/crds.yaml": (
        "//projects/home-cluster/platform/cloudnative-pg/tests:render_test"
    ),
    "projects/home-cluster/platform/external-secrets/resources/upstream/crds.yaml": (
        "//projects/home-cluster/platform/external-secrets/tests:render_test"
    ),
}

# The 1Password admission list must name full vault item paths, so its file
# may add them. Every other rule still applies there, and every other file
# still fails on them. Joe's decision (HOME-1515):
# https://factory-plan.jomcgi.dev/factory/issue/HOME-1515#comment-23162
# Home Assistant pins /32 LAN device egress rules in home-assistant.yaml, so
# that file may add private IPv4 addresses. Every other rule still applies
# there, and every other file still fails on them. Joe's decision (HOME-2024):
# https://factory-plan.jomcgi.dev/factory/issue/HOME-2024#comment-32347
# The gVisor fork SandboxConfig pins its staged asset tarball in the cluster
# snapshot store by S3 bucket URI, so that file may add S3 bucket URIs when
# bumping SandboxConfig versions. Every other rule still applies there, and
# every other file still fails on them.
ALLOWED_LABELS = {
    "projects/home-cluster/platform/onepassword/admission.yaml": frozenset(
        {"1Password vault item path"}
    ),
    "projects/home-assistant/resources/home-assistant.yaml": frozenset(
        {"private IPv4 address"}
    ),
    "projects/home-cluster/platform/substrate/gvisor-fork/sandboxconfig-gvisor-fork.yaml": frozenset(
        {"S3 bucket URI"}
    ),
}

GATEWAY_ROUTE_FILES = {
    b"projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy.yaml",
    b"projects/home-cluster/platform/substrate/resources/egress-scan/gateway-patch.yaml",
}
ROUTE_PORT = re.compile(r"( && destination\.port == )[0-9]+$")


def rename_prefixes(pairs):
    """Each renamed file's old directory prefix and its new one: the part
    before the longest shared path suffix (old/a/b.yaml -> new/x/a/b.yaml
    gives old/ -> new/x/). Git can pair look-alike files across directories,
    so one old prefix may map to several new ones; all are kept."""
    prefixes = set()
    for old, new in pairs:
        o, n = old.split("/"), new.split("/")
        shared = 0
        while shared < min(len(o), len(n)) and o[-1 - shared] == n[-1 - shared]:
            shared += 1
        if shared and shared < len(o):
            prefixes.add(
                (
                    "/".join(o[: len(o) - shared]) + "/",
                    "/".join(n[: len(n) - shared]) + "/",
                )
            )
    return sorted(prefixes)


def scan(base, head):
    found = False
    start = git("merge-base", base, head).decode().strip()
    # Renames compare against the old blob, so a moved file adds only its
    # edits. A layout move otherwise rescans every moved line as new.
    # A deleted file adds nothing and gives its lines to the removed set: a
    # file split into new files is a deletion and additions, with no rename.
    changes = git(
        "diff",
        "--raw",
        "--no-abbrev",
        "--find-renames",
        "--diff-filter=AMTRD",
        "-z",
        start,
        head,
        "--",
    )
    records = iter(changes.split(b"\0")[:-1])
    files = []
    renames = []
    removed = []
    for header in records:
        old_mode, new_mode, old_oid, new_oid, status = header[1:].split()
        path = next(records)
        if status.startswith(b"R"):
            old_path, path = path, next(records)
            renames.append((os.fsdecode(old_path), os.fsdecode(path)))
        before = blob_lines(old_mode, old_oid)
        after = blob_lines(new_mode, new_oid)
        additions = []
        for op, old_first, old_last, first, last in difflib.SequenceMatcher(
            None, before, after, autojunk=False
        ).get_opcodes():
            if (
                path in GATEWAY_ROUTE_FILES
                and op == "replace"
                and old_last - old_first == last - first
            ):
                for old, new in zip(before[old_first:old_last], after[first:last]):
                    # A port-only edit republishes no part of the route's hostname.
                    if ROUTE_PORT.sub("", old) != ROUTE_PORT.sub("", new) or not (
                        ROUTE_PORT.search(old) and ROUTE_PORT.search(new)
                    ):
                        additions.append(new)
            elif op in ("replace", "insert"):
                additions.extend(after[first:last])
            if op in ("replace", "delete"):
                removed.extend(before[old_first:old_last])
        files.append((os.fsdecode(path), additions))
    # A line the PR removes, rewritten only by the PR's own renames, discloses
    # nothing new where it reappears: a section moved to another file, or a
    # link whose path moved beside a node name.
    prefixes = rename_prefixes(renames)
    moved = set()
    for line in removed:
        moved.add(line)
        for old, new in prefixes:
            if old in line:
                moved.add(line.replace(old, new))
    for path, additions in files:
        if path in VENDORED_RENDERS:
            continue
        kept = [line for line in additions if line not in moved]
        found |= report(path, "\n".join(kept), ALLOWED_LABELS.get(path, frozenset()))

    messages = git("log", "-z", "--format=%H%x00%B", f"{start}..{head}", "--")
    records = iter(messages.decode(errors="replace").split("\0")[:-1])
    for commit, message in zip(records, records):
        found |= report(f"commit {commit}", message)
    return found


if __name__ == "__main__":
    sys.exit(scan(*sys.argv[1:]))
