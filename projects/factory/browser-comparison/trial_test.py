"""FACT-BROWSER-1 exercises trial isolation and the cleanup success boundary."""

import importlib.util
import os
from pathlib import Path

import pytest


def test_fresh_session_and_verified_cleanup(monkeypatch, tmp_path):
    spec = importlib.util.spec_from_file_location(
        "compare", Path(__file__).with_name("compare.py")
    )
    driver = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(driver)
    monkeypatch.chdir(tmp_path)
    for key in ("HOME", "XDG_CACHE_HOME", "TMPDIR"):
        monkeypatch.setenv(key, str(tmp_path))
    monkeypatch.setattr(driver.subprocess, "run", lambda *args, **kwargs: None)
    sessions = []

    def arm(url):
        work = Path.cwd()
        assert work not in sessions
        assert all(
            Path(os.environ[k]) == work for k in ("HOME", "XDG_CACHE_HOME", "TMPDIR")
        )
        assert not Path("screen.png").exists()
        sessions.append(work)
        Path("screen.png").write_bytes(b"trial screenshot")

    def no_children(*args):
        raise ChildProcessError

    monkeypatch.setattr(driver.os, "waitpid", no_children)
    assert (
        driver.trial(arm, "normal", "chromium", "fixture")["remaining_processes"] == 0
    )

    # A child is still running when the cleanup deadline expires.
    monkeypatch.setattr(driver.os, "waitpid", lambda *args: (0, 0))
    monkeypatch.setattr(Path, "read_text", lambda self: "")
    ticks = iter((0, 1, 11))
    monkeypatch.setattr(driver.time, "monotonic", lambda: next(ticks))
    with pytest.raises(RuntimeError, match="descendants survived cleanup"):
        driver.trial(arm, "normal", "chromium", "fixture")
