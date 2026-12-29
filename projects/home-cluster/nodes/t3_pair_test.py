#!/usr/bin/env python3
"""The pair-me handler mints a token only for a browser navigation."""

import importlib.util
import io
import json
import subprocess
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("t3_pair", HERE / "t3-pair.py")
t3_pair = importlib.util.module_from_spec(spec)
spec.loader.exec_module(t3_pair)

NAVIGATE = {"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}
GRANT = json.dumps({"id": "grant-1", "credential": "AB12CD34EF56"})


def serve(headers, method="GET", output=GRANT, error=None):
    lines = [f"{method} /pair-me HTTP/1.1"]
    lines += [f"{name}: {value}" for name, value in headers.items()]
    stdout = io.BytesIO()
    calls = []

    def run(command, **kwargs):
        calls.append(command)
        if error:
            raise error
        return subprocess.CompletedProcess(command, 0, stdout=output)

    t3_pair.main(io.BytesIO(("\r\n".join(lines) + "\r\n\r\n").encode()), stdout, run)
    return stdout.getvalue().decode(), calls


def test_navigation_redirects_to_a_pairing_link(capsys):
    response, calls = serve(NAVIGATE)
    assert response.startswith("HTTP/1.1 303 ")
    assert "\r\nLocation: /pair#token=AB12CD34EF56\r\n" in response
    assert "\r\nCache-Control: no-store\r\n" in response
    assert calls == [t3_pair.MINT]
    log = capsys.readouterr().err
    assert "grant-1" in log
    assert "AB12CD34EF56" not in log


@pytest.mark.parametrize(
    "headers,method",
    [
        ({}, "GET"),
        ({**NAVIGATE, "Sec-Fetch-Mode": "cors"}, "GET"),
        ({**NAVIGATE, "Sec-Fetch-Dest": "iframe"}, "GET"),
        (NAVIGATE, "POST"),
    ],
)
def test_other_requests_mint_nothing(headers, method):
    response, calls = serve(headers, method)
    assert response.startswith("HTTP/1.1 403 ")
    assert calls == []


@pytest.mark.parametrize(
    "output,error",
    [
        ("not json", None),
        (json.dumps({"id": "grant-1", "credential": "a\r\nb"}), None),
        (GRANT, subprocess.TimeoutExpired("t3", 20)),
    ],
)
def test_a_failed_mint_does_not_redirect(output, error):
    response, _ = serve(NAVIGATE, output=output, error=error)
    assert response.startswith("HTTP/1.1 502 ")
    assert "Location" not in response


if __name__ == "__main__":
    raise SystemExit(pytest.main([__file__, "-v"]))
