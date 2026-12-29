import json
from pathlib import Path

import prune_external
import pytest

# Directory names of the real output base, with Bazel 9.4.0.
ACTIVE = [
    "bazel_tools",
    "platforms",
    "rules_go+",
    "protobuf+",
    "platforms+host_platform+host_platform",
    "gazelle++go_deps+org_golang_google_grpc",
    "rules_python++pip+pip_313_click_py3_none_any_8bb5376d",
    "aspect_rules_js++npm+npm__at_types_d3-array__3.2.2",
    "aspect_rules_js++npm+npm__at_types_d3-array__3.2.2__links",
    "+http_archive+factory_patchelf",
    "+postgres+postgres_test",
    "+tla+tla2tools",
]
DEAD = [
    "+http_file+timestral_config",
    "aspect_rules_js++npm+npm__at_tanstack_query-core__5.108.7",
    "rules_python++pip+pip_313_click_py3_none_any_0ld0ld00",
]
BUILT_IN = ["_main", "bazel_tools", "platforms", "local_config_cc", ".tmp+dir"]


@pytest.fixture
def output_base(tmp_path):
    external = tmp_path / "external"
    for name in {*ACTIVE, *DEAD, *BUILT_IN}:
        (external / name / "pkg").mkdir(parents=True)
        (external / name / "pkg/BUILD").write_text("x" * 5000)
        (external / f"@{name}.marker").write_text("hash\n")
    return tmp_path


def listing(tmp_path, names):
    """Write what `bazel mod show_repo` prints for these repositories."""
    path = tmp_path / "repos.jsonl"
    path.write_text(
        "".join(
            json.dumps({"canonicalName": name, "repoRuleName": "r", "attribute": []})
            + "\n"
            for name in names
        )
    )
    return path


def entries(output_base):
    return {path.name for path in (output_base / "external").iterdir()}


def run(output_base, repos):
    return prune_external.main(["prune_external.py", str(output_base), str(repos)])


def test_prune_deletes_dead_repos_and_markers_only(output_base, tmp_path, capsys):
    # The module graph also has repositories that no build has fetched.
    repos = listing(tmp_path, [*ACTIVE, "rules_go++go_sdk+never_fetched"])
    assert run(output_base, repos) == 0
    kept = {*ACTIVE, *BUILT_IN}
    assert entries(output_base) == kept | {f"@{name}.marker" for name in kept}

    out = capsys.readouterr().out
    assert "pruned 3 dead external repos" in out
    assert int(out.split("reclaimed ")[1].split()[0]) >= 3 * 5000

    assert run(output_base, repos) == 0
    assert "pruned 0 dead external repos, reclaimed 0 bytes" in capsys.readouterr().out


@pytest.mark.parametrize(
    "content",
    [
        "",
        "not json\n",
        "[]\n",
        '{"repoRuleName": "r"}\n',
        '{"canonicalName": ""}\n',
        "".join(json.dumps({"canonicalName": n}) + "\n" for n in ACTIVE[:9]),
        # A list that ends in the middle of a line.
        "".join(json.dumps({"canonicalName": n}) + "\n" for n in ACTIVE) + '{"cano',
        # A complete list of other repositories.
        "".join(json.dumps({"canonicalName": f"m{n}+"}) + "\n" for n in range(20)),
    ],
)
def test_prune_deletes_nothing_on_a_bad_list(output_base, tmp_path, capsys, content):
    before = entries(output_base)
    repos = tmp_path / "repos.jsonl"
    repos.write_text(content)
    assert run(output_base, repos) == 0
    assert entries(output_base) == before
    assert "WARNING: external prune skipped" in capsys.readouterr().err


def test_prune_survives_missing_paths(output_base, tmp_path, capsys):
    before = entries(output_base)
    assert run(output_base, tmp_path / "missing") == 0
    assert run(tmp_path / "missing", listing(tmp_path, ACTIVE)) == 0
    assert entries(output_base) == before
    assert capsys.readouterr().err.count("WARNING: external prune skipped") == 2


def test_prune_removes_a_symlink_and_keeps_its_target(output_base, tmp_path):
    target = tmp_path / "elsewhere"
    target.mkdir()
    (target / "file").write_text("keep")
    (output_base / "external/+local+dead").symlink_to(target)
    (output_base / "external/+local+dangling").symlink_to(tmp_path / "gone")
    assert run(output_base, listing(tmp_path, ACTIVE)) == 0
    assert (target / "file").read_text() == "keep"
    assert not {"+local+dead", "+local+dangling"} & entries(output_base)


def test_prune_unlinks_dead_vendored_repos_only(output_base, tmp_path, capsys):
    """With --vendor_dir, external/<repo> is a link through .vendor to the
    read-only bazel-deps image, and its marker is in the image."""
    external, vendor = output_base / "external", tmp_path / ".vendor"
    vendor.mkdir()
    # The link of a vendored repository can point at nothing in a newer image.
    for name in ("+live+repo", "+live+gone", "+dead+repo", "+dead+gone"):
        if name.endswith("repo"):
            (tmp_path / "bazel-deps" / name).mkdir(parents=True)
            (tmp_path / "bazel-deps" / name / "BUILD").write_text("keep")
        (vendor / name).symlink_to(tmp_path / "bazel-deps" / name)
        (external / name).symlink_to(vendor / name)

    live = {"+live+repo", "+live+gone"}
    assert run(output_base, listing(tmp_path, [*ACTIVE, *live])) == 0
    captured = capsys.readouterr()
    assert captured.err == ""
    assert f"pruned {len(DEAD) + 2} dead external repos" in captured.out
    assert {name for name in entries(output_base) if "live" in name} == live
    assert not {"+dead+repo", "+dead+gone"} & entries(output_base)
    for name in ("+live+repo", "+dead+repo"):
        assert (tmp_path / "bazel-deps" / name / "BUILD").read_text() == "keep"


def test_a_failed_deletion_leaves_no_marker(output_base, tmp_path, monkeypatch, capsys):
    """Bazel would trust a marker beside a partly deleted directory."""

    def fail(path: Path):
        raise PermissionError(f"cannot delete {path}")

    monkeypatch.setattr(prune_external.shutil, "rmtree", fail)
    assert run(output_base, listing(tmp_path, ACTIVE)) == 0
    left = entries(output_base)
    assert set(DEAD) <= left
    assert not {f"@{name}.marker" for name in DEAD} & left
    captured = capsys.readouterr()
    assert captured.err.count("WARNING: cannot prune") == 3
    assert "pruned 0 dead external repos" in captured.out
