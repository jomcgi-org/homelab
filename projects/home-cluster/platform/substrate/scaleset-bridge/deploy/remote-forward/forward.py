"""Relay kubectl port-forward connections to the bazel-remote session server.

Listens on the loopback of pod bazel-remote-session-forward-0 only. UPSTREAM_HOST
names the server. The port is fixed, so a client cannot choose another one.
"""

import asyncio
import contextlib
import functools
import os
import signal
import socket
import sys

PORT = 8080
LISTEN = ("127.0.0.1", PORT)
CHUNK = 64 * 1024
CONNECT_TIMEOUT = 10


def log(message: str) -> None:
    print(message, file=sys.stderr, flush=True)


def tune(writer: asyncio.StreamWriter) -> None:
    sock = writer.get_extra_info("socket")
    sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    # Find a dead peer, so that its connection does not stay open.
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_KEEPALIVE, 1)
    sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_KEEPIDLE, 60)


async def pipe(
    data: bytes, reader: asyncio.StreamReader, writer: asyncio.StreamWriter
) -> None:
    """Copy data, then reader, to writer. Pass the end of the stream on."""
    while data:
        writer.write(data)
        await writer.drain()
        data = await reader.read(CHUNK)
    writer.write_eof()


async def relay(
    first: bytes,
    client: tuple[asyncio.StreamReader, asyncio.StreamWriter],
    upstream: tuple[asyncio.StreamReader, asyncio.StreamWriter],
) -> None:
    async def respond() -> None:
        await pipe(await upstream[0].read(CHUNK), upstream[0], client[1])

    # An error in one direction cancels the other.
    async with asyncio.TaskGroup() as group:
        group.create_task(pipe(first, client[0], upstream[1]))
        group.create_task(respond())


async def handle(
    upstream: tuple[str, int],
    reader: asyncio.StreamReader,
    writer: asyncio.StreamWriter,
) -> None:
    writers = [writer]
    clean = False
    try:
        tune(writer)
        # An HTTP client speaks first. The probes send nothing, so they do not
        # open an upstream connection.
        if first := await reader.read(CHUNK):
            async with asyncio.timeout(CONNECT_TIMEOUT):
                server = await asyncio.open_connection(*upstream)
            writers.append(server[1])
            tune(server[1])
            await relay(first, (reader, writer), server)
        clean = True
    except* OSError as group:
        log(f"connection failed: {group.exceptions[0]!r}")
    finally:
        for item in writers:
            # close() sends the buffered data first. abort() drops it.
            if clean:
                item.close()
            else:
                item.transport.abort()
    for item in writers:
        with contextlib.suppress(OSError):
            await item.wait_closed()


async def main(upstream: tuple[str, int], listen: tuple[str, int] = LISTEN) -> None:
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for number in (signal.SIGTERM, signal.SIGINT):
        loop.add_signal_handler(number, stop.set)
    server = await asyncio.start_server(functools.partial(handle, upstream), *listen)
    log(f"forwarding {listen} to {upstream}")
    await stop.wait()
    # asyncio.run() then cancels the open connections. Do not wait for the
    # server here: that waits until each client disconnects.
    server.close()


if __name__ == "__main__":
    asyncio.run(main((os.environ["UPSTREAM_HOST"], PORT)))
