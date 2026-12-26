#!/usr/bin/env bash
# Run the published release, observer, Envoy, and fixture on loopback.
set -euo pipefail
work="$TEST_TMPDIR"
cp -RL "$(dirname "$1")"/. "$work/otp/"
"$work/otp/Install" -minimal "$work/otp" >/dev/null
tar -xf "$2" -C "$work"
export PATH="$work/otp/bin:$PATH" HOME="$work" LANG=C.UTF-8
export RELEASE_TMP="$work/reltmp" RELEASE_DISTRIBUTION=none ERL_CRASH_DUMP_BYTES=0
mkdir -p "$RELEASE_TMP"
release="$work/opt/session_mesh/bin/session_mesh"
export MESH_CONFIG="$work/mesh.yaml" MESH_POLICY="$work/policy.yaml"
cat >"$MESH_CONFIG" <<'YAML'
wedges:
  ingress: {enabled: true, sandbox_domain: apps.localhost, auth_host: auth.bench.invalid, interstitial_enabled: false}
extensions:
  meter: {enabled: true, charge_token_mint_zones: [client]}
adapters:
  runtime: {transport: grpc, endpoint: "127.0.0.1:8081"}
  meter: {transport: grpc, endpoint: "127.0.0.1:8081"}
YAML
cat >"$MESH_POLICY" <<'YAML'
version: 1
tenants:
  bench:
    rules:
      - {from_zone: client, to_zone: sandbox, capabilities: [discover, route]}
      - {from_zone: client, to_zone: client, capabilities: [discover, route]}
YAML
"$release" eval 'IO.write(Mesh.Ingress.EnvoyBootstrap.yaml())' >"$work/envoy.yaml"
export NODE=test IMAGE=fixture BENCH_SCRIPT="$PWD/$5"
ERL_FLAGS=$(sed -n '/^flags:/ {n;p;}' "$6")
export ERL_FLAGS
"$release" start &
mesh=$!
"$3" -c "$work/envoy.yaml" --concurrency 2 --disable-hot-restart -l error &
envoy=$!
sed -e 's/fixture.session-mesh-bench.svc/127.0.0.1/g' -e 's/LOGICAL_DNS/STATIC/' "$7" >"$work/baseline.yaml"
"$3" -c "$work/baseline.yaml" --concurrency 2 --disable-hot-restart --base-id 1 -l error &
baseline=$!
trap 'kill "$mesh" "$envoy" "$baseline" 2>/dev/null || true' EXIT
"$4" smoke
