"""Take the masked T3 usage from the workstation and keep it in the private bucket.

The server listens on the loopback of its pod only, so a caller needs the right
to forward a port to that pod. It writes one key. Its answers and its log lines
hold fixed words, counts and a checked time, and no text of a request.
"""

from functools import partial
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import logging
import os
import re
import signal
import sys

import t3_usage_source

LOG = logging.getLogger(__name__)
LOG.setLevel(logging.INFO)

HOST = "127.0.0.1"
PORT = 8788
HEALTH = "/healthz"
USAGE = "/v1/t3-usage"
READ_SECONDS = 30


class Handler(BaseHTTPRequestHandler):
    # A caller that stops sending must not hold the only thread.
    timeout = READ_SECONDS

    def __init__(self, store, bucket, *args):
        self.store, self.bucket = store, bucket
        super().__init__(*args)

    def answer(self, status, content, kind="application/json"):
        body = content.encode()
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def refuse(self, status, reason=None):
        reason = reason or HTTPStatus(status).phrase
        LOG.warning("T3 usage: refused with %d: %s", status, reason)
        self.answer(status, json.dumps({"error": reason}))

    def send_error(self, code, message=None, explain=None):
        # The message of the base class repeats the request.
        self.refuse(405 if code == HTTPStatus.NOT_IMPLEMENTED else code)

    def log_message(self, format, *args):
        # The line of the base class repeats the request.
        pass

    def do_GET(self):
        if self.path == HEALTH:
            self.answer(200, "ok", "text/plain")
        else:
            self.refuse(405 if self.path == USAGE else 404)

    def do_PUT(self):
        if self.path != USAGE:
            return self.refuse(405 if self.path == HEALTH else 404)
        length = self.headers.get("Content-Length") or ""
        if not re.fullmatch(r"[0-9]{1,18}", length):
            return self.refuse(411)
        if int(length) > t3_usage_source.MAX_BYTES:
            return self.refuse(413)
        try:
            body = self.rfile.read(int(length))
        except TimeoutError:
            return self.refuse(408)
        if len(body) != int(length):
            return self.refuse(400, "the body is not complete")
        try:
            document = t3_usage_source.parse(body)
        except t3_usage_source.InvalidUsage as error:
            return self.refuse(400, str(error))
        try:
            self.store.put_object(
                Bucket=self.bucket,
                Key=t3_usage_source.STATE_KEY,
                Body=t3_usage_source.encode(document),
                ContentType="application/json",
            )
        except Exception as error:
            # The class names the fault. The text can hold an address.
            LOG.error("T3 usage: no write (%s)", type(error).__name__)
            return self.refuse(502, "the store took no write")
        count, updated = len(document["buckets"]), document["updatedAt"]
        LOG.info("T3 usage: wrote %d buckets of %s", count, updated)
        self.answer(200, json.dumps({"buckets": count, "updatedAt": updated}))


def server(store, bucket, port):
    return HTTPServer((HOST, port), partial(Handler, store, bucket))


def serve(store, bucket):
    # The first process of a container gets no default action for this signal.
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    with server(store, bucket, int(os.environ.get("INGEST_PORT", PORT))) as running:
        running.serve_forever()
