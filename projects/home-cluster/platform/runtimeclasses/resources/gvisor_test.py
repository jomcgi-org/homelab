from pathlib import Path

import yaml

HERE = Path(__file__).parent


def test_gvisor_runtime_class():
    resources = yaml.safe_load((HERE / "kustomization.yaml").read_text())["resources"]
    objects = [yaml.safe_load((HERE / resource).read_text()) for resource in resources]
    (gvisor,) = [obj for obj in objects if obj["metadata"]["name"] == "gvisor"]
    assert gvisor["kind"] == "RuntimeClass"
    # The containerd handler that projects/home-cluster/nodes/install-node.sh adds.
    assert gvisor["handler"] == "runsc"
    # Without the class, no gVisor pod can start again.
    options = gvisor["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
    assert options == "Prune=false,Delete=false"
