"""Verify the Factory v2 Codex seed image layers, static config, and turn-agent binary."""

from __future__ import annotations

import json
import os
import subprocess
import tarfile
import tempfile
import tomllib
from pathlib import Path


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


def _added(index: int) -> Path:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    layout = Path(os.environ["IMAGE_LAYOUT"])
    return _blob(layout, _layers(layout)[len(base) + index])


def test_seed_keeps_codex_harness_base_and_adds_five_layers() -> None:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    image = _layers(Path(os.environ["IMAGE_LAYOUT"]))
    assert image[: len(base)] == base
    assert len(image) == len(base) + 5


def test_seed_config_layer_contains_static_toml_and_work_dirs() -> None:
    with tarfile.open(_added(3)) as layer:
        members = {m.name.removeprefix("./"): m for m in layer.getmembers()}
        assert "etc/factory-v2/codex/config.toml" in members
        assert "workspace" in members and members["workspace"].isdir()
        assert "work" in members and members["work"].isdir()
        raw = layer.extractfile(members["etc/factory-v2/codex/config.toml"]).read()
    cfg = tomllib.loads(raw.decode("utf-8"))
    assert cfg["model_catalog_json"] == "/etc/codex/models.json"
    assert cfg["disable_response_storage"] is True
    assert cfg["check_for_update_on_startup"] is False
    assert cfg["analytics"]["enabled"] is False


def test_turn_agent_layer_contains_runnable_static_binary() -> None:
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(_added(4)) as layer:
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
