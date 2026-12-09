from pathlib import Path

import yaml

HERE = Path(__file__).parent


def test_coredns_availability():
    resources = yaml.safe_load((HERE / "kustomization.yaml").read_text())["resources"]
    specs = {
        (obj["apiVersion"], obj["kind"]): obj["spec"]
        for resource in resources
        for obj in yaml.safe_load_all((HERE / resource).read_text())
        if obj["metadata"]["name"] == "coredns"
        and obj["metadata"]["namespace"] == "kube-system"
    }
    hpa = specs["autoscaling/v2", "HorizontalPodAutoscaler"]
    assert hpa["scaleTargetRef"] == {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "name": "coredns",
    }
    assert hpa["minReplicas"] == hpa["maxReplicas"] == 2
    assert any(
        metric["type"] == "Resource" and metric["resource"]["name"] == "cpu"
        for metric in hpa["metrics"]
    )
    budget = specs["policy/v1", "PodDisruptionBudget"]
    assert budget["maxUnavailable"] == 1
    assert budget["selector"] == {"matchLabels": {"k8s-app": "kube-dns"}}


def test_coredns_custom_factory_auth_rewrite():
    kustomization = yaml.safe_load((HERE / "kustomization.yaml").read_text())
    resources = kustomization["resources"]
    assert "coredns-custom.yaml" in resources
    docs = [
        obj
        for resource in resources
        for obj in yaml.safe_load_all((HERE / resource).read_text())
        if obj
        and obj["kind"] == "ConfigMap"
        and obj["metadata"]["name"] == "coredns-custom"
    ]
    (cm,) = docs
    assert cm["metadata"]["namespace"] == "kube-system"
    service_domain = cm["metadata"]["annotations"]["factory.jomcgi.dev/service-domain"]
    assert service_domain == ".".join(("svc", "cluster", "local"))

    (replacement,) = kustomization["replacements"]
    assert replacement["source"] == {
        "kind": "ConfigMap",
        "name": "coredns-custom",
        "fieldPath": "metadata.annotations.[factory.jomcgi.dev/service-domain]",
    }
    (target,) = replacement["targets"]
    assert target == {
        "select": {"kind": "ConfigMap", "name": "coredns-custom"},
        "fieldPaths": ["data.[factory-auth.override]"],
        "options": {"delimiter": "edge.", "index": 1},
    }

    template = cm["data"]["factory-auth.override"]
    parts = template.split(target["options"]["delimiter"])
    parts[target["options"]["index"]] = service_domain
    rendered = target["options"]["delimiter"].join(parts)
    expected_target = ".".join(("edge-proxy", "edge", "svc", "cluster", "local"))
    assert rendered == f"rewrite name exact factory-auth.jomcgi.dev {expected_target}"
