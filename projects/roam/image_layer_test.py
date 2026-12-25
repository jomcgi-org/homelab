"""The image holds the scripts that the chart runs in the image's work-dir."""

import os
from pathlib import Path
import tarfile

import yaml


def test_work_dir_holds_the_scripts_as_files():
    apko = yaml.safe_load(Path(__file__).with_name("apko.yaml").read_text())
    work_dir = apko["work-dir"].lstrip("/")
    files = set()
    for layer in os.environ["LAYERS"].split():
        with tarfile.open(layer) as tar:
            files |= {m.name.lstrip("./") for m in tar if m.isfile()}
    for script in ("proxy.mjs", "backup.mjs", "package.json"):
        assert f"{work_dir}/{script}" in files
