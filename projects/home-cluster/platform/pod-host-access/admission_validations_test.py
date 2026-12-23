# invariant: PLAT-17
import re
from pathlib import Path

import pytest
import yaml

EXPECTED_EXCLUDED_NAMESPACES = {"kube-system"}
# Every other namespace, except the ones for sandbox workers, gets no host path.
EXPECTED_NAMESPACES_WITH_PATHS = {
    "ate-system",
    "home-assistant",
    "otel-collector",
    "t3",
    "t3-ate",
}


def assert_host_access_admission(docs):
    policies = [d for d in docs if d.get("kind") == "ValidatingAdmissionPolicy"]
    bindings = [d for d in docs if d.get("kind") == "ValidatingAdmissionPolicyBinding"]
    assert len(policies) == 1, "expected one ValidatingAdmissionPolicy"
    assert len(bindings) == 1, "expected one ValidatingAdmissionPolicyBinding"

    policy = policies[0]
    spec = policy["spec"]
    assert spec["matchConstraints"]["resourceRules"] == [
        {
            "apiGroups": [""],
            "apiVersions": ["v1"],
            "operations": ["CREATE", "UPDATE"],
            "resources": ["pods", "pods/ephemeralcontainers"],
        }
    ]

    privileged = " + ".join(
        f"{group}.filter(c, c.?securityContext.?privileged.orValue(false)).map(c, c.name)"
        for group in (
            "object.spec.containers",
            "object.spec.?initContainers.orValue([])",
            "object.spec.?ephemeralContainers.orValue([])",
        )
    )
    variables = {
        v["name"]: " ".join(v["expression"].split()) for v in spec["variables"]
    }
    assert (
        set(re.findall(r"'([^']+)': \[", variables.pop("namespacePaths")))
        == EXPECTED_NAMESPACES_WITH_PATHS
    )
    assert variables == {
        "worker": (
            "namespaceObject.metadata.?labels[?'factory.jomcgi.dev/substrate-workers']"
            ".orValue('') == 'true' && "
            "'ate.dev/worker-pool' in object.metadata.?labels.orValue({})"
        ),
        "allowedPaths": (
            "variables.worker ? ['/dev/net/tun', '/var/lib/ate'] "
            ": variables.namespacePaths[?request.namespace].orValue([])"
        ),
        "otherPaths": (
            "object.spec.?volumes.orValue([]) "
            ".filter(v, has(v.hostPath) && !(v.hostPath.path in variables.allowedPaths)) "
            ".map(v, v.hostPath.path)"
        ),
        "privileged": (
            f"({privileged}) "
            ".filter(name, request.namespace != 'home-assistant' || name != 'zigbee2mqtt')"
        ),
    }

    expected = {
        "!has(object.spec.hostNetwork) || !object.spec.hostNetwork",
        "!has(object.spec.hostPID) || !object.spec.hostPID",
        "!has(object.spec.hostIPC) || !object.spec.hostIPC",
        "size(variables.otherPaths) == 0",
        "size(variables.privileged) == 0",
    }
    actual = {" ".join(v["expression"].split()) for v in spec["validations"]}
    assert expected <= actual

    binding = bindings[0]["spec"]
    assert binding["policyName"] == policy["metadata"]["name"]
    assert set(binding["validationActions"]) == {"Audit", "Warn"}
    (selector,) = binding["matchResources"]["namespaceSelector"]["matchExpressions"]
    assert selector["key"] == "kubernetes.io/metadata.name"
    assert selector["operator"] == "NotIn"
    assert set(selector["values"]) == EXPECTED_EXCLUDED_NAMESPACES


@pytest.fixture
def admission_docs():
    path = Path(__file__).parent / "resources" / "policies.yaml"
    return [doc for doc in yaml.safe_load_all(path.read_text()) if doc]


def test_host_access_admission_policy_and_binding(admission_docs):
    assert_host_access_admission(admission_docs)


def test_weakened_host_pid_validation_fails(admission_docs):
    policy = next(d for d in admission_docs if d["kind"] == "ValidatingAdmissionPolicy")
    validation = next(
        v
        for v in policy["spec"]["validations"]
        if "object.spec.hostPID" in v["expression"]
    )
    validation["expression"] += " || true"
    with pytest.raises(AssertionError):
        assert_host_access_admission(admission_docs)


def test_host_path_for_an_application_namespace_fails(admission_docs):
    policy = next(d for d in admission_docs if d["kind"] == "ValidatingAdmissionPolicy")
    paths = next(
        v for v in policy["spec"]["variables"] if v["name"] == "namespacePaths"
    )
    paths["expression"] = paths["expression"].replace("{", "{'grimoire': ['/etc'],", 1)
    with pytest.raises(AssertionError):
        assert_host_access_admission(admission_docs)


def test_missing_binding_fails(admission_docs):
    policy_only = [
        d for d in admission_docs if d["kind"] != "ValidatingAdmissionPolicyBinding"
    ]
    with pytest.raises(AssertionError):
        assert_host_access_admission(policy_only)


@pytest.mark.parametrize("actions", [[], ["Audit"], ["Warn"]])
def test_missing_reporting_actions_fail(admission_docs, actions):
    binding = next(
        d for d in admission_docs if d["kind"] == "ValidatingAdmissionPolicyBinding"
    )
    binding["spec"]["validationActions"] = actions
    with pytest.raises(AssertionError):
        assert_host_access_admission(admission_docs)


def test_mismatched_binding_policy_name_fails(admission_docs):
    binding = next(
        d for d in admission_docs if d["kind"] == "ValidatingAdmissionPolicyBinding"
    )
    binding["spec"]["policyName"] = "other-policy"
    with pytest.raises(AssertionError):
        assert_host_access_admission(admission_docs)
