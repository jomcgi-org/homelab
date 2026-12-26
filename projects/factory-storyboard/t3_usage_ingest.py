"""Take the masked T3 usage from the workstation and keep it in the private bucket.

The server listens on the loopback of its pod only, so a caller needs the right
to forward a port to that pod. It writes one key. Its answers and its log lines
hold fixed words, counts and a checked time, and no text of a request.
"""

from functools import partial
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import logging
import os
import re
import signal
import sys
import threading
import time

import t3_usage_source

LOG = logging.getLogger(__name__)
LOG.setLevel(logging.INFO)

HOST = "127.0.0.1"
PORT = 8788
HEALTH = "/healthz"
USAGE = "/v1/t3-usage"
# The time for the full request, from the connection to the last byte.
READ_SECONDS = 15
ANSWER_SECONDS = 5
MAX_REQUESTS = 2
BUSY = b'{"error": "Service Unavailable"}'


class Late(Exception):
    """The caller did not send the full request in time."""


class DeadlineReader(io.RawIOBase):
    """Read a connection until one moment, however slowly the bytes come."""

    def __init__(self, connection, seconds):
        self.connection = connection
        self.end = time.monotonic() + seconds

    def readable(self):
        return True

    def readinto(self, buffer):
        left = self.end - time.monotonic()
        if left <= 0:
            raise Late
        self.connection.settimeout(left)
        try:
            return self.connection.recv_into(buffer)
        except TimeoutError:
            raise Late from None


class Handler(BaseHTTPRequestHandler):
    # The answer to a caller that is late with the first line needs these two.
    requestline = ""
    request_version = "HTTP/1.0"

    def __init__(self, store, bucket, *args):
        self.store, self.bucket = store, bucket
        super().__init__(*args)

    def setup(self):
        super().setup()
        self.rfile.close()
        self.rfile = io.BufferedReader(DeadlineReader(self.connection, READ_SECONDS))

    def handle(self):
        try:
            super().handle()
        except Late:
            self.refuse(408)

    def parse_request(self):
        if not super().parse_request():
            return False
        # The two ends of a connection must agree on where the body ends.
        lengths = self.headers.get_all("Content-Length") or []
        if "Transfer-Encoding" in self.headers or len(lengths) > 1:
            self.refuse(400, "the length of the body is not clear")
            return False
        return True

    def answer(self, status, content, kind="application/json"):
        body = content.encode()
        self.connection.settimeout(ANSWER_SECONDS)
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
        body = self.rfile.read(int(length))
        if len(body) != int(length):
            return self.refuse(400, "the body is not complete")
        try:
            document = t3_usage_source.parse(body)
            encoded = t3_usage_source.encode(document)
        except t3_usage_source.TooLarge:
            return self.refuse(413)
        except t3_usage_source.InvalidUsage as error:
            return self.refuse(400, str(error))
        try:
            self.store.put_object(
                Bucket=self.bucket,
                Key=t3_usage_source.STATE_KEY,
                Body=encoded,
                ContentType="application/json",
            )
        except Exception as error:
            # The class names the fault. The text can hold an address.
            LOG.error("T3 usage: no write (%s)", type(error).__name__)
            return self.refuse(502, "the store took no write")
        count, updated = len(document["buckets"]), document["updatedAt"]
        LOG.info("T3 usage: wrote %d buckets of %s", count, updated)
        self.answer(200, json.dumps({"buckets": count, "updatedAt": updated}))


class Server(ThreadingHTTPServer):
    """Answer MAX_REQUESTS callers at a time, and refuse each other one."""

    def __init__(self, *args):
        self.slots = threading.BoundedSemaphore(MAX_REQUESTS)
        super().__init__(*args)

    def process_request(self, request, client_address):
        if not self.slots.acquire(blocking=False):
            LOG.warning("T3 usage: refused with 503: too many requests")
            return self.refuse(request)
        try:
            super().process_request(request, client_address)
        except BaseException:
            # No thread started, so none gives the slot back.
            self.slots.release()
            raise

    def process_request_thread(self, request, client_address):
        try:
            super().process_request_thread(request, client_address)
        finally:
            self.slots.release()

    def refuse(self, request):
        head = (
            "HTTP/1.0 503 Service Unavailable\r\n"
            "Content-Type: application/json\r\n"
            f"Content-Length: {len(BUSY)}\r\n\r\n"
        )
        try:
            # This thread takes the connections, so it must not wait.
            request.setblocking(False)
            request.sendall(head.encode() + BUSY)
        except OSError:
            pass
        finally:
            self.shutdown_request(request)


def server(store, bucket, port):
    return Server((HOST, port), partial(Handler, store, bucket))


def serve(store, bucket):
    # The first process of a container gets no default action for this signal.
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    with server(store, bucket, int(os.environ.get("INGEST_PORT", PORT))) as running:
        running.serve_forever()
