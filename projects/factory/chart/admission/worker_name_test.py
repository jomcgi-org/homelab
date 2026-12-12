"""Exercise the worker-name patterns in the rendered delete admission policy."""

import os
import re
from pathlib import Path

import pytest

from projects.factory.chart.render_helper import render


@pytest.fixture(scope="module")
def worker_patterns():
    chart = Path(__file__).resolve().parents[1]
    docs = render(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(chart),
            "-f",
            str(chart.parent / "deploy" / "values.yaml"),
            "--set",
            "runbookRevert.enabled=true",
            "-s",
            "templates/runbook-revert.yaml",
        ]
    )
    (policy,) = [
        doc
        for doc in docs
        if doc["kind"] == "ValidatingAdmissionPolicy"
        and doc["metadata"]["name"] == "runbook-revert-credentials"
    ]
    (validation,) = policy["spec"]["validations"]
    return dict(
        re.findall(
            r"request\.namespace == '([^']+)'\s*&&\s*request\.name\.matches\('([^']+)'\)",
            validation["expression"],
        )
    )


@pytest.mark.parametrize(
    ("namespace", "prefix"),
    [
        ("factory-r-homelab", "homelab-codex"),
        ("factory-r-homelab", "factory-agents"),
        ("factory-r-homelab-review", "homelab-reviewer"),
    ],
)
@pytest.mark.parametrize(
    ("tail", "allowed"),
    [
        ("abcdef12-a0b1c", True),
        ("abcdef123-a0b1c", True),
        ("abcdef1234-a0b1c", True),
        ("abcdef1-a0b1c", False),
        ("abcdef12345-a0b1c", False),
        ("abcdef1g-a0b1c", False),
        ("abcdef12-a0b1", False),
        ("abcdef12-a0b1c0", False),
        ("abcdef12-a0b.c", False),
    ],
)
def test_worker_name(worker_patterns, namespace, prefix, tail, allowed):
    # CEL matches() searches for a substring, so anchors matter.
    name = f"{prefix}-{tail}"
    assert bool(re.search(worker_patterns[namespace], name)) == allowed
    if allowed:
        assert not re.search(worker_patterns[namespace], f"other-{name}")
        for other_namespace, pattern in worker_patterns.items():
            if other_namespace != namespace:
                assert not re.search(pattern, name)
