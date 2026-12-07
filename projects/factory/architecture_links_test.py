"""Public entry points for the factory architecture guides."""

from pathlib import Path
import re

import pytest


@pytest.mark.parametrize(
    "section",
    [
        "Findings that shape the design",
        "Merge authority",
        "Factory front page",
        "GitHub webhook receiver",
        "Arbiter first on coder holds",
    ],
)
def test_section_links_to_its_guide(section):
    overview = Path("projects/factory/ARCHITECTURE.md")
    blocks = re.split(r"(?m)^#{1,6} ", overview.read_text())
    (body,) = [
        block.split("\n", 1)[1] for block in blocks if block.startswith(section + "\n")
    ]
    assert len(body.strip().splitlines()) <= 10
    target = re.search(r"\]\(([^)]+)\)", body).group(1)
    path, _, anchor = target.partition("#")
    guide = (overview.parent / path).read_text()
    assert re.search(rf"(?m)^#+ {re.escape(section)}$", guide)
    if section == "Arbiter first on coder holds":
        assert anchor == "arbiter-first-on-coder-holds"
