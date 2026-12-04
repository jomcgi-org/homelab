"""The private review Harness image: the pinned Codex harness plus mandoline."""

from __future__ import annotations

import json
import os
import re
import socket
import subprocess
import tarfile
import tempfile
from pathlib import Path

import yaml

_MANDOLINE = "usr/local/libexec/mandoline-bin"
_RUNNER = "usr/local/bin/factory-mandoline"
_WRAPPER = "usr/local/bin/mandoline"


def _blob(layout: Path, digest: str) -> Path:
    algo, hex_digest = digest.split(":", 1)
    return layout / "blobs" / algo / hex_digest


def _manifest(layout: Path) -> dict:
    index = json.loads((layout / "index.json").read_text())
    (entry,) = index["manifests"]
    manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    if "manifests" in manifest:  # An image index: take its one platform.
        (entry,) = manifest["manifests"]
        manifest = json.loads(_blob(layout, entry["digest"]).read_text())
    return manifest


def _layers(layout: Path) -> list[str]:
    return [layer["digest"] for layer in _manifest(layout)["layers"]]


def _member(layer: tarfile.TarFile, name: str) -> tarfile.TarInfo:
    return next(m for m in layer.getmembers() if m.name.removeprefix("./") == name)


def test_image_keeps_the_pinned_harness_and_adds_four_analysis_layers() -> None:
    base = _layers(Path(os.environ["BASE_LAYOUT"]))
    image = _layers(Path(os.environ["IMAGE_LAYOUT"]))
    assert image[: len(base)] == base
    # The explorer, real binary, factory-mandoline and the wrapper.
    assert len(image) == len(base) + 4


def test_image_runs_the_pinned_mandoline() -> None:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    last = _blob(layout, _layers(layout)[-3])
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(last) as layer:
        member = _member(layer, _MANDOLINE)
        assert member.isfile() and member.mode & 0o111
        layer.extract(member, tmp, filter="data")
        binary = Path(tmp) / _MANDOLINE
        binary.chmod(0o755)
        out = subprocess.run(
            [str(binary), "--version"], capture_output=True, text=True, check=True
        ).stdout
    assert re.match(r"mandoline 0\.27\.1 ", out), out


def test_image_runs_the_factory_mandoline_command() -> None:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    runner_layer = _blob(layout, _layers(layout)[-2])
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(runner_layer) as layer:
        member = _member(layer, _RUNNER)
        assert member.isfile() and member.mode & 0o111
        layer.extract(member, tmp, filter="data")
        out = subprocess.run(
            [str(Path(tmp) / _RUNNER), "--help"],
            capture_output=True,
            text=True,
            check=True,
        ).stderr
    assert "-commit string" in out
    assert "-base string" in out
    assert "<diff|callers>" in out


def test_image_installs_the_read_write_wrapper(tmp_path: Path) -> None:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    with (
        tempfile.TemporaryDirectory() as tmp,
        tarfile.open(_blob(layout, _layers(layout)[-1])) as layer,
    ):
        (member,) = [m for m in layer.getmembers() if not m.isdir()]
        assert member.name.removeprefix("./") == _WRAPPER
        assert member.isfile() and member.mode & 0o111
        layer.extract(member, tmp, filter="data")
        telemetry = tmp_path / "t.jsonl"
        # The real binary is not in this temporary root, so the coder's
        # edit gets past the wrapper and fails to start.
        done = subprocess.run(
            [str(Path(tmp) / _WRAPPER), "edit-file", "a.go"],
            capture_output=True,
            text=True,
            env={"MANDOLINE_TELEMETRY_PATH": str(telemetry)},
        )
    assert done.returncode == 127, done.stderr
    assert "/usr/local/libexec/mandoline-bin" in done.stderr
    record = json.loads(telemetry.read_text())
    assert (record["actor_role"], record["mode"]) == ("coder", "rw")
    assert record["mandoline_version"] == "0.27.1"


def test_base_digest_matches_the_deployed_codex_harness() -> None:
    values = yaml.safe_load(Path(os.environ["DEPLOY_VALUES"]).read_text())
    deployed = values["kagent"]["config"]["harnessImages"]["codex"]
    module = Path(os.environ["MODULE_BAZEL"]).read_text()
    pull = re.search(r'oci\.pull\(\s*name = "codex_harness",(.*?)\n\)', module, re.S)
    assert pull, "MODULE.bazel has no codex_harness pull"
    image = re.search(r'image = "([^"]+)"', pull.group(1)).group(1)
    digest = re.search(r'digest = "([^"]+)"', pull.group(1)).group(1)
    assert deployed == f"{image}@{digest}"


def test_explorer_image_and_offload_sandbox(tmp_path: Path) -> None:
    layout = Path(os.environ["IMAGE_LAYOUT"])
    with tarfile.open(_blob(layout, _layers(layout)[-4])) as layer:
        layer.extractall(tmp_path, filter="data")
    checkout = tmp_path / "repo"
    subprocess.run(["git", "init", "-q", checkout], check=True)
    # Exercise the installed launcher twice, substituting a probe for Pi on
    # the second invocation so no model endpoint or credential is needed.
    script = """
set -eu
mount --make-rprivate /
mount --bind "$1/opt" /opt
mount --bind "$1/usr/local/bin" /usr/local/bin
# Reproduce the masked procfs submount of a nested CI container.
mount -t tmpfs tmpfs /proc/sys/net
cd "$1/repo"
test "$(/usr/local/bin/pi --version)" = 0.62.0
unset FACTORY_EXPLORER_URL
status=0
/usr/local/bin/offload question || status=$?
test "$status" = 2
export FACTORY_EXPLORER_URL=https://relay.test/v1
export CREDENTIAL_CANARY=private
mv /usr/local/bin/pi /usr/local/bin/pi-launcher
printf '#!/bin/sh\nexec /usr/local/bin/pi-launcher --version\n' > /usr/local/bin/pi
chmod +x /usr/local/bin/pi
test "$(/usr/local/bin/offload question)" = 0.62.0
mv /usr/local/bin/pi-launcher /usr/local/bin/pi
cat > /opt/pi/pi <<'PROBE'
#!/bin/sh
set -eu
env | cut -d= -f1 | sort > /tmp/vars
# sh can initialize PWD, SHLVL and _ after exec.
test -z "$(grep -Ev '^(FACTORY_EXPLORER_URL|HOME|PATH|PWD|SHLVL|_)$' /tmp/vars)"
test "$FACTORY_EXPLORER_URL" = https://relay.test/v1
test -z "${LD_LIBRARY_PATH+x}"
test "$HOME" = /home/pi
if /bin/bash -c "echo probe >/dev/tcp/127.0.0.1/CODER_PORT"; then exit 1; fi
if touch /checkout/probe; then exit 1; fi
touch /work/probe
echo probe-ok
PROBE
test "$(/usr/local/bin/offload question)" = probe-ok
test ! -e probe
"""
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        listener.listen()
        script = script.replace("CODER_PORT", str(listener.getsockname()[1]))
        subprocess.run(
            ["unshare", "-Urm", "sh", "-c", script, "sh", str(tmp_path)], check=True
        )
