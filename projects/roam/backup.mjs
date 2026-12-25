// Copies, checks and restores the stores of the Pi Roam host (README.md,
// "Backup and restore").
//
//   node backup.mjs snapshot <dir>  copy the stores of a running host to <dir>
//   node backup.mjs verify <dir>    check a copy
//   node backup.mjs stage <dir>     check a copy and stage it for the host
//
// The host keeps one SQLite store for the server and one for each session, all
// in WAL mode with normal locking. A store in use holds its newest data in the
// -wal file, so a copy of the main file alone loses it. SQLite's backup API
// reads both under a read lock and does not block the writer.
import {
  chmodSync,
  copyFileSync,
  existsSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { backup, DatabaseSync } from "node:sqlite";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath, pathToFileURL } from "node:url";
import { ensurePrivateSubdir } from "./proxy.mjs";

const MANIFEST = "manifest.json";
const SERVER_STORE = "server/store.sqlite";
const ATTEMPTS = 5;
const ALL_PAGES = 2 ** 31 - 1;

export function hostDataDir(dataRoot) {
  return path.join(dataRoot, "data", "pi", "pis", "default");
}

function hostVersion() {
  const pkg = JSON.parse(
    readFileSync(new URL("./package.json", import.meta.url), "utf8"),
  );
  return pkg.dependencies["@earendil-works/pi-roam"];
}

// The stores below `dir`, the server store first. The search index
// (server/search.sqlite) stays out: the host builds it again.
function listStores(dir) {
  const workers = path.join(dir, "workers");
  const sessions = existsSync(workers) ? readdirSync(workers).sort() : [];
  return [
    SERVER_STORE,
    ...sessions.map((session) => `workers/${session}/store.sqlite`),
  ].filter((store) => existsSync(path.join(dir, store)));
}

// Two lists of stores name the same stores, in any order.
function sameStores(a, b) {
  return [...a].sort().join("\n") === [...b].sort().join("\n");
}

function openReadOnly(file, options) {
  const url = pathToFileURL(file);
  for (const option of options) url.searchParams.set(option, "1");
  return new DatabaseSync(url, { readOnly: true, timeout: 5000 });
}

function fingerprint(file) {
  const s = statSync(file, { bigint: true });
  return [s.ino, s.size, s.mtimeNs, s.ctimeNs].join(":");
}

async function copyOnce(source, target) {
  // An open store has a -wal file, and SQLite's locks protect the read. The
  // pod mounts the volume read-only, so it must not write the -shm file.
  // SQLite cannot open a closed WAL store from a read-only volume, except as
  // an immutable file. Only a checkpoint writes the main file, so an unchanged
  // file means that no session wrote it during the copy.
  const open = existsSync(`${source}-wal`);
  const before = fingerprint(source);
  const db = openReadOnly(source, [open ? "readonly_shm" : "immutable"]);
  try {
    // One step takes all pages, so the copy is one read transaction.
    await backup(db, target, { rate: ALL_PAGES });
  } finally {
    db.close();
  }
  if (!open && fingerprint(source) !== before) {
    throw new Error(`${source} changed during the copy`);
  }
}

async function copyStore(source, target) {
  for (let attempt = 1; ; attempt++) {
    try {
      await copyOnce(source, target);
      checkStore(target);
      return true;
    } catch (error) {
      // A store that opens or closes now can fail one attempt.
      if (!existsSync(source)) return false;
      if (attempt === ATTEMPTS) throw error;
      console.error(`copy of ${source} failed, trying again: ${error.message}`);
      rmSync(target, { force: true });
      await sleep(1000);
    }
  }
}

function checkStore(file) {
  const db = openReadOnly(file, ["immutable"]);
  try {
    const problems = db
      .prepare("PRAGMA integrity_check")
      .all()
      .map((row) => row.integrity_check);
    if (problems.join() !== "ok") {
      throw new Error(`${file} is damaged: ${problems.slice(0, 5).join("; ")}`);
    }
    // An empty file is a valid SQLite database too.
    const { tables } = db
      .prepare("SELECT count(*) AS tables FROM sqlite_schema")
      .get();
    if (tables === 0) throw new Error(`${file} has no tables`);
  } finally {
    db.close();
  }
}

export async function snapshot(dataRoot, target) {
  const source = hostDataDir(dataRoot);
  const stores = [];
  const copy = async (store) => {
    const file = path.join(target, store);
    ensurePrivateSubdir(path.dirname(file));
    const copied = await copyStore(path.join(source, store), file);
    if (copied) {
      chmodSync(file, 0o600);
      stores.push(store);
    }
    return copied;
  };
  // The server store first. A session made after it is then only an unknown
  // folder in the copy. A session that the host deletes after it is still
  // named in the copied server store, and its own store is left out below.
  if (!(await copy(SERVER_STORE))) {
    throw new Error(`no ${SERVER_STORE} in ${source}`);
  }
  for (const store of listStores(source)) {
    if (store !== SERVER_STORE && !(await copy(store))) {
      rmSync(path.join(target, path.dirname(store)), { recursive: true });
      console.log(`left out ${store}: the host deleted it during the copy`);
    }
  }
  const manifest = {
    piRoam: hostVersion(),
    takenAt: new Date().toISOString(),
    stores,
  };
  writeFileSync(
    path.join(target, MANIFEST),
    `${JSON.stringify(manifest, null, 2)}\n`,
    { mode: 0o600 },
  );
  return manifest;
}

export function verify(dir) {
  const manifest = JSON.parse(readFileSync(path.join(dir, MANIFEST), "utf8"));
  const found = listStores(dir);
  if (found[0] !== SERVER_STORE) throw new Error(`${dir} has no server store`);
  if (!sameStores(found, manifest.stores)) {
    throw new Error(`the stores in ${dir} are not those of its ${MANIFEST}`);
  }
  for (const store of found) checkStore(path.join(dir, store));
  return manifest;
}

// The host takes a complete staged/ folder at its next start, before it opens a
// store: it replaces server/ and workers/ whole. Without the mark it drops the
// folder, so a stage that stops halfway changes nothing.
export function stage(dir, dataRoot) {
  const manifest = verify(dir);
  ensurePrivateSubdir(dataRoot, "data", "pi", "pis", "default");
  const staged = path.join(hostDataDir(dataRoot), "staged");
  rmSync(staged, { recursive: true, force: true });
  ensurePrivateSubdir(staged, "server");
  // Empty when the copy has no session, so that sessions of now do not stay.
  ensurePrivateSubdir(staged, "workers");
  for (const store of manifest.stores) {
    const file = path.join(staged, store);
    ensurePrivateSubdir(path.dirname(file));
    copyFileSync(path.join(dir, store), file);
    chmodSync(file, 0o600);
    checkStore(file);
  }
  markStaged(staged, manifest.stores);
  return manifest;
}

// The last step of a stage. The host drops an unmarked staged/ folder when it
// starts. A start during the copy leaves only the stores that came after it,
// and the mark would then make the host take a part of the copy.
export function markStaged(staged, stores) {
  if (!sameStores(listStores(staged), stores)) {
    throw new Error(
      `${staged} does not hold each store of the copy, because the host started during the stage; run the stage again`,
    );
  }
  ensurePrivateSubdir(staged, "workers");
  writeFileSync(path.join(staged, ".complete"), "", { mode: 0o600 });
}

async function main([command, dir]) {
  const dataRoot = process.env.PI_ROAM_DATA_ROOT;
  const commands = {
    snapshot: () => snapshot(dataRoot, dir),
    verify: () => verify(dir),
    stage: () => stage(dir, dataRoot),
  };
  if (!Object.hasOwn(commands, command) || !dir) {
    throw new Error("usage: backup.mjs snapshot|verify|stage <dir>");
  }
  if (command !== "verify" && !dataRoot) {
    throw new Error("PI_ROAM_DATA_ROOT is not set");
  }
  const { piRoam, takenAt, stores } = await commands[command]();
  console.log(
    `${command} ok: ${stores.length} stores, Pi Roam ${piRoam}, taken ${takenAt}`,
  );
}

if (
  process.argv[1] &&
  realpathSync(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  main(process.argv.slice(2)).catch((error) => {
    console.error(error);
    process.exit(1);
  });
}
