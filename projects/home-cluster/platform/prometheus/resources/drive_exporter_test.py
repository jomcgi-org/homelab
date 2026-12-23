"""drive_exporter.py: what it reads from udisks2, over a system bus made here."""

import importlib.util
import os
import socketserver
import struct
import threading
import time
import urllib.error
import urllib.request
from http.server import ThreadingHTTPServer
from pathlib import Path

import pytest

_SPEC = importlib.util.spec_from_file_location(
    "drive_exporter", Path(__file__).with_name("drive_exporter.py")
)
drive_exporter = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(drive_exporter)

UDISKS = "org.freedesktop.UDisks2"
DRIVES = "/org/freedesktop/UDisks2/drives/"
BLOCKS = "/org/freedesktop/UDisks2/block_devices/"
MANAGED = "a{oa{sa{sv}}}"


class Message(bytearray):
    """Values in the D-Bus wire format."""

    def align(self, size):
        self.extend(b"\0" * (-len(self) % size))

    def add(self, kind, value):
        code = kind[0]
        if code in "yqut":
            size = {"y": 1, "q": 2, "u": 4, "t": 8}[code]
            self.align(size)
            self.extend(value.to_bytes(size, "little"))
        elif code in "sog":
            self.add("y" if code == "g" else "u", len(value))
            self.extend(value.encode() + b"\0")
        elif code == "v":
            self.add("g", value[0])
            self.add(*value)
        elif code == "a":
            self.add("u", 0)
            size = len(self)
            self.align(8 if kind[1] in "({t" else 1)
            start = len(self)
            for item in value.items() if kind[1] == "{" else value:
                self.add(kind[1:], item)
            self[size - 4 : size] = struct.pack("<I", len(self) - start)
        else:
            self.align(8)
            for field, item in zip(self.fields(kind), value, strict=True):
                self.add(field, item)
        return self

    @staticmethod
    def fields(kind):
        # A struct or a dict entry of the types here: the first field has one
        # letter, and the second field is the rest.
        return kind[1], kind[2:-1]


def message(kind, serial, fields, signature="", body=None):
    """One message from the bus: kind 2 is an answer, 3 an error, 4 a signal."""
    data = Message()
    if signature:
        data.add(signature, body)
        fields = {**fields, 8: ("g", signature)}
    head = Message(struct.pack("<cBBBII", b"l", kind, 1, 1, len(data), serial))
    head.add("a(yv)", list(fields.items()))
    head.align(8)
    return bytes(head + data)


@pytest.fixture
def bus(tmp_path, monkeypatch):
    """A system bus with udisks2. Tests set what udisks2 answers."""
    monkeypatch.chdir(tmp_path)  # The path of a socket holds 107 bytes.
    monkeypatch.setattr(drive_exporter, "SOCKET", "bus")

    class Client(socketserver.StreamRequestHandler):
        def handle(self):
            uid = str(os.getuid()).encode().hex().encode()
            assert self.rfile.readline() == b"\0AUTH EXTERNAL " + uid + b"\r\n"
            self.wfile.write(server.hello)
            if self.rfile.readline() != b"BEGIN\r\n":
                return
            while start := self.rfile.read(16):
                size, serial, fields = struct.unpack("<4xIII", start)
                header = self.rfile.read(fields + -fields % 8)
                assert self.rfile.read(size) == bytes(size)
                self.answer(header, {5: ("u", serial)})

        def answer(self, header, to):
            if b"\0Hello\0" in header:
                # The bus sends a signal before the first answer or after it.
                signal = {3: ("s", "NameAcquired")}
                self.wfile.write(message(4, 1, signal, "s", ":1.7"))
                self.wfile.write(message(2, 2, to, "s", ":1.7"))
            elif b"\0GetManagedObjects\0" in header:
                self.wfile.write(message(2, 3, to, MANAGED, server.objects))
            elif smart := next((s for d, s in server.smart.items() if d in header), 0):
                assert b"\0SmartGetAttributes\0" in header
                self.wfile.write(message(2, 4, to, "a{sv}", smart))
            else:
                error = {**to, 4: ("s", f"{UDISKS}.Error.Failed")}
                self.wfile.write(message(3, 5, error, "s", "SMART data not collected"))

    with socketserver.ThreadingUnixStreamServer("bus", Client) as server:
        server.daemon_threads = True
        server.hello = b"OK 0123456789abcdef0123456789abcdef\r\n"
        server.objects = {}
        server.smart = {}
        threading.Thread(target=server.serve_forever, daemon=True).start()
        yield server
        server.shutdown()


def drive(model, warnings=(), age=600):
    """The object of an NVMe drive that udisks2 read some seconds ago."""
    return {
        f"{UDISKS}.Drive": {"Model": ("s", model), "Serial": ("s", "SECRET")},
        f"{UDISKS}.NVMe.Controller": {
            "SmartUpdated": ("t", int(time.time()) - age),
            "SmartCriticalWarning": ("as", list(warnings)),
        },
    }


def block(device, drive):
    device = f"/dev/{device}\0".encode()
    return {f"{UDISKS}.Block": {"Device": ("ay", device), "Drive": ("o", drive)}}


def smart(used, written=0, errors=0):
    values = {
        "avail_spare": ("y", 100),
        "percent_used": ("y", used),
        "media_errors": ("t", errors),
        "temp_sensors": ("aq", [310, 0]),
    }
    # udisks2 leaves this value out while it is 0.
    return values | ({"total_data_written": ("t", written)} if written else {})


def test_each_nvme_drive_has_its_values(bus):
    bus.objects = {
        DRIVES + "worn_SECRET": drive("Worn 256GB", ["degraded", "pmr_readonly"]),
        DRIVES + "new_SECRET": drive("New 2TB"),
        # A drive on another bus, and a filesystem image.
        DRIVES + "usb_SECRET": {f"{UDISKS}.Drive": {"Model": ("s", "Stick")}},
        BLOCKS + "sda": block("sda", DRIVES + "usb_SECRET"),
        BLOCKS + "loop0": block("loop0", "/"),
        BLOCKS + "nvme0n1": block("nvme0n1", DRIVES + "worn_SECRET"),
        BLOCKS + "nvme0n1p1": {
            **block("nvme0n1p1", DRIVES + "worn_SECRET"),
            f"{UDISKS}.Partition": {"Number": ("u", 1)},
        },
        BLOCKS + "nvme1n1": block("nvme1n1", DRIVES + "new_SECRET"),
    }
    bus.smart = {
        b"/worn_SECRET\0": smart(104, 126_031_465_984_000, 3),
        b"/new_SECRET\0": smart(0),
    }
    text = drive_exporter.metrics().decode()
    assert "SECRET" not in text
    worn = 'device="nvme0n1",model="Worn 256GB"'
    new = 'device="nvme1n1",model="New 2TB"'
    assert sorted(text.splitlines()) == sorted(
        [
            f"drive_wear_ratio{{{worn}}} 1.04",
            f"drive_wear_ratio{{{new}}} 0.0",
            f"drive_spare_ratio{{{worn}}} 1.0",
            f"drive_spare_ratio{{{new}}} 1.0",
            f"drive_written_bytes_total{{{worn}}} 126031465984000",
            f"drive_written_bytes_total{{{new}}} 0",
            f"drive_media_errors_total{{{worn}}} 3",
            f"drive_media_errors_total{{{new}}} 0",
            f'drive_warning{{{worn},warning="degraded"}} 1',
            f'drive_warning{{{worn},warning="pmr_readonly"}} 1',
            *(
                f'drive_warning{{{labels},warning="{warning}"}} 0'
                for labels, warnings in (
                    (worn, "readonly spare temperature volatile_mem"),
                    (new, "degraded readonly spare temperature volatile_mem"),
                )
                for warning in warnings.split()
            ),
        ]
    )


@pytest.mark.parametrize(("age", "lines"), [(3500, 9), (3700, 0)])
def test_old_values_are_left_out(age, lines, bus):
    bus.objects = {DRIVES + "a": drive("A", age=age)}
    bus.smart = {b"/a\0": smart(50)}
    assert len(drive_exporter.metrics().splitlines()) == lines


def scrape(path="/metrics"):
    with ThreadingHTTPServer(("127.0.0.1", 0), drive_exporter.Handler) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            url = f"http://127.0.0.1:{server.server_port}{path}"
            with urllib.request.urlopen(url, timeout=20) as answer:
                return answer.status, answer.read()
        except urllib.error.HTTPError as err:
            return err.code, b""
        finally:
            server.shutdown()


def test_a_scrape_fails_when_a_drive_cannot_be_read(bus):
    bus.objects = {DRIVES + "a": drive("A")}
    bus.smart = {b"/a\0": smart(50)}
    status, body = scrape()
    assert status == 200
    assert b'drive_wear_ratio{device="",model="A"} 0.5\n' in body
    assert scrape("/")[0] == 404

    accepted, bus.hello = bus.hello, b"REJECTED EXTERNAL\r\n"
    assert scrape()[0] == 503
    bus.hello, bus.smart = accepted, {}
    assert scrape()[0] == 503
    os.unlink("bus")
    assert scrape()[0] == 503
