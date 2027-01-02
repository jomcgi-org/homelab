// Checks that the public site serves this release. The PostSync Job runs it
// after each deploy.
// Usage: check.mjs <origin> [dist]
//
// A deploy, and a new custom domain more so, takes time to reach every edge
// location. So the check repeats until it passes or CHECK_SECONDS end.
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

const [origin, dist = "/app/site/dist"] = process.argv.slice(2);
assert.ok(origin, "usage: check.mjs <origin> [dist]");
const deadline = Date.now() + Number(process.env.CHECK_SECONDS ?? 300) * 1000;
const PAUSE = 10_000;

const ROUTES = [
  "/",
  "/architecture/",
  "/security/",
  "/cli/",
  "/providers/",
  "/performance/",
  "/multi-repo/",
  // The pinned commit can have no docs/api.md. Then the build has no such page.
  ...(existsSync(join(dist, "api/index.html")) ? ["/api/"] : []),
];
const WITH_DIAGRAMS = ["/architecture/", "/security/"];

const built = (path) => readFileSync(join(dist, path));
const [, policy] = built("_headers")
  .toString()
  .match(/Content-Security-Policy: (.+)/);
const styles = readdirSync(join(dist, "assets")).filter((name) =>
  name.endsWith(".css"),
);
assert.equal(styles.length, 1, `one stylesheet in the build: ${styles}`);
const style = `/assets/${styles[0]}`;

/**
 * Normalizes a page by removing trailing <script> tags that Cloudflare injects
 * immediately before </body> (such as Web Analytics), keeping <head>,
 * navigation, metadata, <main> and diagrams intact for exact comparison.
 */
const normalizePage = (html) =>
  html
    .toString()
    .replace(/(?:\s*<script\b[^>]*>[\s\S]*?<\/script>)+\s*(<\/body>)/i, "\n$1");

const mainOf = (html) =>
  html.toString().match(/<main\b[^>]*>([\s\S]*)<\/main>/)?.[1] ?? "";

const stylesOf = (html) => [
  ...new Set(html.toString().match(/\/assets\/[\w.-]+\.css\b/g) ?? []),
];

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
  assert.deepEqual(stylesOf(page.body), [style], `${path}: stylesheet`);
  // assert.ok, because a diff of two whole pages does not help in a log.
  assert.ok(
    normalizePage(page.body) === normalizePage(built(file)),
    `${path}: the page is not of this release`,
  );
  assert.equal(
    page.headers.get("content-security-policy"),
    policy,
    `${path}: Content-Security-Policy`,
  );
  assert.equal(
    page.headers.get("x-content-type-options"),
    "nosniff",
    `${path}: X-Content-Type-Options`,
  );
}

async function check() {
  for (const path of ROUTES) {
    const page = await get(path);
    assert.equal(page.status, 200, `${path}: status`);
    if (WITH_DIAGRAMS.includes(path))
      assert.match(mainOf(page.body), /<svg\b/, `${path}: no diagram`);
    checkRelease(path, page, `${path.slice(1)}index.html`);
  }

  const css = await get(style);
  assert.equal(css.status, 200, `${style}: status`);
  assert.ok(
    css.body.equals(built(style)),
    `${style}: bytes differ from the build`,
  );

  // The Workers asset server answers 307 here.
  const bare = await get("/architecture");
  assert.ok(
    [301, 307, 308].includes(bare.status),
    `/architecture: ${bare.status}`,
  );
  assert.equal(
    new URL(
      bare.headers.get("location") ?? "",
      new URL("/architecture", origin),
    ).href,
    new URL("/architecture/", origin).href,
    "/architecture: Location",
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
