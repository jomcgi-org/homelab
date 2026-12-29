#!/usr/bin/env bash
# mix_test.sh INSTALL BIN_ELIXIR MIX_EXS TEST_LOG HEX_EZ [PACKAGE_TAR...]
# Declare the project sources and mix_setup.sh as inputs. Set MIX_REBAR3_SRC
# for rebar3 deps and MIX_GENERATED_PB_SRCS for generated .pb.ex files. Set
# MIX_DEPS_TAR (mix_deps.sh) in place of PACKAGE_TAR to skip their compilation.
# EXUNIT_FILES is a space-separated list of project paths that selects one shard.
# The log then starts with that list, for exunit_shards_check.sh.
set -euo pipefail
# shellcheck source=bazel/erlang/mix_setup.sh
source "$(dirname "$0")/mix_setup.sh"

export MIX_ENV=test
setup_project "$@"
args=()
if [[ -n ${EXUNIT_SEED:-} ]]; then
	args+=(--seed "$EXUNIT_SEED")
fi
files=()
if [[ -n ${EXUNIT_FILES:-} ]]; then
	read -r -a files <<<"$EXUNIT_FILES"
fi
{
	((${#files[@]} == 0)) || printf 'exunit file: %s\n' "${files[@]}"
	mix test --no-deps-check "${args[@]}" "${files[@]}" 2>&1
} | tee "$out"
