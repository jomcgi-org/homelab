"""The private INTSEC audit Harness image: the pinned Claude harness plus mandoline."""

from __future__ import annotations

import gzip
import json
import os
import re
import subprocess
import tarfile
import tempfile
from pathlib import Path

_MANDOLINE = "usr/local/libexec/mandoline-bin"
# The files that depend only on a module version. The rest of Go's download cache
# (locks, partial files, the checksum database) depends on the download.
_MODULE_FILE = re.compile(r"opt/go-proxy/.+/@v/(list|v[^/]+\.(info|mod|zip|ziphash))")
# go.mod's require blocks, and one module of a block.
_REQUIRE = re.compile(r"^require \($(.*?)^\)$", re.M | re.S)
_MODULE = re.compile(r"^\t(\S+) (v\S+)", re.M)
_RUNNER = "usr/local/bin/factory-mandoline"
_WRAPPER = "usr/local/bin/mandoline"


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


def _proxy_layers() -> list[Path]:
    return [Path(p) for p in os.environ["GOPROXY_LAYERS"].split()]


def _added() -> list[Path]:
    """The blobs of the image's layers above the harness base."""
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    layout = Path(os.environ["IMAGE_LAYOUT"])
    return [_blob(layout, digest) for digest in _layers(layout)[len(base) :]]


def test_image_keeps_the_pinned_harness_and_adds_the_audit_layers() -> None:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    image = _layers(Path(os.environ["IMAGE_LAYOUT"]))
    assert image[: len(base)] == base
    # mandoline, factory-mandoline, Python, Go, the Go module proxy and the
    # wrapper.
    assert len(image) == len(base) + 5 + len(_proxy_layers())
    # Docker stops at 125 layers.
    assert len(image) <= 100


def _names(layer: Path) -> set[str]:
    with tarfile.open(layer) as tar:
        return {m.name.removeprefix("./") for m in tar.getmembers()}


def test_image_holds_python_go_and_the_module_proxy() -> None:
    python = _names(Path(os.environ["PYTHON_LAYER"]))
    assert "opt/python/bin/python3" in python
    go = Path(os.environ["GO_LAYER"])
    with tarfile.open(go) as tar:
        version = tar.extractfile("./usr/local/go/VERSION").read().decode()
    # The release go.mod names: toolchain.bzl fails the build otherwise.
    assert version.startswith("go1.")
    proxy = []
    for layer in _proxy_layers():
        with tarfile.open(layer) as tar:
            members = {m.name.removeprefix("./"): m for m in tar.getmembers()}
        # Each layer sets the owner, mode and time of its parent directories.
        for name, member in members.items():
            assert name == "opt" or os.path.dirname(name) in members, name
            assert member.mode == (0o755 if member.isdir() else 0o644), name
            assert (member.uid, member.gid, member.mtime) == (0, 0, 0), name
        proxy += [n for n, m in members.items() if not m.isdir()]
    assert [n for n in proxy if not _MODULE_FILE.fullmatch(n)] == []
    assert len(proxy) == len(set(proxy)), "a module file is in two layers"
    blocks = _REQUIRE.findall(Path(os.environ["GO_MOD"]).read_text())
    wanted = _MODULE.findall("".join(blocks))
    assert len(wanted) > 100
    for module, version in wanted:
        # The proxy writes a capital letter as "!" and the small letter.
        path = re.sub("[A-Z]", lambda m: "!" + m[0].lower(), module)
        assert f"opt/go-proxy/{path}/@v/{version}.zip" in proxy
    # The image carries these layers in this order.
    layers = [Path(os.environ[env]) for env in ["PYTHON_LAYER", "GO_LAYER"]]
    for blob, layer in zip(_added()[2:-1], layers + _proxy_layers(), strict=True):
        content = blob.read_bytes()
        if content[:2] == b"\x1f\x8b":
            content = gzip.decompress(content)
        assert content == layer.read_bytes(), layer.name


def test_image_runs_the_pinned_mandoline() -> None:
    last = _added()[0]
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(last) as layer:
        member = next(
            m for m in layer.getmembers() if m.name.removeprefix("./") == _MANDOLINE
        )
        assert member.isfile() and member.mode & 0o111
        layer.extract(member, tmp, filter="data")
        binary = Path(tmp) / _MANDOLINE
        binary.chmod(0o755)
        out = subprocess.run(
            [str(binary), "--version"], capture_output=True, text=True, check=True
        ).stdout
    assert re.match(r"mandoline 0\.27\.1 ", out), out


def test_image_runs_the_factory_mandoline_command() -> None:
    runner_layer = _added()[1]
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(runner_layer) as layer:
        member = next(
            m for m in layer.getmembers() if m.name.removeprefix("./") == _RUNNER
        )
        assert member.isfile() and member.mode & 0o111
        layer.extract(member, tmp, filter="data")
        out = subprocess.run(
            [str(Path(tmp) / _RUNNER), "--help"],
            capture_output=True,
            text=True,
            check=True,
        ).stderr
    assert "-commit string" in out
    assert "-base string" not in out
    assert "<audit|surface>" in out


def test_image_installs_the_read_only_wrapper(tmp_path: Path) -> None:
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(_added()[-1]) as layer:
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
    assert (record["actor_role"], record["mode"]) == ("intsec", "ro")
    assert record["error_class"] == "blocked"


def test_base_digest_is_pinned_in_module_bazel() -> None:
    module = Path(os.environ["MODULE_BAZEL"]).read_text()
    pull = re.search(r'oci\.pull\(\s*name = "claude_harness",(.*?)\n\)', module, re.S)
    assert pull, "MODULE.bazel has no claude_harness pull"
    image = re.search(r'image = "([^"]+)"', pull.group(1)).group(1)
    digest = re.search(r'digest = "([^"]+)"', pull.group(1)).group(1)
    assert image and digest.startswith("sha256:")
