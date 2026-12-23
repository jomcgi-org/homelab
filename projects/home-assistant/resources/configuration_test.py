"""Validate the Home Assistant YAML as mounted under /config."""

import re
import shutil
from collections import Counter
from pathlib import Path

import pytest
import yaml


class Include(str):
    pass


class Loader(yaml.SafeLoader):
    pass


Loader.add_constructor(
    "!include", lambda loader, node: Include(loader.construct_scalar(node))
)
HERE = Path(__file__).parent
ENTITY = re.compile(r"\b(?:script|input_[a-z_]+|timer)\.[a-z0-9_]+\b")
DAYS = ("mon", "tue", "wed", "thu", "fri", "sat", "sun")


def scalars(node, key=None):
    if isinstance(node, dict):
        for field, value in node.items():
            yield None, field
            yield from scalars(value, field)
    elif isinstance(node, list):
        for item in node:
            yield from scalars(item, key)
    elif isinstance(node, str):
        yield key, node


def validate(root):
    manifest = yaml.safe_load_all((root / "home-assistant.yaml").read_text())
    pod = next(doc for doc in manifest if doc["kind"] == "Deployment")["spec"][
        "template"
    ]["spec"]
    container = next(c for c in pod["containers"] if c["name"] == "home-assistant")
    generators = yaml.safe_load((root / "kustomization.yaml").read_text())[
        "configMapGenerator"
    ]
    mounted = {}
    for volume in pod["volumes"]:
        if "configMap" not in volume:
            continue
        generator = next(
            g for g in generators if g["name"] == volume["configMap"]["name"]
        )
        files = {}
        for entry in generator["files"]:
            key, sep, path = entry.partition("=")
            files[key if sep else Path(key).name] = path if sep else key
        for mount in container["volumeMounts"]:
            if mount["name"] == volume["name"] and mount["subPath"] in files:
                mounted[Path(mount["mountPath"])] = root / files[mount["subPath"]]

    documents = {}

    def read(path):
        assert path in mounted, f"{path} is not shipped at its configured mount"
        document = yaml.load(mounted[path].read_text(), Loader=Loader)
        assert isinstance(document, dict), path
        documents[path] = document
        for _, value in scalars(document):
            if isinstance(value, Include):
                read(path.parent / value)
        return document

    config = read(Path("/config/configuration.yaml"))
    for dashboard in config["lovelace"]["dashboards"].values():
        read(Path("/config") / dashboard["filename"])

    defined = set()
    ids = []
    for filename in config["homeassistant"]["packages"].values():
        package = documents[Path("/config") / filename]
        ids.extend(
            str(item["id"]) for item in package.get("automation", []) if "id" in item
        )
        for domain, entries in package.items():
            if domain in {"script", "timer"} or domain.startswith("input_"):
                defined.update(f"{domain}.{name}" for name in entries)
    duplicates = [name for name, count in Counter(ids).items() if count > 1]
    assert not duplicates, f"duplicate automation ids: {duplicates}"

    for path, document in documents.items():
        for key, value in scalars(document):
            if key in {"action", "service", "perform_action"}:
                if value in {
                    "script.turn_off",
                    "script.turn_on",
                    "script.toggle",
                    "script.reload",
                }:
                    continue
                if not value.startswith("script."):
                    continue
            # The wake template selects its helper suffix by weekday.
            for day in DAYS if "' ~ day" in value else ("",):
                resolved = value.replace("' ~ day", day + "'")
                for entity in ENTITY.findall(resolved):
                    assert entity in defined, f"{path}: undefined {entity}"


def test_configuration():
    validate(HERE)


def test_oidc_trusts_internal_edge_ca():
    config = yaml.load((HERE / "configuration.yaml").read_text(), Loader=Loader)
    oidc = config["auth_oidc"]
    assert oidc["discovery_url"] == (
        "https://factory-auth.jomcgi.dev/application/o/factory-home-assistant/.well-known/openid-configuration"
    )
    assert oidc["network"] == {"tls_ca_path": "/run/factory-auth-ca/ca.crt"}

    docs = [
        doc
        for doc in yaml.safe_load_all((HERE / "home-assistant.yaml").read_text())
        if doc
    ]
    pod = next(doc for doc in docs if doc["kind"] == "Deployment")["spec"]["template"][
        "spec"
    ]
    (volume,) = [v for v in pod["volumes"] if v["name"] == "factory-auth-ca"]
    assert volume == {
        "name": "factory-auth-ca",
        "projected": {
            "sources": [
                {
                    "clusterTrustBundle": {
                        "name": "factory-auth-internal",
                        "path": "ca.crt",
                    }
                }
            ]
        },
    }
    container = next(c for c in pod["containers"] if c["name"] == "home-assistant")
    (mount,) = [m for m in container["volumeMounts"] if m["name"] == "factory-auth-ca"]
    assert mount == {
        "name": "factory-auth-ca",
        "mountPath": "/run/factory-auth-ca",
        "readOnly": True,
    }

    policy = next(doc for doc in docs if doc["kind"] == "CiliumNetworkPolicy")["spec"]
    edge_https = {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "edge",
                    "gateway.envoyproxy.io/owning-gateway-name": "edge",
                    "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "10443", "protocol": "TCP"}]}],
    }
    assert edge_https in policy["egress"]
    assert {
        "toEntities": ["world"],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    } in policy["egress"]


@pytest.mark.parametrize("app", ["home-assistant", "zigbee2mqtt"])
def test_app_with_internet_access_resolves_each_name(app):
    docs = yaml.safe_load_all((HERE / f"{app}.yaml").read_text())
    (policy,) = [doc for doc in docs if doc and doc["kind"] == "CiliumNetworkPolicy"]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "kube-system",
                    "k8s:k8s-app": "kube-dns",
                }
            }
        ],
        "toPorts": [
            {
                "ports": [{"port": "53", "protocol": "ANY"}],
                "rules": {"dns": [{"matchPattern": "*"}]},
            }
        ],
    } in policy["spec"]["egress"]


@pytest.fixture
def resources(tmp_path):
    for path in HERE.glob("*.yaml"):
        shutil.copyfile(path, tmp_path / path.name)
    return tmp_path


def test_duplicate_automation(resources):
    package = resources / "bedroom-package.yaml"
    data = yaml.safe_load(package.read_text())
    data["automation"].append(data["automation"][0].copy())
    package.write_text(yaml.safe_dump(data))
    with pytest.raises(AssertionError, match="duplicate automation ids"):
        validate(resources)


def test_undefined_dashboard_helper(resources):
    path = resources / "bedroom-dashboard.yaml"
    data = yaml.safe_load(path.read_text())
    data["views"][0]["sections"][0]["cards"].append(
        {"type": "entity", "entity": "input_boolean.missing"}
    )
    path.write_text(yaml.safe_dump(data))
    with pytest.raises(AssertionError, match="undefined input_boolean.missing"):
        validate(resources)


def test_unshipped_include(resources):
    path = resources / "kustomization.yaml"
    data = yaml.safe_load(path.read_text())
    generator = next(
        g for g in data["configMapGenerator"] if g["name"] == "home-assistant"
    )
    generator["files"].remove("bedroom-package.yaml")
    path.write_text(yaml.safe_dump(data))
    with pytest.raises(
        AssertionError, match="/config/packages/bedroom.yaml is not shipped"
    ):
        validate(resources)


def test_mosquitto_persists_retained_state():
    conf_lines = [
        line.strip()
        for line in (HERE / "mosquitto.conf").read_text().splitlines()
        if line.strip() and not line.strip().startswith("#")
    ]
    assert "persistence true" in conf_lines
    assert "persistence_location /mosquitto/data/" in conf_lines

    docs = [
        doc for doc in yaml.safe_load_all((HERE / "mosquitto.yaml").read_text()) if doc
    ]
    (claim,) = [d for d in docs if d["kind"] == "PersistentVolumeClaim"]
    assert claim["metadata"]["name"] == "mosquitto-data"
    assert (
        claim["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
        == "Prune=false,Delete=false"
    )
    deploy = next(d for d in docs if d["kind"] == "Deployment")
    assert deploy["spec"]["strategy"] == {
        "type": "RollingUpdate",
        "rollingUpdate": {"maxSurge": 0, "maxUnavailable": 1},
    }
    pod = deploy["spec"]["template"]["spec"]
    assert pod["securityContext"]["fsGroup"] == 1883
    assert {
        "name": "data",
        "persistentVolumeClaim": {"claimName": "mosquitto-data"},
    } in pod["volumes"]
    container = next(c for c in pod["containers"] if c["name"] == "mosquitto")
    assert {"name": "data", "mountPath": "/mosquitto/data"} in container["volumeMounts"]
