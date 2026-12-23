import re
from unittest.mock import AsyncMock

import httpx
import pytest
from fastapi.testclient import TestClient
from grimoire.admission import COOKIE, signed_expiry
import os
from pathlib import Path

from grimoire.app import app
from grimoire.db import get_session
from grimoire.sqlite_fixture import sqlite_session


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
    expected.add(("POST", "/admission"))
    actual = {
        (method.upper(), path.removeprefix("/api/grimoire"))
        for path, operations in app.openapi()["paths"].items()
        for method in operations
    }
    assert actual == expected


@pytest.mark.parametrize(
    "cookie", [None, signed_expiry(1, "test"), signed_expiry(9999999999, "test") + "x"]
)
def test_every_corpus_route_requires_admission(monkeypatch, cookie):
    monkeypatch.setenv("GRIMOIRE_ADMISSION_KEY", "test")
    with TestClient(app, base_url="https://testserver") as client:
        if cookie:
            client.cookies.set(COOKIE, cookie)
        for path, operations in app.openapi()["paths"].items():
            if path == "/api/grimoire/admission":
                continue
            for method in operations:
                response = client.request(method, re.sub(r"{[^}]+}", "1", path))
                assert response.status_code == 401, path
                assert response.headers["cache-control"] == "private, no-store", path


def test_an_oversized_admission_body_is_refused(monkeypatch):
    monkeypatch.setenv("GRIMOIRE_ADMISSION_KEY", "test")
    monkeypatch.setenv("TURNSTILE_SECRET_KEY", "test-secret")
    verify = AsyncMock()
    monkeypatch.setattr(httpx.AsyncClient, "post", verify)
    with TestClient(app, base_url="https://testserver") as client:
        response = client.post("/api/grimoire/admission", json={"token": "x" * 65536})
    assert response.status_code == 413
    verify.assert_not_called()


@pytest.mark.parametrize("outcome", ["denied", "timeout", "passed"])
def test_siteverify_cookie(monkeypatch, outcome):
    monkeypatch.setenv("GRIMOIRE_ADMISSION_KEY", "test")
    monkeypatch.setenv("TURNSTILE_SECRET_KEY", "test-secret")
    verify = AsyncMock(
        return_value=httpx.Response(
            200,
            json={"success": outcome == "passed"},
            request=httpx.Request("POST", "https://example.test"),
        )
    )
    if outcome == "timeout":
        verify.side_effect = httpx.ReadTimeout("timeout")
    monkeypatch.setattr(httpx.AsyncClient, "post", verify)
    with TestClient(app, base_url="https://testserver") as client:
        # The longest token that Turnstile sends.
        response = client.post("/api/grimoire/admission", json={"token": "x" * 2048})
        if outcome != "passed":
            assert response.status_code in (401, 503)
            assert "set-cookie" not in response.headers
            return
        assert response.status_code == 204
        cookie = response.headers["set-cookie"].lower()
        assert all(
            x in cookie
            for x in ("httponly", "secure", "samesite=lax", "max-age=43200", "path=/")
        )
        assert "domain=" not in cookie
        assert COOKIE in client.cookies
        with sqlite_session() as session:
            app.dependency_overrides[get_session] = lambda: session
            try:
                books = client.get("/api/grimoire/books")
                assert books.status_code == 200
                for path in app.openapi()["paths"]:
                    if path.endswith("/admission"):
                        continue
                    response = client.get(re.sub(r"{[^}]+}", "1", path))
                    assert response.status_code != 401, path
                    assert response.headers["cache-control"] == "private, no-store", (
                        path
                    )
            finally:
                del app.dependency_overrides[get_session]
