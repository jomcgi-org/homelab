import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { once } from "node:events";
import {
  chmodSync,
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  rmSync,
  truncateSync,
  writeFileSync,
} from "node:fs";
import http from "node:http";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import test from "node:test";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import {
  BACKGROUND_CONTEXT,
  createHost,
  webSocketLink,
  Workspace,
} from "@earendil-works/pi-roam/v1";
import { WidgetKind } from "@earendil-works/pi-roam/v1/html-widgets";
import { WebSocket } from "@earendil-works/pi-roam/v1/server";
import {
  AgentConversation,
  SessionWorkspace,
} from "@earendil-works/pi-roam/v1/sessions";
import { hostDataDir, markStaged, snapshot, stage, verify } from "./backup.mjs";

const run = promisify(execFile);
const here = path.dirname(fileURLToPath(import.meta.url));
const PUBLIC_HOST = "roam.example.test";
const EDGE_HEADERS = {
  host: PUBLIC_HOST,
  origin: `https://${PUBLIC_HOST}`,
  "x-roam-user": "admin-1",
  "x-roam-name": "Admin",
  "x-roam-groups": "authentik Admins",
};

// Runs the cleanups of a test last to first. t.after runs them first to last,
// and so would remove a folder that a process still uses.
const cleanups = new WeakMap();
function defer(t, cleanup) {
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
function tempDir(t) {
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

// The job runs backup.mjs as a process of its own, and so does this.
async function backupCommand(command, dir, dataRoot) {
  const { stdout } = await run(
    process.execPath,
    [path.join(here, "backup.mjs"), command, dir],
    { env: { ...process.env, PI_ROAM_DATA_ROOT: dataRoot } },
  );
  return stdout;
}

async function freePort() {
  const server = net.createServer().listen(0, "127.0.0.1");
  await once(server, "listening");
  const { port } = server.address();
  server.close();
  await once(server, "close");
  return port;
}

function request(port, method, urlPath, headers = {}) {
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
    req.end();
  });
}

// Starts proxy.mjs, and so the pinned host, as the image does.
async function startHost(t, dataRoot) {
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

// Signs in through homelab.edgeauth and runs `work` as a page's client does.
async function asAdmin(port, work) {
  const signIn = await request(
    port,
    "POST",
    "/_pi-roam/sign-in/authentik/",
    EDGE_HEADERS,
  );
  assert.equal(signIn.status, 200, signIn.body);
  const socket = new WebSocket(
    `ws://127.0.0.1:${port}/chord`,
    ["pi-roam", `pi.token.${JSON.parse(signIn.body).token}`],
    { headers: EDGE_HEADERS },
  );
  const client = createHost({ onError: () => {} });
  client.connect(
    webSocketLink(socket),
    { principal: { kind: "server" } },
    BACKGROUND_CONTEXT,
  );
  try {
    await client.load([], BACKGROUND_CONTEXT);
    return await client.root(work, BACKGROUND_CONTEXT);
  } finally {
    socket.terminate();
  }
}

// The server store holds the widget's state. The session's store holds what
// the widget sent to the agent.
function writeState(port) {
  return asAdmin(port, async (ctx) => {
    const pi = await ctx.get(Workspace, { workspace: "" });
    const { workspace } = await pi.makeWorkspace(
      { kind: SessionWorkspace.name, name: "Proof", input: { model: null } },
      ctx,
    );
    const session = await ctx.get(Workspace, { workspace });
    const { thing } = await session.makeThing(
      { kind: WidgetKind.name, name: "Counter", input: { html: "<p>1</p>" } },
      ctx,
    );
    const widget = await ctx.get(WidgetKind.contract, { workspace, thing });
    await widget.changeState({ ops: [["s", ["count"], 7]] }, ctx);
    await widget.send(
      { version: 1, json: '"worker proof"', requestId: "proof-1" },
      ctx,
    );
    return { workspace, thing };
  });
}

function setCount(port, { workspace, thing }, count) {
  return asAdmin(port, async (ctx) => {
    const widget = await ctx.get(WidgetKind.contract, { workspace, thing });
    await widget.changeState({ ops: [["s", ["count"], count]] }, ctx);
  });
}

function readState(port, { workspace, thing }) {
  return asAdmin(port, async (ctx) => {
    const widget = await ctx.get(WidgetKind.contract, { workspace, thing });
    const talk = await ctx.get(AgentConversation, {
      session: workspace,
      conversation: "1",
    });
    const { items } = await talk.entries({ limit: 100 }, ctx);
    return {
      count: widget.widgetState.value.value.count,
      sent: JSON.stringify(items).includes("worker proof"),
    };
  });
}

test("a host starts from a copy of a running host and reads its state back", async (t) => {
  const dataRoot = path.join(tempDir(t), "roam");
  const copy = path.join(tempDir(t), "copy");
  const host = await startHost(t, dataRoot);
  const made = await writeState(host.port);
  assert.deepEqual(await readState(host.port, made), { count: 7, sent: true });

  assert.match(
    await backupCommand("snapshot", copy, dataRoot),
    /^snapshot ok: 2 stores, Pi Roam 1\.11\.0,/,
  );
  // The host still writes after the copy, and the copy does not have this.
  await setCount(host.port, made, 8);
  assert.equal((await readState(host.port, made)).count, 8);
  await host.stop();

  // The stores of a stopped host have no -wal file.
  const stopped = path.join(tempDir(t), "copy");
  assert.match(
    await backupCommand("snapshot", stopped, dataRoot),
    /^snapshot ok: 2 stores,/,
  );

  const emptyVolume = path.join(tempDir(t), "roam");
  for (const [name, root, from, count] of [
    ["an empty volume", emptyVolume, copy, 7],
    ["the same volume", dataRoot, copy, 7],
    ["a volume with older state", emptyVolume, stopped, 8],
  ]) {
    await t.test(`restores onto ${name}`, async (t) => {
      await backupCommand("stage", from, root);
      const restored = await startHost(t, root);
      assert.deepEqual(await readState(restored.port, made), {
        count,
        sent: true,
      });
      assert.equal(existsSync(path.join(hostDataDir(root), "staged")), false);
    });
  }
});

const WRITER = `
  import { DatabaseSync } from "node:sqlite";
  const db = new DatabaseSync(process.argv[1]);
  db.exec("PRAGMA journal_mode = WAL; CREATE TABLE sides (side TEXT PRIMARY KEY, n INTEGER)");
  db.exec("INSERT INTO sides VALUES ('left', 0), ('right', 0)");
  let n = 0;
  const write = () => {
    db.exec("BEGIN IMMEDIATE; UPDATE sides SET n = n + 1 WHERE side = 'left'");
    db.exec("UPDATE sides SET n = n + 1 WHERE side = 'right'; COMMIT");
    console.log(++n);
    setImmediate(write);
  };
  write();
`;

async function startWriter(t, dataRoot) {
  const file = path.join(hostDataDir(dataRoot), "server", "store.sqlite");
  mkdirSync(path.dirname(file), { recursive: true });
  const child = spawn(
    process.execPath,
    ["--input-type=module", "-e", WRITER, file],
    { stdio: ["ignore", "pipe", "inherit"] },
  );
  defer(t, async () => {
    const exited = once(child, "exit");
    child.kill("SIGKILL");
    await exited;
  });
  // The number of the last transaction that the writer reported as committed.
  let committed = 0;
  child.stdout.setEncoding("utf8").on("data", (chunk) => {
    committed = Number(chunk.trimEnd().split("\n").at(-1));
  });
  const commitAfter = async (n) => {
    while (committed <= n) await once(child.stdout, "data");
    return committed;
  };
  await commitAfter(0);
  return { file, commitAfter };
}

function sides(file) {
  const db = new DatabaseSync(file);
  try {
    return Object.fromEntries(
      db
        .prepare("SELECT side, n FROM sides")
        .all()
        .map(({ side, n }) => [side, n]),
    );
  } finally {
    db.close();
  }
}

test("a copy during writes holds whole transactions, from a read-only volume", async (t) => {
  const dataRoot = tempDir(t);
  const { file, commitAfter } = await startWriter(t, dataRoot);
  // As the pod's read-only mount does, for each user but root.
  const dir = path.dirname(file);
  for (const name of readdirSync(dir)) chmodSync(path.join(dir, name), 0o400);
  chmodSync(dir, 0o500);
  defer(t, () => chmodSync(dir, 0o700));

  let last = 0;
  for (let i = 0; i < 10; i++) {
    const copy = path.join(tempDir(t), "copy");
    const committed = await commitAfter(last);
    await snapshot(dataRoot, copy);
    const { left, right } = sides(path.join(copy, "server", "store.sqlite"));
    assert.equal(left, right);
    assert.ok(left >= committed, `copy ${i} lost ${committed - left} commits`);
    last = left;
  }
});

function idleHost(t, sessions = ["s1"]) {
  const dataRoot = tempDir(t);
  for (const store of ["server", ...sessions.map((s) => `workers/${s}`)]) {
    const dir = path.join(hostDataDir(dataRoot), store);
    mkdirSync(dir, { recursive: true });
    const db = new DatabaseSync(path.join(dir, "store.sqlite"));
    db.exec("PRAGMA journal_mode = WAL; CREATE TABLE t (v TEXT)");
    db.prepare("INSERT INTO t VALUES (?)").run("x".repeat(20000));
    db.close();
  }
  return dataRoot;
}

test("verify and stage refuse a copy that is not whole", async (t) => {
  const damage = {
    "a cut store": (dir) =>
      truncateSync(path.join(dir, "workers/s1/store.sqlite"), 8192),
    "an empty store": (dir) =>
      writeFileSync(path.join(dir, "workers/s1/store.sqlite"), ""),
    "a missing session": (dir) =>
      rmSync(path.join(dir, "workers"), { recursive: true }),
    "a missing server store": (dir) =>
      rmSync(path.join(dir, "server"), { recursive: true }),
  };
  for (const [name, harm] of Object.entries(damage)) {
    await t.test(name, async (t) => {
      const copy = path.join(tempDir(t), "copy");
      await snapshot(idleHost(t), copy);
      assert.equal(verify(copy).stores.length, 2);
      harm(copy);
      assert.throws(() => verify(copy));
      const target = tempDir(t);
      assert.throws(() => stage(copy, target));
      assert.equal(existsSync(hostDataDir(target)), false);
    });
  }
});

test("verify accepts session names that sort in two ways", async (t) => {
  // As a name, "a" comes before "a-b". As a path, "a-b/" comes before "a/".
  const copy = path.join(tempDir(t), "copy");
  await snapshot(idleHost(t, ["a", "a-b"]), copy);
  assert.equal(verify(copy).stores.length, 3);
});

test("stage does not mark a folder that lost a store", async (t) => {
  // A host that starts during a stage drops the folder, and the stage then
  // makes it again with only the stores that it had not copied yet.
  const copy = path.join(tempDir(t), "copy");
  const { stores } = await snapshot(idleHost(t), copy);
  const target = tempDir(t);
  stage(copy, target);
  const staged = path.join(hostDataDir(target), "staged");
  assert.equal(existsSync(path.join(staged, ".complete")), true);
  rmSync(path.join(staged, ".complete"));
  rmSync(path.join(staged, "server"), { recursive: true });
  assert.throws(() => markStaged(staged, stores), /does not hold each store/);
  assert.equal(existsSync(path.join(staged, ".complete")), false);
});

test("snapshot fails when the volume has no server store", async (t) => {
  await assert.rejects(
    snapshot(tempDir(t), path.join(tempDir(t), "copy")),
    /no server\/store\.sqlite/,
  );
});
