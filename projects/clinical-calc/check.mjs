// Checks that the public site serves this release. The PostSync Job runs it
// after each deploy.
// Usage: check.mjs <origin> [dist]
//
// A deploy, and a new custom domain more so, takes time to reach every edge
// location. So the check repeats until it passes or CHECK_SECONDS end.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

const [origin, dist = "/app/site/web/dist"] = process.argv.slice(2);
assert.ok(origin, "usage: check.mjs <origin> [dist]");
const deadline = Date.now() + Number(process.env.CHECK_SECONDS ?? 300) * 1000;
const PAUSE = 10_000;

const built = (path) => readFileSync(join(dist, path));
const [, policy] = built("_headers")
  .toString()
  .match(/Content-Security-Policy: (.+)/);
const engines = readdirSync(join(dist, "assets")).filter((name) =>
  name.endsWith(".wasm"),
);
assert.equal(engines.length, 1, `one engine in the build: ${engines}`);
const [engine] = engines;

/**
 * The hashed files that a page names. They identify its release, and an HTML
 * change that Cloudflare makes, such as an analytics tag, does not matter.
 */
const assetsOf = (html) =>
  [
    ...new Set(html.toString().match(/\/assets\/[\w.-]+\.(?:js|css)\b/g) ?? []),
  ].sort();

async function get(path) {
  const response = await fetch(new URL(path, origin), {
    redirect: "manual",
    headers: { "cache-control": "no-cache" },
    signal: AbortSignal.timeout(15_000),
  });
  return {
    status: response.status,
    headers: response.headers,
    body: Buffer.from(await response.arrayBuffer()),
  };
}

function checkRelease(path, page, file) {
  assert.match(page.headers.get("content-type") ?? "", /^text\/html\b/, path);
  assert.ok(page.body.length > 0, `${path}: empty page`);
  assert.deepEqual(
    assetsOf(page.body),
    assetsOf(built(file)),
    `${path}: the page is not of this release`,
  );
}

async function check() {
  const scripts = new Set();
  for (const [path, file] of [
    ["/", "index.html"],
    ["/docs/", "docs/index.html"],
    ["/docs/api/", "docs/api/index.html"],
  ]) {
    const page = await get(path);
    assert.equal(page.status, 200, `${path}: status`);
    checkRelease(path, page, file);
    const csp = page.headers.get("content-security-policy") ?? "";
    assert.match(csp, /'wasm-unsafe-eval'/, `${path}: the engine cannot start`);
    assert.equal(csp, policy, `${path}: Content-Security-Policy`);
    assert.equal(
      page.headers.get("x-content-type-options"),
      "nosniff",
      `${path}: X-Content-Type-Options`,
    );
    for (const asset of assetsOf(page.body))
      if (asset.endsWith(".js")) scripts.add(asset);
  }

  // The script names the engine, and the engine must be the one of this build.
  const code = [];
  for (const path of scripts) {
    const script = await get(path);
    assert.equal(script.status, 200, `${path}: status`);
    code.push(script.body.toString());
  }
  assert.ok(
    code.some((text) => text.includes(engine)),
    `no script names ${engine}`,
  );
  const wasm = await get(`/assets/${engine}`);
  assert.equal(wasm.status, 200, `${engine}: status`);
  assert.equal(
    wasm.body.subarray(0, 4).toString("latin1"),
    "\0asm",
    `${engine}: not WebAssembly`,
  );
  assert.ok(
    wasm.body.equals(built(`assets/${engine}`)),
    `${engine}: bytes differ from the build`,
  );

  // The Workers asset server answers 307 here.
  const bare = await get("/docs");
  assert.ok([301, 307, 308].includes(bare.status), `/docs: ${bare.status}`);
  assert.equal(
    new URL(bare.headers.get("location") ?? "", new URL("/docs", origin)).href,
    new URL("/docs/", origin).href,
    "/docs: Location",
  );

  const missing = "/no-such-page";
  const page = await get(missing);
  assert.equal(page.status, 404, `${missing}: status`);
  checkRelease(missing, page, "404.html");
  assert.match(page.body.toString(), /<h1>Page not found<\/h1>/, missing);
}

for (;;) {
  try {
    await check();
    console.log(`verified ${origin}: this release is live`);
    break;
  } catch (error) {
    const reason = [error.message, error.cause?.message]
      .filter(Boolean)
      .join(": ");
    if (Date.now() + PAUSE > deadline) {
      console.error(`${origin} does not serve this release: ${reason}`);
      process.exitCode = 1;
      break;
    }
    console.log(`not yet: ${reason}`);
    await sleep(PAUSE);
  }
}
