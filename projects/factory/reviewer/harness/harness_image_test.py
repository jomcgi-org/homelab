"""The reviewer harness: the Codex+mandoline image with python3 and the
read-only wrapper.

The python3 tests unpack every image layer into a root filesystem and run
commands in a chroot of it. The host's Python is never on the path, so an
image without a working python3 fails here (HOME-1384: the review agent
could not run factory-model on the musl Codex harness image).
"""

from __future__ import annotations

import base64
import ctypes
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path, PurePosixPath

import pytest

_WRAPPER = "usr/local/bin/mandoline"

# Bind the host's /dev and /proc, make the root read-only, then enter it.
# CI runners have no chroot(8), so the host Python that runs this test
# calls chroot(2) and execs the command with only the image's environment.
_CHROOT = """
set -eu
python=$1
enter=$2
root=$3
shift 3
mount --make-rprivate /
mount --bind "$root" "$root"
mkdir -p "$root/dev" "$root/proc" "$root/tmp"
mount --rbind /dev "$root/dev"
mount --rbind /proc "$root/proc"
mount -t tmpfs tmpfs "$root/tmp"
mount -o remount,bind,ro "$root"
exec "$python" -I -c "$enter" "$root" "$@"
"""

# argv: root, the count of environment entries, the entries, the command.
_ENTER = """
import os, sys
root, count = sys.argv[1], int(sys.argv[2])
env = dict(item.split("=", 1) for item in sys.argv[3 : 3 + count])
command = sys.argv[3 + count :]
os.chroot(root)
os.chdir("/")
# The host stdlib is out of reach now, so use no call that imports a module
# (os.execvpe imports warnings).
path = command[0]
if "/" not in path:
    for directory in env["PATH"].split(":"):
        if os.access(directory + "/" + path, os.X_OK):
            path = directory + "/" + path
            break
os.execve(path, command, env)
"""

_SPEC = (
    "---- MODULE work_item_writer ----\nVARIABLE x\nInit == x = 0\n"
    "Next == x' = 1\nSafe == x = 0\n====\n"
)
_CFG = "INIT Init\nNEXT Next\nINVARIANT Safe\n"


def _blob(layout: Path, digest: str) -> Path:
    algo, hex_digest = digest.split(":", 1)
    return layout / "blobs" / algo / hex_digest


def _manifest(layout: Path) -> dict:
    index = json.loads((layout / "index.json").read_text())
    (entry,) = index["manifests"]
    manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    if "manifests" in manifest:  # An image index: take its one platform.
        (entry,) = manifest["manifests"]
        manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    return manifest


def _layers(layout: Path) -> list[str]:
    return [layer["digest"] for layer in _manifest(layout)["layers"]]


def _env() -> list[str]:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    digest = _manifest(layout)["config"]["digest"]
    return json.loads(_blob(layout, digest).read_text())["config"]["Env"]


def test_image_adds_python_and_the_wrapper_to_the_codex_harness() -> None:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    image = _layers(Path(os.environ["IMAGE_LAYOUT"]))
    assert image[:-2] == base


def test_reviewer_wrapper_refuses_edits(tmp_path: Path) -> None:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    with (
        tempfile.TemporaryDirectory() as tmp,
        tarfile.open(_blob(layout, _layers(layout)[-1])) as layer,
    ):
        (member,) = [m for m in layer.getmembers() if not m.isdir()]
        assert member.name.removeprefix("./") == _WRAPPER
        assert member.isfile() and member.mode & 0o111
        layer.extract(member, tmp, filter="data")
        telemetry = tmp_path / "t.jsonl"
        done = subprocess.run(
            [str(Path(tmp) / _WRAPPER), "edit-file", "a.go"],
            capture_output=True,
            text=True,
            env={"MANDOLINE_TELEMETRY_PATH": str(telemetry)},
        )
    assert done.returncode == 2
    assert "read-only mode" in done.stderr
    record = json.loads(telemetry.read_text())
    assert record["actor_role"] == "reviewer"
    assert record["mode"] == "ro"
    assert record["error_class"] == "blocked"


@pytest.fixture(scope="module")
def rootfs(tmp_path_factory: pytest.TempPathFactory) -> Path:
    """Apply the layers in order, as a container runtime does."""
    layout = Path(os.environ["IMAGE_LAYOUT"])
    root = tmp_path_factory.mktemp("rootfs")
    for digest in _layers(layout):
        with tarfile.open(_blob(layout, digest)) as archive:
            members = []
            for member in archive.getmembers():
                path = PurePosixPath(member.name)
                if path.name.startswith(".wh."):
                    target = root / path.parent / path.name.removeprefix(".wh.")
                    if path.name == ".wh..wh..opq":
                        for child in (root / path.parent).glob("*"):
                            _remove(child)
                    else:
                        _remove(target)
                    continue
                _remove(root / path, keep_dirs=True)
                members.append(member)
            archive.extractall(root, members=members, filter="tar")
    return root


def _remove(path: Path, keep_dirs: bool = False) -> None:
    if path.is_symlink() or path.is_file():
        path.unlink()
    elif path.is_dir() and not keep_dirs:
        shutil.rmtree(path)


def _resolve(root: Path, path: str) -> Path:
    """Resolve an absolute in-image path, following links inside the root."""
    parts = list(PurePosixPath(path).parts[1:])
    current = PurePosixPath("/")
    hops = 0
    while parts:
        part = parts.pop(0)
        if part == "..":
            current = current.parent
            continue
        current = current / part
        host = root / str(current).lstrip("/")
        if host.is_symlink():
            hops += 1
            assert hops < 40, f"symlink loop at {path}"
            link = os.readlink(host)
            target = PurePosixPath(
                link if link.startswith("/") else current.parent / link
            )
            parts = list(target.parts[1:]) + parts
            current = PurePosixPath("/")
    return root / str(current).lstrip("/")


def _which(root: Path, env: list[str], name: str) -> Path | None:
    path = dict(item.split("=", 1) for item in env)["PATH"]
    for directory in path.split(":"):
        candidate = _resolve(root, f"{directory}/{name}")
        if candidate.is_file() and candidate.stat().st_mode & 0o111:
            return candidate
    return None


def _chroot(root: Path, *command: str, **kwargs):
    return subprocess.run(
        [
            "unshare",
            "-Urm",
            "sh",
            "-c",
            _CHROOT,
            "sh",
            sys.executable,
            _ENTER,
            str(root),
            str(len(_env())),
            *_env(),
            *command,
        ],
        capture_output=True,
        text=True,
        timeout=300,
        **kwargs,
    )


def test_shebang_interpreter_is_in_the_image(rootfs: Path) -> None:
    shebang = (rootfs / "usr/local/bin/factory-model").read_text().splitlines()[0]
    assert shebang == "#!/usr/bin/env python3"
    assert _resolve(rootfs, "/usr/bin/env").is_file()
    interpreter = _which(rootfs, _env(), "python3")
    assert interpreter is not None, "the image PATH has no python3"
    assert interpreter.read_bytes()[:4] == b"\x7fELF"


def test_image_python_has_ctypes_and_libc(rootfs: Path) -> None:
    """factory-model calls the Landlock syscalls through libc's syscall()."""
    probe = (
        "import ctypes, json, tempfile, http.server, subprocess, resource; "
        "libc = ctypes.CDLL(None, use_errno=True); libc.syscall; libc.prctl; "
        "print('ok')"
    )
    run = _chroot(rootfs, "python3", "-c", probe)
    assert run.returncode == 0, run.stderr
    assert run.stdout.split() == ["ok"]


def test_factory_model_starts_in_the_image(rootfs: Path) -> None:
    run = _chroot(rootfs, "/usr/local/bin/factory-model", "--help")
    assert run.returncode == 0, run.stderr
    assert "check" in run.stdout


def test_codex_loads_gpt_6_3_astra_from_system_config(rootfs: Path) -> None:
    """The pinned Codex binary loads /etc/codex/config.toml under --strict-config."""
    env = [*_env(), "CODEX_HOME=/tmp/codex", "HOME=/tmp/codex"]
    proc = subprocess.Popen(
        [
            "unshare",
            "-Urm",
            "sh",
            "-c",
            _CHROOT,
            "sh",
            sys.executable,
            _ENTER,
            str(rootfs),
            str(len(env)),
            *env,
            "sh",
            "-c",
            "mkdir -p /tmp/codex && exec /usr/local/bin/codex app-server --strict-config --stdio",
        ],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    assert (
        proc.stdin is not None and proc.stdout is not None and proc.stderr is not None
    )

    def send(msg: dict) -> None:
        proc.stdin.write(json.dumps(msg) + "\n")
        proc.stdin.flush()

    def recv_id(want: int) -> dict:
        for line in proc.stdout:
            if not line.strip():
                continue
            msg = json.loads(line)
            if msg.get("id") == want:
                return msg
        raise AssertionError(
            f"app-server closed before id={want}: {proc.stderr.read()}"
        )

    try:
        send(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {"clientInfo": {"name": "test", "version": "0.0.1"}},
            }
        )
        recv_id(1)
        send({"jsonrpc": "2.0", "method": "initialized", "params": {}})
        send({"jsonrpc": "2.0", "id": 2, "method": "model/list", "params": {}})
        model_resp = recv_id(2)
        slugs = [m.get("model") or m.get("id") for m in model_resp["result"]["data"]]
        assert "gpt-6.3-astra" in slugs, slugs
    finally:
        proc.stdin.close()
        proc.wait(timeout=30)
    assert proc.returncode == 0, proc.stderr.read()


def _require_landlock() -> None:
    libc = ctypes.CDLL(None, use_errno=True)
    libc.syscall.restype = ctypes.c_long
    if libc.syscall(444, None, ctypes.c_size_t(0), ctypes.c_uint32(1)) < 4:
        pytest.skip("factory-model needs Landlock ABI 4, which this kernel lacks")


def test_factory_model_checks_a_spec_in_the_image(rootfs: Path) -> None:
    """A failing spec gives a violation receipt from the image's python3."""
    _require_landlock()
    blobs = {
        "work_item_writer.tla": base64.b64encode(_SPEC.encode()).decode(),
        "work_item_writer.cfg": base64.b64encode(_CFG.encode()).decode(),
    }
    head = "a" * 40
    run = _chroot(
        rootfs,
        "/usr/local/bin/factory-model",
        head,
        "check",
        "--blob-input",
        input=json.dumps(blobs),
    )
    assert run.returncode == 12, run.stderr
    lines = run.stdout.splitlines()
    assert lines[0].startswith(f"<untrusted-pr-model-{head[:12]}-")
    receipt = json.loads(lines[1].removeprefix("> "))
    assert receipt["head"] == head
    assert receipt["status"] == "violation"
    assert receipt["invariant"] == "Safe"
    assert json.loads(base64.b64decode(receipt["trace"]))
