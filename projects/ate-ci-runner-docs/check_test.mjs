// Runs check.mjs against a local server that answers as the Workers asset
// server does, on the real build, then with one fault at a time.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const dist = resolve(process.env.SITE_DIST ?? "dist");
const [, policy] = readFileSync(join(dist, "_headers"), "utf8").match(
  /Content-Security-Policy: (.+)/,
);
const style = `/assets/${readdirSync(join(dist, "assets")).find((name) => name.endsWith(".css"))}`;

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
  if (!page) headers["content-type"] = "text/css; charset=utf-8";
  return { status: 200, headers, body: readFileSync(file) };
}

// The build has the API reference only when the pinned commit has docs/api.md.
const api = existsSync(join(dist, "api/index.html")) ? ["/api/"] : [];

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

test("passes with an analytics tag from Cloudflare", async () => {
  const { code, output } = await run((url, reply) => {
    if (url.endsWith("/"))
      reply.body = reply.body
        .toString()
        .replace("</body>", "<script defer></script></body>");
  });
  assert.equal(code, 0, output);
});

/** A fault on one path. */
const on = (path, change) => (url, reply) => {
  if (url === path) change(reply);
};
/** A change to the text of a page. */
const edit = (from, to) => (reply) => {
  const before = reply.body.toString();
  reply.body = before.replaceAll(from, to);
  assert.notEqual(reply.body, before);
};
for (const [name, fault, message] of [
  ...[
    "/",
    "/architecture/",
    "/security/",
    "/cli/",
    "/providers/",
    "/performance/",
    "/multi-repo/",
    ...api,
  ].map((path) => [
    `status 500 for ${path}`,
    on(path, (r) => (r.status = 500)),
    new RegExp(`${path}: status`),
  ]),
  ["an empty page", on("/", (r) => (r.body = "")), /\/: empty page/],
  [
    "a page with the stylesheet of another release",
    on("/cli/", edit(/\/assets\/style\.\w+\.css/g, "/assets/style.0.css")),
    /\/cli\/: stylesheet/,
  ],
  [
    "a page with other text",
    on("/multi-repo/", edit("</main>", "<p>old</p></main>")),
    /\/multi-repo\/: the page is not of this release/,
  ],
  [
    "a page with stale navigation",
    on("/", edit("Architecture</a>", "Old Architecture</a>")),
    /\/: the page is not of this release/,
  ],
  [
    "a page with the old name of a page in its navigation",
    on("/cli/", edit("Sizing and multiple repos", "Multiple repositories")),
    /\/cli\/: the page is not of this release/,
  ],
  [
    "a page without the menus of its header",
    on("/providers/", edit(/<details class="menu[\s\S]*?<\/details>/g, "")),
    /\/providers\/: the page is not of this release/,
  ],
  [
    "a table without the names of its columns",
    on("/performance/", edit(/ data-label="[^"]*"/g, "")),
    /\/performance\/: the page is not of this release/,
  ],
  [
    "a diagram with the old name of its source",
    on("/architecture/", edit("Mermaid source", "Diagram as text")),
    /\/architecture\/: the page is not of this release/,
  ],
  [
    "a page with stale canonical metadata",
    on(
      "/cli/",
      edit(
        "https://ate-ci-runner.jomcgi.dev/cli/",
        "https://ate-ci-runner.jomcgi.dev/old/",
      ),
    ),
    /\/cli\/: the page is not of this release/,
  ],
  [
    "a page without its diagrams",
    on("/architecture/", edit(/<svg[\s\S]*?<\/svg>/g, "")),
    /\/architecture\/: no diagram/,
  ],
  [
    "a security page without its diagram",
    on("/security/", edit(/<svg[\s\S]*?<\/svg>/g, "")),
    /\/security\/: no diagram/,
  ],
  [
    "no Content-Security-Policy",
    on("/", (r) => delete r.headers["content-security-policy"]),
    /\/: Content-Security-Policy/,
  ],
  [
    "a weaker Content-Security-Policy",
    on(
      "/",
      (r) => (r.headers["content-security-policy"] = "default-src 'self'"),
    ),
    /\/: Content-Security-Policy/,
  ],
  [
    "no nosniff",
    on("/", (r) => delete r.headers["x-content-type-options"]),
    /\/: X-Content-Type-Options/,
  ],
  ["no stylesheet", on(style, (r) => (r.status = 404)), /\.css: status/],
  [
    "another stylesheet",
    on(style, (r) => (r.body = "body {}")),
    /bytes differ from the build/,
  ],
  [
    "no redirect of /architecture",
    on("/architecture", (r) => (r.status = 200)),
    /\/architecture: 200/,
  ],
  [
    "a redirect to another host",
    on(
      "/architecture",
      (r) => (r.headers.location = "https://example.com/architecture/"),
    ),
    /\/architecture: Location/,
  ],
  [
    "200 for an unknown path",
    on("/no-such-page", (r) => (r.status = 200)),
    /\/no-such-page: status/,
  ],
  [
    "the 404 page of another host",
    on("/no-such-page", (r) => (r.body = "<h1>Not found</h1>")),
    /\/no-such-page: stylesheet/,
  ],
])
  test(`fails on ${name}`, async () => {
    const { code, output } = await run(fault);
    assert.equal(code, 1, output);
    assert.match(output, message);
  });
