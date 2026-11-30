"""Tests for python_deps.py — the shim binary that packages pip deps into the tools image.

python_deps.py has no functions of its own; it is a shim that imports the
pip packages that must be present in the tools image (yaml) so that
py_image_layer can discover and package their transitive dependency trees.
"""


def test_invariant_yaml_loadable():
    import yaml

    assert yaml.safe_load("invariants: []") == {"invariants": []}
