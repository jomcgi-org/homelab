import hashlib
import json
from pathlib import Path

import yaml

ROOT = Path(__file__).parent


def inventory(objects):
    result = {}
    for obj in objects:
        meta = obj["metadata"]
        key = "/".join(
            (obj["apiVersion"], obj["kind"], meta.get("namespace", ""), meta["name"])
        )
        assert key not in result
        spec = obj.get("spec", {})
        if obj["kind"] == "CronJob":
            spec = spec["jobTemplate"]["spec"]
        template = spec.get("template")
        result[key] = (
            hashlib.sha256(json.dumps(template, sort_keys=True).encode()).hexdigest()
            if template is not None
            else None
        )
    return result


def test_previous_object_set_and_pod_templates():
    application = yaml.safe_load((ROOT / "application.yaml").read_text())["spec"]
    source = application["source"]
    assert "sources" not in application and "chart" not in source
    assert source["path"] == "projects/home-cluster/platform/cilium/resources"
    objects = (
        obj
        for manifest in sorted((ROOT / "resources").glob("*.yaml"))
        for obj in yaml.safe_load_all(manifest.read_text())
        if obj
    )
    assert inventory(objects) == json.loads((ROOT / "previous-render.json").read_text())
