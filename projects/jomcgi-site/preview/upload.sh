#!/usr/bin/env bash
set -euo pipefail
pr=${1:?usage: upload.sh PR_NUMBER}
[[ $pr =~ ^[1-9][0-9]*$ ]]
cd "$(git rev-parse --show-toplevel)"
sha=$(git rev-parse HEAD)
tmp=$(mktemp -d)
trap '[[ -z ${forward:-} ]] || kill "$forward" 2>/dev/null || true; rm -rf "$tmp"' EXIT
# Build the named commit without ignored, generated or untracked local data.
git archive "$sha" | tar -x -C "$tmp"
cd "$tmp"
pnpm install --frozen-lockfile --ignore-scripts --reporter=silent
pnpm --dir projects/jomcgi-site/web build
dist=projects/jomcgi-site/web/dist
mkdir -p "$dist/data/factory"
cp -R projects/factory-storyboard/fixtures/{manifest.json,objects} "$dist/data/factory/"
node --input-type=module - "$dist" >bundle.json <<'JS'
import {readdir, readFile} from "node:fs/promises";
import {staticPath} from "./projects/jomcgi-site/uploader/policy.mjs";
const root=process.argv[2];
const files=[];
async function walk(dir=""){
  for(const entry of await readdir(root+"/"+dir,{withFileTypes:true})){
    const name=dir+entry.name;
    if(entry.name.startsWith(".")) continue;
    if(entry.isDirectory()) await walk(name+"/");
    else if(entry.isFile() && staticPath(name)) files.push([name,(await readFile(root+"/"+name)).toString("base64")]);
  }
}
await walk();
process.stdout.write(JSON.stringify(files));
JS
kubectl -n jomcgi-site-dev port-forward --address 127.0.0.1 pod/site-preview-0 :8787 >forward.log &
forward=$!
for ((i = 0; i < 100; i++)); do
	port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) -> 8787$/\1/p' forward.log)
	[[ -z $port ]] || break
	kill -0 "$forward"
	sleep 0.1
done
curl --fail-with-body --max-time 300 --data-binary @bundle.json "http://127.0.0.1:${port:?port-forward failed}/$pr/$sha"
