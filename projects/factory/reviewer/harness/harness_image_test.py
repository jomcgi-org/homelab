"""The reviewer harness: the Codex+mandoline image with the read-only wrapper."""

from __future__ import annotations

import json
import os
import subprocess
import tarfile
import tempfile
from pathlib import Path

_WRAPPER = "usr/local/bin/mandoline"


def _blob(layout: Path, digest: str) -> Path:
    algo, hex_digest = digest.split(":", 1)
    return layout / "blobs" / algo / hex_digest


def _layers(layout: Path) -> list[str]:
    index = json.loads((layout / "index.json").read_text())
    (entry,) = index["manifests"]
    manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    if "manifests" in manifest:
        (entry,) = manifest["manifests"]
        manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    return [layer["digest"] for layer in manifest["layers"]]


def test_image_adds_one_layer_to_the_codex_harness() -> None:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    image = _layers(Path(os.environ["IMAGE_LAYOUT"]))
    assert image[:-1] == base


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
