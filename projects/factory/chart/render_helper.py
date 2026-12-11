"""Render each Helm command once per process and isolate callers' documents."""

import subprocess
from copy import deepcopy
from functools import cache

import yaml


@cache
def _documents(argv: tuple[str, ...]) -> list[dict] | str:
    result = subprocess.run(argv, capture_output=True, text=True)
    if result.returncode:
        if result.returncode == 1 and result.stderr.startswith(
            (
                "Error: execution error at (",
                "Error: values don't meet the specifications",
            )
        ):
            return result.stderr
        raise RuntimeError(result.stderr)
    loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
    return [doc for doc in yaml.load_all(result.stdout, Loader=loader) if doc]


def render(argv: list[str]) -> list[dict]:
    result = _documents(tuple(argv))
    if isinstance(result, str):
        raise RuntimeError(result)
    return deepcopy(result)
