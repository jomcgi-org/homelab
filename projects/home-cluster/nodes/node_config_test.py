"""Check CLUS-1, CLUS-3 and the session memory limits on the first server."""

from pathlib import Path

import pytest
import yaml

HERE = Path(__file__).parent


def read_config(name):
    return yaml.safe_load((HERE / name).read_text())


def assert_encryption(config):
    assert config.get("secrets-encryption") is True


def assert_registry_policy(config):
    mirrors = config.get("mirrors", {})
    assert "ghcr.io" not in mirrors
    assert "*" not in mirrors
    assert not config.get("configs")


def test_node_configuration():
    assert_encryption(read_config("k3s-config.yaml"))
    assert_registry_policy(read_config("registries.yaml"))


def test_session_slice_limits_memory_and_swap():
    lines = [
        line.strip()
        for line in (HERE / "factory-session-memory.conf").read_text().splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    assert lines == ["[Slice]", "MemoryMax=36G", "MemorySwapMax=8G"]


def test_missing_encryption_is_rejected():
    config = read_config("k3s-config.yaml")
    config.pop("secrets-encryption", None)
    with pytest.raises(AssertionError):
        assert_encryption(config)


def test_ghcr_mirror_is_rejected():
    config = read_config("registries.yaml")
    config.setdefault("mirrors", {})["ghcr.io"] = {}
    with pytest.raises(AssertionError):
        assert_registry_policy(config)


@pytest.mark.parametrize(
    ("source", "destination"),
    [("k3s-config.yaml", "config.yaml"), ("registries.yaml", "registries.yaml")],
)
def test_installer_copies_configuration(source, destination):
    commands = (HERE / "install-node.sh").read_text().splitlines()
    paths = f'"${{HERE}}/{source}" /etc/rancher/k3s/{destination}'
    assert any(
        line.strip().startswith("install ") and line.rstrip().endswith(" " + paths)
        for line in commands
    )
