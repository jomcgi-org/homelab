"""The static layer must depend only on its files: a build time in it gives an
unchanged page a new image digest, a chart version and a rollout."""

import os
import tarfile


def test_static_layer_has_no_build_metadata() -> None:
    with tarfile.open(os.environ["STATIC_TAR"]) as layer:
        members = layer.getmembers()
    assert {(m.mtime, m.uid, m.gid, m.mode) for m in members} == {
        (1672560000, 65532, 65532, 0o755)
    }
    paths = [m.name.split("/") for m in members]
    assert paths == sorted(paths)
