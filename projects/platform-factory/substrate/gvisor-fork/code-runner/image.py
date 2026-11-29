"""Package a Linux root filesystem as a single-layer docker-load archive."""

import hashlib
import io
import json
import sys
import tarfile
from pathlib import Path


def add_json(archive, name, value):
    data = json.dumps(value, separators=(",", ":")).encode()
    name = name or hashlib.sha256(data).hexdigest() + ".json"
    entry = tarfile.TarInfo(name)
    entry.size = len(data)
    archive.addfile(entry, io.BytesIO(data))
    return name


def build(layer, destination, repository):
    with layer.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    with tarfile.open(destination, "w") as archive:
        archive.add(layer, arcname="layer.tar")
        config = add_json(
            archive,
            None,
            {
                "os": "linux",
                "architecture": "amd64",
                "config": {
                    "User": "65532:65532",
                    "Entrypoint": ["/bin/sh", "/runner/start.sh"],
                },
                "rootfs": {"type": "layers", "diff_ids": ["sha256:" + digest]},
            },
        )
        add_json(
            archive,
            "manifest.json",
            [
                {
                    "Config": config,
                    "RepoTags": [repository + ":local"],
                    "Layers": ["layer.tar"],
                }
            ],
        )


if __name__ == "__main__":
    build(Path(sys.argv[1]), sys.argv[2], sys.argv[3])
