#!/usr/bin/env bash
set -euo pipefail
pr=${1:?usage: upload.sh PR_NUMBER}
[[ $pr =~ ^[1-9][0-9]*$ ]]
cd "$(git rev-parse --show-toplevel)"
sha=$(git rev-parse HEAD)
tmp=$(mktemp -d)
trap '[[ -z ${forward:-} ]] || kill "$forward" 2>/dev/null || true; rm -rf "$tmp"' EXIT
cd "$tmp"
ssh -o BatchMode=yes site-preview-builder "build $pr $sha" >signed
IFS= read -r signature <signed
[[ $signature =~ ^[A-Za-z0-9+/=]+$ ]]
tail -n +2 signed >bundle.json
kubectl -n jomcgi-site-dev port-forward --address 127.0.0.1 pod/site-preview-0 :8787 >forward.log &
forward=$!
for ((i = 0; i < 100; i++)); do
	port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) -> 8787$/\1/p' forward.log)
	[[ -z $port ]] || break
	kill -0 "$forward"
	sleep 0.1
done
curl --fail-with-body --max-time 300 -H "X-Preview-Signature: $signature" --data-binary @bundle.json "http://127.0.0.1:${port:?port-forward failed}/$pr/$sha"
