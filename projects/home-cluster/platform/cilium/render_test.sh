#!/usr/bin/env bash
set -euo pipefail

export HELM="$PWD/$1"
"$3" "$PWD/$2" | diff - "$4"
