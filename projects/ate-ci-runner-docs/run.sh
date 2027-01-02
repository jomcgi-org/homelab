#!/usr/bin/env bash
# Deploys the built pages of the image as an assets-only Worker. wrangler writes
# .wrangler/ under its working directory, and the root filesystem is read-only,
# so it runs from a copy in /tmp.
#
# Env: CLOUDFLARE_API_TOKEN, CLOUDFLARE_ACCOUNT_ID, and RELEASE (chart version
# and image digest), which labels the deployment. The SITE_SRC, SITE_DIR and
# WRANGLER_BIN overrides exist for run_test.sh.
set -o errexit -o nounset -o pipefail

SITE_SRC="${SITE_SRC:-/app/site}"
SITE_DIR="${SITE_DIR:-/tmp/site}"
WRANGLER_BIN="${WRANGLER_BIN:-/app/projects/jomcgi-site/wrangler/wrangler}"

rm -rf "$SITE_DIR"
cp -R "$SITE_SRC" "$SITE_DIR"
cd "$SITE_DIR"
exec "$WRANGLER_BIN" deploy --config "$SITE_DIR/wrangler.jsonc" \
	--message "ate-ci-runner-docs ${RELEASE:-manual}"
