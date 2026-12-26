"""sync-all.sh builds Gazelle again after a change of anything the binary comes from."""

import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

_SOURCES = [
    label.removeprefix("//").removeprefix(":").replace(":", "/")
    for label in Path(os.environ["GAZELLE_SOURCES"]).read_text().split()
]
_INPUTS = sorted(
    {
        ".bazelrc",
        ".bazelversion",
        "BUILD",
        "MODULE.bazel",
        "bazel/helm/gazelle/BUILD",
        "bazel/patches/a.patch",
        "bazel/remote.bazelrc",
        "bazel/sync/sync-all.sh",
        "bazel/tools/preset.bazelrc",
        "go.mod",
        "go.sum",
        "user.bazelrc",
        *_SOURCES,
    }
)
# What a CI runner keeps for its next run. Every other ignored file is written again.
_KEPT = {
    "MODULE.bazel.lock",
    "bazel/.gazelle-binary.stamp",
    "bazel/.homelab-gazelle",
    "bazel/generated.MODULE.bazel",
}
_TOOLS = ("bash", "cat", "chmod", "cp", "mkdir", "mv", "touch")
_STUBS = {
    "bin/python3": f'exec "{sys.executable}" "$@"\n',
    "bin/bazel": """\
echo "$*" >>"$BUILDS"
[[ ! -e build-fails ]]
mkdir -p bazel-bin/gazelle_binary_
printf '#!/usr/bin/env bash\\necho "$*" >>"$RUNS"\\n' >bazel-bin/gazelle_binary_/gazelle_binary
chmod 0755 bazel-bin/gazelle_binary_/gazelle_binary
touch MODULE.bazel.lock
""",
    "bazel/sync/bazel-sync": """\
touch bazel/generated.MODULE.bazel
case "$1" in
--check-go-stamp) [[ -e synced ]] ;;
--seed-go) touch bazel/generated.go_repo_config.WORKSPACE ;;
--post-gazelle) touch synced ;;
esac
""",
}


class Workspace:
    def __init__(self, tmp_path: Path) -> None:
        self.root = root = tmp_path / "workspace"
        self.logs = {name: tmp_path / name for name in ("BUILDS", "RUNS")}
        for rel in _INPUTS:
            self.write(rel, "first\n")
        for rel, body in _STUBS.items():
            self.write(rel, "#!/usr/bin/env bash\nset -eu\n" + body, 0o755)
        for tool in _TOOLS:
            (root / "bin" / tool).symlink_to(shutil.which(tool))
        sync_all = root / "bazel/sync/sync-all.sh"
        shutil.copyfile(os.environ["SYNC_ALL"], sync_all)
        sync_all.chmod(0o755)

    def write(self, rel: str, text: str, mode: int = 0o644) -> None:
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        path.chmod(mode)

    def change(self, rel: str) -> None:
        with (self.root / rel).open("a") as file:
            file.write("# changed\n")

    def sync(self) -> tuple[int, int]:
        """Runs the script and returns the builds and runs of Gazelle so far."""
        subprocess.run(
            ["bash", "bazel/sync/sync-all.sh"],
            cwd=self.root,
            env={
                "BUILD_WORKSPACE_DIRECTORY": str(self.root),
                # No other directory: it could hold an installed homelab-gazelle.
                "PATH": f"{self.root}/bin",
                **{name: str(path) for name, path in self.logs.items()},
            },
            check=True,
        )
        builds, runs = (
            len(path.read_text().splitlines()) if path.exists() else 0
            for path in self.logs.values()
        )
        return builds, runs

    def git(self, *args: str) -> list[str]:
        identity = ("-c", "user.name=test", "-c", "user.email=test@example.invalid")
        return subprocess.run(
            ["git", *identity, *args],
            cwd=self.root,
            check=True,
            stdout=subprocess.PIPE,
            text=True,
        ).stdout.splitlines()


@pytest.fixture
def workspace(tmp_path: Path) -> Workspace:
    return Workspace(tmp_path)


def test_the_query_finds_the_gazelle_extension() -> None:
    assert "bazel/helm/gazelle/generate.go" in _SOURCES


def test_an_unchanged_workspace_runs_nothing_again(workspace: Workspace) -> None:
    assert workspace.sync() == (1, 1)
    assert workspace.sync() == (1, 1)


def test_a_go_change_runs_the_kept_binary(workspace: Workspace) -> None:
    workspace.sync()
    (workspace.root / "synced").unlink()
    assert workspace.sync() == (1, 2)


@pytest.mark.parametrize("rel", _INPUTS)
def test_a_changed_input_builds_and_runs_the_binary_again(
    workspace: Workspace, rel: str
) -> None:
    workspace.sync()
    workspace.change(rel)
    assert workspace.sync() == (2, 2)


def test_a_failed_build_does_not_keep_the_previous_binary(
    workspace: Workspace,
) -> None:
    workspace.sync()
    workspace.change("go.mod")
    workspace.write("build-fails", "")
    with pytest.raises(subprocess.CalledProcessError):
        workspace.sync()
    (workspace.root / "build-fails").unlink()
    builds, runs = workspace.sync()
    assert (builds, runs) == (4, 2)  # The failed sync also tried `bazel run`.


def test_an_installed_gazelle_ignores_the_kept_binary(workspace: Workspace) -> None:
    workspace.sync()
    workspace.write(
        "bin/homelab-gazelle", '#!/usr/bin/env bash\necho >>"$RUNS"\n', 0o755
    )
    workspace.change("go.mod")
    assert workspace.sync() == (1, 1)
    (workspace.root / "synced").unlink()
    assert workspace.sync() == (1, 2)


def test_a_ci_runner_keeps_the_binary_and_the_bazel_inputs(
    workspace: Workspace,
) -> None:
    workflow = yaml.safe_load(Path(os.environ["WORKFLOW"]).read_text())
    (action,) = workflow["actions"]
    workspace.git("init", "--quiet")
    workspace.git("add", "--all")
    workspace.git("commit", "--quiet", "--message=first")
    workspace.sync()
    # The command that BuildBuddy runs before the workflow.
    keep = [arg for path in action["git_clean_exclude"] for arg in ("-e", path)]
    workspace.git("clean", "-x", "-d", "--force", *keep)
    assert set(workspace.git("ls-files", "--others")) == _KEPT
    assert workspace.sync() == (1, 2)


def test_a_new_source_file_builds_the_binary_again(workspace: Workspace) -> None:
    workspace.sync()
    workspace.write("bazel/helm/gazelle/new.go", "package gazelle\n")
    assert workspace.sync() == (2, 2)


def test_targeted_gazelle_dirs_and_skip_modes(workspace: Workspace) -> None:
    workspace.write(
        "bazel/sync/bazel-sync",
        """#!/usr/bin/env bash
set -eu
case "$1" in
--check-go-stamp) [[ -e synced ]] ;;
--seed-go)
    touch bazel/generated.go_repo_config.WORKSPACE
    if [[ -f gazelle_plan ]]; then
        cat gazelle_plan
    fi
    ;;
--post-gazelle) touch synced ;;
esac
""",
        0o755,
    )

    workspace.write("gazelle_plan", "dirs\nprojects/a\nprojects/b\n")
    assert workspace.sync() == (1, 1)
    runs = (workspace.root / "runs").read_text().splitlines()
    assert runs[-1].endswith("-lang=go,proto -r=false projects/a projects/b")

    (workspace.root / "synced").unlink()
    workspace.write("gazelle_plan", "skip\n")
    assert workspace.sync() == (1, 1)
    assert (workspace.root / "synced").is_file()
