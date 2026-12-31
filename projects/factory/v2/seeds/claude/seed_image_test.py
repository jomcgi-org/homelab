"""Verify the Factory v2 Claude seed image layers, static settings, and turn-agent binary."""

from __future__ import annotations

import json
import os
import subprocess
import tarfile
import tempfile
from pathlib import Path

from seed_checks import verify_offline_checks


def _blob(layout: Path, digest: str) -> Path:
    algo, hex_digest = digest.split(":", 1)
    return layout / "blobs" / algo / hex_digest


def _manifest(layout: Path) -> dict:
    index = json.loads((layout / "index.json").read_text())
    (entry,) = index["manifests"]
    manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    if "manifests" in manifest:
        (entry,) = manifest["manifests"]
        manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    return manifest


def _layers(layout: Path) -> list[str]:
    return [layer["digest"] for layer in _manifest(layout)["layers"]]


def _added() -> list[Path]:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    layout = Path(os.environ["IMAGE_LAYOUT"])
    return [_blob(layout, digest) for digest in _layers(layout)[len(base) :]]


def _names(layer: Path) -> set[str]:
    with tarfile.open(layer) as tar:
        return {m.name.removeprefix("./") for m in tar.getmembers()}


def test_seed_keeps_claude_harness_base_and_adds_its_layers() -> None:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    image = _layers(Path(os.environ["IMAGE_LAYOUT"]))
    assert image[: len(base)] == base
    # python, go, the goproxy layers, checks, prettier, seed_config, turn-agent.
    goproxy = os.environ["GOPROXY_LAYERS"].split()
    assert len(image) == len(base) + 6 + len(goproxy)


def test_toolchain_layers_provide_python_go_and_goproxy() -> None:
    python_names = _names(_added()[0])
    assert "opt/python/bin/python3" in python_names
    with tarfile.open(_added()[1]) as go_layer:
        go_names = {m.name.removeprefix("./") for m in go_layer.getmembers()}
        assert {"usr/local/go/bin/go", "usr/local/go/bin/gofmt"} <= go_names
        version_member = next(
            m
            for m in go_layer.getmembers()
            if m.name.removeprefix("./") == "usr/local/go/VERSION"
        )
        version = go_layer.extractfile(version_member).read().decode("utf-8")
        assert version.startswith("go1.")
    proxy_names = set()
    goproxy = os.environ["GOPROXY_LAYERS"].split()
    for blob, layer in zip(_added()[2:-4], goproxy, strict=True):
        assert _names(blob) == _names(Path(layer)), layer
        proxy_names |= _names(blob)
    assert any(
        n.startswith("opt/go-proxy/") and n.endswith(".zip") for n in proxy_names
    )
    assert not any(n.endswith(".lock") for n in proxy_names)


def test_seed_runs_offline_checks(tmp_path: Path) -> None:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    digest = _manifest(layout)["config"]["digest"]
    config = json.loads(_blob(layout, digest).read_text())
    env = dict(entry.split("=", 1) for entry in config["config"]["Env"])
    assert env["GOPROXY"] == "file:///opt/go-proxy"
    layers = _added()
    verify_offline_checks(tmp_path, env, layers[0], layers[-4:-2])


def test_seed_config_layer_contains_static_settings_work_dirs_and_path_symlinks() -> (
    None
):
    with tarfile.open(_added()[-2]) as layer:
        members = {m.name.removeprefix("./"): m for m in layer.getmembers()}
        assert "etc/factory-v2/claude/settings.json" in members
        assert "workspace" in members and members["workspace"].isdir()
        assert members["workspace"].uid == 65532 and members["workspace"].gid == 65532
        assert "work" in members and members["work"].isdir()
        assert members["work"].uid == 65532 and members["work"].gid == 65532
        expected_links = {
            "usr/local/bin/go": "/usr/local/go/bin/go",
            "usr/local/bin/gofmt": "/usr/local/go/bin/gofmt",
            "usr/local/bin/python": "/opt/python/bin/python3",
            "usr/local/bin/python3": "/opt/python/bin/python3",
        }
        for path, target in expected_links.items():
            assert path in members, path
            assert members[path].issym(), path
            assert members[path].linkname == target, path
        raw = layer.extractfile(members["etc/factory-v2/claude/settings.json"]).read()
    settings = json.loads(raw.decode("utf-8"))
    assert settings["autoUpdates"] is False
    assert settings["disableAllHooks"] is True
    assert settings["enableAllProjectMcpServers"] is False
    assert settings["enabledPlugins"] == {}
    assert settings["extraKnownMarketplaces"] == {}
    # The tool takes the findings that a reviewer must give as text.
    assert settings["permissions"]["deny"] == ["ReportFindings"]
    assert settings["env"]["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] == "1"
    assert settings["env"]["DISABLE_TELEMETRY"] == "1"


def test_turn_agent_layer_contains_runnable_static_binary() -> None:
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(_added()[-1]) as layer:
        member = next(
            m
            for m in layer.getmembers()
            if m.name.removeprefix("./") == "usr/local/bin/turn-agent"
        )
        assert member.isfile() and (member.mode & 0o111)
        layer.extract(member, tmp, filter="data")
        binary = Path(tmp) / "usr/local/bin/turn-agent"
        binary.chmod(0o755)
        out = subprocess.run(
            [str(binary), "--help"],
            capture_output=True,
            text=True,
            check=True,
        )
        combined = out.stdout + out.stderr
        assert "-mode" in combined
        assert "-artifacts-url" in combined
