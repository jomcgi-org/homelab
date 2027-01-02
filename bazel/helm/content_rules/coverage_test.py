"""Every application chart on the factory cluster opts in to the content rules.

The BUILD file lists the applications, and Bazel fails the build when one of
them has no content_rules_opt_in marker. This test fails when the factory
cluster's kustomization deploys an application that the list omits.
"""

import os

import pytest
import yaml

# Platform charts that run Agent Substrate WorkerPools in project default, not
# restricted `apps` applications.
NOT_APPLICATIONS = {"bosun", "factory", "live-app"}

# Applications whose chart comes from another repository, so no build here can
# render it.
REGISTRY_CHARTS = {"session-mesh"}


def applications(kustomization):
    out = set()
    for entry in kustomization.get("resources") or []:
        parts = entry.split("/")
        # ../<project>/deploy, with as many ../ as the kustomization's depth.
        if (
            len(parts) >= 3
            and parts[-1] == "deploy"
            and all(p == ".." for p in parts[:-2])
        ):
            out.add(parts[-2])
    return out - NOT_APPLICATIONS - REGISTRY_CHARTS


def test_applications_parses_deploy_entries():
    k = {
        "resources": [
            "./cilium",
            "../factory/deploy",
            "../site/deploy",
            "../site/chart",
        ]
    }
    assert applications(k) == {"site"}


def test_every_application_opts_in():
    path = os.environ["KUSTOMIZATION"]
    listed = set(os.environ["APPLICATIONS"].split())
    with open(path) as f:
        deployed = applications(yaml.safe_load(f))
    missing = deployed - listed
    assert not missing, (
        f"{sorted(missing)} deploy on the factory cluster without the content rules: "
        "set content_rules = True on its argocd_app and add it to APPLICATIONS in "
        "bazel/helm/content_rules/BUILD"
    )
    stale = listed - deployed
    assert not stale, f"{sorted(stale)} are listed but not deployed; remove them"


def test_restricted_application_namespaces_enforce():
    specs = {}
    for path in os.environ["APPLICATION_MANIFESTS"].split():
        with open(path) as f:
            specs[path] = yaml.safe_load(f)["spec"]
    assert_restricted_namespaces(specs)


def assert_restricted_namespaces(specs):
    # A data application can create the namespace before an apps project sync.
    # Check the labels of both, regardless of manifest order.
    required = set()
    created = set()
    for path, spec in specs.items():
        destination = spec["destination"]
        # Storyboard shares the factory platform namespace.
        if destination["namespace"] == "factory":
            continue
        policy = spec["syncPolicy"]
        prefix = "pod-security.kubernetes.io/"
        labels = policy.get("managedNamespaceMetadata", {}).get("labels", {})
        assert labels.get(prefix + "enforce") == "restricted", path
        assert labels.get(prefix + "enforce-version") == "latest", path
        if destination["namespace"] == "factory-landing":
            with open(os.environ["LANDING_NAMESPACE"]) as f:
                namespace = yaml.safe_load(f)
            assert namespace["kind"] == "Namespace"
            assert namespace["metadata"]["name"] == destination["namespace"]
            for suffix in ("enforce", "enforce-version"):
                key = prefix + suffix
                assert namespace["metadata"]["labels"].get(key) == labels[key], path
            continue
        target = (destination["server"], destination["namespace"])
        required.add(target)
        if "CreateNamespace=true" in policy.get("syncOptions", []):
            created.add(target)
    missing = required - created
    assert not missing, f"No namespace creator for {missing}"


def test_shared_namespace_needs_a_restricted_creator():
    def spec(create):
        return {
            "destination": {"server": "cluster", "namespace": "shared"},
            "syncPolicy": {
                "syncOptions": ["CreateNamespace=true"] if create else [],
                "managedNamespaceMetadata": {
                    "labels": {
                        "pod-security.kubernetes.io/enforce": "restricted",
                        "pod-security.kubernetes.io/enforce-version": "latest",
                    }
                },
            },
        }

    app, data = spec(False), spec(True)
    specs = {"app": app, "data": data}
    assert_restricted_namespaces(specs)
    with pytest.raises(AssertionError, match="No namespace creator"):
        assert_restricted_namespaces({"app": app})
    for key in ("server", "namespace"):
        creator = spec(True)
        creator["destination"][key] = "other"
        with pytest.raises(AssertionError, match="No namespace creator"):
            assert_restricted_namespaces({"app": app, "data": creator})
    for key in ("enforce", "enforce-version"):
        creator = spec(True)
        labels = creator["syncPolicy"]["managedNamespaceMetadata"]["labels"]
        del labels["pod-security.kubernetes.io/" + key]
        with pytest.raises(AssertionError, match="data"):
            assert_restricted_namespaces({"app": app, "data": creator})
