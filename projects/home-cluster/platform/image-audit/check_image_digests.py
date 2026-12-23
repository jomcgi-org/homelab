"""Check a YAML stream of rendered factory manifests or kubectl get pods -A -o yaml."""
# invariant: PLAT-11

import re
import sys

import yaml

DIGEST = re.compile(r"@sha256:[0-9a-f]{64}$")

# The repository of the image that k3s deploys by tag for each add-on. Each
# add-on is a Deployment in kube-system.
K3S_ADDONS = {
    "coredns": "rancher/mirrored-coredns-coredns",
    "local-path-provisioner": "rancher/local-path-provisioner",
    "metrics-server": "rancher/mirrored-metrics-server",
}


def images(node):
    if isinstance(node, list):
        for item in node:
            yield from images(item)
    elif isinstance(node, dict):
        for key, value in node.items():
            if key in {
                "containers",
                "initContainers",
                "ephemeralContainers",
            } and isinstance(value, list):
                for container in value:
                    yield container.get("image", "")
                    # CloudNativePG adds this image to every instance Pod.
                    for variable in container.get("env") or []:
                        if variable["name"] == "OPERATOR_IMAGE_NAME":
                            yield variable["value"]
            elif key == "image" and isinstance(value, dict) and "reference" in value:
                yield value["reference"]
            elif key in {"image", "imageName", "workerImage"} and isinstance(
                value, str
            ):
                yield value
            else:
                yield from images(value)


def audited_spec(doc):
    """Return the spec without the image that k3s sets in an add-on's Pod."""
    spec = doc.get("spec", {})
    meta = doc.get("metadata", {})
    if doc.get("kind") != "Pod" or meta.get("namespace") != "kube-system":
        return spec
    for owner in meta.get("ownerReferences", []):
        # A ReplicaSet is named after its Deployment and one hash.
        repository = K3S_ADDONS.get(owner["name"].rpartition("-")[0])
        if owner["kind"] == "ReplicaSet" and repository:
            containers = [
                container
                for container in spec["containers"]
                if container["image"].rpartition(":")[0] != repository
            ]
            return {**spec, "containers": containers}
    return spec


def violations(doc):
    if doc.get("kind") in {"List", "PodList"}:
        for item in doc["items"]:
            # The API server leaves the kind out of the items of a PodList.
            yield from violations({"kind": "Pod", **item})
        return
    meta = doc.get("metadata", {})
    namespace = meta.get("namespace", "")
    name = meta.get("name", "")
    if doc.get("kind") == "ConfigMap" and "envoy-gateway.yaml" in doc.get("data", {}):
        config = yaml.safe_load(doc["data"]["envoy-gateway.yaml"])
        if config and config.get("kind") == "EnvoyGateway":
            provider = config.get("provider", {}).get("kubernetes", {})
            for role, container in (
                ("shutdownManager", provider.get("shutdownManager", {})),
                (
                    "rateLimitDeployment",
                    provider.get("rateLimitDeployment", {}).get("container", {}),
                ),
            ):
                image = container.get("image", "")
                if not DIGEST.search(image):
                    yield f"{namespace}/{name}: {role}: {image or 'missing image'}"
    spec = audited_spec(doc)
    if (
        doc.get("apiVersion") == "postgresql.cnpg.io/v1"
        and doc.get("kind") == "Cluster"
        and not spec.get("imageName")
    ):
        yield f"{namespace}/{name}: missing spec.imageName"
    if (
        doc.get("apiVersion") == "gateway.envoyproxy.io/v1alpha1"
        and doc.get("kind") == "EnvoyProxy"
        and spec.get("provider", {}).get("type") == "Kubernetes"
    ):
        provider = spec["provider"].get("kubernetes", {})
        workload = provider.get("envoyDaemonSet", provider.get("envoyDeployment", {}))
        if not workload.get("container", {}).get("image"):
            yield f"{namespace}/{name}: EnvoyProxy container: missing image"
    for image in images(spec):
        if not DIGEST.search(image):
            yield f"{namespace}/{name}: {image}"


if __name__ == "__main__":
    failures = [
        msg for doc in yaml.safe_load_all(sys.stdin) if doc for msg in violations(doc)
    ]
    for failure in failures:
        print(failure)
    sys.exit(bool(failures))
