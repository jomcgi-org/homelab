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
