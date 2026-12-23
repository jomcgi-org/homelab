#!/usr/bin/env bash
# verify-py3-image.sh — Verify Python OCI image has correct runtime configuration.
#
# Inspects the OCI image config blob to ensure PYTHONPATH, RUNFILES_DIR, and
# entrypoint are set. This catches packaging regressions where py_venv_binary
# images ship without the environment needed to locate Python modules.
#
# Also checks that the interpreter layer has no package, and that the names of the
# packages depend on the commit alone. It reads the file lists that rules_py makes
# for the layers, and does not open the layers.
#
# Usage: verify-py3-image.sh <image_dir> <interpreter_list> <packages_list>
set -euo pipefail

IMAGE_DIR="$1"
INTERPRETER_LIST="$2"
PACKAGES_LIST="$3"

for input in "$IMAGE_DIR/index.json" "$INTERPRETER_LIST" "$PACKAGES_LIST"; do
	if [ ! -s "$input" ]; then
		echo "FAIL: not found: $input" >&2
		exit 1
	fi
done

# The repositories of the packages in a layer, one line for each.
packages() { grep -oE '/rules_python\+\+pip\+[^/]+/site-packages' "$1" | sort -u; }

if packages "$INTERPRETER_LIST" >&2; then
	echo "FAIL: the interpreter layer has these packages, so the image has two copies of them" >&2
	exit 1
fi

if ! NAMES=$(packages "$PACKAGES_LIST"); then
	echo "FAIL: no package in $PACKAGES_LIST, so this test cannot find a package in the wrong layer" >&2
	exit 1
fi
# rules_python names a repository after the file that it found in a package index,
# with 8 digits of its hash, and with the platform if a package has two versions.
# A name without the digits is a package that pip had to find. What rules_python
# finds can depend on the cache of the runner.
if grep -vE '_[0-9a-f]{8}(_[a-z0-9_]+)?/site-packages$' <<<"$NAMES" >&2; then
	echo "FAIL: rules_python did not find these packages in their index" >&2
	echo "Did PyPI yank the release? Then update the lock. If not, see experimental_index_url_overrides in MODULE.bazel." >&2
	exit 1
fi

exec python3 -c '
import json, os, sys

image_dir = sys.argv[1]

# Walk the OCI layout: index.json -> manifest -> config
with open(os.path.join(image_dir, "index.json")) as f:
    index = json.load(f)

manifest_ref = index["manifests"][0]["digest"]
algo, digest = manifest_ref.split(":", 1)
with open(os.path.join(image_dir, "blobs", algo, digest)) as f:
    manifest = json.load(f)

config_ref = manifest["config"]["digest"]
algo, digest = config_ref.split(":", 1)
with open(os.path.join(image_dir, "blobs", algo, digest)) as f:
    config = json.load(f)

container = config.get("config", {})
env_list = container.get("Env", [])
entrypoint = container.get("Entrypoint", [])
env = dict(e.split("=", 1) for e in env_list)

errors = []

if "PYTHONPATH" not in env:
    errors.append("PYTHONPATH not set in image environment")
elif not env["PYTHONPATH"]:
    errors.append("PYTHONPATH is empty")

if "RUNFILES_DIR" not in env:
    errors.append("RUNFILES_DIR not set in image environment")

if not entrypoint:
    errors.append("No entrypoint configured")

if errors:
    for e in errors:
        print(f"FAIL: {e}", file=sys.stderr)
    sys.exit(1)

print("PASS: entrypoint=" + str(entrypoint))
print("PASS: PYTHONPATH=" + env["PYTHONPATH"])
print("PASS: RUNFILES_DIR=" + env["RUNFILES_DIR"])
' "$IMAGE_DIR"
