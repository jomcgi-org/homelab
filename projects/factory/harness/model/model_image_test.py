"""The model-verifier image runs its scripts with its own interpreter.

The tests unpack every image layer into a root filesystem and run the
scripts in a chroot of it, with the sidecar's read-only root and a tmpfs
/tmp. The host's Python is never on the path, so an image without python3
fails here (HOME-1384: the sidecar crash-looped on the Codex harness image).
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
import urllib.request
from pathlib import Path, PurePosixPath

import pytest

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


def _enter(root: Path, env: list[str], command: list[str]) -> list[str]:
    return [
        "unshare",
        "-Urm",
        "sh",
        "-c",
        _CHROOT,
        "sh",
        sys.executable,
        _ENTER,
        str(root),
        str(len(env)),
        *env,
        *command,
    ]


_SPEC = (
    "---- MODULE work_item_writer ----\nVARIABLE x\nInit == x = 0\n"
    "Next == x' = 1\nSafe == x = 0\n====\n"
)
_CFG = "INIT Init\nNEXT Next\nINVARIANT Safe\n"
_BROKEN = {"work_item_writer.tla": _SPEC, "work_item_writer.cfg": _CFG}
_CORRECT = {
    "pool_sweep.tla": "---- MODULE pool_sweep ----\nEXTENDS SubstratePool\n"
    "VARIABLE x\nInit == x = 0\nNext == x' = x\nSafe == x = 0\n====\n",
    "pool_sweep.cfg": _CFG,
    "SubstratePool.tla": "---- MODULE SubstratePool ----\n====\n",
}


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


def _config(layout: Path) -> dict:
    digest = _manifest(layout)["config"]["digest"]
    return json.loads(_blob(layout, digest).read_text())["config"]


def _env(layout: Path) -> list[str]:
    return _config(layout)["Env"]


@pytest.fixture(scope="module")
def rootfs(tmp_path_factory: pytest.TempPathFactory) -> Path:
    """Apply the layers in order, as a container runtime does."""
    layout = Path(os.environ["IMAGE_LAYOUT"])
    root = tmp_path_factory.mktemp("rootfs")
    for layer in _manifest(layout)["layers"]:
        with tarfile.open(_blob(layout, layer["digest"])) as archive:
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


def _chroot(root: Path, env: list[str], *command: str, **kwargs):
    return subprocess.run(
        _enter(root, env, list(command)),
        capture_output=True,
        text=True,
        timeout=300,
        **kwargs,
    )


def test_environment_keeps_the_root_read_only() -> None:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    env = dict(item.split("=", 1) for item in _env(layout))
    assert env["PYTHONDONTWRITEBYTECODE"] == "1"
    assert env["TMPDIR"] == "/tmp"


@pytest.mark.parametrize("script", ["model-server", "factory-model"])
def test_shebang_interpreter_is_in_the_image(rootfs: Path, script: str) -> None:
    env = _env(Path(os.environ["IMAGE_LAYOUT"]))
    shebang = (rootfs / "usr/local/bin" / script).read_text().splitlines()[0]
    assert shebang == "#!/usr/bin/env python3"
    assert _resolve(rootfs, "/usr/bin/env").is_file()
    interpreter = _which(rootfs, env, "python3")
    assert interpreter is not None, "the image PATH has no python3"
    assert interpreter.read_bytes()[:4] == b"\x7fELF"


def test_image_python_has_ctypes_and_libc(rootfs: Path) -> None:
    """factory-model calls the Landlock syscalls through glibc's syscall()."""
    env = _env(Path(os.environ["IMAGE_LAYOUT"]))
    probe = (
        "import ctypes, sys; libc = ctypes.CDLL(None, use_errno=True); "
        "libc.syscall; libc.prctl; print(sys.executable, sys.dont_write_bytecode)"
    )
    run = _chroot(rootfs, env, "python3", "-c", probe)
    assert run.returncode == 0, run.stderr
    assert run.stdout.split() == ["/usr/local/bin/python3", "True"]


def test_image_python_is_the_toolchain_python(rootfs: Path) -> None:
    """The image has no Python pin of its own."""
    env = _env(Path(os.environ["IMAGE_LAYOUT"]))
    run = _chroot(rootfs, env, "python3", "-c", "import sys; print(sys.version)")
    assert run.returncode == 0, run.stderr
    assert run.stdout.strip() == sys.version


def test_image_python_has_no_debug_symbols(rootfs: Path) -> None:
    """rules_python falls back to the archive with symbols without a warning."""
    interpreter = _which(rootfs, _env(Path(os.environ["IMAGE_LAYOUT"])), "python3")
    assert interpreter is not None
    assert b".debug_info" not in interpreter.read_bytes()


def test_factory_model_starts_in_the_image(rootfs: Path) -> None:
    env = _env(Path(os.environ["IMAGE_LAYOUT"]))
    run = _chroot(rootfs, env, "/usr/local/bin/factory-model", "--help")
    assert run.returncode == 0, run.stderr
    assert "check" in run.stdout


def _require_landlock() -> None:
    libc = ctypes.CDLL(None, use_errno=True)
    libc.syscall.restype = ctypes.c_long
    if libc.syscall(444, None, ctypes.c_size_t(0), ctypes.c_uint32(1)) < 4:
        pytest.skip("the verifier needs Landlock ABI 4, which this kernel lacks")


def _verify(port: int, mode: str, config: str, blobs: dict[str, str]) -> dict:
    """Send one request to the model server and return its receipt."""
    request = {
        "Head": "a" * 40,
        "Mode": mode,
        "Config": config,
        "Input": "",
        "Blobs": {
            name: base64.b64encode(text.encode()).decode()
            for name, text in blobs.items()
        },
    }
    reply = urllib.request.urlopen(
        urllib.request.Request(
            f"http://127.0.0.1:{port}/", data=json.dumps(request).encode()
        ),
        timeout=240,
    )
    return json.loads(reply.read())


def test_model_server_checks_a_spec_in_the_image(rootfs: Path) -> None:
    """The sidecar's command, end to end: HTTP request to checker receipt."""
    _require_landlock()
    env = _env(Path(os.environ["IMAGE_LAYOUT"]))
    server = subprocess.Popen(
        _enter(rootfs, env, ["/usr/local/bin/model-server", "0"]),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    try:
        line = server.stdout.readline()
        if not line:
            server.kill()
            pytest.fail("model-server exited: " + server.communicate(timeout=30)[1])
        receipt = _verify(int(line), "check", "work_item_writer.cfg", _BROKEN)
    finally:
        server.kill()
        _, stderr = server.communicate(timeout=30)
    assert receipt["head"] == "a" * 40, stderr
    assert receipt["status"] == "violation"
    assert receipt["invariant"] == "Safe"
    assert json.loads(base64.b64decode(receipt["trace"]))


def _check_deployment_pin(image: str, layout: Path) -> None:
    (manifest,) = json.loads((layout / "index.json").read_text())["manifests"]
    assert image == (
        "ghcr.io/jomcgi/homelab/projects/factory/harness/model@" + manifest["digest"]
    ), "deployment and canary verifier images differ"


def test_deployed_verifier_rejects_different_manifest(tmp_path: Path) -> None:
    """A stale canary image must block promotion even if its checker works."""
    digest = "sha256:" + "a" * 64
    (tmp_path / "index.json").write_text(
        json.dumps({"manifests": [{"digest": digest}]})
    )
    repository = "ghcr.io/jomcgi/homelab/projects/factory/harness/model@"
    _check_deployment_pin(repository + digest, tmp_path)
    with pytest.raises(
        AssertionError, match="deployment and canary verifier images differ"
    ):
        _check_deployment_pin(repository + "sha256:" + "b" * 64, tmp_path)


@pytest.mark.skipif("DEPLOY_VALUES" not in os.environ, reason="deployment target only")
def test_deployed_verifier(rootfs: Path) -> None:
    """The image that review-apply runs completes both checks of a correct spec."""
    import yaml

    layout = Path(os.environ["IMAGE_LAYOUT"])
    v2_review = yaml.safe_load(Path(os.environ["DEPLOY_VALUES"]).read_text())["v2"][
        "review"
    ]
    _check_deployment_pin(v2_review["modelVerifierImage"], layout)
    with subprocess.Popen(
        _enter(rootfs, _env(layout), ["/usr/local/bin/model-server", "0"]),
        stdout=subprocess.PIPE,
        text=True,
    ) as server:
        try:
            port = int(server.stdout.readline())
            for mode in ("check", "simulate"):
                assert _verify(port, mode, "pool_sweep.cfg", _CORRECT) == {
                    "head": "a" * 40,
                    "mode": mode,
                    "config": "pool_sweep.cfg",
                    "status": "complete",
                }
        finally:
            server.kill()
