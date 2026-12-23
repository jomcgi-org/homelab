#!/usr/bin/env bash
# mix_release.sh INSTALL BIN_ELIXIR MIX_EXS OUTPUT_TAR HEX_EZ [PACKAGE_TAR...]
# Uses the same inputs and environment as mix_test.sh. Set RELEASE_NAME to
# select a named release when the project declares more than one.
set -euo pipefail
# shellcheck source=bazel/erlang/mix_setup.sh
source "$(dirname "$0")/mix_setup.sh"

export MIX_ENV=prod
setup_project "$@"
mix release ${RELEASE_NAME:+"$RELEASE_NAME"} --overwrite >&2

# A clean build produces one release. Keep the Mix name under opt/.
mkdir -p "$work/pkg/opt"
cp -RL _build/prod/rel/* "$work/pkg/opt/"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out" -C "$work/pkg" opt
