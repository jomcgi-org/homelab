#!/usr/bin/env bash
# otp_smoke.sh INSTALL OUTPUT_MARKER
# Exercise the native crypto library as well as the Erlang VM.
set -euo pipefail

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cp -RL "$(dirname "$1")"/. "$work"/
"$work/Install" -minimal "$work" >/dev/null
"$work/bin/erl" -noshell -eval '
    "27" = erlang:system_info(otp_release),
    16 = byte_size(crypto:strong_rand_bytes(16)),
    io:format("otp_release=27 crypto_bytes=16~n"),
    halt().
' | tee "$2"
