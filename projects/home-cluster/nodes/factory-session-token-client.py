#!/usr/bin/python3 -I
"""Read a kubectl ExecCredential from the root-owned factory session token socket."""

import json
import socket
import sys

SOCKET_PATH = "/run/factory-session-token/token.sock"
MAX_RESPONSE_BYTES = 65536
TIMEOUT_SECONDS = 15

if len(sys.argv) != 1:
    sys.exit("factory session token client takes no arguments")

try:
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as conn:
        conn.settimeout(TIMEOUT_SECONDS)
        conn.connect(SOCKET_PATH)
        chunks = []
        total = 0
        while True:
            chunk = conn.recv(4096)
            if not chunk:
                break
            total += len(chunk)
            if total > MAX_RESPONSE_BYTES:
                sys.exit("factory session token socket returned an oversized response")
            chunks.append(chunk)
    payload = json.loads(b"".join(chunks).decode("utf-8"))
    status = payload.get("status") if isinstance(payload, dict) else None
    if (
        not isinstance(payload, dict)
        or payload.get("apiVersion") != "client.authentication.k8s.io/v1"
        or payload.get("kind") != "ExecCredential"
        or not isinstance(status, dict)
        or not isinstance(status.get("token"), str)
        or not status["token"]
        or not isinstance(status.get("expirationTimestamp"), str)
        or not status["expirationTimestamp"]
    ):
        sys.exit("factory session token socket returned an incomplete credential")
except (OSError, UnicodeDecodeError, ValueError):
    sys.exit("factory session token socket could not issue a credential")

print(json.dumps(payload))
