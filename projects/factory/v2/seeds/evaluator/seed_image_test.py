"""Verify the Factory v2 evaluator seed: its user, its tools and its judges."""

from __future__ import annotations

import json
import os
import subprocess
import tarfile
from pathlib import Path

import pytest
import yaml

LAYOUT = Path(os.environ["IMAGE_LAYOUT"])


def _blob(digest: str) -> Path:
    algo, hex_digest = digest.split(":", 1)
    return LAYOUT / "blobs" / algo / hex_digest


def _manifest() -> dict:
    (entry,) = json.loads((LAYOUT / "index.json").read_text())["manifests"]
    return json.loads(_blob(entry["digest"]).read_text())


def _layers() -> list[Path]:
    return [_blob(layer["digest"]) for layer in _manifest()["layers"]]


@pytest.fixture(scope="module")
def members() -> dict[str, tarfile.TarInfo]:
    found = {}
    for layer in _layers():
        with tarfile.open(layer) as tar:
            found |= {m.name.removeprefix("./").rstrip("/"): m for m in tar}
    return found


def _resolve(members: dict[str, tarfile.TarInfo], path: str) -> tarfile.TarInfo:
    """The file of an absolute path, through the links of merged /usr."""
    for _ in range(20):
        parts = path.strip("/").split("/")
        for i in range(1, len(parts) + 1):
            member = members.get("/".join(parts[:i]))
            if member is not None and member.issym():
                base = "/".join(parts[: i - 1])
                path = os.path.normpath(
                    os.path.join("/", base, member.linkname, *parts[i:])
                )
                break
        else:
            return members[path.strip("/")]
    raise AssertionError(f"too many links: {path}")


def test_runs_without_root() -> None:
    config = json.loads(_blob(_manifest()["config"]["digest"]).read_text())["config"]
    assert config["User"].split(":")[0] == "65532"
    path = next(e for e in config["Env"] if e.startswith("PATH="))
    assert "/usr/local/bin" in path


def test_actor_directories_belong_to_the_user(members) -> None:
    for name in ("workspace", "work"):
        assert members[name].isdir()
        assert members[name].uid == 65532


@pytest.mark.parametrize(
    "tool",
    [
        "/bin/sh",
        "/usr/bin/bash",
        "/usr/bin/cp",
        "/usr/bin/gcc",
        "/usr/bin/git",
        "/usr/bin/python3",
        "/usr/bin/sha256sum",
        "/usr/bin/tar",
        "/usr/bin/valgrind",
        "/usr/libexec/valgrind/cachegrind-amd64-linux",
        "/usr/local/bin/everystate",
        "/usr/local/bin/factory-model",
        "/usr/local/bin/turn-agent",
        "/opt/discord-render-oracle/gate",
        "/opt/envoy-oracle/envoy",
        "/opt/envoy-oracle/envoy_test",
        "/opt/envoy-oracle/loopback_test",
        "/opt/envoy-oracle/rust/bin/rustc",
    ],
)
def test_tool_is_executable(members, tool: str) -> None:
    member = _resolve(members, tool)
    assert member.isreg() or member.islnk()
    assert member.mode & 0o111


@pytest.mark.parametrize("path", os.environ["CONTRACTS"].split())
def test_commands_of_the_contract_are_in_the_image(members, path: str) -> None:
    contract = yaml.safe_load(Path(path).read_text())
    checks = contract["correctness_gate"]["checks"]
    commands = [c["cmd"] for c in checks] + [contract["benchmark_gate"]["cmd"]]
    for command in commands:
        member = _resolve(members, command.split()[0])
        assert member.isreg() and member.mode & 0o111, command


def test_judges_belong_to_root(members) -> None:
    for name, member in members.items():
        if name.startswith(("opt/", "usr/local/bin/")) and not member.issym():
            assert member.uid == 0 and not member.mode & 0o022, name


def test_turn_agent_runs(tmp_path) -> None:
    with tarfile.open(_layers()[-1]) as layer:
        layer.extractall(tmp_path, filter="data")
    out = subprocess.run(
        [str(tmp_path / "usr/local/bin/turn-agent"), "--help"],
        capture_output=True,
        text=True,
        check=True,
    )
    assert "-artifacts-url" in out.stdout + out.stderr
