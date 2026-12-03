#!/usr/bin/env bash
# Launcher for tla_spec_lint_test (lint.bzl). $1 is //bazel/tla:lint_spec and
# the other arguments are its flags.
set -euo pipefail
exec "$@"
