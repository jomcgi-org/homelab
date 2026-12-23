"""Serve the Grimoire campaign API, or run one Grimoire job.

``serve`` with no argument runs the campaign app (``grimoire.app_campaign``)
under uvicorn. ``serve jobs <command>`` runs one job of
``grimoire.jobs_main`` and exits, so the API and the workers share one image.
``serve --check`` imports the app, prints its route paths and exits. The
image test runs it, so a missing dependency fails the build and not the pod.
"""

import sys

PORT = 8080


def main(argv):
    if argv[:1] == ["jobs"]:
        from grimoire.jobs_main import main as jobs

        raise SystemExit(jobs(argv[1:]))

    from grimoire.app_campaign import app

    if argv == ["--check"]:
        # Included routers are nested, so walk them for the full paths.
        from fastapi.routing import iter_route_contexts

        for path in sorted({c.path for c in iter_route_contexts(app.routes)}):
            print(path)
        return
    if argv:
        raise SystemExit(f"usage: serve [--check | jobs <command>], got {argv}")

    import uvicorn

    from grimoire.db import corpus_engine, engine

    # A missing database URL stops the process here, not the first request.
    engine()
    corpus_engine()
    uvicorn.run(app, host="0.0.0.0", port=PORT, server_header=False)


if __name__ == "__main__":
    main(sys.argv[1:])
