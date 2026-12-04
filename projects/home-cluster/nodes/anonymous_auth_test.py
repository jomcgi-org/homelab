"""Reject explicit anonymous-auth opt-ins while CLUS-2 is unproven."""

from pathlib import Path

import pytest
import yaml


@pytest.fixture(params=["kube-apiserver-arg", "kubelet-arg"])
def arguments(request):
    config = yaml.safe_load(Path(__file__).with_name("k3s-config.yaml").read_text())
    return config[request.param]


def assert_no_anonymous_opt_in(arguments):
    for argument in arguments:
        flag, _, value = argument.lstrip("-").partition("=")
        if flag == "anonymous-auth":
            assert value.lower() in {"false", "f", "0"}, argument


def test_no_explicit_anonymous_opt_in(arguments):
    assert_no_anonymous_opt_in(arguments)


def test_enabling_anonymous_auth_is_rejected(arguments):
    with pytest.raises(AssertionError, match="anonymous-auth=true"):
        assert_no_anonymous_opt_in([*arguments, "anonymous-auth=true"])
