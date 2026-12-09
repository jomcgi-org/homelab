from configparser import ConfigParser
from pathlib import Path

import yaml


def test_operator_groups_receive_admin():
    config = ConfigParser(interpolation=None)
    config.read(Path(__file__).with_name("grafana.ini"))
    oauth = config["auth.generic_oauth"]
    assert oauth.getboolean("role_attribute_strict")
    assert oauth["role_attribute_path"] == (
        "(contains(groups[*], 'authentik Admins') || contains(groups[*], 'factory-operators')) && 'Admin'"
    )


def test_oauth_uses_factory_auth_internal_ca():
    config = ConfigParser(interpolation=None)
    config.read(Path(__file__).with_name("grafana.ini"))
    oauth = config["auth.generic_oauth"]
    assert oauth["tls_client_ca"] == "/etc/grafana/auth-ca/ca.crt"

    docs = list(
        yaml.safe_load_all(Path(__file__).with_name("grafana.yaml").read_text())
    )
    deployment = next(doc for doc in docs if doc["kind"] == "Deployment")
    pod_spec = deployment["spec"]["template"]["spec"]
    grafana = next(c for c in pod_spec["containers"] if c["name"] == "grafana")
    assert {
        "name": "factory-auth-ca",
        "mountPath": "/etc/grafana/auth-ca",
        "readOnly": True,
    } in grafana["volumeMounts"]
    assert {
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
    } in pod_spec["volumes"]
