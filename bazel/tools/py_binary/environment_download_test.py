"""CI keeps the interpreter file of a py_venv_binary environment on disk.

In an environment, bin/python3 is a link to the file bin/python. A build that
leaves the file in the remote cache writes a dangling link. The next build then
rejects the environment on disk and fetches it again.
"""

from __future__ import annotations

import os
import re
import shlex
from pathlib import Path

import pytest

_ENVIRONMENT = "bazel-out/k8-fastbuild/bin/bazel/tools/py_binary/.fixture"


def _options(config: str) -> list[str]:
    options = []
    for line in Path(os.environ["REMOTE_BAZELRC"]).read_text().splitlines():
        words = shlex.split(line, comments=True)
        if words[:1] == [f"build:{config}"]:
            options += words[1:]
    return options


@pytest.mark.parametrize("config", ["ci", "nativelink"])
def test_only_the_interpreter_file_is_downloaded(config: str) -> None:
    options = _options(config)
    assert "--remote_download_minimal" in options
    prefix = "--remote_download_regex="
    patterns = [o.removeprefix(prefix) for o in options if o.startswith(prefix)]

    def downloaded(path: str) -> bool:
        return any(re.fullmatch(p, f"{_ENVIRONMENT}/{path}") for p in patterns)

    assert downloaded("bin/python")
    assert not downloaded("bin/python3")
    assert not downloaded("lib/python3.13/site-packages/pytest/__init__.py")


def test_an_environment_has_the_interpreter_file() -> None:
    environment = Path(os.environ["FIXTURE"]).with_name(".fixture")
    assert (environment / "bin/python").is_file()
    assert (environment / "bin/python3").exists()
