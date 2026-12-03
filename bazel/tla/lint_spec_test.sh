#!/usr/bin/env bash
# Launcher for tla_spec_lint_test (lint.bzl) and tla_drift_test (drift.bzl).
# $1 is the tool binary and the other arguments are its flags.
set -euo pipefail
exec "$@"
