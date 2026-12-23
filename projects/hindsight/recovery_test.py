"""Check the break-glass patches that put local models in place of OpenRouter's.

README.md "Models and rollback" lists them in resources/kustomization.yaml.
rollback_test runs their settings in the image.
"""

import os
import shutil
import subprocess
from pathlib import Path

import pytest
import yaml

PROJECTS = Path(__file__).resolve().parents[1]
RANKING = {
    "HINDSIGHT_API_DECISION_MODEL_PROVIDER": "none",
    "HINDSIGHT_API_RERANKER_PROVIDER": "local",
}
EMBEDDINGS = {"HINDSIGHT_API_EMBEDDINGS_PROVIDER": "local"}


def render(resources, patches):
    """{(kind, name): document} as Argo CD builds ``resources`` with ``patches``."""
    path = resources / "kustomization.yaml"
    kustomization = yaml.safe_load(path.read_text())
    kustomization["patches"] = [{"path": f"patches/{name}.yaml"} for name in patches]
    path.write_text(yaml.safe_dump(kustomization))
    result = subprocess.run(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", str(resources)],
        check=True,
        capture_output=True,
        text=True,
    )
    documents = list(yaml.safe_load_all(result.stdout))
    by_name = {(doc["kind"], doc["metadata"]["name"]): doc for doc in documents}
    assert len(by_name) == len(documents)
    # Kustomize puts a patched variable first. No variable refers to another, so
    # the order has no effect.
    for key in (("Deployment", "hindsight"), ("Job", "hindsight-preflight")):
        container(by_name[key])["env"].sort(key=lambda entry: entry["name"])
    return by_name


def container(document):
    (container,) = document["spec"]["template"]["spec"]["containers"]
    return container


def set_env(target, values):
    env = {entry["name"]: entry for entry in target["env"]}
    for name, value in values.items():
        env[name]["value"] = value


@pytest.mark.parametrize("project", ["hindsight", "hindsight-discord"])
@pytest.mark.parametrize(
    "patches,values,dimensions",
    [
        (["local-ranking"], RANKING, "1024"),
        (["local-ranking", "local-embeddings"], RANKING | EMBEDDINGS, "384"),
    ],
)
def test_patches_change_only_models_resources_and_the_preflight(
    project, patches, values, dimensions, tmp_path
):
    # A copy, because Kustomize refuses a Bazel sandbox's links. copyfile leaves
    # out their read-only mode.
    resources = shutil.copytree(
        PROJECTS / project / "resources",
        tmp_path / "resources",
        copy_function=shutil.copyfile,
    )
    expected = render(resources, [])
    api = container(expected["Deployment", "hindsight"])
    set_env(api, values)
    api["resources"] = {
        "requests": {"cpu": "250m", "memory": "1536Mi"},
        "limits": {"memory": "3Gi"},
    }
    preflight = container(expected["Job", "hindsight-preflight"])
    preflight["args"] = ["stored"]
    set_env(preflight, {"EMBEDDINGS_DIMENSIONS": dimensions})

    assert render(resources, patches) == expected
