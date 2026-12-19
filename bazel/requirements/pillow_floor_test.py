# invariant: ROOT-6
import tomllib
from pathlib import Path

from packaging.requirements import Requirement
from packaging.version import Version

_FLOOR = Version("13.0.0")


def test_pillow_floor_and_locks():
    repo_root = Path(__file__).absolute().parents[2]
    manifest = repo_root / "pyproject.toml"
    dependencies = tomllib.loads(manifest.read_text())["project"]["dependencies"]
    pillow = next(r for r in map(Requirement, dependencies) if r.name == "pillow")
    assert any(
        spec.operator in (">=", ">", "~=", "==") and Version(spec.version) >= _FLOOR
        for spec in pillow.specifier
    )
    assert Version("12.99.99") not in pillow.specifier

    uv_lock = tomllib.loads((repo_root / "uv.lock").read_text())
    pillow_pkgs = [
        pkg for pkg in uv_lock.get("package", []) if pkg.get("name") == "pillow"
    ]
    assert pillow_pkgs, "pillow missing from uv.lock"
    for pkg in pillow_pkgs:
        pinned = Version(pkg["version"])
        assert pinned >= _FLOOR
        assert pinned in pillow.specifier
