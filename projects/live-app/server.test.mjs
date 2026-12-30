// Runs the server with real folders, git and SQLite, and with local mock
// servers for the model broker and the mesh.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  createLiveAppServer,
  CSP,
  extractHtml,
  injectRuntime,
  isCanonicalPath,
  isWritablePath,
  optionsFromEnvironment,
  preflightHtml,
  sanitizeSummary,
} from "./server.mjs";

const ADMIN = { "x-mesh-user": "u_admin", "x-mesh-groups": "authentik Admins" };
const MEMBER = { "x-mesh-user": "u_member", "x-mesh-groups": "friends" };
const RUNTIME_TAG = '<script defer src="/_runtime/live-app.js"></script>';
const TRACE = "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01";
const page = (body) =>
  `<!doctype html>\n<html lang="en"><body>${body}</body></html>\n`;

function temporaryFolder(t) {
  const root = mkdtempSync(
    path.join(process.env.TEST_TMPDIR ?? os.tmpdir(), "live-app-"),
  );
  t.after(() => rmSync(root, { recursive: true, force: true }));
  return root;
}

async function listen(server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return server.address().port;
}

/** A request on node:http, which can send any path and any Host. */
function request(port, method, url, { headers = {}, body } = {}) {
  return new Promise((resolve, reject) => {
    const hasContentType = Object.keys(headers).some(
      (k) => k.toLowerCase() === "content-type",
    );
    const sendHeaders =
      body !== undefined && !hasContentType
        ? { "content-type": "application/json", ...headers }
        : headers;
    const req = http.request(
      {
        host: "127.0.0.1",
        port,
        method,
        path: url,
        headers: sendHeaders,
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("error", reject);
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          const json = /json/.test(res.headers["content-type"] ?? "")
            ? JSON.parse(text)
            : undefined;
          resolve({ status: res.statusCode, headers: res.headers, text, json });
        });
      },
    );
    req.on("error", reject);
    req.end(
      body === undefined || typeof body === "string"
        ? body
        : JSON.stringify(body),
    );
  });
}

async function startApp(t, options = {}) {
  const root = options.root ?? temporaryFolder(t);
  const appDir = path.join(root, "app");
  const dataDir = path.join(root, "data");
  const { root: _, ...rest } = options;
  const { server, close } = await createLiveAppServer({
    appDir,
    dataDir,
    ...rest,
  });
  t.after(close);
  const port = await listen(server);
  return {
    root,
    port,
    close,
    index: path.join(appDir, "public/index.html"),
    git: (...args) =>
      execFileSync("git", ["-C", appDir, ...args], {
        encoding: "utf8",
        env: { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null" },
      }).trim(),
    call: (method, url, headers, body) =>
      request(port, method, url, { headers, body }),
  };
}

/** Opens /_events and returns a reader that waits for the next event. */
async function openEvents(t, port, headers) {
  const events = [];
  const waiters = new Set();
  const req = http.get({
    host: "127.0.0.1",
    port,
    path: "/_events",
    headers,
    agent: false,
  });
  req.on("error", () => {});
  t.after(() => req.destroy());
  const [res] = await once(req, "response");
  res.on("error", () => {});
  res.setEncoding("utf8");
  let buffer = "";
  res.on("data", (chunk) => {
    buffer += chunk;
    const blocks = buffer.split("\n\n");
    buffer = blocks.pop();
    for (const block of blocks) {
      const event = /^event: (.+)$/m.exec(block)?.[1];
      if (!event) continue;
      events.push({ event, data: JSON.parse(/^data: (.+)$/m.exec(block)[1]) });
      for (const waiter of [...waiters]) waiter();
    }
  });
  return {
    res,
    events,
    close: () => req.destroy(),
    /** Takes the first event of the name that the filter accepts. */
    next(name, accept = () => true) {
      return new Promise((resolve, reject) => {
        const look = () => {
          const at = events.findIndex(
            ({ event, data }) => event === name && accept(data),
          );
          if (at < 0) return;
          clearTimeout(timer);
          waiters.delete(look);
          resolve(events.splice(at, 1)[0].data);
        };
        const timer = setTimeout(() => {
          waiters.delete(look);
          reject(new Error(`no ${name} event; got ${JSON.stringify(events)}`));
        }, 5000);
        waiters.add(look);
        look();
      });
    },
  };
}

/** A server that keeps each request and answers with `answer(body)`. */
async function startMock(t, answer) {
  const requests = [];
  const server = http.createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
    requests.push({
      method: req.method,
      url: req.url,
      headers: req.headers,
      body,
    });
    const { status = 200, json } = await answer(body);
    res.writeHead(status, { "content-type": "application/json" });
    res.end(JSON.stringify(json));
  });
  t.after(() => {
    server.close();
    server.closeAllConnections();
  });
  const port = await listen(server);
  return { requests, url: `http://127.0.0.1:${port}` };
}

const says = (text, extra = {}) => ({
  json: { type: "message", content: [{ type: "text", text }], ...extra },
});

// ---------- 1. Boundary ----------

test("a health probe needs no headers, and each other request needs a user", async (t) => {
  const app = await startApp(t, { publicHost: "app.example.test" });
  const host = { host: "app.example.test" };
  for (const [url, text] of [
    ["/healthz", "ok\n"],
    ["/readyz", "ready\n"],
  ]) {
    const probe = await app.call("GET", url);
    assert.equal(probe.status, 200);
    assert.equal(probe.text, text);
  }
  for (const url of [
    "/",
    "/_events",
    "/_versions",
    "/_api/me",
    "/_kit/kit.css",
  ])
    assert.equal((await app.call("GET", url, host)).status, 401, url);
  for (const user of ["", "a:b", "a b", "a, b"]) {
    const headers = { ...host, "x-mesh-user": user };
    assert.equal((await app.call("GET", "/", headers)).status, 401, user);
  }

  const wrongHost = { ...ADMIN, host: "other.example.test" };
  assert.equal((await app.call("GET", "/", wrongHost)).status, 421);
  for (const url of [
    "//",
    "/a/../b",
    "/%2e%2e/x",
    "/a%2fb",
    "/a\\b",
    "/%00",
    "/%zz",
    "/%61",
  ]) {
    const refused = await app.call("GET", url, { ...ADMIN, ...host });
    assert.equal(refused.status, 400, url);
    assert.equal(refused.headers["cache-control"], "no-store");
  }

  const home = await app.call("GET", "/", { ...MEMBER, ...host });
  assert.equal(home.status, 200);
  assert.equal(home.headers["content-security-policy"], CSP);
  assert.equal(home.headers["x-content-type-options"], "nosniff");
  assert.equal(home.headers["referrer-policy"], "no-referrer");
  assert.equal(home.headers["x-frame-options"], "SAMEORIGIN");
});

test("a request of another origin or of a service worker is refused", async (t) => {
  const app = await startApp(t);
  const host = `127.0.0.1:${app.port}`;
  const patch = { set: { a: 1 } };
  for (const origin of ["https://evil.example", "null", "not a url"]) {
    const headers = { ...ADMIN, host, origin };
    const refused = await app.call("PATCH", "/_api/state", headers, patch);
    assert.equal(refused.status, 403, origin);
    assert.equal(refused.json.error, "origin_not_allowed");
  }
  const same = { ...ADMIN, host, origin: `http://${host}` };
  assert.equal(
    (await app.call("PATCH", "/_api/state", same, patch)).status,
    200,
  );

  writeFileSync(path.join(path.dirname(app.index), "sw.js"), "self.x = 1;");
  const worker = { ...ADMIN, "service-worker": "script" };
  assert.equal((await app.call("GET", "/sw.js", worker)).status, 403);
  assert.equal((await app.call("GET", "/sw.js", ADMIN)).status, 200);
});

test("the relaxed modes name a user and do not make an admin", async (t) => {
  const dev = await startApp(t, { devUser: "joe" });
  const me = await dev.call("GET", "/_api/me");
  assert.deepEqual(me.json, {
    user: "joe",
    groups: [],
    isAdmin: false,
    routeId: null,
    hasChargeHandle: false,
  });
  const anonymous = await startApp(t, {
    requireMeshHeaders: false,
    allowAllAdmin: true,
  });
  const caller = (await anonymous.call("GET", "/_api/me")).json;
  assert.equal(caller.user, "anonymous");
  assert.equal(caller.isAdmin, true);
});

test("the variables make the options, and an empty one is the default", () => {
  assert.equal(optionsFromEnvironment({}).requireMeshHeaders, true);
  assert.equal(optionsFromEnvironment({}).egressAuthPlaceholder, false);
  const options = optionsFromEnvironment({
    LIVE_APP_REQUIRE_MESH_HEADERS: "false",
    LIVE_APP_ALLOW_ALL_ADMIN: "true",
    LIVE_APP_EGRESS_AUTH_PLACEHOLDER: "true",
    LIVE_APP_ADMIN_GROUPS: "a b, c",
    LIVE_APP_LLM_MODELS: "",
    LIVE_APP_STATE_URL: "http://state.test/v1/state",
    LIVE_APP_STATE_TOKEN_FILE: "/token",
    [["LIVE_APP_STATE", "TOKEN"].join("_")]: "t",
  });
  assert.equal(options.stateUrl, "http://state.test/v1/state");
  assert.equal(options.stateTokenFile, "/token");
  assert.equal(options.stateToken, "t");
  assert.equal(options.requireMeshHeaders, false);
  assert.equal(options.allowAllAdmin, true);
  assert.equal(options.egressAuthPlaceholder, true);
  assert.deepEqual(options.adminGroups, ["a b", "c"]);
  assert.equal("llmModels" in options, false);
});

test("the command starts the server and stops on SIGTERM", async (t) => {
  const root = temporaryFolder(t);
  const child = spawn(
    process.execPath,
    [fileURLToPath(new URL("server.mjs", import.meta.url))],
    {
      env: {
        ...process.env,
        LIVE_APP_DIR: path.join(root, "app"),
        LIVE_APP_DATA_DIR: path.join(root, "data"),
        LIVE_APP_HOST: "127.0.0.1",
        LIVE_APP_PORT: "0",
      },
      stdio: ["ignore", "pipe", "inherit"],
    },
  );
  t.after(() => child.kill("SIGKILL"));
  const [line] = await once(child.stdout.setEncoding("utf8"), "data");
  const port = Number(/:(\d+)\n/.exec(line)[1]);
  assert.equal((await request(port, "GET", "/healthz")).status, 200);
  assert.equal((await request(port, "GET", "/")).status, 401);
  child.kill("SIGTERM");
  assert.deepEqual(await once(child, "exit"), [0, null]);
});

test("the path rules take one spelling only", () => {
  for (const url of ["/", "/a/b.html", "/a%20b", "/a?x=../%2e"])
    assert.equal(isCanonicalPath(url), true, url);
  for (const url of ["", "a", "/a//b", "/./a", "/a#b", "/é", "/%C3", "/%7e"])
    assert.equal(isCanonicalPath(url), false, url);
  for (const file of ["public/index.html", "public/a/b.css", "public/x.y.js"])
    assert.equal(isWritablePath(file), true, file);
  for (const file of [
    "index.html",
    "public",
    "public/../server.mjs",
    "public/.git/config.txt",
    "public//a.js",
    "/public/a.js",
    "public/a\\b.js",
    "public/_kit/kit.css",
    "public/a.sh",
    "public/a.html\n",
  ])
    assert.equal(isWritablePath(file), false, file);
});

// ---------- 2. Files ----------

test("the kit, the runtime and the starter page load", async (t) => {
  const app = await startApp(t);
  const css = await app.call("GET", "/_kit/kit.css", MEMBER);
  assert.equal(css.status, 200);
  assert.match(css.headers["content-type"], /^text\/css/);
  assert.match(css.text, /@layer tokens/);
  const again = { ...MEMBER, "if-none-match": css.headers.etag };
  assert.equal((await app.call("GET", "/_kit/kit.css", again)).status, 304);
  const font = /url\("([\w.-]+\.woff2)"\)/.exec(css.text)[1];
  const moved = await app.call("GET", `/_kit/${font}`, MEMBER);
  assert.equal(moved.status, 302);
  assert.equal(
    moved.headers.location,
    `https://artifact.jomcgi.dev/_lib/${font}`,
  );
  assert.equal((await app.call("GET", "/_kit/x.woff2", MEMBER)).status, 404);

  const kit = await app.call("GET", "/_kit/kit.js", MEMBER);
  assert.match(kit.headers["content-type"], /^text\/javascript/);
  assert.match(kit.text, /globalThis\.Kit/);
  const runtime = await app.call("GET", "/_runtime/live-app.js", MEMBER);
  assert.match(runtime.text, /new EventSource\("\/_events"\)/);
  assert.doesNotThrow(() => new Function(runtime.text));

  const home = await app.call("GET", "/", MEMBER);
  assert.match(home.headers["content-type"], /^text\/html/);
  assert.match(home.text, /<title>Blank canvas \/ Live app<\/title>/);
  assert.match(home.text, /What should this page be\?/);
  assert.match(home.text, /Build page/);
  assert.match(home.text, /This app has not been built yet/);
  assert.match(home.text, /href="\/_versions" hidden/);
  assert.match(home.text, /class="spinner"/);
  assert.match(home.text, /prefers-reduced-motion: reduce/);
  assert.match(home.text, /role="timer"/);
  assert.equal(home.text.split(RUNTIME_TAG).length, 2);
  assert.ok(home.text.indexOf(RUNTIME_TAG) < home.text.indexOf("</body>"));
  assert.deepEqual(preflightHtml(readFileSync(app.index, "utf8")), {
    ok: true,
  });
  assert.equal(injectRuntime("<p>x"), `<p>x\n${RUNTIME_TAG}\n`);
});

test("the last closing tag is found in any case and after any character", () => {
  // "\u0130".toLowerCase() has two code units, so it moves an index.
  for (const text of ["x", "\u0130", "\u0130stanbul ".repeat(30)])
    for (const close of ["</body>", "</BODY>", "</BoDy>"]) {
      const before = `<body><script>f("</body>")</script>${text}`;
      assert.equal(
        injectRuntime(`${before}${close}</html>\n`),
        `${before}${RUNTIME_TAG}\n${close}</html>\n`,
      );
      for (const end of ["</html>", "</HTML>", "</HtMl>"]) {
        const page = `<html><!-- </html> -->${text}${close}${end}`;
        assert.equal(extractHtml(`\u0130: ${page}\nDone.`), `${page}\n`);
      }
    }
  assert.equal(injectRuntime("\u0130"), `\u0130\n${RUNTIME_TAG}\n`);
  assert.equal(extractHtml("</html> \u0130 <html>"), "");
});

test("the starter page has only token colours", () => {
  const starter = readFileSync(
    new URL("starter/public/index.html", import.meta.url),
    "utf8",
  );
  const style = /<style>([\s\S]*?)<\/style>/.exec(starter)[1];
  assert.doesNotMatch(style, /#[0-9a-f]{3,8}\b|rgb|hsl|gradient|shadow/i);
  assert.doesNotMatch(starter, /\p{Extended_Pictographic}|innerHTML/u);
});

test("a file outside public/ or a hidden file is not served", async (t) => {
  const app = await startApp(t);
  const publicDir = path.dirname(app.index);
  writeFileSync(path.join(app.root, "secret.txt"), "secret");
  symlinkSync(path.join(app.root, "secret.txt"), path.join(publicDir, "a.txt"));
  symlinkSync(app.root, path.join(publicDir, "out"));
  writeFileSync(path.join(publicDir, ".env.txt"), "secret");
  for (const url of ["/a.txt", "/out/secret.txt", "/.env.txt", "/_x", "/none"])
    assert.equal((await app.call("GET", url, ADMIN)).status, 404, url);
  assert.equal((await app.call("POST", "/", ADMIN, {})).status, 405);
});

// ---------- 3. Events ----------

test("the event stream sends presence, file changes and state", async (t) => {
  const app = await startApp(t);
  const first = await openEvents(t, app.port, ADMIN);
  assert.match(first.res.headers["content-type"], /^text\/event-stream/);
  const hello = await first.next("hello");
  assert.equal(hello.rev, 0);
  const alone = await first.next("presence");
  assert.equal(alone.count, 1);
  assert.equal(alone.users[0].user, "u_admin");
  assert.deepEqual(alone.users[0].groups, ["authentik Admins"]);
  assert.ok(Date.parse(alone.users[0].since));

  const second = await openEvents(t, app.port, MEMBER);
  await first.next("presence", ({ count }) => count === 2);
  second.close();
  await first.next("presence", ({ count }) => count === 1);

  const start = performance.now();
  writeFileSync(app.index, page("<p>one</p>"));
  const reload = await first.next("reload");
  t.diagnostic(`reload after ${Math.round(performance.now() - start)} ms`);
  assert.notEqual(reload.build, hello.build);

  // An editor writes a new file and renames it over the old one.
  for (const text of ["two", "three"]) {
    writeFileSync(`${app.index}.tmp`, page(`<p>${text}</p>`));
    renameSync(`${app.index}.tmp`, app.index);
    await first.next("reload");
  }
  // A new folder gets a watcher of its own.
  const folder = path.join(path.dirname(app.index), "deep");
  mkdirSync(folder);
  await first.next("reload");
  writeFileSync(path.join(folder, "a.css"), "p { margin: 0 }");
  await first.next("reload");
  writeFileSync(path.join(folder, "b.css.tmp"), "x");
  await new Promise((done) => setTimeout(done, 250));
  assert.equal(
    first.events.some(({ event }) => event === "reload"),
    false,
  );

  const patch = { set: { mood: "good" }, del: ["old"] };
  await app.call("PATCH", "/_api/state", MEMBER, patch);
  assert.deepEqual(await first.next("state"), {
    rev: 1,
    by: "u_member",
    ...patch,
  });
});

// ---------- 4. State ----------

test("the state has owners for its keys and stays after a restart", async (t) => {
  const app = await startApp(t);
  const patch = (headers, body) =>
    app.call("PATCH", "/_api/state", headers, body);
  const set = { "item:1": { title: "a", done: false }, n: 0, none: null };
  assert.deepEqual((await patch(MEMBER, { set })).json, { ok: true, rev: 1 });
  const own = { "user:u_member:vote:1": true };
  assert.equal((await patch(MEMBER, { set: own })).status, 200);

  for (const key of [
    "user:u_admin:vote:1",
    "user:u_member2:x",
    "user:u_member",
    "admin:motd",
  ]) {
    const written = await patch(MEMBER, { set: { n: 9, [key]: 1 } });
    assert.equal(written.status, 403, key);
    assert.equal((await patch(MEMBER, { del: [key] })).status, 403, key);
  }
  const all = { "admin:motd": "hi", "user:u_other:x": 1 };
  assert.equal((await patch(ADMIN, { set: all })).status, 200);

  for (const key of ["", "x".repeat(201), "a\nb", "a\u0000"])
    assert.equal((await patch(ADMIN, { set: { [key]: 1 } })).status, 400);
  for (const body of ["[]", "{", {}, { set: [] }, { del: "a" }, { del: [1] }])
    assert.equal((await patch(ADMIN, body)).status, 400, JSON.stringify(body));
  const large = { set: { big: "x".repeat(256 * 1024) } };
  assert.equal((await patch(ADMIN, large)).status, 413);

  // JSON can name a key that has a meaning in JavaScript.
  await patch(MEMBER, '{"set":{"__proto__":{"x":1}},"del":["none"]}');
  const before = (await app.call("GET", "/_api/state", MEMBER)).json;
  assert.equal(before.rev, 4);
  assert.deepEqual(Object.keys(before.state), [
    "__proto__",
    "admin:motd",
    "item:1",
    "n",
    "user:u_member:vote:1",
    "user:u_other:x",
  ]);
  assert.equal(before.state.n, 0);

  await app.close();
  const next = await startApp(t, { root: app.root });
  const after = (await next.call("GET", "/_api/state", MEMBER)).json;
  assert.deepEqual(after, before);
});

/**
 * A state proxy with the answers of projects/live-app/state-proxy. `fail` can
 * answer in place of it, with a status or "hang", before or after the write.
 */
async function startStore(t, stored = null) {
  const store = { stored, calls: [], fail: () => {} };
  const server = http.createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const text = Buffer.concat(chunks).toString("utf8");
    const body = text ? JSON.parse(text) : undefined;
    const call = { method: req.method, headers: req.headers, body };
    store.calls.push(call);
    const answer = (status, json) => {
      res.writeHead(status, { "content-type": "application/json" });
      res.end(typeof json === "string" ? json : JSON.stringify(json));
    };
    const failure = await store.fail(call);
    if (failure === "hang") return;
    if (failure) return answer(failure.status, failure.json ?? { ok: false });
    if (req.method === "GET")
      return store.stored
        ? answer(200, store.stored)
        : answer(404, { ok: false, error: "not_found" });
    const currentRev = store.stored?.rev ?? 0;
    if (Buffer.byteLength(JSON.stringify(body.state)) > 9 * 1024 * 1024)
      return answer(413, { ok: false, error: "state_too_large" });
    if (body.expectedRev !== currentRev)
      return answer(409, { ok: false, error: "conflict", currentRev });
    store.stored = { rev: body.rev, state: body.state };
    return answer(200, { ok: true, rev: body.rev });
  });
  t.after(() => {
    server.close();
    server.closeAllConnections();
  });
  store.url = `http://127.0.0.1:${await listen(server)}/v1/state`;
  store.puts = () => store.calls.filter(({ method }) => method === "PUT");
  return store;
}

const readState = async (app) =>
  (await app.call("GET", "/_api/state", MEMBER)).json;

test("the state proxy fills the memory and gets each change first", async (t) => {
  const store = await startStore(t, { rev: 7, state: { b: 1, gone: 2 } });
  const app = await startApp(t, {
    stateUrl: store.url,
    egressAuthPlaceholder: true,
  });
  assert.deepEqual(await readState(app), {
    rev: 7,
    state: { b: 1, gone: 2 },
  });
  assert.equal(existsSync(path.join(app.root, "data/state.db")), false);

  const page = await openEvents(t, app.port, MEMBER);
  assert.equal((await page.next("hello")).rev, 7);
  const change = '{"set":{"a":"é","__proto__":{"x":1}},"del":["gone"]}';
  const written = await app.call("PATCH", "/_api/state", MEMBER, change);
  assert.deepEqual(written.json, { ok: true, rev: 8 });
  assert.equal(
    JSON.stringify(store.stored),
    '{"rev":8,"state":{"__proto__":{"x":1},"a":"é","b":1}}',
  );
  const event = await page.next("state");
  assert.equal(event.rev, 8);
  assert.equal(event.by, "u_member");
  assert.deepEqual(await readState(app), store.stored);

  // The memory answers each read, and each call has the placeholder.
  assert.deepEqual(
    store.calls.map(({ method }) => method),
    ["GET", "PUT"],
  );
  for (const { headers } of store.calls)
    assert.equal(headers.authorization, "Bearer actor-jwt");
  assert.equal(store.puts()[0].headers["content-type"], "application/json");

  // The next server has the same state.
  await app.close();
  const next = await startApp(t, { stateUrl: store.url });
  assert.deepEqual(await readState(next), store.stored);
});

test("concurrent changes reach the state proxy one at a time", async (t) => {
  const store = await startStore(t);
  const app = await startApp(t, { stateUrl: store.url });
  assert.deepEqual(await readState(app), { rev: 0, state: {} });
  const answers = await Promise.all(
    Array.from({ length: 12 }, (_, n) =>
      app.call("PATCH", "/_api/state", MEMBER, { set: { [`k${n}`]: n } }),
    ),
  );
  assert.deepEqual(
    answers.map(({ json }) => json.rev).sort((a, b) => a - b),
    Array.from({ length: 12 }, (_, n) => n + 1),
  );
  assert.equal(Object.keys(store.stored.state).length, 12);
  assert.deepEqual(await readState(app), store.stored);
});

test("a conflict takes the stored state, and each open page reads it", async (t) => {
  const store = await startStore(t, { rev: 1, state: { a: 1 } });
  const app = await startApp(t, { stateUrl: store.url });
  const page = await openEvents(t, app.port, MEMBER);
  await page.next("hello");
  const patch = (set) => app.call("PATCH", "/_api/state", MEMBER, { set });

  store.stored = { rev: 2, state: { a: 2 } };
  const lost = await patch({ a: 3 });
  assert.equal(lost.status, 409);
  assert.equal(lost.json.error, "state_conflict");
  // A page accepts any revision after "hello", also the next one or a lower one.
  assert.equal((await page.next("hello")).rev, 2);
  assert.deepEqual(await readState(app), store.stored);
  assert.equal((await patch({ a: 3 })).json.rev, 3);

  // The stored state goes away: the memory has the only copy, and keeps it.
  store.stored = null;
  assert.equal((await patch({ a: 4 })).json.error, "state_unavailable");
  assert.deepEqual(await readState(app), { rev: 3, state: { a: 3 } });
});

test("a change that the state proxy does not take leaves the memory", async (t) => {
  const store = await startStore(t, { rev: 1, state: { a: 1 } });
  const app = await startApp(t, { stateUrl: store.url, stateTimeoutMs: 200 });
  const page = await openEvents(t, app.port, MEMBER);
  await page.next("hello");
  const patch = () =>
    app.call("PATCH", "/_api/state", MEMBER, { set: { a: 2 } });
  for (const failure of [
    { status: 500 },
    { status: 502, json: "no JSON" },
    { status: 401 },
    { status: 307 },
    { status: 200, json: { ok: true, rev: 9 } },
    "hang",
  ]) {
    store.fail = () => failure;
    const refused = await patch();
    assert.equal(refused.status, 503, JSON.stringify(failure));
    assert.equal(refused.json.error, "state_unavailable");
    assert.deepEqual(await readState(app), { rev: 1, state: { a: 1 } });
  }
  store.fail = () => ({ status: 413 });
  assert.equal((await patch()).json.error, "state_too_large");
  assert.equal(
    page.events.some(({ event }) => event === "state"),
    false,
  );
  store.fail = () => {};
  assert.equal((await patch()).json.rev, 2);
});

test("the first start with the state proxy moves the local state to it", async (t) => {
  const old = await startApp(t);
  for (const set of [{ a: 1 }, { b: { c: "é" } }, { __proto__x: 1 }])
    await old.call("PATCH", "/_api/state", MEMBER, { set });
  const before = await readState(old);
  await old.close();
  assert.equal(before.rev, 3);

  const store = await startStore(t);
  const app = await startApp(t, { root: old.root, stateUrl: store.url });
  assert.deepEqual(store.puts()[0].body, {
    expectedRev: 0,
    rev: 3,
    state: before.state,
  });
  assert.deepEqual(await readState(app), before);
  const set = { a: 2 };
  await app.call("PATCH", "/_api/state", MEMBER, { set });
  assert.equal(store.stored.rev, 4);
  await app.close();

  // The local file is old now, and the stored state has priority.
  const next = await startApp(t, { root: old.root, stateUrl: store.url });
  assert.equal((await readState(next)).state.a, 2);
  assert.equal(store.puts().length, 2);
});

test("a local state.db without a change is not moved", async (t) => {
  const old = await startApp(t);
  await old.close();
  const store = await startStore(t);
  const app = await startApp(t, { root: old.root, stateUrl: store.url });
  assert.deepEqual(await readState(app), { rev: 0, state: {} });
  assert.equal(store.puts().length, 0);
});

test("a start tries again, and does not take an error for an empty state", async (t) => {
  const stored = { rev: 4, state: { a: 1 } };
  const store = await startStore(t, stored);
  const failures = [
    { status: 503 },
    // A gateway can answer 404 when the proxy is not there.
    { status: 404, json: "404 page not found" },
  ];
  store.fail = () => failures.shift();
  const app = await startApp(t, { stateUrl: store.url });
  assert.deepEqual(await readState(app), stored);
  assert.equal(store.calls.length, 3);

  store.fail = () => ({ status: 200, json: { rev: 1, state: [] } });
  await assert.rejects(
    startApp(t, { stateUrl: store.url }),
    /state_unavailable/,
  );
  assert.equal(store.puts().length, 0);
});

test("a lost answer to the move of the local state does no harm", async (t) => {
  const old = await startApp(t);
  await old.call("PATCH", "/_api/state", MEMBER, { set: { a: 1 } });
  await old.close();
  const store = await startStore(t);
  let lost = false;
  store.fail = ({ method, body }) => {
    if (method !== "PUT" || lost) return undefined;
    lost = true;
    store.stored = { rev: body.rev, state: body.state };
    return { status: 502 };
  };
  const app = await startApp(t, { root: old.root, stateUrl: store.url });
  assert.deepEqual(await readState(app), { rev: 1, state: { a: 1 } });
  assert.equal(store.puts().length, 1);
});

test("the state has the same limits with and without the state proxy", async (t) => {
  const many = Object.fromEntries(
    Array.from({ length: 1999 }, (_, n) => [`k${n}`, 0]),
  );
  // Each entry has 1 byte of key and the quotes: 8 MiB less 4 bytes in all.
  const text = "é".repeat((4 * 1024 * 1024 - 6) / 2);
  const large = { a: text, b: text };
  for (const [label, state, fits, over] of [
    ["keys", many, { x: 1 }, { y: 1 }],
    ["size", large, { c: 100 }, { c: 1000, d: 1 }],
  ]) {
    const store = await startStore(t, { rev: 1, state });
    const remote = await startApp(t, { stateUrl: store.url });
    const patch = (set) => remote.call("PATCH", "/_api/state", MEMBER, { set });
    assert.equal((await patch(fits)).status, 200, label);
    const puts = store.puts().length;
    const refused = await patch(over);
    assert.equal(refused.status, 413, label);
    assert.equal(refused.json.error, "state_too_large");
    assert.equal(store.puts().length, puts);
    assert.equal((await readState(remote)).rev, 2);
  }
});

test("a near-8 MiB local state.db with escaped keys migrates under the 9 MiB proxy rule", async (t) => {
  const old = await startApp(t);
  // Fill SQLite right up to 8 MiB raw key+value bytes, using quotes in keys
  // so compacted JSON exceeds 8 MiB while staying well inside the 9 MiB proxy cap.
  const escapedKey = (n) => `${String(n).padStart(4, "0")}_${'"'.repeat(180)}`;
  const padValue = "x".repeat(4180);
  for (let batch = 0; batch < 38; batch += 1) {
    const set = {};
    for (let i = 0; i < 50; i += 1) set[escapedKey(batch * 50 + i)] = padValue;
    assert.equal(
      (await old.call("PATCH", "/_api/state", MEMBER, { set })).status,
      200,
    );
  }
  const before = await readState(old);
  const rawJsonBytes = Buffer.byteLength(JSON.stringify(before.state));
  assert.ok(
    rawJsonBytes > 8 * 1024 * 1024,
    `expected > 8 MiB JSON, got ${rawJsonBytes}`,
  );
  assert.ok(
    rawJsonBytes < 9 * 1024 * 1024,
    `expected < 9 MiB JSON, got ${rawJsonBytes}`,
  );
  await old.close();

  const store = await startStore(t);
  const migrated = await startApp(t, { root: old.root, stateUrl: store.url });
  assert.equal((await readState(migrated)).rev, before.rev);
  assert.equal(Object.keys((await readState(migrated)).state).length, 1900);
});

test("startup against a hanging state proxy stops within the startup budget", async (t) => {
  const store = await startStore(t);
  store.fail = () => "hang";
  const start = performance.now();
  await assert.rejects(
    startApp(t, {
      stateUrl: store.url,
      stateStartupBudgetMs: 180,
      stateStartupAttemptMs: 80,
    }),
    /state_unavailable/,
  );
  const elapsed = performance.now() - start;
  assert.ok(elapsed < 1000, `startup took ${elapsed} ms`);
});

test("the state token comes from its file at each call", async (t) => {
  const store = await startStore(t);
  const root = temporaryFolder(t);
  const file = path.join(root, "token");
  writeFileSync(file, "one\n");
  const app = await startApp(t, {
    root,
    stateUrl: store.url,
    stateTokenFile: file,
  });
  const patch = () =>
    app.call("PATCH", "/_api/state", MEMBER, { set: { a: 1 } });
  writeFileSync(file, "two\n");
  assert.equal((await patch()).status, 200);
  assert.deepEqual(
    store.calls.map(({ headers }) => headers.authorization),
    ["Bearer one", "Bearer two"],
  );
  rmSync(file);
  assert.equal((await patch()).json.error, "state_token_unavailable");
});

test("a stop does not wait for a state proxy that hangs", async (t) => {
  const store = await startStore(t, { rev: 1, state: {} });
  const app = await startApp(t, { stateUrl: store.url });
  store.fail = () => "hang";
  const patch = app.call("PATCH", "/_api/state", MEMBER, { set: { a: 1 } });
  patch.catch(() => {});
  while (!store.puts().length) await new Promise((done) => setTimeout(done, 5));
  const start = performance.now();
  await app.close();
  assert.ok(performance.now() - start < 10_000);
});

// ---------- 5. Model ----------

test("a model call sends the mesh headers and holds the model list", async (t) => {
  const mock = await startMock(t, (body) =>
    body.messages.at(-1).content === "fail"
      ? { status: 500, json: { error: { message: "no model" } } }
      : says("Do this."),
  );
  const root = temporaryFolder(t);
  const llmTokenFile = path.join(root, "token");
  writeFileSync(llmTokenFile, "first\n");
  const app = await startApp(t, {
    root,
    llmTokenFile,
    llmUrl: `${mock.url}/api/v1/v1/messages`,
  });
  const headers = {
    ...ADMIN,
    "x-mesh-charge-handle": "charge-1",
    "x-mesh-route-id": "route-1",
    traceparent: TRACE,
  };
  const me = (await app.call("GET", "/_api/me", headers)).json;
  assert.equal(me.hasChargeHandle, true);
  assert.equal(me.routeId, "route-1");
  assert.equal(JSON.stringify(me).includes("charge-1"), false);

  const llm = (body, as = headers) => app.call("POST", "/_api/llm", as, body);
  const answer = await llm({ system: "Be short.", prompt: "What next?" });
  assert.equal(answer.status, 200);
  assert.equal(answer.json.ok, true);
  assert.equal(answer.json.text, "Do this.");
  assert.equal(answer.json.model, "anthropic/claude-sonnet-5.6");
  assert.equal(answer.json.raw.type, "message");
  const [sent] = mock.requests;
  assert.equal(sent.url, "/api/v1/v1/messages");
  assert.equal(sent.headers["x-mesh-charge-handle"], "charge-1");
  assert.equal(sent.headers["x-mesh-user"], "u_admin");
  assert.equal(sent.headers["x-mesh-route-id"], "route-1");
  assert.equal(sent.headers.traceparent, TRACE);
  assert.equal(sent.headers.authorization, "Bearer first");
  assert.equal("origin" in sent.headers, false);
  assert.deepEqual(sent.body, {
    model: "anthropic/claude-sonnet-5.6",
    max_tokens: 1024,
    system: "Be short.",
    messages: [{ role: "user", content: "What next?" }],
  });

  writeFileSync(llmTokenFile, "second\n");
  const haiku = "anthropic/claude-haiku-4.5";
  assert.equal((await llm({ prompt: "x", model: haiku })).json.model, haiku);
  assert.equal(mock.requests[1].headers.authorization, "Bearer second");

  const count = mock.requests.length;
  assert.equal((await llm({ prompt: "x", model: "other" })).status, 400);
  assert.equal((await llm({})).status, 400);
  assert.equal((await llm({ prompt: "x", max_tokens: 1e6 })).status, 400);
  assert.equal((await llm({ messages: [{ role: "system" }] })).status, 400);
  assert.equal((await llm({ prompt: "x".repeat(128 * 1024) })).status, 413);
  assert.equal((await llm({ prompt: "x" }, MEMBER)).status, 403);
  rmSync(llmTokenFile);
  assert.equal((await llm({ prompt: "x" })).status, 503);
  assert.equal(mock.requests.length, count);

  writeFileSync(llmTokenFile, "third");
  const failed = await llm({ prompt: "fail" });
  assert.equal(failed.status, 502);
  assert.equal(failed.json.error, "llm_error");
  assert.equal("detail" in failed.json, false);
});

test("a member can call the model only when the option is on", async (t) => {
  const mock = await startMock(t, () => says("ok"));
  const app = await startApp(t, {
    llmUrl: mock.url,
    allowMemberLlm: true,
    llmToken: "key",
    llmAuthHeader: "x-api-key",
  });
  const answer = await app.call("POST", "/_api/llm", MEMBER, { prompt: "x" });
  assert.equal(answer.status, 200);
  assert.equal(mock.requests[0].headers["x-api-key"], "key");
  assert.equal("authorization" in mock.requests[0].headers, false);
  assert.equal("x-mesh-charge-handle" in mock.requests[0].headers, false);

  const bare = await startApp(t);
  const off = await bare.call("POST", "/_api/llm", ADMIN, { prompt: "x" });
  assert.equal(off.status, 503);
  assert.equal(off.json.error, "llm_not_configured");
});

// ---------- 6. Mesh ----------

test("a mesh call is for admins, for listed tools, with the token", async (t) => {
  const peers = [{ actor_id: "a1", zone: "coder", topics: [] }];
  const mock = await startMock(t, ({ id, params }) =>
    params.name === "ask"
      ? {
          status: 404,
          json: {
            jsonrpc: "2.0",
            id,
            error: { code: -32004, message: "gone" },
          },
        }
      : {
          json: {
            jsonrpc: "2.0",
            id,
            result: {
              content: [],
              structuredContent: { peers },
              isError: false,
            },
          },
        },
  );
  const root = temporaryFolder(t);
  const meshTokenFile = path.join(root, "mesh-token");
  writeFileSync(meshTokenFile, "mesh-1\n");
  const app = await startApp(t, {
    root,
    meshTokenFile,
    meshUrl: `${mock.url}/mcp`,
  });
  const mesh = (headers, body) => app.call("POST", "/_api/mesh", headers, body);

  assert.equal((await mesh(MEMBER, { tool: "peers" })).status, 403);
  for (const tool of ["expose", "detach", "reply", "service_call", undefined])
    assert.equal((await mesh(ADMIN, { tool })).status, 403, tool);
  assert.equal(mock.requests.length, 0);

  const headers = {
    ...ADMIN,
    traceparent: TRACE,
    "x-mesh-charge-handle": "charge-1",
  };
  const topic = { kind: "role", key: "coder" };
  const answer = await mesh(headers, { tool: "peers", args: { topic } });
  assert.deepEqual(answer.json, { ok: true, result: { peers } });
  const [sent] = mock.requests;
  assert.equal(sent.url, "/mcp");
  assert.equal(sent.headers["x-mesh-authorization"], "Bearer mesh-1");
  assert.equal("authorization" in sent.headers, false);
  assert.equal("x-mesh-charge-handle" in sent.headers, false);
  assert.equal(sent.headers["x-mesh-user"], "u_admin");
  assert.equal(sent.headers.traceparent, TRACE);
  assert.equal(sent.body.jsonrpc, "2.0");
  assert.equal(sent.body.method, "tools/call");
  assert.deepEqual(sent.body.params, { name: "peers", arguments: { topic } });

  const gone = await mesh(ADMIN, { tool: "ask", args: { target: "x" } });
  assert.equal(gone.status, 502);
  assert.equal(gone.json.error, "mesh_error");
  assert.equal("detail" in gone.json, false);

  const bare = await startApp(t);
  const off = await bare.call("POST", "/_api/mesh", ADMIN, { tool: "peers" });
  assert.equal(off.status, 503);
});

test("egressAuthPlaceholder sends non-secret placeholders when no token is configured", async (t) => {
  const llmMock = await startMock(t, () => says("ok"));
  const meshMock = await startMock(t, () => ({
    json: {
      jsonrpc: "2.0",
      id: "1",
      result: { structuredContent: { peers: [] } },
    },
  }));
  const app = await startApp(t, {
    llmUrl: `${llmMock.url}/api/v1/v1/messages`,
    meshUrl: `${meshMock.url}/mcp`,
    egressAuthPlaceholder: true,
  });

  const llm = await app.call("POST", "/_api/llm", ADMIN, { prompt: "hi" });
  assert.equal(llm.status, 200);
  assert.equal(llmMock.requests[0].headers.authorization, "Bearer actor-jwt");

  const mesh = await app.call("POST", "/_api/mesh", ADMIN, { tool: "peers" });
  assert.equal(mesh.status, 200);
  assert.equal(
    meshMock.requests[0].headers["x-mesh-authorization"],
    "Bearer actor-jwt",
  );
  assert.equal("authorization" in meshMock.requests[0].headers, false);
});

// ---------- 7. Mutations ----------

test("the pre-flight reads a page as a browser does", () => {
  const good = [
    page('<script>const a = "<script>";</script>'),
    page('<script type="application/json">{"a": 1}</script>'),
    page("<!-- <script> --><p>x</p>"),
    page('<script src="https://artifact.jomcgi.dev/_lib/kit.js"></script>'),
    page('<a href="/_versions" title="a > b">x</a>'),
  ];
  for (const html of good) assert.deepEqual(preflightHtml(html), { ok: true });
  const bad = [
    "",
    "<p>x</p>",
    "<html><p>x</p></html>",
    page("<script>let a = ;</script>"),
    page("<script>a()"),
    page("a()</script>"),
    page("<!-- open"),
    page('<script src="https://cdn.example/x.js"></script>'),
    page("<img src=http://cdn.example/x.png>"),
    page('<a href="//cdn.example/x">x</a>'),
    page('<script src="https://artifact.jomcgi.dev/_lib/../x.js"></script>'),
    page(
      '<script src="https://artifact.jomcgi.dev.evil.example/_lib/x"></script>',
    ),
    page('<script>fetch("https://api.example/x")</script>'),
    page("<script>import('https://cdn.example/x.js')</script>"),
    page("x".repeat(512 * 1024)),
  ];
  for (const html of bad) {
    const result = preflightHtml(html);
    assert.equal(result.ok, false, html.slice(0, 100));
    assert.ok(result.errors.length > 0);
  }
  assert.equal(
    extractHtml("Here:\n```html\n<html>x</html>\n```"),
    "<html>x</html>\n",
  );
  assert.equal(extractHtml("no page"), "");
  assert.equal(sanitizeSummary("a\n\nb\u0000 c‮"), "a b c");
  assert.equal(sanitizeSummary("x".repeat(500)).length, 120);
});

test("a file push that fails changes nothing, and a good one is a version", async (t) => {
  const app = await startApp(t);
  const events = await openEvents(t, app.port, ADMIN);
  const push = (files, headers = ADMIN) =>
    app.call("POST", "/_api/mutate", headers, { files, summary: "new\nhead" });
  const before = readFileSync(app.index, "utf8");
  const head = app.git("rev-parse", "HEAD");
  assert.equal(app.git("log", "--format=%s"), "init: starter app");

  const good = page("<h1>pushed</h1>");
  for (const files of [
    { "public/index.html": page("<script>let a = ;</script>") },
    {
      "public/index.html": page(
        '<script src="https://cdn.example/x.js"></script>',
      ),
    },
    { "public/index.html": good, "public/app.js": "function (" },
    { "public/index.html": good, "public/data.json": "{" },
  ]) {
    const refused = await push(files);
    assert.equal(refused.status, 422);
    assert.equal(refused.json.ok, false);
    assert.ok(refused.json.errors.length > 0);
  }
  for (const name of ["public/../x.html", "server.js", "public/.x.html"])
    assert.equal((await push({ [name]: good })).status, 400, name);
  assert.equal((await push({ "public/index.html": good }, MEMBER)).status, 403);
  assert.equal(readFileSync(app.index, "utf8"), before);
  assert.equal(app.git("rev-parse", "HEAD"), head);
  assert.equal(app.git("status", "--porcelain"), "");
  assert.equal(
    events.events.some(({ event }) => event === "reload"),
    false,
  );

  const done = await push({ "public/index.html": good, "public/a/b.js": "1;" });
  assert.equal(done.status, 200);
  assert.equal(done.json.sha, app.git("rev-parse", "HEAD"));
  assert.equal(done.json.shortSha, done.json.sha.slice(0, 7));
  assert.equal(done.json.summary, "new head");
  assert.equal(app.git("log", "-1", "--format=%s"), "mutate: new head");
  assert.equal(app.git("status", "--porcelain"), "");
  assert.equal(readFileSync(app.index, "utf8"), good);
  assert.deepEqual(readdirSync(path.dirname(app.index)).sort(), [
    "a",
    "index.html",
  ]);
  await events.next("reload");
  assert.match((await app.call("GET", "/", MEMBER)).text, /<h1>pushed<\/h1>/);
});

test("a prompt makes a page through the model", async (t) => {
  let answer = says("");
  let during = () => {};
  const mock = await startMock(t, () => {
    during();
    return answer;
  });
  const app = await startApp(t, { llmUrl: mock.url });
  const events = await openEvents(t, app.port, ADMIN);
  const headers = { ...ADMIN, "x-mesh-charge-handle": "charge-2" };
  const ask = (as = headers) =>
    app.call("POST", "/_api/mutate", as, { prompt: "Add a clock" });
  const before = readFileSync(app.index, "utf8");

  assert.equal((await ask(MEMBER)).status, 403);
  assert.equal(mock.requests.length, 0);
  const good = page("<h1>clock</h1>");
  for (const bad of [
    says(page("<script>let = 1 1</script>")),
    says(page('<script src="https://cdn.example/x.js"></script>')),
    says("I cannot do that."),
    says(good, { stop_reason: "max_tokens" }),
  ]) {
    answer = bad;
    const refused = await ask();
    assert.equal(refused.status, 422);
    assert.ok(refused.json.errors.length > 0);
    assert.equal(readFileSync(app.index, "utf8"), before);
  }

  answer = says(`\`\`\`html\n${good}\`\`\``);
  const done = await ask();
  assert.equal(done.status, 200);
  assert.equal(readFileSync(app.index, "utf8"), good);
  assert.equal(app.git("log", "-1", "--format=%s"), "mutate: Add a clock");
  await events.next("reload");
  const sent = mock.requests.at(-1);
  assert.equal(sent.headers["x-mesh-charge-handle"], "charge-2");
  assert.ok(sent.body.messages[0].content.includes(before));
  assert.match(sent.body.system, /window\.LiveApp/);
  assert.match(sent.body.system, /Edit this page.*isAdmin/);
  assert.match(sent.body.system, /\/_versions.*elapsed seconds/);

  // An edit that comes while the model works must not be lost.
  const edit = page("<h1>edit</h1>");
  during = () => writeFileSync(app.index, edit);
  assert.equal((await ask()).status, 409);
  assert.equal(readFileSync(app.index, "utf8"), edit);
});

// ---------- 8. Versions ----------

test("a rollback restores the page and keeps the state", async (t) => {
  const app = await startApp(t);
  const starter = readFileSync(app.index, "utf8");
  const first = app.git("rev-parse", "HEAD");
  await app.call("PATCH", "/_api/state", MEMBER, { set: { kept: [1, 2] } });
  const files = {
    "public/index.html": page("<h1>second</h1>"),
    "public/extra.css": "p { margin: 0 }",
  };
  await app.call("POST", "/_api/mutate", ADMIN, {
    files,
    summary: "<b>second</b>",
  });
  // An edit on the disk is not a version yet.
  const broken = "<script>";
  writeFileSync(app.index, broken);

  for (const [method, url] of [
    ["GET", "/_versions"],
    ["GET", "/_api/versions"],
    ["POST", "/_api/rollback"],
  ]) {
    const body = method === "POST" ? { sha: first } : undefined;
    assert.equal((await app.call(method, url, MEMBER, body)).status, 403, url);
  }
  const versionsPage = await app.call("GET", "/_versions", ADMIN);
  assert.equal(versionsPage.status, 200);
  assert.match(versionsPage.text, /href="\/_kit\/kit\.css"/);
  assert.match(versionsPage.text, new RegExp(`data-sha="${first}"`));
  assert.match(versionsPage.text, /&lt;b&gt;second&lt;\/b&gt;/);
  assert.match(versionsPage.text, /<a class="btn" href="\/">/);
  assert.deepEqual(preflightHtml(versionsPage.text), { ok: true });

  const back = (sha) => app.call("POST", "/_api/rollback", ADMIN, { sha });
  for (const sha of ["HEAD", "--help", "abc", `${first}0`, 7])
    assert.equal((await back(sha)).status, 400, String(sha));
  assert.equal((await back("0123456789")).status, 404);

  const events = await openEvents(t, app.port, ADMIN);
  const done = await back(first.slice(0, 7));
  assert.equal(done.status, 200);
  assert.equal(done.json.restoredFrom, first);
  assert.equal(done.json.sha, app.git("rev-parse", "HEAD"));
  await events.next("reload");
  assert.equal(readFileSync(app.index, "utf8"), starter);
  assert.equal(
    existsSync(path.join(path.dirname(app.index), "extra.css")),
    false,
  );
  const { state } = (await app.call("GET", "/_api/state", MEMBER)).json;
  assert.deepEqual(state, { kept: [1, 2] });

  const { versions } = (await app.call("GET", "/_api/versions", ADMIN)).json;
  assert.deepEqual(
    versions.map(({ message }) => message),
    [
      `rollback: restore ${first.slice(0, 7)}`,
      "checkpoint: edits on disk",
      "mutate: <b>second</b>",
      "init: starter app",
    ],
  );
  assert.deepEqual(
    versions.map(({ isCurrent }) => isCurrent),
    [true, false, false, false],
  );
  assert.equal(app.git("show", `${versions[1].sha}:public/index.html`), broken);
});

test("the versions stay apart from a repository around the app", async (t) => {
  const root = temporaryFolder(t);
  const env = { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null" };
  execFileSync("git", ["init", "--quiet", root], { env });
  const app = await startApp(t, { root });
  assert.equal(app.git("log", "--format=%s"), "init: starter app");
  assert.throws(() =>
    execFileSync("git", ["-C", root, "rev-parse", "--verify", "HEAD"], {
      env,
      stdio: "ignore",
    }),
  );
  await app.close();
  // A crash during a commit leaves a lock file.
  writeFileSync(path.join(root, "app/.git/index.lock"), "");
  const next = await startApp(t, { root });
  const files = { "public/index.html": page("x") };
  const done = await next.call("POST", "/_api/mutate", ADMIN, { files });
  assert.equal(done.status, 200);
  assert.equal(done.json.summary, "update the page");
});

test("security hardening: symlinks, rollback tree modes, caps, content-type, and quoted script attrs", async (t) => {
  // Quoted attribute values must not bypass inline script compilation.
  const quotedBypass = preflightHtml(
    page('<script data-note="src=x type=application/json">const = ;</script>'),
  );
  assert.equal(quotedBypass.ok, false);

  const mock = await startMock(t, () => says(page("<h1>ok</h1>")));
  const app = await startApp(t, { llmUrl: mock.url });
  const publicDir = path.dirname(app.index);
  const secretFile = path.join(app.root, "secret.txt");
  writeFileSync(secretFile, "TOP_SECRET_CREDENTIAL");

  // 1. Prompt mutation refuses a symlinked target file before reading it.
  const linkPage = path.join(publicDir, "leak.html");
  symlinkSync(secretFile, linkPage);
  const leakRes = await app.call("POST", "/_api/mutate", ADMIN, {
    file: "public/leak.html",
    prompt: "echo this",
  });
  assert.equal(leakRes.status, 400);
  assert.equal(mock.requests.length, 0);
  rmSync(linkPage);

  // 2. Direct file mutation refuses creating directories through a symlinked ancestor.
  const outsideDir = path.join(app.root, "outside");
  mkdirSync(outsideDir);
  const linkDir = path.join(publicDir, "escape");
  symlinkSync(outsideDir, linkDir);
  const escapeRes = await app.call("POST", "/_api/mutate", ADMIN, {
    files: { "public/escape/nested/pwn.html": page("<h1>pwn</h1>") },
    summary: "escape",
  });
  assert.equal(escapeRes.status, 400);
  assert.equal(existsSync(path.join(outsideDir, "nested")), false);
  rmSync(linkDir);

  // 3. Anchored .gitignore still tracks public/state.db.js cleanly.
  const trackedRes = await app.call("POST", "/_api/mutate", ADMIN, {
    files: { "public/state.db.js": "const x = 1;\n" },
    summary: "add state helper",
  });
  assert.equal(trackedRes.status, 200);
  assert.equal(app.git("ls-files", "public/state.db.js"), "public/state.db.js");

  // 4. Rollback refuses a git commit containing a symlink under public/.
  symlinkSync(secretFile, path.join(publicDir, "bad-link.txt"));
  app.git("add", "public/bad-link.txt");
  app.git("commit", "--quiet", "--no-gpg-sign", "-m", "add symlink");
  const symlinkSha = app.git("rev-parse", "HEAD");
  rmSync(path.join(publicDir, "bad-link.txt"));
  app.git("add", "--all", "--", "public");
  app.git("commit", "--quiet", "--no-gpg-sign", "-m", "remove symlink");
  const badRollback = await app.call("POST", "/_api/rollback", ADMIN, {
    sha: symlinkSha,
  });
  assert.equal(badRollback.status, 409);
  assert.equal(badRollback.json.error, "version_has_unsupported_file");

  // 5. Writes require application/json and reject cross-site Sec-Fetch-Site.
  const wrongType = await request(app.port, "PATCH", "/_api/state", {
    headers: { ...MEMBER, "content-type": "text/plain" },
    body: JSON.stringify({ set: { a: 1 } }),
  });
  assert.equal(wrongType.status, 415);
  const crossSite = await app.call(
    "PATCH",
    "/_api/state",
    { ...MEMBER, "sec-fetch-site": "cross-site" },
    { set: { a: 1 } },
  );
  assert.equal(crossSite.status, 403);

  // 6. Patch op count is capped.
  const tooManyOps = Object.fromEntries(
    Array.from({ length: 101 }, (_, i) => [`k${i}`, i]),
  );
  const cappedPatch = await app.call("PATCH", "/_api/state", MEMBER, {
    set: tooManyOps,
  });
  assert.equal(cappedPatch.status, 400);
  assert.equal(cappedPatch.json.error, "too_many_patch_ops");

  // 7. Per-user SSE stream cap prevents one user exhausting all streams.
  const opened = [];
  for (let i = 0; i < 8; i++)
    opened.push(await openEvents(t, app.port, MEMBER));
  const ninth = await app.call("GET", "/_events", MEMBER);
  assert.equal(ninth.status, 429);
  assert.match(ninth.text, /too_many_user_streams/);
  for (const s of opened) s.close();
});
