#!/usr/bin/env bash
# mix_test.sh INSTALL BIN_ELIXIR MIX_EXS TEST_LOG HEX_EZ [PACKAGE_TAR...]
# Declare the project sources and mix_setup.sh as inputs. Set MIX_REBAR3_SRC
# for rebar3 deps and MIX_GENERATED_PB_SRCS for generated .pb.ex files.
set -euo pipefail
# shellcheck source=bazel/erlang/mix_setup.sh
source "$(dirname "$0")/mix_setup.sh"

export MIX_ENV=test
setup_project "$@"
args=()
if [[ -n ${EXUNIT_SEED:-} ]]; then
	args+=(--seed "$EXUNIT_SEED")
fi
mix test --no-deps-check "${args[@]}" 2>&1 | tee "$out"
