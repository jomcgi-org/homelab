#!/usr/bin/env bash
set -euo pipefail
cd /work
tar -xf -
pnpm install --frozen-lockfile --ignore-scripts --reporter=silent >&2
pnpm --dir projects/jomcgi-site/web build >&2
dist=projects/jomcgi-site/web/dist
mkdir -p "$dist/data/factory"
cp -R projects/factory-storyboard/fixtures/{manifest.json,experiments.json,objects} "$dist/data/factory/"
node --input-type=module - "$dist" <<'JS'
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
files.sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0);
process.stdout.write(JSON.stringify(files));
JS
