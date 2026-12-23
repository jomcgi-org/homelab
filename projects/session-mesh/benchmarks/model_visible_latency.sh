#!/usr/bin/env bash
# The receiver is an already attached CLI. Only its matching tool call ends a sample.
set -euo pipefail
exec python3 - "$@" <<'PY'
import argparse
import json
import math
import os
import secrets
import time
import urllib.request

parser = argparse.ArgumentParser(description="Measure time to a model's MCP reply or notification.")
parser.add_argument("--client", choices=["claude", "codex"])
parser.add_argument("--state", choices=["idle", "mid-turn"], default="idle")
parser.add_argument("--tool", choices=["ask", "notify"], default="ask")
parser.add_argument("--target", default="bob")
parser.add_argument("--samples", type=int, default=20)
parser.add_argument("--timeout", type=int, default=60, help="seconds per sample")
parser.add_argument("--dry-run", action="store_true")
args = parser.parse_args()
if args.samples < 1 or not 1 <= args.timeout <= 3600:
    parser.error("use positive samples and a timeout of 1 to 3600 seconds")
if not args.dry_run and not (args.client and os.getenv("MESH_CREDENTIAL")):
    parser.error("set MESH_CREDENTIAL and pass --client or use --dry-run")

url = os.getenv("MESH_MCP_URL", "http://127.0.0.1:4000/mcp")
stub = []

# Keep the caller credential on the selected MCP endpoint.
class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None

opener = urllib.request.build_opener(NoRedirect)

def call(name, **arguments):
    if args.dry_run:
        if name in ("ask", "notify"):
            time.sleep(0.002)
            stub.append({"msg_id": "stub", "payload": arguments["payload"]})
            return {"ask_id": "stub"}
        if name == "ack":
            stub.clear()
        return {"messages": stub}
    request = {"jsonrpc": "2.0", "id": 1, "method": "tools/call",
               "params": {"name": name, "arguments": arguments}}
    headers = {"Content-Type": "application/json",
               "x-mesh-authorization": "Bearer " + os.environ["MESH_CREDENTIAL"]}
    req = urllib.request.Request(url, data=json.dumps(request).encode(), headers=headers)
    with opener.open(req, timeout=min(args.timeout, 10)) as response:
        reply = json.load(response)
    if "error" in reply or reply["result"].get("isError"):
        raise SystemExit(f"{name} failed")
    return reply["result"]["structuredContent"]

call("attach")
seen = []
for _ in range(args.samples):
    nonce = secrets.token_hex(12)
    extra = {"timeout_s": args.timeout} if args.tool == "ask" else {}
    start = time.monotonic()
    result = call(args.tool, target=args.target, payload=nonce, **extra)
    while time.monotonic() - start < args.timeout:
        messages = call("mesh_inbox")["messages"]
        elapsed = time.monotonic() - start
        action = next((m for m in messages if m["payload"] == nonce and
                       (args.tool == "notify" or m["msg_id"] == result["ask_id"])), None)
        if action:
            if elapsed <= args.timeout:
                seen.append(elapsed * 1000)
            call("ack", msg_ids=[action["msg_id"]])
            break
        time.sleep(0.1)

seen.sort()
def percentile(p):
    return round(seen[math.ceil(len(seen) * p / 100) - 1], 3) if seen else None

print(json.dumps({"client": "stub" if args.dry_run else args.client, "state": args.state,
                  "tool": args.tool, "samples": args.samples, "seen": len(seen),
                  "unseen_pct": round(100 * (args.samples - len(seen)) / args.samples, 3),
                  "timeout_s": args.timeout,
                  "time_to_model_action_ms": {f"p{p}": percentile(p) for p in (50, 95, 99)}}))
PY
