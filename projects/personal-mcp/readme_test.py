from pathlib import Path


def test_allowlist_source_and_activation():
    readme = Path(__file__).with_name("README.md").read_text()
    row = next(
        line
        for line in readme.splitlines()
        if line.startswith("| `actorJwt.atespaces`")
    )
    assert "(chart/values.yaml" in row.split("|")[2]

    activation = readme.split("### Activate after review", 1)[1].split("###", 1)[0]
    assert "spec.source.helm.valuesObject" in activation
    assert "actorJwt.atespaces" in activation
