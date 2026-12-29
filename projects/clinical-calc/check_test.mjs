// Runs check.mjs against a local server that answers as the Workers asset
// server does, on the real build, then with one fault at a time.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const dist = resolve(process.env.SITE_DIST ?? "web/dist");
const [, policy] = readFileSync(join(dist, "_headers"), "utf8").match(
  /Content-Security-Policy: (.+)/,
);
const engine = `/assets/${readdirSync(join(dist, "assets")).find((name) => name.endsWith(".wasm"))}`;

function answer(path) {
  const headers = {
    "content-security-policy": policy,
    "x-content-type-options": "nosniff",
    "content-type": "text/html; charset=utf-8",
  };
  const page = path.endsWith("/");
  const file = join(dist, page ? `${path}index.html` : path);
  if (!page && existsSync(join(file, "index.html")))
    return { status: 307, headers: { location: `${path}/` }, body: "" };
  if (!existsSync(file))
    return { status: 404, headers, body: readFileSync(join(dist, "404.html")) };
  if (!page) headers["content-type"] = "application/octet-stream";
  return { status: 200, headers, body: readFileSync(file) };
}

/** Runs the check once. `fault` changes the answer for a path. */
async function run(fault = () => {}) {
  const server = createServer((request, response) => {
    const reply = answer(request.url);
    fault(request.url, reply);
    response.writeHead(reply.status, reply.headers).end(reply.body);
  });
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  try {
    const child = spawn(
      process.execPath,
      [
        fileURLToPath(new URL("./check.mjs", import.meta.url)),
        `http://127.0.0.1:${server.address().port}`,
        dist,
      ],
      { env: { ...process.env, CHECK_SECONDS: "0" } },
    );
    let output = "";
    child.stdout.on("data", (chunk) => (output += chunk));
    child.stderr.on("data", (chunk) => (output += chunk));
    const code = await new Promise((done) => child.on("close", done));
    return { code, output };
  } finally {
    server.close();
  }
}

test("passes on the build", async () => {
  const { code, output } = await run();
  assert.equal(code, 0, output);
  assert.match(output, /this release is live/);
});

/** A fault on one path. */
const on = (path, change) => (url, reply) => {
  if (url === path) change(reply);
};
for (const [name, fault, message] of [
  [
    "a page with status 500",
    on("/docs/", (r) => (r.status = 500)),
    /\/docs\/: status/,
  ],
  ["an empty page", on("/", (r) => (r.body = "")), /\/: empty page/],
  [
    "a page of another release",
    on("/docs/api/", (r) => {
      r.body = r.body
        .toString()
        .replaceAll(/\/assets\/[\w.-]+\.js/g, "/assets/old-12345678.js");
    }),
    /\/docs\/api\/: the page is not of this release/,
  ],
  [
    "no Content-Security-Policy",
    on("/", (r) => delete r.headers["content-security-policy"]),
    /\/: the engine cannot start/,
  ],
  [
    "a weaker Content-Security-Policy",
    on(
      "/",
      (r) =>
        (r.headers["content-security-policy"] =
          "script-src * 'wasm-unsafe-eval'"),
    ),
    /\/: Content-Security-Policy/,
  ],
  [
    "no nosniff",
    on("/", (r) => delete r.headers["x-content-type-options"]),
    /\/: X-Content-Type-Options/,
  ],
  ["no engine", on(engine, (r) => (r.status = 404)), /\.wasm: status/],
  [
    "HTML in place of the engine",
    on(engine, (r) => (r.body = "<!doctype html>")),
    /not WebAssembly/,
  ],
  [
    "another engine",
    on(engine, (r) => (r.body = Buffer.concat([r.body, Buffer.from([0])]))),
    /bytes differ from the build/,
  ],
  ["no redirect of /docs", on("/docs", (r) => (r.status = 200)), /\/docs: 200/],
  [
    "a redirect to another host",
    on("/docs", (r) => (r.headers.location = "https://example.com/docs/")),
    /\/docs: Location/,
  ],
  [
    "200 for an unknown path",
    on("/no-such-page", (r) => (r.status = 200)),
    /\/no-such-page: status/,
  ],
  [
    "the 404 page of another host",
    on("/no-such-page", (r) => (r.body = "<h1>Not found</h1>")),
    /\/no-such-page: the page is not of this release/,
  ],
])
  test(`fails on ${name}`, async () => {
    const { code, output } = await run(fault);
    assert.equal(code, 1, output);
    assert.match(output, message);
  });
