"""Render each Helm command once per process and isolate callers' documents."""

import subprocess
from copy import deepcopy
from functools import cache

import yaml


@cache
def _documents(argv: tuple[str, ...]) -> list[dict]:
    result = subprocess.run(argv, capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(result.stderr)
    loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
    return [doc for doc in yaml.load_all(result.stdout, Loader=loader) if doc]


def render(argv: list[str]) -> list[dict]:
    return deepcopy(_documents(tuple(argv)))
