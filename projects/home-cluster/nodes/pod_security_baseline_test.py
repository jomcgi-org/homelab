"""Prove CLUS-7 against the admission policy selected by k3s."""

from pathlib import Path

import pytest
import yaml

HERE = Path(__file__).parent


def assert_baseline(k3s, admission):
    args = k3s["kube-apiserver-arg"]
    paths = [
        a.split("=", 1)[1]
        for a in args
        if a.startswith("admission-control-config-file=")
    ]
    assert paths == ["/etc/rancher/k3s/pod-security.yaml"]
    for arg in args:
        key, _, value = arg.partition("=")
        if key == "disable-admission-plugins":
            assert "PodSecurity" not in value.split(","), "PodSecurity disabled"

    (policy,) = [
        p["configuration"] for p in admission["plugins"] if p["name"] == "PodSecurity"
    ]
    assert policy["defaults"]["enforce"] == "baseline"
    for key in ("usernames", "runtimeClasses"):
        assert not policy.get("exemptions", {}).get(key)


@pytest.fixture
def configs():
    return tuple(
        yaml.safe_load((HERE / name).read_text())
        for name in ("k3s-config.yaml", "pod-security.yaml")
    )


def test_unlabelled_namespace_requires_baseline(configs):
    assert_baseline(*configs)


def test_disabling_plugin_breaks_baseline(configs):
    k3s, admission = configs
    k3s["kube-apiserver-arg"].append("disable-admission-plugins=PodSecurity")
    with pytest.raises(AssertionError, match="PodSecurity disabled"):
        assert_baseline(k3s, admission)
