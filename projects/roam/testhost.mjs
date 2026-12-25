// Test helpers: start the pinned host as the image does, and act on it as the
// browser of a person behind the edge does.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { copyFileSync, cpSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import http from "node:http";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import {
  BACKGROUND_CONTEXT,
  createHost,
  webSocketLink,
} from "@earendil-works/pi-roam/v1";
import { WebSocket } from "@earendil-works/pi-roam/v1/server";
import { hostDataDir } from "./backup.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const PUBLIC_HOST = "roam.example.test";

// The headers that the edge sends for a person whom it signed in.
export function edgeHeaders({ user, name = user, groups = [] }) {
  return {
    host: PUBLIC_HOST,
    origin: `https://${PUBLIC_HOST}`,
    "x-roam-user": user,
    "x-roam-name": name,
    "x-roam-groups": groups.join(","),
  };
}

export const ADMIN = edgeHeaders({
  user: "admin-1",
  name: "Admin",
  groups: ["authentik Admins"],
});

// Runs the cleanups of a test last to first. t.after runs them first to last,
// and so would remove a folder that a process still uses.
const cleanups = new WeakMap();
export function defer(t, cleanup) {
  if (!cleanups.has(t)) {
    cleanups.set(t, []);
    t.after(async () => {
      for (const next of cleanups.get(t).reverse()) await next();
    });
  }
  cleanups.get(t).push(cleanup);
}

// The host binds sockets below its data folder, and a socket path holds at
// most 108 bytes. The temporary folder of a test runner can be too long for
// that, so this takes the first base that gives a short path.
const SHORT_PATH = 60;
export function tempDir(t) {
  let dir;
  for (const base of [os.tmpdir(), "/tmp", "/dev/shm"]) {
    if (path.join(base, "r-XXXXXX").length > SHORT_PATH) continue;
    try {
      dir = mkdtempSync(path.join(base, "r-"));
      break;
    } catch {
      // This base is not writable. Try the next one.
    }
  }
  assert.ok(dir, "no short temporary folder for the sockets of the host");
  defer(t, () => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

async function freePort() {
  const server = net.createServer().listen(0, "127.0.0.1");
  await once(server, "listening");
  const { port } = server.address();
  server.close();
  await once(server, "close");
  return port;
}

export function request(port, method, urlPath, headers = {}, json) {
  return new Promise((resolve, reject) => {
    const req = http.request(
      { hostname: "127.0.0.1", port, method, path: urlPath, headers },
      (res) => {
        let body = "";
        res.setEncoding("utf8");
        res.on("data", (chunk) => {
          body += chunk;
        });
        res.on("end", () => resolve({ status: res.statusCode, body }));
      },
    );
    req.on("error", reject);
    if (json !== undefined) {
      req.setHeader("content-type", "application/json");
      req.write(JSON.stringify(json));
    }
    req.end();
  });
}

// Starts proxy.mjs, and so the pinned host, as the image does.
export async function startHost(t, dataRoot, env = {}) {
  const scratch = tempDir(t);
  const config = path.join(scratch, "etc");
  mkdirSync(path.join(config, "pi", "server", "default"), { recursive: true });
  for (const file of ["pi.json", "models.json", "mcp.json"]) {
    copyFileSync(
      path.join(here, file),
      path.join(config, "pi", "server", "default", file),
    );
  }
  cpSync(
    path.join(here, "plugins", "homelab-edgeauth"),
    path.join(config, "pi", "plugins", "homelab-edgeauth"),
    { recursive: true, dereference: true },
  );
  mkdirSync(path.join(scratch, "home"));
  const port = await freePort();
  const child = spawn(process.execPath, [path.join(here, "proxy.mjs")], {
    stdio: ["ignore", "pipe", "pipe"],
    env: {
      ...process.env,
      HOME: path.join(scratch, "home"),
      XDG_CONFIG_HOME: config,
      PI_ROAM_DATA_ROOT: dataRoot,
      PI_ROAM_CACHE_ROOT: path.join(scratch, "cache"),
      PORT: String(port),
      PI_ROAM_INTERNAL_PORT: String(await freePort()),
      PI_ROAM_PUBLIC_HOST: PUBLIC_HOST,
      ...env,
    },
  });
  let log = "";
  for (const stream of [child.stdout, child.stderr]) {
    stream.setEncoding("utf8").on("data", (chunk) => {
      log += chunk;
    });
  }
  const stop = async () => {
    if (child.exitCode !== null || child.signalCode !== null) return;
    const exited = once(child, "exit");
    child.kill("SIGTERM");
    await exited;
  };
  defer(t, stop);
  for (let i = 0; ; i++) {
    const ready = await request(port, "GET", "/readyz").catch(() => undefined);
    if (ready?.status === 200) break;
    if (i === 300 || child.exitCode !== null) {
      throw new Error(`the host did not start:\n${log}`);
    }
    await sleep(200);
  }
  return { port, stop };
}

// Runs a command of the host on the socket in its data folder, as a process
// beside the host in the pod does. The answer is one line of JSON.
export async function serverCommand(dataRoot, name, args) {
  const socket = net.connect(path.join(hostDataDir(dataRoot), "server.sock"));
  socket.setEncoding("utf8");
  socket.write(`${JSON.stringify({ kind: "command", name, args })}\n`);
  let line = "";
  for await (const chunk of socket) line += chunk;
  return JSON.parse(line);
}

export const SIGN_IN = "/_pi-roam/sign-in/authentik/";

// Signs in through homelab.edgeauth and returns the token that a browser keeps.
export async function signIn(port, headers) {
  const answer = await request(port, "POST", SIGN_IN, headers);
  assert.equal(answer.status, 200, answer.body);
  return JSON.parse(answer.body).token;
}

// Opens the connection of a page. A refused one emits "close" too.
export function openSocket(port, headers, token) {
  const socket = new WebSocket(
    `ws://127.0.0.1:${port}/chord`,
    ["pi-roam", `pi.token.${token}`],
    { headers },
  );
  socket.on("error", () => {});
  return socket;
}

// Opens the page of a person: `run` acts as its client does, and `connect`
// gives that client a new connection.
export async function openPage(port, headers, token) {
  const client = createHost({ onError: () => {} });
  const page = {
    token: token ?? (await signIn(port, headers)),
    run: (work) => client.root(work, BACKGROUND_CONTEXT),
    connect() {
      page.socket = openSocket(port, headers, page.token);
      client.connect(
        webSocketLink(page.socket),
        { principal: { kind: "server" } },
        BACKGROUND_CONTEXT,
      );
    },
  };
  page.connect();
  await client.load([], BACKGROUND_CONTEXT);
  return page;
}

// Signs in as an administrator and runs `work` as the client of the page does.
export async function asAdmin(port, work) {
  const page = await openPage(port, ADMIN);
  try {
    return await page.run(work);
  } finally {
    page.socket.terminate();
  }
}
