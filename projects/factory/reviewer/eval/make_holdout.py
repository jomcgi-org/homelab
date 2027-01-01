"""Build holdout.tar in a clone that has the private base and head commits.

    python3 make_holdout.py PRIVATE_DIR /private/path/holdout.tar

PRIVATE_DIR contains cases.json, rubrics.json and a package.json object with
max_control_false_blocks. Keep both paths outside the checkout.

Building the archive does not enable the private check. The worker must stage
holdout.tar as an evaluator input and pin its SHA-256 in holdout_sha256.
holdout_max_prs bounds the number of distinct PRs, including controls.
Gate 1 runs the broker_replay check `gate stage-holdout` after `gate stage-live`
once the gate and worker changes in HOME-2849 land.
"""

import argparse
import json
import tarfile
import tempfile
from pathlib import Path

import make_bundle
import make_fixtures
import score

MAX_BYTES = 64 << 20


def build(private, output):
    root = make_fixtures.ROOT
    private, output = private.resolve(), output.resolve()
    if private.is_relative_to(root) or output.is_relative_to(root):
        raise ValueError("the private directory and output must be outside the checkout")

    def read(name):
        path = private / name
        if path.resolve().is_relative_to(root):
            raise ValueError("private inputs must be outside the checkout")
        return json.loads(path.read_text(encoding="utf-8"))

    cases, rubrics = read("cases.json"), read("rubrics.json")
    package = {"schema": score.HOLDOUT_SCHEMA} | read("package.json")
    public = json.loads(Path(__file__).with_name("cases.json").read_text())
    score.check_holdout(cases, rubrics, package, public)

    # Build from the same local Git objects as the fixtures. Publish only a
    # complete package, with no other files from the private directory.
    with tempfile.TemporaryDirectory(dir=output.parent) as tmp:
        stage = Path(tmp)
        for name, data in (
            ("package.json", package),
            ("cases.json", cases),
            ("rubrics.json", rubrics),
        ):
            (stage / name).write_text(json.dumps(data) + "\n", encoding="utf-8")
        make_fixtures.build(cases, stage / "fixtures", split="holdout")
        make_bundle.build(
            cases, stage / "replay-cases.bundle", root.as_uri(), split="holdout"
        )
        archive = stage / "holdout.tar"
        members = sorted(stage.iterdir())
        with tarfile.open(archive, "w", format=tarfile.USTAR_FORMAT) as tar:
            for member in members:
                tar.add(member, arcname=member.name)
        if archive.stat().st_size > MAX_BYTES:
            raise ValueError("holdout.tar exceeds 64 MiB")
        archive.chmod(0o600)
        archive.replace(output)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("private", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    build(args.private, args.output)
