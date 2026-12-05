"""Command dispatch for the Grimoire jobs entrypoint. No job runs."""

from __future__ import annotations

import asyncio
import importlib
from unittest import mock

import pytest

from grimoire import jobs_main


@pytest.mark.parametrize("command", sorted(jobs_main.COMMANDS))
def test_each_command_dispatches_to_its_handler(command):
    argv = [command, "--dry-run"] if command == jobs_main.VERIFY else [command]
    with mock.patch.object(jobs_main, "_run_job") as run_job:
        assert jobs_main.main(argv) == 0
    module, handler, _summary = jobs_main.COMMANDS[command]
    run_job.assert_called_once_with(command, module, handler)


@pytest.mark.parametrize("command", sorted(jobs_main.COMMANDS))
def test_each_handler_is_an_async_function(command):
    module, handler, _summary = jobs_main.COMMANDS[command]
    assert asyncio.iscoroutinefunction(
        getattr(importlib.import_module(module), handler)
    )


@pytest.mark.parametrize("options", [[], ["--apply"], ["--no-dry-run"]])
def test_the_verifier_cannot_dispatch_mutation(options):
    with mock.patch.object(jobs_main, "_run_job") as run_job:
        with pytest.raises(SystemExit) as stopped:
            jobs_main.main([jobs_main.VERIFY, *options])
    assert stopped.value.code != 0
    run_job.assert_not_called()


def test_an_unknown_command_stops():
    with mock.patch.object(jobs_main, "_run_job") as run_job:
        with pytest.raises(SystemExit) as stopped:
            jobs_main.main(["ships-heat-rollup"])
    assert stopped.value.code != 0
    run_job.assert_not_called()


def test_run_job_gives_the_handler_a_session(monkeypatch, tmp_path):
    from sqlmodel import Session

    from grimoire import db

    seen = []

    async def handler(session):
        seen.append(session)

    monkeypatch.setenv("DATABASE_URL", f"sqlite:///{tmp_path / 'jobs.db'}")
    db.engine.cache_clear()
    monkeypatch.setattr(jobs_main, "configure_logging", lambda: None)
    monkeypatch.setattr(jobs_main, "handler", handler, raising=False)
    try:
        jobs_main._run_job("test-job", "grimoire.jobs_main", "handler")
    finally:
        db.engine.cache_clear()
    assert len(seen) == 1 and isinstance(seen[0], Session)
