import { spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  unlinkSync,
} from "node:fs";
import http from "node:http";
import net from "node:net";
import path from "node:path";
import { fileURLToPath } from "node:url";

const HOST_PATTERN =
  /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$/;

export const WIDGET_FRAME_PREFIX = "/x/pi.html-widgets/frame/";
export const INVITE_PREFIXES = ["/_pi-roam/invite/", "/_p4/invite/"];
export const OWNER_SIGN_IN_PREFIXES = [
  "/_pi-roam/sign-in/owner/",
  "/_p4/sign-in/owner/",
];
export const DEVICE_LINK_PREFIXES = [
  "/_pi-roam/sign-in/link/",
  "/_p4/sign-in/link/",
];
const OWNER_SIGN_IN_LOG_PATTERN =
  /(\/(?:_pi-roam|_p4)\/sign-in\/owner\/#)[^\s"'<>]+/g;

export function buildWidgetCsp(libsOrigin) {
  const libSrc = libsOrigin ? ` ${libsOrigin}` : "";
  return [
    "default-src 'none'",
    `script-src 'unsafe-inline' 'unsafe-eval' 'wasm-unsafe-eval'${libSrc}`,
    `style-src 'unsafe-inline'${libSrc}`,
    "img-src data: blob:",
    `font-src data:${libSrc}`,
    "media-src data: blob:",
    "connect-src 'none'",
    "worker-src blob:",
    "frame-src 'none'",
    "object-src 'none'",
    "base-uri 'none'",
    "form-action 'none'",
    "sandbox allow-scripts allow-modals",
    "frame-ancestors 'self'",
  ].join("; ");
}

export function normalizeHost(raw) {
  const host = (raw ?? "").trim().toLowerCase();
  if (!HOST_PATTERN.test(host)) {
    throw new Error(`Invalid PI_ROAM_PUBLIC_HOST: ${JSON.stringify(raw)}`);
  }
  return host;
}

const UNRESERVED = /[A-Za-z0-9._~-]/;

// The host decodes a path and resolves its dot segments, and the edge and this
// proxy compare it as sent. So only a path with one spelling may pass.
export function isCanonicalPath(urlPath) {
  const raw = urlPath.split("?")[0];
  // Printable ASCII only. The host drops a fragment, and `\` can become `/`.
  if (!/^\/[\x21-\x7e]*$/.test(raw) || /[\\#]/.test(raw)) return false;
  for (const [, hex] of raw.matchAll(/%(.{0,2})/g)) {
    if (!/^[0-9a-f]{2}$/i.test(hex)) return false;
    const code = Number.parseInt(hex, 16);
    const char = String.fromCharCode(code);
    if (code < 0x20 || code === 0x7f || char === "/" || char === "\\")
      return false;
    if (UNRESERVED.test(char)) return false;
  }
  let decoded;
  try {
    decoded = decodeURIComponent(raw);
  } catch {
    return false;
  }
  return path.posix.normalize(decoded) === decoded;
}

export function isInvitePath(urlPath) {
  const clean = urlPath.split("?")[0];
  return INVITE_PREFIXES.some(
    (prefix) => clean === prefix.slice(0, -1) || clean.startsWith(prefix),
  );
}

export function isOwnerSignInPath(urlPath) {
  const clean = urlPath.split("?")[0];
  return OWNER_SIGN_IN_PREFIXES.some(
    (prefix) => clean === prefix.slice(0, -1) || clean.startsWith(prefix),
  );
}

export function isDeviceLinkPath(urlPath) {
  const clean = urlPath.split("?")[0];
  return DEVICE_LINK_PREFIXES.some(
    (prefix) => clean === prefix.slice(0, -1) || clean.startsWith(prefix),
  );
}

export function redactLogLine(line) {
  return line.replace(OWNER_SIGN_IN_LOG_PATTERN, "$1<redacted>");
}

export function pipeRedactedStream(readable, writable) {
  if (!readable) return;
  let pending = "";
  readable.setEncoding("utf8");
  readable.on("data", (chunk) => {
    pending += chunk;
    let newlineIndex = pending.indexOf("\n");
    while (newlineIndex !== -1) {
      const line = pending.slice(0, newlineIndex + 1);
      pending = pending.slice(newlineIndex + 1);
      writable.write(redactLogLine(line));
      newlineIndex = pending.indexOf("\n");
    }
  });
  readable.on("end", () => {
    if (pending.length > 0) {
      writable.write(redactLogLine(pending));
      pending = "";
    }
  });
}

export function isWidgetFramePath(urlPath) {
  const clean = urlPath.split("?")[0];
  return clean.startsWith(WIDGET_FRAME_PREFIX);
}

export function sanitizeForwardHeaders(rawHeaders, proxySecret) {
  const headers = {};
  for (const [key, value] of Object.entries(rawHeaders)) {
    if (value === undefined) continue;
    const lower = key.toLowerCase();
    if (lower === "x-roam-proxy-secret") continue;
    headers[lower] = value;
  }
  headers["x-roam-proxy-secret"] = proxySecret;
  return headers;
}

export function createProxyServer({
  publicHost,
  upstreamHost = "127.0.0.1",
  upstreamPort,
  proxySecret,
  disableInvites = true,
  disableOwnerSignIn = true,
  disableDeviceLinks = true,
  widgetLibsOrigin = "https://artifact.jomcgi.dev/_lib/",
  isReady = () => true,
}) {
  const expectedHost = normalizeHost(publicHost);
  const widgetCsp = buildWidgetCsp(widgetLibsOrigin);

  const server = http.createServer((req, res) => {
    const urlPath = req.url ?? "/";
    if (!isCanonicalPath(urlPath)) {
      res.writeHead(400, {
        "content-type": "text/plain; charset=utf-8",
        "cache-control": "no-store",
      });
      res.end("Bad Request\n");
      return;
    }
    const cleanPath = urlPath.split("?")[0];

    if (cleanPath === "/healthz") {
      res.writeHead(200, { "content-type": "text/plain; charset=utf-8" });
      res.end("ok\n");
      return;
    }
    if (cleanPath === "/readyz") {
      if (isReady()) {
        res.writeHead(200, { "content-type": "text/plain; charset=utf-8" });
        res.end("ready\n");
      } else {
        res.writeHead(503, { "content-type": "text/plain; charset=utf-8" });
        res.end("starting\n");
      }
      return;
    }

    const reqHost = (req.headers.host ?? "").trim().toLowerCase();
    if (reqHost !== expectedHost) {
      res.writeHead(421, { "content-type": "text/plain; charset=utf-8" });
      res.end("Misdirected Request\n");
      return;
    }

    if (disableInvites && isInvitePath(urlPath)) {
      res.writeHead(403, {
        "content-type": "text/plain; charset=utf-8",
        "cache-control": "no-store",
      });
      res.end("Invites are disabled on this Pi Roam host.\n");
      return;
    }

    if (disableOwnerSignIn && isOwnerSignInPath(urlPath)) {
      res.writeHead(403, {
        "content-type": "text/plain; charset=utf-8",
        "cache-control": "no-store",
      });
      res.end("Owner sign-in links are disabled on this Pi Roam host.\n");
      return;
    }

    if (disableDeviceLinks && isDeviceLinkPath(urlPath)) {
      res.writeHead(403, {
        "content-type": "text/plain; charset=utf-8",
        "cache-control": "no-store",
      });
      res.end("Device links are disabled on this Pi Roam host.\n");
      return;
    }

    const headers = sanitizeForwardHeaders(req.headers, proxySecret);
    // Avoid Node's global keep-alive pool on loopback: reusing a socket that
    // the upstream closed between requests surfaces as a spurious 502 on POST.
    delete headers.connection;
    delete headers["keep-alive"];
    const upstreamReq = http.request(
      {
        hostname: upstreamHost,
        port: upstreamPort,
        method: req.method,
        path: urlPath,
        headers,
        agent: false,
      },
      (upstreamRes) => {
        const outHeaders = { ...upstreamRes.headers };
        if (isWidgetFramePath(urlPath)) {
          outHeaders["content-security-policy"] = widgetCsp;
          outHeaders["x-content-type-options"] = "nosniff";
          outHeaders["referrer-policy"] = "no-referrer";
          outHeaders["x-frame-options"] = "SAMEORIGIN";
          delete outHeaders["set-cookie"];
          delete outHeaders["access-control-allow-origin"];
        }
        res.writeHead(upstreamRes.statusCode ?? 502, outHeaders);
        upstreamRes.pipe(res);
      },
    );

    upstreamReq.on("error", () => {
      if (!res.headersSent) {
        res.writeHead(502, { "content-type": "text/plain; charset=utf-8" });
        res.end("Bad Gateway\n");
      } else {
        res.destroy();
      }
    });

    req.pipe(upstreamReq);
  });

  server.on("upgrade", (req, socket, head) => {
    const urlPath = req.url ?? "/";
    if (!isCanonicalPath(urlPath)) {
      socket.write(
        "HTTP/1.1 400 Bad Request\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n",
      );
      socket.destroy();
      return;
    }
    const reqHost = (req.headers.host ?? "").trim().toLowerCase();
    if (reqHost !== expectedHost) {
      socket.write(
        "HTTP/1.1 421 Misdirected Request\r\nConnection: close\r\n\r\n",
      );
      socket.destroy();
      return;
    }

    const headers = sanitizeForwardHeaders(req.headers, proxySecret);
    const upstream = net.connect(upstreamPort, upstreamHost, () => {
      const lines = [`${req.method} ${urlPath} HTTP/${req.httpVersion}`];
      for (const [k, v] of Object.entries(headers)) {
        if (Array.isArray(v)) {
          for (const item of v) lines.push(`${k}: ${item}`);
        } else {
          lines.push(`${k}: ${v}`);
        }
      }
      upstream.write(`${lines.join("\r\n")}\r\n\r\n`);
      if (head && head.length > 0) upstream.write(head);
      upstream.pipe(socket);
      socket.pipe(upstream);
    });

    upstream.on("error", () => {
      socket.destroy();
    });
    socket.on("error", () => {
      upstream.destroy();
    });
  });

  return server;
}

export function ensurePrivateSubdir(root, ...segments) {
  let current = root;
  mkdirSync(current, { recursive: true, mode: 0o700 });
  chmodSync(current, 0o700);
  for (const segment of segments) {
    current = path.join(current, segment);
    mkdirSync(current, { recursive: true, mode: 0o700 });
    chmodSync(current, 0o700);
  }
  return current;
}

function mirrorReadOnlyTree(sourceDir, targetDir) {
  if (!existsSync(sourceDir)) return [];
  ensurePrivateSubdir(targetDir);
  const installed = [];
  for (const entry of readdirSync(sourceDir, { withFileTypes: true })) {
    const src = path.join(sourceDir, entry.name);
    const dst = path.join(targetDir, entry.name);
    if (entry.isDirectory()) {
      installed.push(...mirrorReadOnlyTree(src, dst));
    } else if (entry.isFile()) {
      if (existsSync(dst)) unlinkSync(dst);
      copyFileSync(src, dst);
      chmodSync(dst, 0o444);
      installed.push(dst);
    }
  }
  return installed;
}

export function ensureGlobalAgentsFile(homeDir, sourcePath) {
  if (!sourcePath || !existsSync(sourcePath)) return null;
  const targetDir = ensurePrivateSubdir(path.join(homeDir, ".config"), "pi");
  const targetPath = path.join(targetDir, "AGENTS.md");
  if (existsSync(targetPath)) unlinkSync(targetPath);
  copyFileSync(sourcePath, targetPath);
  chmodSync(targetPath, 0o444);
  return targetPath;
}

export function ensureGlobalPromptAssets(homeDir, sourcePiDir) {
  const installed = [];
  const agents = ensureGlobalAgentsFile(
    homeDir,
    path.join(sourcePiDir, "AGENTS.md"),
  );
  if (agents) installed.push(agents);
  for (const subdir of ["skills", "prompts"]) {
    const srcDir = path.join(sourcePiDir, subdir);
    if (existsSync(srcDir)) {
      const dstDir = ensurePrivateSubdir(
        path.join(homeDir, ".config"),
        "pi",
        subdir,
      );
      installed.push(...mirrorReadOnlyTree(srcDir, dstDir));
    }
  }
  return installed;
}

async function probeUpstream(port) {
  return new Promise((resolve) => {
    const req = http.get(
      { hostname: "127.0.0.1", port, path: "/", timeout: 1000, agent: false },
      (res) => {
        res.resume();
        resolve(res.statusCode !== undefined && res.statusCode < 500);
      },
    );
    req.on("error", () => resolve(false));
    req.on("timeout", () => {
      req.destroy();
      resolve(false);
    });
  });
}

async function main() {
  const appRoot = path.dirname(fileURLToPath(import.meta.url));
  const listenPort = Number(process.env.PORT || "8799");
  const internalPort = Number(process.env.PI_ROAM_INTERNAL_PORT || "8798");
  const configHome = process.env.XDG_CONFIG_HOME || "/etc/roam";
  const dataRoot = process.env.PI_ROAM_DATA_ROOT || "/data/roam";
  const cacheRoot = process.env.PI_ROAM_CACHE_ROOT || "/tmp/roam-cache";
  const publicHost = normalizeHost(process.env.PI_ROAM_PUBLIC_HOST);
  const disableInvites = process.env.PI_ROAM_DISABLE_INVITES !== "false";
  const disableOwnerSignIn =
    process.env.PI_ROAM_DISABLE_OWNER_SIGNIN !== "false";
  const disableDeviceLinks =
    process.env.PI_ROAM_DISABLE_DEVICE_LINKS !== "false";
  const widgetLibsOrigin =
    process.env.PI_ROAM_WIDGET_LIBS_ORIGIN ??
    "https://artifact.jomcgi.dev/_lib/";
  const proxySecret =
    process.env.PI_ROAM_PROXY_NONCE || randomBytes(32).toString("hex");

  const xdgDataHome = path.join(dataRoot, "data");
  const xdgStateHome = path.join(dataRoot, "state");
  const homeDir = process.env.HOME || "/tmp";
  ensurePrivateSubdir(dataRoot, "data", "pi", "pis");
  ensurePrivateSubdir(dataRoot, "state", "pi", "pis");
  ensurePrivateSubdir(cacheRoot, "pi", "pis");
  ensureGlobalPromptAssets(homeDir, path.join(configHome, "pi"));

  const piRoamBin =
    process.env.PI_ROAM_BIN ||
    path.join(
      appRoot,
      "node_modules",
      "@earendil-works",
      "pi-roam",
      "dist",
      "pi-roam.js",
    );

  let ready = false;
  const child = spawn(
    process.execPath,
    [piRoamBin, "server", "--port", String(internalPort)],
    {
      stdio: ["ignore", "pipe", "pipe"],
      env: {
        ...process.env,
        HOME: homeDir,
        XDG_CONFIG_HOME: configHome,
        XDG_DATA_HOME: xdgDataHome,
        XDG_STATE_HOME: xdgStateHome,
        XDG_CACHE_HOME: cacheRoot,
        PI_ROAM_PUBLIC_HOST: publicHost,
        PI_ROAM_PROXY_NONCE: proxySecret,
      },
    },
  );
  pipeRedactedStream(child.stdout, process.stdout);
  pipeRedactedStream(child.stderr, process.stderr);

  const probeTimer = setInterval(async () => {
    ready = await probeUpstream(internalPort);
  }, 1000);
  probeTimer.unref();

  const server = createProxyServer({
    publicHost,
    upstreamPort: internalPort,
    proxySecret,
    disableInvites,
    disableOwnerSignIn,
    disableDeviceLinks,
    widgetLibsOrigin,
    isReady: () => ready && child.exitCode === null,
  });

  server.listen(listenPort, "0.0.0.0", () => {
    console.log(
      `roam-proxy listening on 0.0.0.0:${listenPort} -> 127.0.0.1:${internalPort} (host=${publicHost})`,
    );
  });

  let shuttingDown = false;
  const shutdown = (signal) => {
    if (shuttingDown) return;
    shuttingDown = true;
    ready = false;
    clearInterval(probeTimer);
    server.close();
    if (child.exitCode === null) {
      child.kill(signal);
    }
  };

  process.on("SIGTERM", () => shutdown("SIGTERM"));
  process.on("SIGINT", () => shutdown("SIGINT"));

  child.on("exit", (code, signal) => {
    ready = false;
    clearInterval(probeTimer);
    server.close(() => {
      if (shuttingDown) {
        process.exit(0);
      }
      console.error(
        `pi-roam exited unexpectedly (code=${code}, signal=${signal})`,
      );
      process.exit(code ?? 1);
    });
  });
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === path.resolve(fileURLToPath(import.meta.url))
) {
  main().catch((err) => {
    console.error(err);
    process.exit(1);
  });
}
