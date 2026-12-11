"""Install the pinned tuya-local integration and its locked packages.

The release zip must match SHA256 and every package must match its hash in
tuya-local-requirements.lock, or the pod does not start. A matching install
is kept, so a restart needs no download.

The manifest's requirements are removed: the lockfile packages are on
PYTHONPATH (/config/deps/tuya_local) and tuya-device-sharing-sdk comes from
the Home Assistant image, so Home Assistant installs nothing from PyPI at
startup.
"""

import hashlib
import io
import json
import pathlib
import shutil
import subprocess
import urllib.request
import zipfile

# make-all/tuya-local release 2026.11.2
COMMIT = "9f3493f0a76384c6d2b1297bab41ac5c8cb550b8"
URL = f"https://github.com/make-all/tuya-local/archive/{COMMIT}.zip"
SHA256 = "574d52d836c12d21559134e7421f113fccb76cf989ad2ced828febb486c514e4"
PREFIX = f"tuya-local-{COMMIT}/custom_components/tuya_local/"
LOCK = pathlib.Path("/seed/tuya-local-requirements.lock")

DEST = pathlib.Path("/config/custom_components/tuya_local")
DEPS = pathlib.Path("/config/deps/tuya_local")


def installed(path: pathlib.Path, want: str) -> bool:
    marker = path / ".lock-sha256"
    return marker.exists() and marker.read_text() == want


def replace(path: pathlib.Path, build, want: str) -> None:
    staging = path.with_name(path.name + ".new")
    shutil.rmtree(staging, ignore_errors=True)
    staging.mkdir(parents=True, exist_ok=True)
    build(staging)
    (staging / ".lock-sha256").write_text(want)
    shutil.rmtree(path, ignore_errors=True)
    staging.rename(path)


def extract_integration(
    data: bytes,
    staging: pathlib.Path,
    *,
    expected_sha256: str = SHA256,
    prefix: str = PREFIX,
) -> None:
    digest = hashlib.sha256(data).hexdigest()
    if digest != expected_sha256:
        raise SystemExit(f"tuya-local zip sha256 {digest}, want {expected_sha256}")
    staging_root = staging.resolve()
    extracted = 0
    with zipfile.ZipFile(io.BytesIO(data)) as archive:
        for info in archive.infolist():
            if info.is_dir() or not info.filename.startswith(prefix):
                continue
            rel = info.filename[len(prefix) :]
            if not rel:
                continue
            target = (staging_root / rel).resolve()
            if not target.is_relative_to(staging_root):
                raise SystemExit(f"tuya-local zip path escapes target: {info.filename}")
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(archive.read(info))
            extracted += 1
    if extracted == 0:
        raise SystemExit(f"tuya-local zip has no files under {prefix}")
    manifest = staging / "manifest.json"
    spec = json.loads(manifest.read_text())
    spec["requirements"] = []
    manifest.write_text(json.dumps(spec, indent=2))


def integration(staging: pathlib.Path) -> None:
    data = urllib.request.urlopen(URL, timeout=60).read()
    extract_integration(data, staging)


def packages(staging: pathlib.Path) -> None:
    subprocess.run(
        [
            "uv",
            "pip",
            "install",
            "--require-hashes",
            "--no-deps",
            "--target",
            str(staging),
            "-r",
            str(LOCK),
        ],
        check=True,
    )


def main() -> None:
    if not installed(DEST, SHA256):
        DEST.parent.mkdir(parents=True, exist_ok=True)
        replace(DEST, integration, SHA256)
    lock_sha = hashlib.sha256(LOCK.read_bytes()).hexdigest()
    if not installed(DEPS, lock_sha):
        DEPS.parent.mkdir(parents=True, exist_ok=True)
        replace(DEPS, packages, lock_sha)


if __name__ == "__main__":
    main()
