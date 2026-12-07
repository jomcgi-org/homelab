"""Retain deployment bindings while testing the chart's own autoscaling defaults."""

import sys
from pathlib import Path

import yaml


def prepare(source: Path, base: Path, concurrency: Path) -> None:
    values = yaml.safe_load(source.read_text())
    concurrency.write_text(str(values["reviewer"]["concurrency"]) + "\n")
    binding = values["connector"]["bindings"]["homelab"]
    binding.pop("arms", None)
    binding.pop("complexityMap", None)
    for agent in ("codex", "reviewer"):
        values["agents"][agent].pop("autoscaling", None)
    base.write_text(yaml.safe_dump(values))


if __name__ == "__main__":
    prepare(*map(Path, sys.argv[1:]))
