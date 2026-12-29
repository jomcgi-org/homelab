#!/usr/bin/env bash
# Shared by the Mix drivers. Declare this file alongside the driver in tools.
# Callers set MIX_ENV and pass Install, bin/elixir and the local Hex archive.
setup_mix() {
	work="$(mktemp -d)"
	trap 'rm -rf "$work"' EXIT

	# Install writes absolute paths into the OTP tree. Keep inputs read-only.
	cp -RL "$(dirname "$1")"/. "$work/otp/"
	cp -RL "$(dirname "$2")"/../. "$work/elixir/"
	"$work/otp/Install" -minimal "$work/otp" >/dev/null
	export HOME="$work" PATH="$work/otp/bin:$work/elixir/bin:$PATH"
	export HEX_OFFLINE=1 LANG=C.UTF-8 LC_ALL=C.UTF-8
	if [[ -n ${MIX_REBAR3_SRC:-} ]]; then
		export MIX_REBAR3="$work/otp/bin/rebar3"
		cp "$MIX_REBAR3_SRC" "$MIX_REBAR3"
		chmod +x "$MIX_REBAR3"
	fi
	mix archive.install "$3" --force >&2
}

# Hex wraps contents.tar.gz in <package>-<version>.tar.
unpack_hex() {
	local tarball name dest
	for tarball in "$@"; do
		name="${tarball##*/}"
		dest="$work/project/deps/${name%-[0-9]*}"
		mkdir -p "$dest"
		tar -xOf "$tarball" contents.tar.gz | tar -xz -C "$dest"
	done
}

# Stage a writable Mix project. Paths may be absolute or execroot-relative.
# MIX_GENERATED_PB_SRCS is a space-separated Bazel $(locations ...) list.
# Preserve paths under proto/ so different packages can use the same basename.
# MIX_DEPS_TAR is the output of mix_deps.sh for the same MIX_ENV and replaces
# the package tars. Without it, the dependencies compile here.
setup_project() {
	local -a generated
	local src rel
	setup_mix "$1" "$2" "$5"
	out="$4"
	[[ $out = /* ]] || out="$PWD/$out"
	cp -RL "$(dirname "$3")"/. "$work/project/"
	shift 5
	if [[ -n ${MIX_DEPS_TAR:-} ]]; then
		tar -xf "$MIX_DEPS_TAR" -C "$work/project"
	else
		unpack_hex "$@"
	fi

	read -r -a generated <<<"${MIX_GENERATED_PB_SRCS:-}"
	for src in "${generated[@]}"; do
		rel="${src##*/proto/}"
		[[ $rel != "$src" ]] || rel="${src##*/}"
		mkdir -p "$work/project/lib/$(dirname "$rel")"
		cp "$src" "$work/project/lib/$rel"
	done
	cd "$work/project" || exit 1
	# Path dependencies need compilation before Mix can skip lock checks.
	[[ -n ${MIX_DEPS_TAR:-} ]] || mix deps.compile --no-deps-check >&2
}
