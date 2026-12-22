#!/usr/bin/env python3
"""Receive Linux netconsole UDP datagrams and write sanitized lines to stdout.

Intended to run on the first server under factory-netconsole-recv.service so
systemd's journal stores kernel oops, panic, MCE and watchdog lines emitted by
joining servers even when a hard lockup prevents local journal flush.
"""

from __future__ import annotations

import os
import signal
import socket
import threading


def sanitize(payload: bytes) -> str:
    text = payload.decode("utf-8", errors="replace").rstrip("\r\n")
    return "".join(
        ch if ch == "\t" or ord(ch) >= 0x20 else f"\\x{ord(ch):02x}" for ch in text
    )


def serve(bind_ip: str, port: int, max_packets: int | None = None) -> None:
    stop = False

    def handle_signal(_signum: int, _frame: object) -> None:
        nonlocal stop
        stop = True

    if threading.current_thread() is threading.main_thread():
        signal.signal(signal.SIGTERM, handle_signal)
        signal.signal(signal.SIGINT, handle_signal)

    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.settimeout(1.0)
    sock.bind((bind_ip, port))

    received = 0
    try:
        while not stop:
            try:
                data, (src_ip, _src_port) = sock.recvfrom(65535)
            except TimeoutError:
                continue
            for raw_line in data.splitlines() or [data]:
                line = sanitize(raw_line)
                if line:
                    print(f"{src_ip} {line}", flush=True)
            received += 1
            if max_packets is not None and received >= max_packets:
                break
    finally:
        sock.close()


def main() -> None:
    # The host firewall admits UDP 6666 only from @nodes on enp*.
    bind_ip = os.environ.get("NETCONSOLE_BIND", "0.0.0.0")
    port = int(os.environ.get("NETCONSOLE_PORT", "6666"))
    serve(bind_ip, port)


if __name__ == "__main__":
    main()
