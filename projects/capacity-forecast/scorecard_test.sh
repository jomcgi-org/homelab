#!/usr/bin/env bash
set -euo pipefail
exec "$1" test rules "$2"
