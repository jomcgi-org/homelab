#!/usr/bin/env python3
"""Ask factory-ci-attester to run the full pr-checks profile for a commit.

`ci attest` opens the port forward and calls this. The request has the names of
the commit and a git bundle. The attester selects the command.
"""

import base64
import http.client
import json
import sys
import urllib.parse
import uuid
from pathlib import Path

# The attester sends a ping each 15 seconds.
IDLE_SECONDS = 120


def request_body(commit: dict, bundle: bytes) -> tuple[str, bytes]:
    boundary = uuid.uuid4().hex
    parts = (
        ("meta", "application/json", json.dumps(commit).encode()),
        ("bundle", "application/octet-stream", bundle),
    )
    body = b"".join(
        (
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="{name}"\r\n'
            f"Content-Type: {kind}\r\n\r\n"
        ).encode()
        + data
        + b"\r\n"
        for name, kind, data in parts
    )
    return (
        f"multipart/form-data; boundary={boundary}",
        body + f"--{boundary}--\r\n".encode(),
    )


def follow(lines, out) -> int:
    """Print a run. Only a result frame with an attestation is a success."""
    for line in lines:
        if not line.strip():
            continue
        frame = json.loads(line)
        kind = frame.get("type")
        if kind in ("out", "err"):
            out.buffer.write(base64.b64decode(frame.get("b64", "")))
            out.flush()
        elif kind == "status":
            print(f"attester: {frame.get('message', '')}", file=out, flush=True)
        elif kind == "result":
            found = frame.get("attestation") or {}
            if not found.get("attestation_id") or frame.get("error"):
                reason = frame.get("error") or "the result has no attestation"
                print(f"ci attest: {reason}", file=sys.stderr)
                return 1
            print(f"attestation_id: {found['attestation_id']}", file=out)
            print(f"expires_at: {found.get('expires_at', '')}", file=out)
            return 0
    print(
        "ci attest: the attester closed the stream before the result", file=sys.stderr
    )
    return 1


def main(argv: list[str]) -> int:
    server, repository, merge_base, head, tree, bundle = argv
    kind, body = request_body(
        {
            "repository": repository,
            "merge_base": merge_base,
            "head_sha": head,
            "tree_sha": tree,
        },
        Path(bundle).read_bytes(),
    )
    url = urllib.parse.urlsplit(server)
    conn = http.client.HTTPConnection(url.hostname, url.port, timeout=IDLE_SECONDS)
    try:
        conn.request("POST", "/internal/v1/attest", body, {"Content-Type": kind})
        response = conn.getresponse()
        if response.status == 200:
            return follow(response, sys.stdout)
        text = response.read(1 << 16).decode(errors="replace").strip()
    except (OSError, http.client.HTTPException, ValueError) as err:
        print(f"ci attest: the attester did not answer: {err}", file=sys.stderr)
        return 1
    finally:
        conn.close()
    try:
        answer = json.loads(text)
        text = ": ".join(filter(None, (answer["factory_error"], answer.get("detail"))))
    except (ValueError, KeyError, TypeError, AttributeError):
        pass
    print(
        f"ci attest: the attester refused ({response.status}): {text}", file=sys.stderr
    )
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
