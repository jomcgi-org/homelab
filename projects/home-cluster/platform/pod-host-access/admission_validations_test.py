# invariant: PLAT-17
from pathlib import Path

import pytest
import yaml


def assert_host_access_validations(spec):
    privileged = (
        "!has(c.securityContext) || !has(c.securityContext.privileged) "
        "|| !c.securityContext.privileged"
    )
    containers = [f"object.spec.containers.all(c, {privileged})"]
    for field in ("initContainers", "ephemeralContainers"):
        group = f"object.spec.{field}"
        containers.append(f"(!has({group}) || {group}.all(c, {privileged}))")

    expected = {
        "!has(object.spec.hostNetwork) || !object.spec.hostNetwork",
        "!has(object.spec.hostPID) || !object.spec.hostPID",
        "!has(object.spec.volumes) || !object.spec.volumes.exists(v, has(v.hostPath))",
        " && ".join(containers),
    }
    actual = {" ".join(v["expression"].split()) for v in spec["validations"]}
    assert expected <= actual


@pytest.fixture
def policy_spec():
    path = Path(__file__).parent / "resources" / "policies.yaml"
    return next(
        doc["spec"]
        for doc in yaml.safe_load_all(path.read_text())
        if doc["kind"] == "ValidatingAdmissionPolicy"
    )


def test_host_access_validations(policy_spec):
    assert_host_access_validations(policy_spec)


def test_weakened_host_pid_validation(policy_spec):
    validation = next(
        v
        for v in policy_spec["validations"]
        if "object.spec.hostPID" in v["expression"]
    )
    validation["expression"] += " || true"
    with pytest.raises(AssertionError):
        assert_host_access_validations(policy_spec)
