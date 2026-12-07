#!/usr/bin/env bash
# Rootless local checks for the Alpine 3.22 Codex harness. No remote credentials.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
if [[ "$(uname -s)-$(uname -m)" != Linux-x86_64 ]] ||
	[[ "$(cat /etc/alpine-release 2>/dev/null)" != 3.22.* ]]; then
	echo "sandbox bootstrap requires the Alpine 3.22 amd64 Codex harness" >&2
	exit 1
fi

TOOLS_BASE="${XDG_CACHE_HOME:-$HOME/.cache}/homelab-sandbox-tools"
mkdir -p "$TOOLS_BASE"
# /tmp is a 4 GiB tmpfs; /data can also be tmpfs in source guests.
# /var/tmp is on the writable root overlay instead.
TOOLS_TMPDIR="/var/tmp/homelab-sandbox-$(id -u)"
# Only the final per-user directory needs private permissions.
# shellcheck disable=SC2174
mkdir -p -m 0700 "$TOOLS_TMPDIR"
export TMPDIR="$TOOLS_TMPDIR"
fingerprint="$(cat "$SCRIPT_DIR/bootstrap.sh" "$SCRIPT_DIR/install.py" \
	"$REPO_ROOT/MODULE.bazel" "$SCRIPT_DIR"/browser/*.sha256 "$SCRIPT_DIR"/browser/*.json "$REPO_ROOT/bazel/tools/tools.lock.json" "$REPO_ROOT/package.json" \
	"$REPO_ROOT/projects/jomcgi-site/web/package.json" | sha256sum)"
# The deployed prompt opts in together with the SDK download policy.
with_go=false
case "${1:-}" in
--require-go | --require-browser) with_go=true ;;
esac
TOOLS_ROOT="$TOOLS_BASE/${fingerprint%% *}-$with_go"

smoke() {
	local root="$1" tool
	for tool in node pnpm prettier ruff shfmt gofumpt buildifier shellcheck; do
		"$root/bin/$tool" --version >/dev/null || return 1
	done
	"$root/bin/helm" version --short >/dev/null || return 1
	if "$with_go"; then "$root/bin/go" version >/dev/null || return 1; fi
	"$root/bin/crane" version >/dev/null || return 1
	"$root/bin/astryx" --version >/dev/null || return 1
	"$root/bin/grep" --version >/dev/null || return 1
	"$root/bin/python3" -c 'import pytest, yaml' || return 1
	"$root/bin/pytest" --version >/dev/null || return 1
	"$root/bin/node" -e 'if (!process.versions.node.startsWith("22.")) process.exit(1); new Intl.Collator("en")' || return 1
	printf '<h1>{1+2}</h1>\n' |
		"$root/bin/prettier" --config "$REPO_ROOT/bazel/tools/format/prettier.config.cjs" \
			--parser svelte >/dev/null || return 1
}

if [[ ! -f "$TOOLS_ROOT/.complete" ]] || ! smoke "$TOOLS_ROOT"; then
	stage="$(mktemp -d "$TOOLS_BASE/.install.XXXXXX")"
	trap 'rm -rf "$stage"' EXIT
	# APK verifies the indexes and packages with the harness image's Alpine
	# keys. Install in a private root without chown, hooks or root privileges.
	# The v3.22 repositories supply security fixes within the Node 22 stream.
	printf '%s\n' \
		https://dl-cdn.alpinelinux.org/alpine/v3.22/main \
		https://dl-cdn.alpinelinux.org/alpine/v3.22/community >"$stage/repositories"
	apk --root "$stage/runtime" --initdb --no-cache --no-scripts --no-commit-hooks \
		--keys-dir /etc/apk/keys --repositories-file "$stage/repositories" \
		--arch x86_64 add --no-chown 'nodejs~22' npm python3 py3-pip py3-pytest py3-yaml grep
	mkdir -p "$stage/bin"
	# Use the APK root's libraries only for its own executables. Do not change
	# the harness/git library search path or replace its CA certificates.
	for tool in node python3 grep; do
		cat >"$stage/bin/$tool" <<'WRAPPER'
#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
export LD_LIBRARY_PATH="$root/runtime/usr/lib:$root/runtime/lib"
if [[ "$(basename "$0")" == node ]]; then
	# Alpine's ICU data must resolve inside this relocated runtime.
	icu_data=("$root"/runtime/usr/share/icu/*)
	export ICU_DATA="${icu_data[0]}"
fi
binary="$root/runtime/usr/bin/$(basename "$0")"
if [[ ! -x "$binary" ]]; then
	# Alpine packages GNU grep under /bin.
	binary="$root/runtime/bin/$(basename "$0")"
fi
exec "$binary" "$@"
WRAPPER
		chmod 0755 "$stage/bin/$tool"
	done
	# Alpine installs pytest as a module only; the prompt and docs call the
	# pytest command, so run the module with the runtime's Python.
	cat >"$stage/bin/pytest" <<'WRAPPER'
#!/usr/bin/env bash
set -euo pipefail
exec "$(cd "$(dirname "$0")" && pwd)/python3" -m pytest "$@"
WRAPPER
	chmod 0755 "$stage/bin/pytest"
	PATH="$stage/bin:$PATH" "$stage/bin/python3" "$SCRIPT_DIR/install.py" "$REPO_ROOT" "$stage"
	if "$with_go"; then
		# Reuse the Linux amd64 SDK archive pinned for the audit sandbox.
		go_url="$(sed -n 's/^    go_url = "\([^"]*\)",$/\1/p' "$REPO_ROOT/MODULE.bazel")"
		go_sha256="$(sed -n 's/^    go_sha256 = "\([0-9a-f]*\)",$/\1/p' "$REPO_ROOT/MODULE.bazel")"
		if ! wget -q -O "$stage/go.tar.gz" "$go_url"; then
			# Policy sync can trail the prompt. Publish the core environment
			# while keeping the required SDK install retryable.
			bash "$SCRIPT_DIR/bootstrap.sh"
			echo "SDK download failed; retry bootstrap after download access is available" >&2
			exit 1
		fi
		(cd "$stage" && printf '%s  go.tar.gz\n' "$go_sha256" | sha256sum -c -)
		tar -xzf "$stage/go.tar.gz" -C "$stage"
		rm "$stage/go.tar.gz"
		ln -s ../go/bin/go "$stage/bin/go"
	fi
	smoke "$stage"
	touch "$stage/.complete"
	# A failed refresh never becomes the active cache. Each actor has its own
	# writable home; bootstrap runs once before work starts.
	rm -rf "$TOOLS_ROOT"
	mv "$stage" "$TOOLS_ROOT"
	trap - EXIT
fi

# Source this in each command shell; no direnv or shell startup edits needed.
# Keep PATH expansion for the shell that sources env.sh.
# shellcheck disable=SC2016 # Expand PATH when the caller sources env.sh.
printf 'export PATH=%q:"$PATH"\n' "$TOOLS_ROOT/bin:$REPO_ROOT/bazel/tools/ci" >"$TOOLS_BASE/env.sh"
printf 'export FACTORY_SANDBOX_GO=%s\n' "$with_go" >>"$TOOLS_BASE/env.sh"
printf 'export TMPDIR=%q\n' "$TOOLS_TMPDIR" >>"$TOOLS_BASE/env.sh"
echo "Local tools ready. Source $TOOLS_BASE/env.sh in each shell."
echo "Run ci lint, ci regen, ci ratchet and scoped helm/pytest checks; PR CI runs remote tests."

# Browser downloads can fail independently of the published core toolchain.
install_browser() (
	set -e
	stage="$(mktemp -d "$TOOLS_BASE/.browser.XXXXXX")"
	trap 'rm -rf "$stage"' EXIT
	mkdir -p "$stage/bin"
	printf '%s\n' \
		https://dl-cdn.alpinelinux.org/alpine/v3.22/main \
		https://dl-cdn.alpinelinux.org/alpine/v3.22/community >"$stage/repositories"
	read -r _ package <"$SCRIPT_DIR/browser/package.sha256"
	local release="https://github.com/jomcgi-org/homelab/releases/download/factory-toolchain-${package%.apk}"
	local upstream="https://dl-cdn.alpinelinux.org/alpine/v3.22/community/x86_64"
	# The upstream URL also supports CI before the release is first published.
	wget -q -O "$stage/$package" "$release/$package" ||
		wget -O "$stage/$package" "$upstream/$package"
	(cd "$stage" && sha256sum -c "$SCRIPT_DIR/browser/package.sha256")
	apk --root "$stage/runtime" --initdb --no-cache --no-scripts --no-commit-hooks \
		--keys-dir /etc/apk/keys --repositories-file "$stage/repositories" \
		--arch x86_64 add --force-non-repository --no-chown "$stage/$package" font-dejavu
	rm "$stage/$package"
	(cd "$stage/runtime" && sha256sum -c "$SCRIPT_DIR/browser/chromium.sha256")
	cp "$SCRIPT_DIR"/browser/package*.json "$stage/"
	"$TOOLS_ROOT/bin/node" "$TOOLS_ROOT/runtime/usr/lib/node_modules/npm/bin/npm-cli.js" ci --prefix "$stage" --ignore-scripts --no-audit --no-fund
	cat >"$stage/bin/playwright-cli" <<'WRAPPER'
#!/usr/bin/env bash
set -eu
root="$(cd "$(dirname "$0")/.." && pwd)"
export PATH="$root/bin:$PATH"
exec node "$root/node_modules/@playwright/cli/playwright-cli.js" "$@"
WRAPPER
	cat >"$stage/bin/chromium" <<'WRAPPER'
#!/usr/bin/env bash
set -eu
root="$(cd "$(dirname "$0")/.." && pwd)/runtime"
export LD_LIBRARY_PATH="$root/usr/lib:$root/lib:$root/usr/lib/chromium:$root/usr/lib/pulseaudio"
export FONTCONFIG_PATH="$root/etc/fonts"
export FONTCONFIG_SYSROOT="$root"
exec "$root/usr/lib/chromium/chrome" "$@"
WRAPPER
	chmod 0755 "$stage/bin/"{chromium,playwright-cli}
	PATH="$TOOLS_ROOT/bin:$PATH" "$stage/bin/playwright-cli" --version
	"$stage/bin/chromium" --version
	mv "$stage" "$TOOLS_ROOT/browser"
)

if ! "$TOOLS_ROOT/browser/bin/chromium" --version >/dev/null 2>&1 ||
	! PATH="$TOOLS_ROOT/bin:$PATH" "$TOOLS_ROOT/browser/bin/playwright-cli" --version >/dev/null 2>&1; then
	rm -rf "$TOOLS_ROOT/browser"
	set +e
	install_browser
	browser_status=$?
	set -e
	if ((browser_status)); then
		echo "Browser installation failed. Core tools are ready; rerun bootstrap to retry." >&2
		[[ "${1:-}" != --require-browser ]] || exit "$browser_status"
		exit 0
	fi
fi
# shellcheck disable=SC2016 # Expand PATH when the caller sources env.sh.
printf 'export PATH=%q:"$PATH"\n' "$TOOLS_ROOT/browser/bin" >>"$TOOLS_BASE/env.sh"
