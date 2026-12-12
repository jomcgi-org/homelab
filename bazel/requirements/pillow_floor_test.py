import tomllib
from pathlib import Path

from packaging.requirements import Requirement
from packaging.version import Version


def test_pillow_floor_and_locks():
    directory = Path(__file__).absolute().parent
    manifest = directory.parents[1] / "pyproject.toml"
    dependencies = tomllib.loads(manifest.read_text())["project"]["dependencies"]
    pillow = next(r for r in map(Requirement, dependencies) if r.name == "pillow")
    assert any(
        spec.operator in (">=", ">", "~=", "==")
        and Version(spec.version) >= Version("13.0.0")
        for spec in pillow.specifier
    )
    for lock in ("runtime.txt", "all.txt"):
        pin = next(
            line.split()[0]
            for line in (directory / lock).read_text().splitlines()
            if line.startswith("pillow==")
        )
        assert Version(pin.removeprefix("pillow==")) in pillow.specifier
