"""Expose the health of this node's NVMe drives: the share of its rated life
that each drive has used, the bytes written to it and its own warnings.

udisks2 on the host reads these values from each drive every ten minutes. It
answers any user of the system bus, so this pod needs neither root nor the
device. Reader and Bus speak the part of D-Bus that two calls need."""

import json
import os
import socket
import struct
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SOCKET = os.environ.get("DRIVE_EXPORTER_BUS", "/host/dbus/system_bus_socket")
UDISKS = "org.freedesktop.UDisks2"
# The warnings of the NVMe specification, as udisks2 names them.
WARNINGS = ("spare", "temperature", "degraded", "readonly", "volatile_mem")
# Leave out a drive that udisks2 has not read for this many seconds.
MAX_AGE = 3600

# The D-Bus wire format: the struct code and the alignment of each type.
FIXED = {
    "y": "B",
    "b": "I",
    "n": "h",
    "q": "H",
    "i": "i",
    "u": "I",
    "x": "q",
    "t": "Q",
    "d": "d",
}
ALIGN = {"g": 1, "v": 1, "s": 4, "o": 4, "a": 4, "(": 8, "{": 8}


def padding(size, to):
    return b"\0" * (-size % to)


def type_end(signature, at):
    """Return the index after the complete type that starts at signature[at]."""
    if signature[at] == "a":
        return type_end(signature, at + 1)
    if signature[at] in "({":
        at += 1
        while signature[at] not in ")}":
            at = type_end(signature, at)
    return at + 1


class Reader:
    def __init__(self, data):
        self.data = data
        self.at = 0

    def fixed(self, code):
        size = struct.calcsize(code)
        self.at += -self.at % size
        (value,) = struct.unpack_from("<" + code, self.data, self.at)
        self.at += size
        return value

    def text(self, size):
        value = self.data[self.at : self.at + size].decode()
        self.at += size + 1  # a zero byte ends it
        return value

    def read(self, kind):
        """Read one value of a complete type."""
        code = kind[0]
        if code in FIXED:
            return self.fixed(FIXED[code])
        if code in "so":
            return self.text(self.fixed("I"))
        if code == "g":
            return self.text(self.fixed("B"))
        if code == "v":
            return self.read(self.read("g"))
        if code == "a":
            size, item = self.fixed("I"), kind[1:]
            align = ALIGN.get(item[0]) or struct.calcsize(FIXED[item[0]])
            self.at += -self.at % align
            end, items = self.at + size, []
            while self.at < end:
                items.append(self.read(item))
            return dict(items) if item[0] == "{" else items
        self.at += -self.at % 8
        fields, at = [], 1
        while kind[at] not in ")}":
            end = type_end(kind, at)
            fields.append(self.read(kind[at:end]))
            at = end
        return tuple(fields)


class Bus:
    """A client of the system bus for calls that take nothing or an empty dict."""

    def __init__(self, path):
        self.serial = 0
        self.socket = socket.socket(socket.AF_UNIX)
        self.socket.settimeout(10)
        try:
            self.socket.connect(path)
            self.stream = self.socket.makefile("rb")
            uid = str(os.getuid()).encode().hex()
            self.socket.sendall(f"\0AUTH EXTERNAL {uid}\r\n".encode())
            if not self.stream.readline().startswith(b"OK "):
                raise OSError("the system bus refused this user")
            self.socket.sendall(b"BEGIN\r\n")
            self.call(
                "org.freedesktop.DBus",
                "/org/freedesktop/DBus",
                "org.freedesktop.DBus",
                "Hello",
            )
        except BaseException:
            self.socket.close()
            raise

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.stream.close()
        self.socket.close()

    def call(self, service, path, interface, method, options=False):
        self.serial += 1
        body = struct.pack("<II", 0, 0) if options else b""
        header = b""
        for code, kind, value in (
            (1, b"o", path),
            (2, b"s", interface),
            (3, b"s", method),
            (6, b"s", service),
            (8, b"g", "a{sv}" if options else ""),
        ):
            size = struct.pack("<B" if kind == b"g" else "<I", len(value))
            header += padding(len(header), 8) + struct.pack("<BB1sx", code, 1, kind)
            header += size + value.encode() + b"\0"
        start = struct.pack(
            "<cBBBIII", b"l", 1, 0, 1, len(body), self.serial, len(header)
        )
        self.socket.sendall(start + header + padding(len(header), 8) + body)
        # Skip signals. Only one call is open, so the next answer belongs to it.
        while True:
            kind, fields, reply = self.receive()
            if kind == 2:
                return reply.read(fields[8])
            if kind == 3:
                raise OSError(f"{method}: {fields.get(4)}")

    def receive(self):
        """Return the type, the header fields and the body of the next message."""
        start = self.exactly(16)
        _, kind, _, _, size, _, fields = struct.unpack("<cBBBIII", start)
        # The length of the header fields is at byte 12 of the message. The
        # reader starts at byte 8, which keeps the alignment of the message.
        header = Reader(start[8:] + self.exactly(fields + -fields % 8))
        header.at = 4
        return kind, dict(header.read("a(yv)")), Reader(self.exactly(size))

    def exactly(self, size):
        data = self.stream.read(size)
        if len(data) != size:
            raise OSError("the system bus closed the connection")
        return data


def metrics():
    lines = []
    with Bus(SOCKET) as bus:
        objects = bus.call(
            UDISKS,
            "/org/freedesktop/UDisks2",
            "org.freedesktop.DBus.ObjectManager",
            "GetManagedObjects",
        )
        disks = {}
        for interfaces in objects.values():
            block = interfaces.get(f"{UDISKS}.Block")
            if block and f"{UDISKS}.Partition" not in interfaces:
                disks[block["Drive"]] = os.path.basename(
                    bytes(block["Device"]).rstrip(b"\0").decode()
                )
        for drive, interfaces in sorted(objects.items()):
            nvme = interfaces.get(f"{UDISKS}.NVMe.Controller")
            if not nvme or time.time() - nvme["SmartUpdated"] > MAX_AGE:
                continue
            smart = bus.call(
                UDISKS,
                drive,
                f"{UDISKS}.NVMe.Controller",
                "SmartGetAttributes",
                options=True,
            )
            labels = f"device={json.dumps(disks.get(drive, ''))},model={json.dumps(interfaces[f'{UDISKS}.Drive']['Model'])}"
            for name, value in (
                ("wear_ratio", smart["percent_used"] / 100),
                ("spare_ratio", smart["avail_spare"] / 100),
                ("written_bytes_total", smart.get("total_data_written", 0)),
                ("media_errors_total", smart["media_errors"]),
            ):
                lines.append(f"drive_{name}{{{labels}}} {value}\n")
            warnings = nvme["SmartCriticalWarning"]
            for warning in sorted({*WARNINGS, *warnings}):
                lines.append(
                    f"drive_warning{{{labels},warning={json.dumps(warning)}}} {int(warning in warnings)}\n"
                )
    return "".join(lines).encode()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/metrics":
            self.send_error(404)
            return
        try:
            body = metrics()
        except OSError as err:
            self.log_error("%s", err)
            self.send_error(503, "udisks2 does not answer")
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    ThreadingHTTPServer(("", 8080), Handler).serve_forever()
