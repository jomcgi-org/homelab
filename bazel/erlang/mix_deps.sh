#!/usr/bin/env bash
# mix_deps.sh INSTALL BIN_ELIXIR MIX_EXS OUTPUT_TAR HEX_EZ PACKAGE_TAR...
# Compile the Hex dependencies only, for MIX_DEPS_TAR of mix_test.sh. Set
# MIX_ENV to the environment of that driver. The project's config/ is not an
# input, so it must not set options of a dependency.
set -euo pipefail
# shellcheck source=bazel/erlang/mix_setup.sh
source "$(dirname "$0")/mix_setup.sh"

export MIX_ENV="${MIX_ENV:-test}"
setup_mix "$1" "$2" "$5"
out="$4"
[[ $out = /* ]] || out="$PWD/$out"
mkdir -p "$work/project"
cp -L "$3" "$work/project/mix.exs"
shift 5
unpack_hex "$@"
cd "$work/project"
mix deps.compile --no-deps-check >&2
# _build links to priv/ and include/ in deps/, so pack both.
tar --sort=name --mtime=@1672560000 --owner=0 --group=0 --numeric-owner -cf "$out" deps _build
