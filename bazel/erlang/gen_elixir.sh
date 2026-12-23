#!/usr/bin/env bash
# gen_elixir.sh INSTALL BIN_ELIXIR PROTOC PLUGIN_MIX_EXS HEX_EZ PROTOBUF_TAR \
#               PROTO_ROOT OUTPUT_ROOT FILE.proto [FILE.proto ...]
# Pass files under PROTO_ROOT with distinct basenames. Each FILE.proto
# produces OUTPUT_ROOT/FILE.pb.ex, independent of package name. Include
# mix_setup.sh and protoc's include/ tree in the action inputs.
set -euo pipefail
# shellcheck source=bazel/erlang/mix_setup.sh
source "$(dirname "$0")/mix_setup.sh"

export MIX_ENV=prod
setup_mix "$1" "$2" "$5"
protoc="$3"
unpack_hex "$6"
cp "$4" "$work/project/mix.exs"
proto_root="$7"
output_root="$8"
shift 8

# protobuf includes the gRPC service and stub generators. Build the plugin
# once for all inputs and run protoc from the original execution directory.
(
	cd "$work/project"
	mix deps.compile --no-deps-check >&2
	mix escript.build >&2
)
mkdir -p "$work/gen" "$output_root"
"$protoc" \
	--plugin=protoc-gen-elixir="$work/project/protoc-gen-elixir" \
	--elixir_out=plugins=grpc:"$work/gen" \
	-I "$proto_root" -I "$(dirname "$protoc")/../include" \
	"$@"

# The plugin prefixes the source path with the package path, so they
# can appear twice. Publish exactly one file per declared input.
shopt -s globstar nullglob
generated=("$work/gen"/**/*.pb.ex)
if ((${#generated[@]} != $#)); then
	echo "Expected $# generated files, found ${#generated[@]}" >&2
	exit 1
fi
declare -A seen
for src in "${generated[@]}"; do
	name="${src##*/}"
	if [[ -n ${seen[$name]:-} ]]; then
		echo "Duplicate generated basename $name" >&2
		exit 1
	fi
	seen[$name]=1
	cp "$src" "$output_root/$name"
done
