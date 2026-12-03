"""Capture a loopback HTTP page with the bootstrapped factory toolchain."""

import argparse
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import tempfile
from urllib.parse import urlsplit

from compare import ROOT, adopt_descendants, cleanup, interrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("url")
    parser.add_argument("output", type=Path)
    parser.add_argument("width", type=int)
    parser.add_argument("height", type=int)
    parser.add_argument("--fixture", action="store_true")
    args = parser.parse_args()
    page = urlsplit(args.url)
    if page.scheme != "http" or page.hostname != "127.0.0.1":
        parser.error("serve the page on http://127.0.0.1")
    cli = Path(shutil.which("playwright-cli")).resolve()
    output = args.output.resolve()
    adopt_descendants()
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGALRM):
        signal.signal(sig, interrupt)
    with tempfile.TemporaryDirectory() as work:
        os.chdir(work)
        os.environ.update(HOME=work, TMPDIR=work, XDG_CACHE_HOME=work)
        os.environ["NODE_PATH"] = str(cli.parent.parent / "node_modules")
        config = dict(
            browser=dict(
                browserName="chromium",
                launchOptions=dict(
                    executablePath=shutil.which("chromium"),
                    headless=True,
                    args=["--proxy-server=http://127.0.0.1:1", "--disable-quic"],
                ),
                contextOptions=dict(
                    viewport=dict(width=args.width, height=args.height)
                ),
            )
        )
        Path("config.json").write_text(json.dumps(config))
        signal.alarm(60)
        try:
            for command in [
                ["open", args.url, "--config=config.json"],
                ["screenshot", "--filename=screen.png"],
                ["close"],
            ]:
                result = subprocess.check_output([cli, *command], text=True)
                if "### Error" in result:
                    raise RuntimeError(result)
            subprocess.run(
                [
                    "node",
                    ROOT / "validate.cjs",
                    str(args.width),
                    str(args.height),
                    "fixture" if args.fixture else "page",
                ],
                check=True,
            )
            shutil.copyfile("screen.png", output)
        finally:
            signal.alarm(0)
            cleanup()


if __name__ == "__main__":
    main()
