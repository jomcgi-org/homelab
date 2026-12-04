import os
from pathlib import Path

from grimoire.app import app


def test_registered_routes_match_corpus_plan():
    root = Path(__file__).resolve().parents[2]
    if "TEST_SRCDIR" in os.environ:
        root = (
            Path(os.environ["TEST_SRCDIR"])
            / os.environ["TEST_WORKSPACE"]
            / "projects/grimoire"
        )
    plan = (root / "ARCHITECTURE.md").read_text()
    section = plan.split("### Live gated corpus under `/api/grimoire`", 1)[1]
    entries = section.split("```text\n", 1)[1].split("```", 1)[0].splitlines()
    expected = {tuple(entry.split()) for entry in entries}
    expected.remove(("GET", "/chunks/{chunk_id}/image"))
    actual = {
        (method.upper(), path.removeprefix("/api/grimoire"))
        for path, operations in app.openapi()["paths"].items()
        for method in operations
    }
    assert actual == expected
