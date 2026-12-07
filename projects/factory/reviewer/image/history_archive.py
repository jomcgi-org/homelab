"""Package the trusted verifier with the pure-Python YAML reader."""

import sys
import zipfile
from pathlib import Path

import yaml


if __name__ == "__main__":
    with zipfile.ZipFile(sys.argv[2], "w") as archive:
        archive.writestr(zipfile.ZipInfo("__main__.py"), Path(sys.argv[1]).read_bytes())
        for source in sorted(Path(yaml.__file__).parent.glob("*.py")):
            archive.writestr(
                zipfile.ZipInfo("yaml/" + source.name), source.read_bytes()
            )
