"""Build and commit a v1 storyboard snapshot to an S3-compatible store."""

from datetime import timedelta
import hashlib
import http.client
import logging
import os
import shutil
import json
from pathlib import Path
import re
import subprocess
import tempfile

# The publish rule: the projects that publish, and the labels that withhold
# an issue (security-finding is the GitHub-era name). The connector reads the
# same file to record each issue's withheld flag for factory-db row security
# (HOME-1163), so change the rule only there.
_RULE = json.loads((Path(__file__).parent / "publishrule" / "rule.json").read_text())
PUBLIC_PROJECTS = frozenset(_RULE["projects"])
WITHHELD_LABELS = frozenset(label.casefold() for label in _RULE["withheldLabels"])


def encode(value):
    return json.dumps(
        value,
        ensure_ascii=False,
        sort_keys=True,
        separators=(",", ":"),
        allow_nan=False,
    ).encode()


def gitleaks(bodies):
    """Return the indexes of the bodies that match the secret scan.

    One gitleaks run scans each body as its own file. A run costs about half
    a second, and one cycle can hold thousands of turns. A body is published
    text, so nothing in it can suppress a finding: the scan ignores inline
    gitleaks:allow comments, and reads a .gitleaksignore only from its own
    temporary directory, which holds none.
    """
    if not bodies:
        return set()
    with tempfile.TemporaryDirectory() as tmp:
        source = Path(tmp, "bodies")
        source.mkdir()
        for index, body in enumerate(bodies):
            (source / str(index)).write_bytes(body)
        report = Path(tmp, "report.json")
        result = subprocess.run(
            [
                "gitleaks",
                "dir",
                str(source),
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
        if result.returncode not in (0, 42):
            result.check_returncode()
        flagged = {int(Path(f["File"]).name) for f in json.loads(report.read_text())}
    if (result.returncode == 42) != bool(flagged) or not flagged <= set(
        range(len(bodies))
    ):
        raise ValueError("the secret scan report does not match its exit status")
    return flagged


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
        if index in flagged or any(
            _SECRET_READ.search(call["input"]) or _SECRET_READ.search(call["name"])
            for call in turn["toolCalls"]
        ):
            public.append({**header, "withheld": True})
        else:
            public.append({**header, "withheld": False, **content})
    return public


def publish(s3, bucket, now, story, goals, issues, sessions, scan=gitleaks):
    """Commit pre-sanitized documents, then expire unreachable objects."""
    objects = {}

    def put(document):
        body = encode(document)
        key = f"objects/{hashlib.sha256(body).hexdigest()}.json"
        objects[key] = body
        return key

    manifest = {
        "version": 1,
        "generatedAt": now.isoformat(timespec="seconds").replace("+00:00", "Z"),
        "story": put(story),
    }
    for name, records in (("goals", goals), ("issues", issues), ("sessions", sessions)):
        manifest[name] = {key: put(records[key]) for key in sorted(records)}
    writes = [*objects.items(), ("manifest.json", encode(manifest))]
    # One scan covers every body before the first write.
    if scan([body for _, body in writes]):
        raise ValueError("secret detected in public object")
    for key, body in writes:
        s3.put_object(Bucket=bucket, Key=key, Body=body, ContentType="application/json")
    live = set(objects)
    pages = s3.get_paginator("list_objects_v2").paginate(
        Bucket=bucket, Prefix="objects/"
    )
    for page in pages:
        for entry in page.get("Contents", []):
            key = entry["Key"]
            if (
                key not in live
                and re.fullmatch(r"objects/[a-f0-9]{64}\.json", key)
                and now - entry["LastModified"] >= timedelta(hours=24)
            ):
                # invariant: STORYBOARD-1
                # Live puts clear this metadata when a digest returns.
                # The post-commit copy starts a fresh LastModified interval.
                head = s3.head_object(Bucket=bucket, Key=key)
                if head["Metadata"].get("dropped") == "1":
                    s3.delete_object(Bucket=bucket, Key=key)
                else:
                    s3.copy_object(
                        Bucket=bucket,
                        Key=key,
                        CopySource={"Bucket": bucket, "Key": key},
                        MetadataDirective="REPLACE",
                        Metadata={"dropped": "1"},
                        ContentType="application/json",
                    )


_SECRET_READ = re.compile(
    r"\bkubectl\b[^;&|\n]*?\bget\b[^;&|\n]*?\bsecrets?\b"
    r"|\bop\s+(?:read|item\s+get)\b"
    r"|(?<![\w.-])(?:env|printenv)(?![\w.-])"
    r"|(?<![\w.-])\.env\b|/var/run/secrets\b",
    re.I,
)


def secrets_rules():
    """Download the deployment's Secrets rules, then scan entirely locally."""
    conn = http.client.HTTPSConnection("semgrep.dev", timeout=30)
    try:
        conn.request(
            "GET",
            "/api/agent/deployments/scans/config?is_secrets_scan=true"
            "&dry_run=true&full_scan=true&semgrep_version=1.186.0",
            headers={
                "Authorization": "Bearer " + os.environ["SEMGREP_APP_TOKEN"],
                "User-Agent": "Semgrep/1.186.0",
            },
        )
        response = conn.getresponse()
        if response.status != 200:
            raise ValueError("Secrets rules unavailable")
        config = json.load(response)
    finally:
        conn.close()
    config = config.get("rule_config", config)
    if isinstance(config, str):
        config = json.loads(config)
    if not config["rules"]:
        raise ValueError("empty Secrets rules")
    return {"rules": config["rules"]}


def semgrep(bodies, rules, engine_dir=Path("/engine/semgrep")):
    with tempfile.TemporaryDirectory() as folder:
        root = Path(folder)
        # OCI image volumes may be mounted noexec.
        engine = root / "semgrep-core-proprietary"
        shutil.copy(engine_dir / engine.name, engine)
        shutil.copytree(engine_dir / "libs", root / "libs")
        (root / "rules.json").write_bytes(encode(rules))
        targets = []
        paths = {}
        for index, body in enumerate(bodies):
            path = root / f"{index}.json"
            path.write_bytes(body)
            paths[str(path)] = index
            targets.append(
                [
                    "CodeTarget",
                    {
                        "path": {"fpath": str(path), "ppath": "/" + path.name},
                        "analyzer": "regex",
                        "products": ["secrets"],
                    },
                ]
            )
        (root / "targets.json").write_bytes(encode(["Targets", targets]))
        proc = subprocess.run(
            [
                str(engine),
                "-rules",
                str(root / "rules.json"),
                "-targets",
                str(root / "targets.json"),
                "-json",
                "-j",
                "1",
                "-secrets",
                "-disable-secrets-validation",
                "-pro_intra_file",
            ],
            env={
                "LD_LIBRARY_PATH": str(root / "libs"),
                "SEMGREP_APP_TOKEN": (engine_dir / ".tok").read_text().strip(),
            },
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=180,
            check=True,
        )
        report = json.loads(proc.stdout)
        if (
            report["errors"]
            or report.get("skipped_rules")
            or set(report["paths"]["scanned"]) != paths.keys()
        ):
            raise ValueError("incomplete Secrets scan")
        return {paths[match["path"]] for match in report["results"]}


def cached_turn_scan(
    bodies, store, bucket, leaks=gitleaks, secrets=semgrep, fetch=secrets_rules
):
    try:
        rules = fetch()
        policy = hashlib.sha256(encode([os.environ["SCAN_IMAGES"], rules])).hexdigest()
    except (OSError, http.client.HTTPException, ValueError, KeyError, TypeError):
        logging.warning("Secrets rules unavailable; withholding turns")
        return set(range(len(bodies)))
    key = f"turn-verdicts/v2/{policy}.json"
    try:
        cache = json.load(store.get_object(Bucket=bucket, Key=key)["Body"])
    except store.exceptions.NoSuchKey:
        cache = {}
    digests = [hashlib.sha256(body).hexdigest() for body in bodies]
    missing = {d: b for d, b in zip(digests, bodies) if type(cache.get(d)) is not bool}
    if missing:
        batch = list(missing.values())
        try:
            flagged = leaks(batch) | secrets(batch, rules)
        except (
            OSError,
            http.client.HTTPException,
            ValueError,
            KeyError,
            TypeError,
            subprocess.SubprocessError,
        ):
            logging.warning("turn scan incomplete; withholding new turns until retry")
            return {i for i, d in enumerate(digests) if d in missing or cache[d]}
        cache.update({d: i in flagged for i, d in enumerate(missing)})
        store.put_object(Bucket=bucket, Key=key, Body=encode(cache))
    return {i for i, d in enumerate(digests) if cache[d]}
