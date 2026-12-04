#!/usr/bin/env bash
set -euo pipefail
# Run with gh authenticated to publish release assets for this repository.
manifest="$(cd "$(dirname "$0")" && pwd)/browser/package.sha256"
repo=jomcgi-org/homelab
commit="$(git rev-parse HEAD)"
# A publisher can also seed the release from a previously downloaded APK.
archive=""
if (( $# )); then
	archive="$(realpath "$1")"
fi
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$work"
read -r _ package <"$manifest"
tag="factory-toolchain-${package%.apk}"
if ! gh release download "$tag" --repo "$repo" --pattern "$package"; then
	if [[ -n "$archive" ]]; then
		cp "$archive" "$package"
	else
		curl --fail --location --retry 3 --output "$package" "https://dl-cdn.alpinelinux.org/alpine/v3.22/community/x86_64/$package"
	fi
	sha256sum -c "$manifest"
	if gh release view "$tag" --repo "$repo" >/dev/null; then
		gh release upload "$tag" "$package" --repo "$repo"
	else
		gh release create "$tag" "$package" --repo "$repo" --target "$commit" --latest=false --title "${package%.apk}" --notes "Signed Alpine x86_64 package for the factory toolchain."
	fi
	rm "$package"
	gh release download "$tag" --repo "$repo" --pattern "$package"
fi
sha256sum -c "$manifest"
