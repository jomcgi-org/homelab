"""In CI, `bazel run` looks for the files of its program on disk.

The tests of `//...` leave their outputs in the remote cache. A later
`bazel run` of the same server fetches them only if it checks the output files.
Without the check, the formatter failed on a new runner: prettier was missing.
"""

from __future__ import annotations

import os
import shlex
from pathlib import Path

import pytest

_CHECK = "experimental_check_output_files"


# A command reads its own lines last, so they win.
@pytest.mark.parametrize(
    ("sections", "checks"),
    [
        (("common", "build"), False),
        (("common", "build", "test"), False),
        (("common", "build", "run"), True),
    ],
)
def test_only_run_checks_the_output_files(
    sections: tuple[str, ...], checks: bool
) -> None:
    lines = Path(os.environ["REMOTE_BAZELRC"]).read_text().splitlines()
    options = [shlex.split(line, comments=True) for line in lines]
    found = [
        option == f"--{_CHECK}"
        for section in sections
        for words in options
        if words[:1] == [f"{section}:ci"]
        for option in words[1:]
        if option in (f"--{_CHECK}", f"--no{_CHECK}")
    ]
    assert found[-1] is checks


def test_nativelink_sets_remote_timeout_above_default() -> None:
    lines = Path(os.environ["REMOTE_BAZELRC"]).read_text().splitlines()
    options = [shlex.split(line, comments=True) for line in lines]
    timeouts = [
        option.split("=", 1)[1]
        for words in options
        if words[:1] in (["common:nativelink"], ["build:nativelink"])
        for option in words[1:]
        if option.startswith("--remote_timeout=")
    ]
    assert timeouts, "nativelink config must set --remote_timeout"
    raw = timeouts[-1]
    seconds = int(raw[:-1]) if raw.endswith("s") else int(raw)
    assert seconds >= 300
