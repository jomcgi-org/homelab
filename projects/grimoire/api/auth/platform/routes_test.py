"""The router serves the preserved account operations and nothing else."""

import os
from pathlib import Path

from fastapi import FastAPI

from auth.platform.router import router

PREFIX = "/api/auth/platform"


def test_registered_routes_match_account_plan():
    root = Path(__file__).resolve().parents[3]
    if "TEST_SRCDIR" in os.environ:
        root = (
            Path(os.environ["TEST_SRCDIR"])
            / os.environ["TEST_WORKSPACE"]
            / "projects/grimoire"
        )
    plan = (root / "ARCHITECTURE.md").read_text()
    section = plan.split("The shared account calls remain live under", 1)[1]
    blocks = section.split("```text\n")[1:3]
    expected = {
        tuple(entry.split())
        for block in blocks
        for entry in block.split("```", 1)[0].splitlines()
    }
    assert len(expected) == 10
    app = FastAPI()
    app.include_router(router)
    actual = set()
    for path, operations in app.openapi()["paths"].items():
        for method, operation in operations.items():
            kinds = [
                parameter["schema"]["enum"]
                for parameter in operation.get("parameters", [])
                if parameter["name"] == "kind"
            ]
            for kind in kinds[0] if kinds else [None]:
                concrete = path.replace("{kind}", kind) if kind else path
                actual.add((method.upper(), concrete.removeprefix(PREFIX)))
    assert actual == expected
