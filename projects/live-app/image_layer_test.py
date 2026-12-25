"""The image holds the server, starter app and Survey Kit files."""

import os
from pathlib import Path
import tarfile

import yaml


def test_work_dir_holds_server_starter_and_kit():
    apko = yaml.safe_load(Path(__file__).with_name("apko.yaml").read_text())
    work_dir = apko["work-dir"].lstrip("/")
    main_root = work_dir.removesuffix("/projects/live-app")
    files = set()
    for layer in os.environ["LAYERS"].split():
        with tarfile.open(layer) as tar:
            files |= {m.name.lstrip("./") for m in tar if m.isfile()}
    for rel in ("server.mjs", "starter/public/index.html"):
        assert f"{work_dir}/{rel}" in files, f"missing {work_dir}/{rel}"
    for kit_file in ("kit.css", "kit.js"):
        expected = f"{main_root}/projects/shared/design-system/kit/{kit_file}"
        assert expected in files, f"missing {expected}"
