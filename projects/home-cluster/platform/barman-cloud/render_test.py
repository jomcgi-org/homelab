import base64
import os
from pathlib import Path
import re
import subprocess

import yaml

RESOURCES = Path(__file__).parent / "resources"


def test_release_manifest():
    assert (RESOURCES / "upstream/barman-install.yaml").read_bytes() == Path(
        os.environ["RELEASE_MANIFEST"]
    ).read_bytes()


def render():
    rendered = subprocess.check_output(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", RESOURCES]
    )
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(rendered)
    }


def test_plugin_survives_the_loss_of_a_node():
    spec = render()["Deployment", "barman-cloud"]["spec"]
    pod = spec["template"]["spec"]
    assert spec["replicas"] == 2
    (term,) = pod["affinity"]["podAntiAffinity"][
        "requiredDuringSchedulingIgnoredDuringExecution"
    ]
    assert term == {
        "labelSelector": {"matchLabels": spec["selector"]["matchLabels"]},
        "topologyKey": "kubernetes.io/hostname",
    }
    assert pod["priorityClassName"] == "factory-platform"
    for container in pod["containers"]:
        assert {"cpu", "memory"} <= set(container["resources"]["requests"])
        assert "memory" in container["resources"]["limits"]


def test_render():
    objects = render()
    pod = objects["Deployment", "barman-cloud"]["spec"]["template"]["spec"]
    containers = pod.get("initContainers", []) + pod["containers"]
    images = [c["image"] for c in containers]
    plugin = next(c for c in containers if c["name"] == "barman-cloud")
    sidecar = next(env for env in plugin["env"] if env["name"] == "SIDECAR_IMAGE")
    ref = sidecar["valueFrom"]["secretKeyRef"]
    images.append(
        base64.b64decode(objects["Secret", ref["name"]]["data"][ref["key"]]).decode()
    )
    for image in images:
        assert re.fullmatch(r".+@sha256:[0-9a-f]{64}", image), image
    crd = objects["CustomResourceDefinition", "objectstores.barmancloud.cnpg.io"]
    options = crd["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
    assert {"Prune=false", "Delete=false"} <= set(options.split(","))
    for (kind, name), obj in objects.items():
        if kind in {"Role", "ClusterRole"}:
            for rule in obj["rules"]:
                if {"", "*"} & set(rule.get("apiGroups", [])):
                    assert not {"secrets", "*"} & set(rule["resources"]), name
                if kind == "ClusterRole" and {"rbac.authorization.k8s.io", "*"} & set(
                    rule.get("apiGroups", [])
                ):
                    if {"roles", "rolebindings", "*"} & set(rule["resources"]):
                        assert set(rule["verbs"]) <= {"get", "list", "watch"}, name
