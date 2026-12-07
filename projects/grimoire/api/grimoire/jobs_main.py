"""Batch-job entrypoint for the Grimoire workers.

Each command runs one job to completion and exits, as
``python -m grimoire.jobs_main <command>``. The commands and their handlers
are the Grimoire commands of the hub's jobs CLI. A job reads its database,
bucket, endpoints and credentials from the environment.

Each handler module is imported lazily, so startup stays cheap and free of
side effects.
"""

from __future__ import annotations

import argparse
import asyncio
import importlib
import logging

logger = logging.getLogger("grimoire.jobs")

VERIFY = "grimoire-verify-entities"

# command: (module, handler, help)
COMMANDS: dict[str, tuple[str, str, str]] = {
    "grimoire-load-chunks": (
        "grimoire.jobs",
        "grimoire_load_chunks",
        "Load S3 chunk manifests into knowledge_chunk and embedding.",
    ),
    "grimoire-embed-play": (
        "grimoire.jobs",
        "grimoire_embed_play",
        "Embed current notes and eligible session events in a bounded batch.",
    ),
    "grimoire-extract-facts": (
        "grimoire.jobs",
        "grimoire_extract_facts",
        "Extract campaign facts for queued ended sessions. Off by default.",
    ),
    "grimoire-create-fact-queue": (
        "grimoire.jobs",
        "grimoire_create_fact_queue",
        "Create the fact extraction queue table when it is absent.",
    ),
    "grimoire-redact-transcripts": (
        "grimoire.jobs",
        "grimoire_redact_transcripts",
        "Redact expired transcript text and vectors regardless of capture flags.",
    ),
    "grimoire-extract-entities": (
        "grimoire.jobs",
        "grimoire_extract_entities",
        "Extract entities, mentions and relationships from pending chunks.",
    ),
    "grimoire-migration-dump": (
        "grimoire.migration",
        "grimoire_migration_dump",
        "Upload a Grimoire dump and a copy of its objects.",
    ),
    "grimoire-backfill-hierarchy": (
        "grimoire.jobs",
        "grimoire_backfill_hierarchy",
        "Backfill section_hierarchy onto already-loaded chunks.",
    ),
    VERIFY: (
        "grimoire.jobs",
        "grimoire_verify_entities",
        "Report verification outcomes without changing stored details or markers.",
    ),
}


def configure_logging() -> None:
    logging.basicConfig(
        level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s"
    )


def _run_job(name: str, import_path: str, handler_name: str) -> None:
    """Run a session-taking async batch handler as a one-shot."""
    from sqlmodel import Session

    from grimoire.db import engine

    handler = getattr(importlib.import_module(import_path), handler_name)
    configure_logging()
    logger.info("%s: starting", name)
    with Session(engine()) as session:
        asyncio.run(handler(session))
    logger.info("%s: done", name)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="grimoire-jobs",
        description="Grimoire batch jobs. Each command runs one job and exits.",
    )
    commands = parser.add_subparsers(dest="command", required=True)
    for name, (_module, _handler, summary) in COMMANDS.items():
        command = commands.add_parser(name, help=summary, description=summary)
        if name == VERIFY:
            command.add_argument(
                "--dry-run", action="store_true", help="Report without writing"
            )
    args = parser.parse_args(argv)
    # Applying corrections or nulls stays unavailable, as on the hub.
    if args.command == VERIFY and not args.dry_run:
        parser.error("only --dry-run is available")
    module, handler, _summary = COMMANDS[args.command]
    _run_job(args.command, module, handler)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
