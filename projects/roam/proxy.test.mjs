import assert from "node:assert/strict";
import {
  chmodSync,
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
} from "node:fs";
import http from "node:http";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { PassThrough } from "node:stream";
import test from "node:test";
import {
  buildWidgetCsp,
  createProxyServer,
  ensureGlobalAgentsFile,
  ensureGlobalPromptAssets,
  ensurePrivateSubdir,
  isCanonicalPath,
  isDeviceLinkPath,
  isInvitePath,
  isOwnerSignInPath,
  isWidgetFramePath,
  normalizeHost,
  pipeRedactedStream,
  redactLogLine,
} from "./proxy.mjs";

function listen(server) {
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const addr = server.address();
      resolve(addr.port);
    });
  });
}

function request(port, { method = "GET", path = "/", headers = {} } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request(
      { hostname: "127.0.0.1", port, method, path, headers },
      (res) => {
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () =>
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: Buffer.concat(chunks).toString("utf8"),
          }),
        );
      },
    );
    req.on("error", reject);
    req.end();
  });
}

test("normalizeHost accepts valid hostnames and rejects invalid input", () => {
  assert.equal(normalizeHost("Roam.Jomcgi.Dev"), "roam.jomcgi.dev");
  assert.throws(() => normalizeHost("https://roam.jomcgi.dev"));
  assert.throws(() => normalizeHost(""));
});

test("path helpers classify widget frames and invite paths", () => {
  assert.equal(
    isWidgetFramePath("/x/pi.html-widgets/frame/ws/w1/1?pi-roam-token=x"),
    true,
  );
  assert.equal(isWidgetFramePath("/_pi-roam/signed-in"), false);
  assert.equal(isInvitePath("/_pi-roam/invite/abc"), true);
  assert.equal(isInvitePath("/_p4/invite/abc"), true);
  assert.equal(isInvitePath("/_pi-roam/sign-in/authentik/"), false);
});

// The host reads each of these as another path than the proxy compares, or
// refuses it.
const NOT_CANONICAL = [
  "/_pi-roam/%69nvite/",
  "/_p4/%69nvite/",
  "/_pi-roam/sign-in/%6fwne%72/",
  "/_pi-roam/./invite/",
  "/_pi-roam//invite/",
  "//_pi-roam/invite/",
  "/_pi-roam/foo/../sign-in/owner/",
  "/_pi-roam/foo/%2e%2e/sign-in/owner/",
  "/_pi-roam/invite#x",
  "/_pi-roam\\invite/",
  "/_pi-roam%2finvite/",
  "/_pi-roam%5Cinvite/",
  "/x/pi.html-widgets/%66rame/ws/w1/1",
  "/x/..",
  "/x/.",
  "/x%00",
  "/x%1F",
  "/x%7f",
  "/x%7E",
  "/x%2D",
  "/x%",
  "/x%4",
  "/x%zz",
  "/x%ff",
  "/%68ealthz",
  "http://roam.jomcgi.dev/",
  "*",
];

test("isCanonicalPath accepts one spelling of a path", () => {
  for (const path of [
    "/",
    "/healthz",
    "/_pi-roam/sign-in/authentik/",
    "/x/pi.html-widgets/frame/ws/w1/1",
    "/w/a%20b",
    "/w/caf%C3%A9",
    "/w/a%2541",
    "/?route=%2Fw%2F1",
    "/w/1?next=/../%69//x",
  ]) {
    assert.equal(isCanonicalPath(path), true, path);
  }
  for (const path of [...NOT_CANONICAL, "", "x", "/a b", "/a\tb", "/a\0b"]) {
    assert.equal(isCanonicalPath(path), false, path);
  }
});

test("proxy refuses a path that is not canonical before each other check", async (t) => {
  const seen = [];
  const upstream = http.createServer((req, res) => {
    seen.push(req.url);
    res.end("upstream");
  });
  upstream.on("upgrade", (req, socket) => {
    seen.push(req.url);
    socket.end("HTTP/1.1 101 Switching Protocols\r\n\r\n");
  });
  const upstreamPort = await listen(upstream);
  t.after(() => upstream.close());
  const proxy = createProxyServer({
    publicHost: "roam.jomcgi.dev",
    upstreamPort,
    proxySecret: "secret",
  });
  const proxyPort = await listen(proxy);
  t.after(() => proxy.close());

  // Writes the path as it is. An HTTP client can change it.
  const send = (path, host, upgrade) =>
    new Promise((resolve, reject) => {
      const connection = upgrade
        ? "Connection: Upgrade\r\nUpgrade: websocket"
        : "Connection: close";
      const sock = net.connect(proxyPort, "127.0.0.1", () =>
        sock.write(
          `GET ${path} HTTP/1.1\r\nHost: ${host}\r\n${connection}\r\n\r\n`,
        ),
      );
      let answer = "";
      sock.setEncoding("utf8").on("data", (chunk) => {
        answer += chunk;
      });
      sock.on("close", () => resolve(answer));
      sock.on("error", reject);
    });

  for (const upgrade of [false, true]) {
    for (const path of NOT_CANONICAL) {
      for (const host of ["roam.jomcgi.dev", "evil.example"]) {
        const answer = await send(path, host, upgrade);
        assert.match(answer, /^HTTP\/1\.1 400 /, `${path} ${upgrade}`);
        assert.match(answer, /\r\ncache-control: no-store\r\n/i, path);
      }
    }
  }
  assert.deepEqual(seen, []);

  const query = "/?route=%2Fw%2F1";
  assert.match(await send(query, "roam.jomcgi.dev", false), /^HTTP\/1\.1 200 /);
  assert.match(await send(query, "roam.jomcgi.dev", true), /^HTTP\/1\.1 101 /);
  assert.deepEqual(seen, [query, query]);
});

test("proxy enforces host, injects secret, blocks invites, and tightens widget CSP", async (t) => {
  const seen = [];
  const upstream = http.createServer((req, res) => {
    seen.push({ url: req.url, headers: req.headers });
    if (req.url?.startsWith("/x/pi.html-widgets/frame/")) {
      res.writeHead(200, {
        "content-type": "text/html",
        "content-security-policy": "connect-src https:; script-src https:",
        "set-cookie": "bad=1",
        "access-control-allow-origin": "*",
      });
      res.end("<html>widget</html>");
      return;
    }
    res.writeHead(200, { "content-type": "application/json" });
    res.end(
      JSON.stringify({ ok: true, secret: req.headers["x-roam-proxy-secret"] }),
    );
  });
  const upstreamPort = await listen(upstream);
  t.after(() => upstream.close());

  let ready = false;
  const proxy = createProxyServer({
    publicHost: "roam.jomcgi.dev",
    upstreamPort,
    proxySecret: "internal-secret-value",
    disableInvites: true,
    widgetLibsOrigin: "https://artifact.jomcgi.dev/_lib/",
    isReady: () => ready,
  });
  const proxyPort = await listen(proxy);
  t.after(() => proxy.close());

  // Health and readiness probes work without Host match.
  assert.equal((await request(proxyPort, { path: "/healthz" })).status, 200);
  assert.equal((await request(proxyPort, { path: "/readyz" })).status, 503);
  ready = true;
  assert.equal((await request(proxyPort, { path: "/readyz" })).status, 200);

  // Wrong Host is refused with 421.
  const wrongHost = await request(proxyPort, {
    path: "/",
    headers: { host: "evil.example" },
  });
  assert.equal(wrongHost.status, 421);

  // Invite paths are blocked when disableInvites is true.
  const invite = await request(proxyPort, {
    path: "/_pi-roam/invite/token123",
    headers: { host: "roam.jomcgi.dev" },
  });
  assert.equal(invite.status, 403);

  // Spoofed proxy secret from caller is stripped and replaced with real secret.
  const ok = await request(proxyPort, {
    path: "/_pi-roam/sign-in/authentik/",
    headers: {
      host: "roam.jomcgi.dev",
      "x-roam-proxy-secret": "spoofed",
      "x-roam-user": "joe-1",
    },
  });
  assert.equal(ok.status, 200);
  assert.equal(JSON.parse(ok.body).secret, "internal-secret-value");

  // Widget frame responses get strict CSP (connect-src 'none') and no Set-Cookie/ACAO.
  const widget = await request(proxyPort, {
    path: "/x/pi.html-widgets/frame/ws/w1/1?pi-roam-token=t",
    headers: { host: "roam.jomcgi.dev" },
  });
  assert.equal(widget.status, 200);
  assert.equal(
    widget.headers["content-security-policy"],
    buildWidgetCsp("https://artifact.jomcgi.dev/_lib/"),
  );
  assert.ok(
    widget.headers["content-security-policy"].includes("connect-src 'none'"),
  );
  assert.equal(widget.headers["set-cookie"], undefined);
  assert.equal(widget.headers["access-control-allow-origin"], undefined);
});

test("proxy forwards WebSocket upgrades with secret and rejects wrong host", async (t) => {
  const upstream = http.createServer();
  upstream.on("upgrade", (req, socket) => {
    const secret = req.headers["x-roam-proxy-secret"] ?? "";
    const proto = req.headers["sec-websocket-protocol"] ?? "";
    socket.write(
      `HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nX-Seen-Secret: ${secret}\r\nX-Seen-Proto: ${proto}\r\n\r\n`,
    );
    socket.end();
  });
  const upstreamPort = await listen(upstream);
  t.after(() => upstream.close());

  const proxy = createProxyServer({
    publicHost: "roam.jomcgi.dev",
    upstreamPort,
    proxySecret: "ws-secret",
  });
  const proxyPort = await listen(proxy);
  t.after(() => proxy.close());

  const rawUpgrade = (hostHeader) =>
    new Promise((resolve, reject) => {
      const sock = net.connect(proxyPort, "127.0.0.1", () => {
        sock.write(
          [
            "GET /chord HTTP/1.1",
            `Host: ${hostHeader}`,
            "Upgrade: websocket",
            "Connection: Upgrade",
            "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==",
            "Sec-WebSocket-Version: 13",
            "Sec-WebSocket-Protocol: chord, pi.token.abc",
            "X-Roam-Proxy-Secret: spoof",
            "\r\n",
          ].join("\r\n"),
        );
      });
      const chunks = [];
      sock.on("data", (c) => chunks.push(c));
      sock.on("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
      sock.on("error", reject);
    });

  const denied = await rawUpgrade("other.example");
  assert.ok(denied.startsWith("HTTP/1.1 421"));

  const upgraded = await rawUpgrade("roam.jomcgi.dev");
  assert.ok(upgraded.startsWith("HTTP/1.1 101"));
  assert.ok(upgraded.includes("X-Seen-Secret: ws-secret"));
  assert.ok(upgraded.includes("X-Seen-Proto: chord, pi.token.abc"));
});

test("ensurePrivateSubdir creates 0700 chain under a 0777 PVC mount", (t) => {
  const pvcRoot = mkdtempSync(path.join(os.tmpdir(), "roam-pvc-"));
  t.after(() => rmSync(pvcRoot, { recursive: true, force: true }));
  chmodSync(pvcRoot, 0o777);

  const root = path.join(pvcRoot, "roam");
  const leaf = ensurePrivateSubdir(root, "data", "pi", "pis");

  assert.equal(leaf, path.join(pvcRoot, "roam", "data", "pi", "pis"));
  for (const dir of [
    root,
    path.join(root, "data"),
    path.join(root, "data", "pi"),
    leaf,
  ]) {
    assert.equal(statSync(dir).mode & 0o7777, 0o700, dir);
  }
});

test("pi.json keeps Coding UI and MCP enabled while disabling host coding tools", () => {
  const cfg = JSON.parse(
    readFileSync(new URL("./pi.json", import.meta.url), "utf8"),
  );
  const off = new Set(cfg.plugins?.off ?? []);
  assert.equal(
    off.has("pi.coding"),
    false,
    "pi.coding is the workspace/session UI app and must stay enabled",
  );
  assert.equal(
    off.has("pi.mcp"),
    false,
    "pi.mcp must stay enabled for the cluster-internal ate-mesh server",
  );
  for (const dangerous of [
    "pi.tools",
    "pi.terminals",
    "pi.ssh",
    "pi.ports",
    "pi.shell-env",
    "pi.radius",
    "pi.backup",
  ]) {
    assert.equal(off.has(dangerous), true, `${dangerous} must stay disabled`);
  }
});

test("mcp.json points ate-mesh at roam-broker with zero credentials", () => {
  const cfg = JSON.parse(
    readFileSync(new URL("./mcp.json", import.meta.url), "utf8"),
  );
  assert.deepEqual(cfg, {
    mcpServers: {
      "ate-mesh": {
        url: "http://roam-broker.roam-broker.svc:8080/mcp",
      },
    },
  });
});

test("ensureGlobalAgentsFile installs read-only AGENTS.md in ~/.config/pi", (t) => {
  const homeDir = mkdtempSync(path.join(os.tmpdir(), "roam-home-"));
  t.after(() => rmSync(homeDir, { recursive: true, force: true }));
  const sourcePath = new URL("./roam-agents.md", import.meta.url).pathname;

  const target = ensureGlobalAgentsFile(homeDir, sourcePath);
  assert.equal(target, path.join(homeDir, ".config", "pi", "AGENTS.md"));
  assert.equal(statSync(target).mode & 0o7777, 0o444);
  // Idempotent on container restart when target already exists as 0444.
  assert.equal(ensureGlobalAgentsFile(homeDir, sourcePath), target);
  const content = readFileSync(target, "utf8");
  assert.ok(content.includes("`--focal`"), "includes the Survey tokens");
  assert.ok(content.includes("ate-mesh"), "includes ate-mesh guidance");
});

test("admin-pi.json enforces device policy locking plugins, MCP, and providers", () => {
  const policy = JSON.parse(
    readFileSync(new URL("./admin-pi.json", import.meta.url), "utf8"),
  );
  assert.deepEqual(Object.keys(policy).sort(), ["kinds", "plugins"]);
  assert.deepEqual(Object.keys(policy.plugins).sort(), ["deny", "required"]);

  const required = new Set(policy.plugins.required);
  const deny = new Set(policy.plugins.deny);
  for (const keep of [
    "homelab.edgeauth",
    "pi.coding",
    "pi.mcp",
    "pi.html-widgets",
    "pi.canvas",
    "pi.markdown-documents",
  ]) {
    assert.equal(required.has(keep), true, `${keep} must be required`);
    assert.equal(deny.has(keep), false, `${keep} must not be denied`);
  }
  for (const blocked of [
    "pi.tools",
    "pi.terminals",
    "pi.ssh",
    "pi.ports",
    "pi.shell-env",
    "pi.radius",
    "pi.backup",
  ]) {
    assert.equal(deny.has(blocked), true, `${blocked} must be denied`);
  }

  assert.deepEqual(policy.kinds["pi.mcp.server"], {
    make: "listed",
    allow: [{ url: "http://roam-broker.roam-broker.svc:8080/mcp" }],
  });
  // Admin models.json forbids literal apiKey strings and pi.shell-env is denied,
  // so model providers stay in the pi config layer (egress is locked to roam-broker by Cilium).
  assert.equal(policy.kinds["pi.providers.model-provider"], undefined);
});

test("ensureGlobalPromptAssets mirrors AGENTS.md, skills, and slash-command prompts", (t) => {
  const root = mkdtempSync(path.join(os.tmpdir(), "roam-assets-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const srcPi = path.join(root, "etc-pi");
  mkdirSync(path.join(srcPi, "skills"), { recursive: true });
  mkdirSync(path.join(srcPi, "prompts"), { recursive: true });

  copyFileSync(
    new URL("./roam-agents.md", import.meta.url),
    path.join(srcPi, "AGENTS.md"),
  );
  for (const skill of ["multiplayer-widget", "ate-mesh"]) {
    const src = new URL(`./skills/${skill}.md`, import.meta.url);
    const body = readFileSync(src, "utf8");
    assert.match(body, /^---\n[\s\S]*name:\s+\S+[\s\S]*description:\s+.+\n---/);
    copyFileSync(src, path.join(srcPi, "skills", `${skill}.md`));
  }
  for (const prompt of ["widget", "redesign", "mesh", "board"]) {
    const src = new URL(`./prompts/${prompt}.md`, import.meta.url);
    const body = readFileSync(src, "utf8");
    assert.match(body, /^---\n[\s\S]*description:\s+.+\n[\s\S]*---/);
    copyFileSync(src, path.join(srcPi, "prompts", `${prompt}.md`));
  }

  const homeDir = path.join(root, "home");
  mkdirSync(homeDir, { mode: 0o755 });
  chmodSync(homeDir, 0o755);
  const installed = ensureGlobalPromptAssets(homeDir, srcPi);
  assert.equal(installed.length, 7);
  // Leaves an existing shared HOME mount (like /tmp) untouched to avoid EPERM.
  assert.equal(statSync(homeDir).mode & 0o7777, 0o755);
  assert.equal(statSync(path.join(homeDir, ".config")).mode & 0o7777, 0o700);
  assert.equal(
    statSync(path.join(homeDir, ".config", "pi")).mode & 0o7777,
    0o700,
  );
  // Idempotent on restart when existing targets are 0444.
  assert.equal(ensureGlobalPromptAssets(homeDir, srcPi).length, 7);

  for (const rel of [
    ".config/pi/AGENTS.md",
    ".config/pi/skills/multiplayer-widget.md",
    ".config/pi/skills/ate-mesh.md",
    ".config/pi/prompts/widget.md",
    ".config/pi/prompts/redesign.md",
    ".config/pi/prompts/mesh.md",
    ".config/pi/prompts/board.md",
  ]) {
    const p = path.join(homeDir, rel);
    assert.equal(statSync(p).mode & 0o7777, 0o444, rel);
  }
});

test("owner sign-in tokens are redacted from logs and blocked on the public proxy", async (t) => {
  assert.equal(isOwnerSignInPath("/_pi-roam/sign-in/owner"), true);
  assert.equal(isOwnerSignInPath("/_pi-roam/sign-in/owner/"), true);
  assert.equal(isOwnerSignInPath("/_pi-roam/sign-in/owner/redeem?x=1"), true);
  assert.equal(isOwnerSignInPath("/_p4/sign-in/owner/"), true);
  assert.equal(isOwnerSignInPath("/_pi-roam/sign-in/authentik/"), false);

  const sample =
    "Pi Roam on /data/roam/data/pi/pis/default, port 8798. Open http://127.0.0.1:8798/_pi-roam/sign-in/owner/#secret-owner-token-123\n";
  assert.equal(
    redactLogLine(sample),
    "Pi Roam on /data/roam/data/pi/pis/default, port 8798. Open http://127.0.0.1:8798/_pi-roam/sign-in/owner/#<redacted>\n",
  );

  // Handles tokens split across chunk boundaries and trailing lines without newline.
  const src = new PassThrough();
  const dst = new PassThrough();
  const chunks = [];
  dst.on("data", (c) => chunks.push(c.toString("utf8")));
  pipeRedactedStream(src, dst);
  src.write("Pi Roam on /data. Open http://127.0.0.1:8798/_pi-roam/sign-in/ow");
  src.write("ner/#split-secret-token\nnormal line\n");
  src.end("tail http://127.0.0.1:8798/_p4/sign-in/owner/#tail-secret");
  await new Promise((resolve) => src.on("end", resolve));
  const out = chunks.join("");
  assert.equal(out.includes("split-secret-token"), false);
  assert.equal(out.includes("tail-secret"), false);
  assert.equal(
    out,
    "Pi Roam on /data. Open http://127.0.0.1:8798/_pi-roam/sign-in/owner/#<redacted>\nnormal line\ntail http://127.0.0.1:8798/_p4/sign-in/owner/#<redacted>",
  );

  // Proxy blocks /_pi-roam/sign-in/owner/ while continuing to forward Authentik sign-in.
  const upstream = http.createServer((req, res) => {
    res.writeHead(200, { "content-type": "text/plain" });
    res.end(`upstream:${req.url}`);
  });
  const upstreamPort = await listen(upstream);
  t.after(() => upstream.close());

  const proxy = createProxyServer({
    publicHost: "roam.jomcgi.dev",
    upstreamPort,
    proxySecret: "secret",
  });
  const proxyPort = await listen(proxy);
  t.after(() => proxy.close());

  const blocked = await request(proxyPort, {
    path: "/_pi-roam/sign-in/owner/",
    headers: { host: "roam.jomcgi.dev" },
  });
  assert.equal(blocked.status, 403);
  assert.equal(blocked.headers["cache-control"], "no-store");

  const blockedPost = await request(proxyPort, {
    method: "POST",
    path: "/_pi-roam/sign-in/owner",
    headers: { host: "roam.jomcgi.dev" },
  });
  assert.equal(blockedPost.status, 403);

  const authentik = await request(proxyPort, {
    path: "/_pi-roam/sign-in/authentik/",
    headers: { host: "roam.jomcgi.dev" },
  });
  assert.equal(authentik.status, 200);
  assert.equal(authentik.body, "upstream:/_pi-roam/sign-in/authentik/");

  // Device-link sign-in routes are blocked on the public proxy (HOME-2620).
  assert.equal(isDeviceLinkPath("/_pi-roam/sign-in/link"), true);
  assert.equal(isDeviceLinkPath("/_pi-roam/sign-in/link/"), true);
  assert.equal(isDeviceLinkPath("/_pi-roam/sign-in/link/redeem?x=1"), true);
  assert.equal(isDeviceLinkPath("/_p4/sign-in/link/"), true);
  assert.equal(isDeviceLinkPath("/_pi-roam/sign-in/authentik/"), false);

  for (const method of ["GET", "POST"]) {
    for (const linkPath of [
      "/_pi-roam/sign-in/link",
      "/_pi-roam/sign-in/link/",
      "/_p4/sign-in/link/",
    ]) {
      const blockedLink = await request(proxyPort, {
        method,
        path: linkPath,
        headers: { host: "roam.jomcgi.dev" },
      });
      assert.equal(blockedLink.status, 403, `${method} ${linkPath}`);
      assert.equal(blockedLink.headers["cache-control"], "no-store");
    }
  }
  const encodedLink = await request(proxyPort, {
    method: "POST",
    path: "/_pi-roam/sign-in/%6cink/",
    headers: { host: "roam.jomcgi.dev" },
  });
  assert.equal(encodedLink.status, 400);
});

test("proxy uses fresh loopback connections instead of reusing stale keep-alive sockets", async (t) => {
  let requests = 0;
  const upstream = http.createServer((req, res) => {
    requests += 1;
    assert.equal(req.headers.connection, "close");
    res.writeHead(200, { "content-type": "text/plain" });
    res.end(`ok:${requests}`);
    // Simulate an upstream closing the socket immediately after replying.
    res.on("finish", () => req.socket.destroy());
  });
  const upstreamPort = await listen(upstream);
  t.after(() => upstream.close());

  const proxy = createProxyServer({
    publicHost: "roam.jomcgi.dev",
    upstreamPort,
    proxySecret: "secret",
  });
  const proxyPort = await listen(proxy);
  t.after(() => proxy.close());

  for (let i = 1; i <= 5; i += 1) {
    const res = await request(proxyPort, {
      method: i === 1 ? "GET" : "POST",
      path: "/",
      headers: { host: "roam.jomcgi.dev", connection: "keep-alive" },
    });
    assert.equal(res.status, 200);
    assert.equal(res.body, `ok:${i}`);
  }
});
