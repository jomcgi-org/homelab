// Check that each public storyboard host serves a complete, valid snapshot.
// Run from a network that can reach the hosts.
import { createHash } from "node:crypto";
import { realpathSync } from "node:fs";
import { pathToFileURL } from "node:url";
import { validate } from "./schema/validate.ts";

const concurrency = 16;
/** A publisher run starts every five minutes and writes for up to three. The
 * mirror copies once a minute. After a missed run the manifest gets older. */
const mirrorAge = 10 * 60_000;

const tokenSeries = [
  "tokensPerShippedIssue",
  "weeklyCacheHitRate",
  "tokensByModel",
];

async function read(url) {
  const response = await fetch(url, {
    redirect: "error",
    signal: AbortSignal.timeout(15000),
  });
  if (response.status !== 200)
    throw new Error(`${url}: HTTP ${response.status}`);
  return Buffer.from(await response.arrayBuffer());
}

function* entries(manifest) {
  yield ["story", null, manifest.story];
  for (const kind of ["goal", "issue", "session"])
    for (const [id, path] of Object.entries(manifest[`${kind}s`]))
      yield [kind, id, path];
}

// The site shows "not available" for an object with an invalid field and for
// an object of another entry, so a digest alone does not prove that it renders.
async function object(manifestURL, [kind, id, path]) {
  const body = await read(new URL(path, manifestURL));
  if (
    path !== `objects/${createHash("sha256").update(body).digest("hex")}.json`
  )
    throw new Error(`digest mismatch: ${path}`);
  const value = JSON.parse(body);
  if (!validate(kind, value)) throw new Error(`invalid ${kind}: ${path}`);
  if (kind !== "story" && (kind === "issue" ? value.key : value.id) !== id)
    throw new Error(`not ${kind} ${id}: ${path}`);
  return value;
}

/** Reads a whole snapshot. Returns a summary, or throws on the first fault. */
export async function check(url, maxAge) {
  const manifest = JSON.parse(await read(url));
  if (!validate("manifest", manifest)) throw new Error("invalid v1 manifest");
  if (maxAge !== undefined) {
    const age = Date.now() - Date.parse(manifest.generatedAt);
    if (!Number.isFinite(age) || age < 0 || age > maxAge)
      throw new Error(`manifest generated at ${manifest.generatedAt}`);
  }
  let count = 0;
  let charts;
  // The readers share one generator, so the first fault stops all of them.
  const queue = entries(manifest);
  await Promise.all(
    Array.from({ length: concurrency }, async () => {
      for (const entry of queue) {
        const value = await object(url, entry);
        if (value.kind === "story") charts = value.charts;
        count += 1;
      }
    }),
  );
  const empty = tokenSeries.filter((name) => charts[name]?.length === 0);
  if (empty.length > 0)
    throw new Error(`token series with no point: ${empty.join(", ")}`);
  const points = Object.entries(charts).map(
    ([name, { length }]) => `${name} ${length}`,
  );
  return (
    `${count} objects from ${manifest.generatedAt}\n` +
    `  chart points: ${points.join(", ")}`
  );
}

const script = process.argv[1] && realpathSync(process.argv[1]);
if (script && import.meta.url === pathToFileURL(script).href) {
  for (const [url, maxAge] of [
    ["https://factory-data.jomcgi.dev/manifest.json", mirrorAge],
    ["https://next.jomcgi.dev/data/factory/manifest.json"],
    ["https://jomcgi.dev/data/factory/manifest.json"],
  ]) {
    if (maxAge === undefined && process.argv.includes("--mirror-only"))
      continue;
    try {
      console.log(`PASS ${url}: ${await check(url, maxAge)}`);
    } catch (error) {
      console.error(`FAIL ${url}: ${error.cause?.message ?? error.message}`);
      process.exitCode = 1;
    }
  }
}
