"""Build and commit a v1 storyboard snapshot to an S3-compatible store."""

from datetime import timedelta
import hashlib
import json
import logging
from pathlib import Path
import re
import subprocess
import tempfile

import public_schema

LOG = logging.getLogger(__name__)

# The publish rule: the projects that publish, and the labels that withhold
# an issue (security-finding is the GitHub-era name). The connector reads the
# same file to record each issue's withheld flag for factory-db row security
# (HOME-1163), so change the rule only there.
_RULE = json.loads((Path(__file__).parent / "publishrule" / "rule.json").read_text())
PUBLIC_PROJECTS = frozenset(_RULE["projects"])
WITHHELD_LABELS = frozenset(label.casefold() for label in _RULE["withheldLabels"])
# The headline of a story without the prose of a model.
HEADLINE = "Factory delivery"


def encode(value):
    return json.dumps(
        value,
        ensure_ascii=False,
        sort_keys=True,
        separators=(",", ":"),
        allow_nan=False,
    ).encode()


# gitleaks skips a file that looks like a binary format, and its report then
# looks clean. Each scan input starts with this line, and the config makes it
# a finding, so the report names every input that gitleaks read.
_SCAN_MARK = "storyboard-scan-mark"
_SCAN_CONFIG = f"""\
[extend]
useDefault = true

[[rules]]
id = "{_SCAN_MARK}"
description = "The first line of a scan input"
regex = "{_SCAN_MARK}"
"""


def _strings(value):
    """Yield every string value of a JSON document, decoded."""
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        yield from _strings(list(value.values()))
    elif isinstance(value, list):
        for item in value:
            yield from _strings(item)


def _scan_inputs(body):
    """Yield two scan inputs: the serialized body and its decoded strings.

    The rules describe text as a reader sees it, so the serialized form alone
    is not enough. A rule can match across lines, so the forms never share a
    file, and a # line keeps two strings of one form apart.
    """
    for strings in ([body.decode()], _strings(json.loads(body))):
        yield "\n\n#\n\n".join([_SCAN_MARK, *strings]).encode()


def gitleaks(bodies):
    """Return the indexes of the bodies that match the secret scan.

    One gitleaks run scans each body as its own two files. A run costs about
    half a second, and one cycle can hold thousands of turns. A body is
    published text, so nothing in it can suppress a finding: the scan ignores
    inline gitleaks:allow comments, and reads a .gitleaksignore only from its
    own temporary directory, which holds none. A body that gitleaks did not
    read counts as a match.
    """
    if not bodies:
        return set()
    with tempfile.TemporaryDirectory() as tmp:
        source = Path(tmp, "bodies")
        source.mkdir()
        inputs = {}
        for index, body in enumerate(bodies):
            for form, text in enumerate(_scan_inputs(body)):
                path = source / f"{index}-{form}"
                path.write_bytes(text)
                inputs[str(path)] = index
        config = Path(tmp, "config.toml")
        config.write_text(_SCAN_CONFIG)
        report = Path(tmp, "report.json")
        result = subprocess.run(
            [
                "gitleaks",
                "dir",
                str(source),
                "--config",
                str(config),
                "--redact",
                "--no-banner",
                "--ignore-gitleaks-allow",
                "--gitleaks-ignore-path",
                tmp,
                "--report-format",
                "json",
                "--report-path",
                str(report),
                "--exit-code",
                "42",
            ],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            timeout=300,
        )
        # Each mark is a finding, so a complete scan always exits with 42.
        if result.returncode != 42:
            raise ValueError(f"the secret scan exited with {result.returncode}")
        findings = json.loads(report.read_text())
    read = {found["File"] for found in findings if found["RuleID"] == _SCAN_MARK}
    matched = {found["File"] for found in findings if found["RuleID"] != _SCAN_MARK}
    return {inputs[path] for path in matched | (inputs.keys() - read)}


def public_issue(issue, projects=PUBLIC_PROJECTS):
    """Itsaplan label names compare case-insensitively."""
    return issue["project"] in projects and all(
        label.casefold() not in WITHHELD_LABELS for label in issue["labels"]
    )


def redact(text, user_ids):
    # Match the entire address before redacting its contents. A backtick can
    # be either Markdown or part of a local name. Retaining each run keeps
    # the original delimiters even inside nested Markdown containers.
    def replace_address(match):
        parts = re.split(r"(`+)", match.group())
        for index in range(0, len(parts), 2):
            part = parts[index]
            if part and not (len(parts) > 1 and re.fullmatch(r"\*+|@[.]+", part)):
                parts[index] = "[redacted]"
        return "".join(parts)

    text = re.sub(r"[\w.!#$%&'*+/=?^_`{|}~-]+@[\w.-]+", replace_address, text)
    for identifier in sorted(set(user_ids), key=len, reverse=True):
        if identifier:
            text = re.sub(rf"(?<!\w){re.escape(identifier)}(?!\w)", "[redacted]", text)
    return text


def public_texts(texts, user_ids, scan=gitleaks):
    """Redact each text, or return None for a text the secret scan matches."""
    redacted = [redact(text, user_ids) for text in texts]
    flagged = scan([encode(text) for text in redacted])
    return [None if i in flagged else text for i, text in enumerate(redacted)]


def public_turns(turns, user_ids, scan=gitleaks):
    """Redact each turn and withhold every turn the secret scan matches."""
    contents = []
    for turn in turns:
        content = {
            "text": redact(turn["text"], user_ids),
            "toolCalls": [
                {k: redact(call[k], user_ids) for k in ("name", "input", "output")}
                for call in turn["toolCalls"]
            ],
        }
        if "diff" in turn:
            content["diff"] = redact(turn["diff"], user_ids)
        contents.append(content)
    flagged = scan([encode(content) for content in contents])
    public = []
    for index, (turn, content) in enumerate(zip(turns, contents)):
        header = {key: turn[key] for key in ("number", "at", "role")}
        if index in flagged:
            public.append({**header, "withheld": True})
        else:
            public.append({**header, "withheld": False, **content})
    return public


_OBJECT_KEY = re.compile(r"objects/[a-f0-9]{64}\.json")


def _references(body):
    """Return the object keys in a manifest, or None if the body is not one."""
    try:
        manifest = json.loads(body)
        if not isinstance(manifest, dict) or not isinstance(manifest.get("story"), str):
            return None
        if not _OBJECT_KEY.fullmatch(manifest["story"]):
            return None
        return {text for text in _strings(manifest) if _OBJECT_KEY.fullmatch(text)}
    except (ValueError, RecursionError):
        # A body with very deep nesting is no manifest of this publisher.
        return None


# invariant: HOME-2761-2
def _check_withdrawal(previous, body):
    """Only the paths can change when the reduced objects get new hashes."""
    current = json.loads(body)
    if (
        current.keys() != previous.keys()
        or current["version"] != previous["version"]
        or current["generatedAt"] != previous["generatedAt"]
        or any(
            current[name].keys() - previous[name].keys()
            for name in ("goals", "issues", "sessions")
        )
    ):
        raise ValueError("the withdrawal adds to the last manifest")


def publish(
    s3,
    bucket,
    now,
    story,
    goals,
    issues,
    sessions,
    scan=gitleaks,
    withdraw_from=None,
):
    """Commit pre-sanitized documents, then expire unreachable objects.

    A withdrawal keeps the time of its input manifest. The age of an object
    always counts to now.

    The cycle also writes again a published object that the bucket lost, that
    has other content, or that changed after the last manifest.
    """
    objects = {}
    checked = []

    def put(kind, document):
        body = encode(document)
        key = f"objects/{hashlib.sha256(body).hexdigest()}.json"
        objects[key] = body
        checked.append((kind, body))
        return key

    manifest = {
        "version": 1 if withdraw_from is None else withdraw_from["version"],
        "generatedAt": (
            withdraw_from["generatedAt"]
            if withdraw_from is not None
            else now.isoformat(timespec="seconds").replace("+00:00", "Z")
        ),
        "story": put("story", story),
    }
    for name, records in (("goals", goals), ("issues", issues), ("sessions", sessions)):
        kind = name.removesuffix("s")
        manifest[name] = {key: put(kind, records[key]) for key in sorted(records)}
    commit = encode(manifest)
    if withdraw_from is not None:
        _check_withdrawal(withdraw_from, commit)
    # One scan covers every body before the first write.
    if scan([*objects.values(), commit]):
        raise ValueError("secret detected in public object")
    # The site shows no object with a field that its schema does not have. So
    # one object that does not fit stops the cycle, and the last story stays.
    public_schema.refuse_misfits([*checked, ("manifest", commit)])
    try:
        last = s3.get_object(Bucket=bucket, Key="manifest.json")
    except s3.exceptions.NoSuchKey:
        last = None
    committed = None if last is None else _references(last["Body"].read())
    pages = s3.get_paginator("list_objects_v2").paginate(
        Bucket=bucket, Prefix="objects/"
    )
    stored = {
        entry["Key"]: entry for page in pages for entry in page.get("Contents", [])
    }
    # Without a last manifest that names its objects, any listed object can be
    # live. Then the cycle writes each object of its story, and expires none.
    live = committed
    if committed is None:
        committed = set()
        live = {key for key in stored if _OBJECT_KEY.fullmatch(key)}
        LOG.warning(
            "the last manifest is %s: %d listed objects count as live",
            "absent" if last is None else "not a manifest",
            len(live),
        )

    def second(entry):
        # The list can have milliseconds, and get_object has whole seconds.
        return entry["LastModified"].replace(microsecond=0)

    for key, body in objects.items():
        # The name of an object is its content, so an object that the last
        # manifest references needs no write while the bucket has that content.
        if key in committed and key in stored:
            # The ETag of an object is the MD5 of its body.
            etag = stored[key].get("ETag")
            if etag != f'"{hashlib.md5(body, usedforsecurity=False).hexdigest()}"':
                LOG.warning("%s has the wrong ETag %s: writing it again", key, etag)
            # A complete cycle writes its objects before its manifest.
            elif second(stored[key]) > second(last):
                LOG.warning("%s changed after the last manifest: writing it again", key)
            else:
                continue
        s3.put_object(Bucket=bucket, Key=key, Body=body, ContentType="application/json")

    def mark(key):
        # The copy starts a new LastModified interval.
        s3.copy_object(
            Bucket=bucket,
            Key=key,
            CopySource={"Bucket": bucket, "Key": key},
            MetadataDirective="REPLACE",
            Metadata={"dropped": "1"},
            ContentType="application/json",
        )

    # invariant: STORYBOARD-1
    # A cycle marks each object that it drops before it commits the manifest. A
    # later cycle deletes the object when that mark is a day old. So each drop
    # has a mark of its own cycle, also when the cycle stops at any write. The
    # put of an object that returns clears the mark. A cycle that stops can leave
    # the mark of a drop on a payload that is still live. The next cycle that
    # publishes that payload writes it again, and the put clears the mark.
    for key in sorted((live & stored.keys()) - objects.keys()):
        mark(key)
    s3.put_object(
        Bucket=bucket,
        Key="manifest.json",
        Body=commit,
        ContentType="application/json",
    )
    day = timedelta(hours=24)
    for key, entry in stored.items():
        if key in objects or key in live or not _OBJECT_KEY.fullmatch(key):
            continue
        if now - entry["LastModified"] < day:
            continue
        # Another publisher can mark the object after this cycle listed it.
        head = s3.head_object(Bucket=bucket, Key=key)
        if head["Metadata"].get("dropped") != "1":
            mark(key)
        elif now - head["LastModified"] >= day:
            s3.delete_object(Bucket=bucket, Key=key)


def publish_experiments(s3, bucket, document, scan=gitleaks):
    """Replace only the standalone ledger. It has no manifest or object keys."""
    body = encode(document)
    public_schema.refuse_misfits([("experiments", body)])
    if scan([body]):
        raise ValueError("secret detected in public experiments")
    s3.put_object(
        Bucket=bucket, Key="experiments.json", Body=body, ContentType="application/json"
    )
