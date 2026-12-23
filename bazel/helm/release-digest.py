#!/usr/bin/env python3
"""Print one digest of what a chart release deploys.

Usage: release-digest.py <chart package .tgz> <chart dir>

Run it in the repository. The digest covers each file of the package. It also
covers each tracked file of the deploy directories beside the chart, because
the Argo CD Application reads its values there. It leaves out:

- the chart version and the source commit annotation of the package, because
  two builds of the same content must give the same digest
- the timestamp tag of an image that has a digest (images deploy by digest)
- the chart version that an Application names. The promotion of a release to
  production moves only this line
- Markdown files in the deploy directories, because no deployment reads them
- BUILD and .bzl files. push.sh.tpl packages the built chart again, and that
  drops the ones that came with a library chart (.helmignore, helm_package)

main publishes a chart when this digest changes (push.sh.tpl). A change to the
rules above gives every chart a new digest, so it releases all of them once.
"""

import hashlib
import pathlib
import re
import subprocess
import sys
import tarfile

# What push.sh.tpl writes into Chart.yaml. It adds the annotations if necessary.
PUBLISH_LINES = re.compile(
    rb"(?m)^(version:|annotations:|  homelab\.jomcgi\.dev/source-commit:).*\n"
)
TARGET_REVISION = re.compile(rb'(?m)^\s*targetRevision:\s*"?\d+\.\d+\.\d+"?\s*$')
BUILD_TAG = re.compile(rb'( *)tag: "?\d{4}(\.\d\d){5}-[0-9a-f]{7,40}"?$')
IMAGE_DIGEST = re.compile(rb"""digest: ["']?sha256:[0-9a-f]{64}\b""")


def without_build_tags(values: bytes) -> bytes:
    """Drop each timestamp tag that has an image digest in the same mapping."""
    lines = values.split(b"\n")

    def has_digest(tag: int, indent: bytes) -> bool:
        for step in (-1, 1):
            at = tag + step
            while 0 <= at < len(lines):
                line = lines[at]
                text = line.lstrip(b" ")
                at += step
                if not text or text.startswith(b"#"):
                    continue
                depth = len(line) - len(text)
                if depth < len(indent):
                    break
                if depth == len(indent) and IMAGE_DIGEST.match(text):
                    return True
        return False

    return b"\n".join(
        line
        for number, line in enumerate(lines)
        if not ((tag := BUILD_TAG.match(line)) and has_digest(number, tag[1]))
    )


def is_build_file(path: str) -> bool:
    name = path.rsplit("/", 1)[-1]
    return name in ("BUILD", "BUILD.bazel") or name.endswith(".bzl")


def package_files(package: str) -> dict[str, bytes]:
    files = {}
    with tarfile.open(package, "r:gz") as archive:
        for member in archive:
            if member.isdir() or is_build_file(member.name):
                continue
            path = member.name.split("/", 1)[1]
            data = archive.extractfile(member).read()
            if path == "Chart.yaml":
                data = PUBLISH_LINES.sub(b"", data)
            elif path == "values.yaml":
                data = without_build_tags(data)
            files[f"package/{path}"] = data
    return files


def deploy_files(chart_dir: str) -> dict[str, bytes]:
    project = pathlib.PurePosixPath(chart_dir).parent
    tracked = subprocess.run(
        ["git", "ls-files", "-z", "--", f"{project}/deploy", f"{project}/dev/deploy"],
        check=True,
        capture_output=True,
        text=True,
    ).stdout
    files = {}
    for name in filter(None, tracked.split("\0")):
        if is_build_file(name) or name.endswith(".md"):
            continue
        path = pathlib.PurePosixPath(name)
        data = pathlib.Path(name).read_bytes()
        if path.match("application*.yaml"):
            data = TARGET_REVISION.sub(b"", data)
        files[str(path.relative_to(project))] = data
    return files


def release_digest(package: str, chart_dir: str) -> str:
    digest = hashlib.sha256()
    files = package_files(package) | deploy_files(chart_dir)
    for path, data in sorted(files.items()):
        digest.update(f"{path}\0{hashlib.sha256(data).hexdigest()}\n".encode())
    return f"sha256:{digest.hexdigest()}"


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    print(release_digest(sys.argv[1], sys.argv[2]))
