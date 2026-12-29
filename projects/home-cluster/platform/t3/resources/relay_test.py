"""The T3 relay stays up while its node has disk pressure."""

from pathlib import Path

import yaml

RELAY = Path(__file__).resolve().parent / "relay.yaml"


def test_relay_is_critical_and_tolerates_disk_pressure():
    (pod,) = [
        doc["spec"]["template"]["spec"]
        for doc in yaml.safe_load_all(RELAY.read_text())
        if doc["kind"] == "Deployment"
    ]
    # The toleration without the critical class creates failed pods without end.
    assert pod["priorityClassName"] == "system-cluster-critical"
    assert pod["tolerations"] == [
        {
            "key": "node.kubernetes.io/disk-pressure",
            "operator": "Exists",
            "effect": "NoSchedule",
        }
    ]
