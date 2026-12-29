#!/usr/bin/env python3
"""Answer one /pair-me request with a redirect to a fresh T3 pairing link.

systemd starts one process for each connection on /run/t3-cluster/pair.sock and
gives it the socket as stdin and stdout. The edge has already checked that the
caller is an Authentik admin with MFA.
"""

import json
import subprocess
import sys

T3 = "/home/jomcgi/.local/bin/t3"
# The browser follows the redirect at once, so the token can be short-lived.
MINT = [T3, "auth", "pairing", "create", "--ttl", "1m", "--label", "pair-me", "--json"]
HEADER_LIMIT = 32768


def read_request(stream):
    request = stream.readline(HEADER_LIMIT).decode("latin-1").split()
    headers = {}
    remaining = HEADER_LIMIT
    while remaining > 0:
        line = stream.readline(remaining)
        remaining -= len(line)
        if line in (b"\r\n", b"\n", b""):
            break
        name, _, value = line.decode("latin-1").partition(":")
        headers[name.strip().lower()] = value.strip()
    return request, headers


def respond(stream, status, location=None):
    lines = [
        f"HTTP/1.1 {status}",
        "Content-Length: 0",
        "Cache-Control: no-store",
        "Referrer-Policy: no-referrer",
        "Connection: close",
    ]
    if location:
        lines.append(f"Location: {location}")
    stream.write(("\r\n".join(lines) + "\r\n\r\n").encode())
    stream.flush()


def main(stdin=None, stdout=None, run=subprocess.run):
    stdin = stdin or sys.stdin.buffer
    stdout = stdout or sys.stdout.buffer
    request, headers = read_request(stdin)
    # A page script cannot make a request with these headers, so only a real
    # browser navigation mints a token.
    if (
        request[:1] != ["GET"]
        or headers.get("sec-fetch-mode") != "navigate"
        or headers.get("sec-fetch-dest") != "document"
    ):
        respond(stdout, "403 Forbidden")
        return
    try:
        result = run(MINT, capture_output=True, text=True, timeout=20, check=True)
        grant = json.loads(result.stdout)
        token, grant_id = grant["credential"], grant["id"]
        if not token.isalnum():
            raise ValueError("unexpected token format")
    except (OSError, subprocess.SubprocessError, ValueError, KeyError) as error:
        # Never log the command output: it can hold a token.
        print(f"pairing failed: {type(error).__name__}", file=sys.stderr)
        respond(stdout, "502 Bad Gateway")
        return
    client = headers.get("cf-connecting-ip", "unknown")
    agent = headers.get("user-agent", "unknown")
    print(f"issued {grant_id} to {client!r} {agent[:200]!r}", file=sys.stderr)
    respond(stdout, "303 See Other", f"/pair#token={token}")


if __name__ == "__main__":
    main()
