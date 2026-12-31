"""Verify the Factory v2 replay evaluator seed: its tools, its judges and its oracle."""

from __future__ import annotations

import json
import os
import runpy
import shutil
import subprocess
import tarfile
from pathlib import Path

import pytest
import yaml

LAYOUT = Path(os.environ["IMAGE_LAYOUT"])
ORACLE = "var/lib/review-replay-oracle"
FIXTURES = "opt/factory-eval/live-fixtures"
GARAGE_POLICY = "projects/home-cluster/platform/garage/resources/network-policy.yaml"


def _blob(layout: Path, digest: str) -> Path:
    algo, hex_digest = digest.split(":", 1)
    return layout / "blobs" / algo / hex_digest


def _manifest(layout: Path) -> dict:
    (entry,) = json.loads((layout / "index.json").read_text())["manifests"]
    manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    if "manifests" in manifest:
        (entry,) = manifest["manifests"]
        manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    return manifest


def _layers(layout: Path) -> list[Path]:
    return [_blob(layout, layer["digest"]) for layer in _manifest(layout)["layers"]]


def _name(member: tarfile.TarInfo) -> str:
    return member.name.removeprefix("./").rstrip("/")


@pytest.fixture(scope="module")
def added() -> list[Path]:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    image = _layers(LAYOUT)
    assert [p.name for p in image[: len(base)]] == [p.name for p in base]
    return image[len(base) :]


@pytest.fixture(scope="module")
def members(added) -> dict[str, tarfile.TarInfo]:
    found = {}
    for layer in added:
        with tarfile.open(layer) as tar:
            found |= {_name(m): m for m in tar}
    return found


def test_layers_are_python_config_judge_oracle_and_turn_agent(added) -> None:
    assert len(added) == 5


def test_actor_directories_belong_to_the_user(members) -> None:
    for name in ("workspace", "work"):
        assert members[name].isdir()
        assert members[name].uid == members[name].gid == 65532


def test_python_is_on_the_path(members) -> None:
    link = members["usr/local/bin/python3"]
    assert link.issym() and link.linkname == "/opt/python/bin/python3"
    assert "opt/python/bin/python3" in members


def test_settings_turn_off_hooks_plugins_and_mcp_servers(added) -> None:
    with tarfile.open(added[1]) as layer:
        member = next(m for m in layer if _name(m).endswith("claude/settings.json"))
        settings = json.loads(layer.extractfile(member).read())
    assert settings["disableAllHooks"] is True
    assert settings["enableAllProjectMcpServers"] is False
    assert settings["enabledPlugins"] == {}
    assert settings["permissions"]["deny"] == ["ReportFindings"]


def test_commands_of_the_contract_are_in_the_image(members) -> None:
    contract = yaml.safe_load(Path(os.environ["CONTRACT"]).read_text())
    assert contract["evaluator"]["mode"] == "broker_replay"
    checks = contract["correctness_gate"]["checks"]
    commands = [c["cmd"] for c in checks] + [contract["benchmark_gate"]["cmd"]]
    for command in commands:
        member = members[command.split()[0].strip("/")]
        assert member.isreg() and member.mode & 0o111 and member.uid == 0, command


def test_oracle_belongs_to_root_and_is_read_only(members) -> None:
    for name in (".", "var", "var/lib", ORACLE):
        directory = members[name]
        assert directory.isdir() and directory.mode == 0o755
        assert directory.uid == directory.gid == 0
    bundles = [name for name in members if name.endswith("replay-cases.bundle")]
    assert bundles == [f"{ORACLE}/replay-cases.bundle"]
    assert members[bundles[0]].isreg()
    files = {
        name.removeprefix(ORACLE + "/"): m.mode & 0o7777
        for name, m in members.items()
        if name.startswith(ORACLE + "/") and name != f"{ORACLE}/holdout"
    }
    assert files == {
        "cases.json": 0o444,
        "replay-cases.bundle": 0o444,
        "rubrics.json": 0o444,
        "runner": 0o555,
        "score.py": 0o444,
    }
    for name, member in members.items():
        if name != f"{ORACLE}/holdout" and (name == "var" or name.startswith("var/")):
            assert member.uid == member.gid == 0 and not member.mode & 0o022, name


def test_private_input_directory_is_empty_and_owned_by_the_actor(members) -> None:
    path = f"{ORACLE}/holdout"
    directory = members[path]
    assert directory.isdir() and directory.mode == 0o700
    assert directory.uid == directory.gid == members["work"].uid == 65532
    assert not any(
        name.startswith(path + "/") or Path(name).name == "holdout.tar"
        for name in members
    )


def test_only_the_oracle_has_the_answers(added) -> None:
    """The candidate and the reviewer see /opt and /usr, but not /var."""
    found = set()
    for layer in added[1:]:
        with tarfile.open(layer) as tar:
            for member in tar:
                if not member.isreg() or member.size > 1 << 20:
                    continue
                raw = tar.extractfile(member).read()
                if b'"control_for"' in raw or b'"concept_groups"' in raw:
                    found.add(_name(member))
    assert found and all(name.startswith(ORACLE + "/") for name in found)


def test_judges_belong_to_root(members) -> None:
    for name, member in members.items():
        if name.startswith(("opt/", "usr/local/bin/")) and not member.issym():
            assert member.uid == 0 and not member.mode & 0o022, name


def test_live_fixtures_agree_with_the_oracle(added) -> None:
    with tarfile.open(added[2]) as layer:
        member = next(m for m in layer if _name(m).endswith("fixtures/manifest.json"))
        manifest = json.loads(layer.extractfile(member).read())
    with tarfile.open(added[3]) as layer:
        member = next(m for m in layer if _name(m) == f"{ORACLE}/cases.json")
        cases = json.loads(layer.extractfile(member).read())
    assert all(c["split"] != "holdout" for c in cases)
    scored = {c["head"]: c["base"] for c in cases if c["split"] == "scored"}
    assert {c["head"]: c["base"] for c in manifest["cases"]} == scored


def test_runner_exports_only_the_pinned_tree_of_each_case(added, tmp_path) -> None:
    with tarfile.open(added[3]) as layer:
        layer.extractall(tmp_path, filter="data")
    oracle = tmp_path / ORACLE
    runner = runpy.run_path(str(oracle / "runner"))
    scored = runner["scored_cases"](oracle)
    repository = tmp_path / "replay.git"
    heads = runner["unbundle"](oracle / "replay-cases.bundle", repository)
    assert heads == scored.keys()
    assert len(heads) == 14
    git = runner["git"]
    objects = git(repository, "cat-file", "--batch-all-objects", "--batch-check")
    assert {s.split()[0] for s in objects.splitlines() if " commit " in s} == heads

    with tarfile.open(added[2]) as layer:
        for member in layer:
            if _name(member).startswith(FIXTURES + "/") and member.isreg():
                layer.extract(member, tmp_path, filter="data")
    fixtures = runner["load_fixtures"](tmp_path / FIXTURES, scored)
    workspace = tmp_path / "workspace"
    hidden = ("projects/factory/reviewer/eval/", ".factory-review/")
    for head, fixture in fixtures.items():
        runner["stage"](workspace, fixture, repository)
        tree = git(repository, "ls-tree", "-rz", "--name-only", head)
        expected = {
            name for name in tree.split("\0") if name and not name.startswith(hidden)
        }
        files = {
            str(p.relative_to(workspace))
            for p in workspace.rglob("*")
            if p.is_symlink() or p.is_file()
        }
        assert files == expected | {".factory-review/pr.patch"}, head
        assert not (workspace / ".git").exists()
        if fixture["pr"] == 9056:
            assert GARAGE_POLICY not in {f["path"] for f in fixture["files"]}
            label = "factory.jomcgi.dev/garage-client"
            assert label in (workspace / GARAGE_POLICY).read_text()
            chart = workspace / "projects/scotland-connector/chart/templates"
            assert label not in (chart / "warnings-producer.yaml").read_text()
        shutil.rmtree(workspace)


def test_turn_agent_runs(added, tmp_path) -> None:
    with tarfile.open(added[-1]) as layer:
        layer.extractall(tmp_path, filter="data")
    out = subprocess.run(
        [str(tmp_path / "usr/local/bin/turn-agent"), "--help"],
        capture_output=True,
        text=True,
        check=True,
    )
    assert "-artifacts-url" in out.stdout + out.stderr
