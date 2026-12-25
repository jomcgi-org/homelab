// The parent with a made-up child, so no browser runs here.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { request } from "node:http";
import { isBuiltin } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, test } from "node:test";
import * as library from "../../../shared/design-system/check/check.mjs";
import * as answer from "./answer.mjs";
import { createGate, FIRST_PAGE, LIMITS } from "./gate.mjs";
import { members } from "./processes.mjs";

const MIB = 1024 * 1024;
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "child-"));
after(() => rmSync(root, { recursive: true, force: true }));

const command = [process.execPath, join(import.meta.dirname, "fake.mjs")];

/** Starts a gate with made-up children, and keeps their process ids. */
async function start(options = {}) {
  const pids = [];
  const log = [];
  const fatal = [];
  const gate = createGate({
    folder: root,
    command,
    log: (line) => log.push(line),
    fatal: (message) => fatal.push(message),
    spawn: (...args) => {
      const child = spawn(...args);
      pids.push(child.pid);
      return child;
    },
    ...options,
    // A busy machine can need long to start a process.
    limits: { wait: 120_000, call: 120_000, ...options.limits },
  });
  gate.server.listen(0, "127.0.0.1");
  await once(gate.server, "listening");
  const origin = `http://127.0.0.1:${gate.server.address().port}`;
  const health = async () => (await fetch(`${origin}/healthz`)).status;
  return {
    pids,
    log,
    fatal,
    health,
    origin,
    close: gate.close,
    async healthy() {
      while ((await health()) !== 200)
        await new Promise((done) => setTimeout(done, 20));
    },
    async post(name, { query = "", type = "text/html" } = {}) {
      const response = await fetch(`${origin}/check${query}`, {
        method: "POST",
        headers: { "content-type": type },
        body: `<b>${name}</b>`,
      });
      const { status, headers } = response;
      return { status, headers, body: await response.json() };
    },
  };
}

let gate;
before(async () => {
  gate = await start();
  assert.equal(await gate.health(), 503);
  await gate.healthy();
});
after(() => gate?.close());

/** No process of the last child is left, and the next call works. */
async function goodAfter(other = gate) {
  assert.deepEqual(members(other.pids.at(-1)), []);
  const { status, body } = await other.post("good");
  assert.equal(status, 200);
  assert.deepEqual(body.lines, []);
  assert.equal(body.screens.length, 1);
}

test("the program loads no file of the library or the browser tool", () => {
  const seen = new Set();
  const outside = [];
  const walk = (url) => {
    if (seen.has(url.href)) return;
    seen.add(url.href);
    const text = readFileSync(url, "utf8");
    // Each import has its name in a text, also one inside a function.
    assert.doesNotMatch(text, /\bimport\(|\brequire\b/, url.href);
    for (const [, name] of text.matchAll(
      /^(?:import|export|\})[^;]*?["']([^"']+)["'];/gm,
    ))
      if (name.startsWith("./")) walk(new URL(name, url));
      else if (!isBuiltin(name)) outside.push(name);
  };
  walk(new URL("main.mjs", import.meta.url));
  assert.deepEqual(outside, []);
  assert.deepEqual([...seen].map((url) => url.split("/").at(-1)).sort(), [
    "answer.mjs",
    "child.mjs",
    "gate.mjs",
    "main.mjs",
    "processes.mjs",
  ]);
});

test("the names and bounds are those of the library", () => {
  const { CHECKS, STATES, BOUNDS, LIB_URL } = library;
  assert.deepEqual(
    answer.STATES,
    STATES.map(({ width, theme }) => ({ width, theme })),
  );
  assert.deepEqual(answer.CHECKS.slice(0, CHECKS.length), CHECKS);
  assert.equal(answer.TEXT, BOUNDS.text);
  assert.equal(answer.FAULTS, BOUNDS.faults + 2);
  assert.ok(FIRST_PAGE.includes(`"${LIB_URL}kit.css"`));
  for (const count of [1, 2]) {
    const fault = {
      check: "csp",
      state: STATES[2],
      element: "a",
      value: "b",
      limit: "c",
      count,
    };
    assert.equal(answer.faultLine(fault), library.faultLine(fault));
  }
});

const LIGHT = "390 light";
const SHAPE = `${LIGHT} not-measured: html: the answer has a wrong shape (limit: a report)`;
const CRASH = `${LIGHT} crash: html: the check ended (limit: an answer)`;
for (const [name, line] of [
  [
    "huge",
    `${LIGHT} not-measured: html: the answer is too long (limit: 32 MiB)`,
  ],
  ...[
    "states",
    "json",
    "second",
    "empty",
    "deep",
    "many",
    "countText",
    "countZero",
    "countHalf",
    "elementList",
    "valueLong",
    "checkOther",
    "stateOther",
    "faultsMany",
    "faultsObject",
    "screensMany",
    "pngLong",
    "pngList",
  ].map((name) => [name, SHAPE]),
  // A line without an end is no answer.
  ...["silent", "half", "code", "killed"].map((name) => [name, CRASH]),
])
  test(`a child that does "${name}" gives a named fault`, async () => {
    const { status, body } = await gate.post(name);
    assert.equal(status, 200);
    assert.deepEqual(body.lines, [line]);
    assert.equal(body.faults.length, 1);
    assert.deepEqual(body.screens, []);
    await goodAfter();
  });

test("the largest report of the library is an answer", async () => {
  const { body } = await gate.post("full");
  assert.equal(body.faults.length, answer.FAULTS);
  assert.equal(body.faults[0].value, "[".repeat(answer.TEXT));
});

test("an answer has the known fields only", async () => {
  const { body } = await gate.post("added");
  const [{ width, theme }] = answer.STATES;
  assert.deepEqual(body, {
    faults: [
      {
        check: "console",
        state: { width, theme },
        element: "html",
        value: "Words",
        limit: "no error",
        count: 1,
      },
    ],
    lines: ["390 light console: html: Words (limit: no error)"],
    screens: [{ width, theme, index: 0, of: 1, png: "AAAA" }],
  });
});

for (const name of ["endless", "stubborn"])
  test(`a child that is "${name}" ends at the limit of the call`, async () => {
    const other = await start({ limits: { call: 5_000 } });
    try {
      await other.healthy();
      const begin = performance.now();
      const { status, body } = await other.post(name);
      assert.ok(performance.now() - begin >= 4_900);
      assert.equal(status, 200);
      const state = name === "endless" ? "390 dark" : LIGHT;
      assert.deepEqual(body, {
        faults: body.faults,
        lines: [
          `${state} time-limit: html: not finished (limit: 5 s for the page)`,
        ],
        screens: [],
      });
      assert.equal(await other.health(), 200);
      await goodAfter(other);
    } finally {
      await other.close();
    }
  });

test("a child that fills the memory is ended", async () => {
  const other = await start({ limits: { memory: 400 * MIB } });
  try {
    await other.healthy();
    const { status, body } = await other.post("memory");
    assert.equal(status, 200);
    assert.deepEqual(body.lines, [
      `${LIGHT} memory-limit: html: stopped (limit: 400 MiB)`,
    ]);
    await goodAfter(other);
  } finally {
    await other.close();
  }
});

test("the log counts the bytes on stderr and has no word of them", async () => {
  gate.log.length = 0;
  const { status, body } = await gate.post("stderr");
  assert.equal(status, 200);
  assert.deepEqual(body.lines, []);
  await gate.post("value Private words");
  await gate.post("x", { type: "text/plain" });
  const lines = gate.log.map((line) => {
    const { ms, ...rest } = JSON.parse(line);
    assert.equal(typeof ms, "number");
    return rest;
  });
  assert.deepEqual(lines, [
    { bytes: 13, faults: 0, result: "checked", stderr: 10 * MIB },
    { bytes: 26, faults: 1, result: "checked", stderr: 0 },
    { result: 415 },
  ]);
});

test("a system without /proc has no watch, and says so once", async () => {
  const other = await start({
    proc: join(root, "nothing"),
    limits: { every: 5 },
  });
  try {
    await other.healthy();
    await goodAfter(other);
    await other.post("code");
    await goodAfter(other);
    const events = other.log.filter((line) => line.includes("event"));
    assert.deepEqual(events, ['{"event":"no memory watch"}']);
  } finally {
    await other.close();
  }
});

test("six calls at once run one after the other, or get a 503", async () => {
  let live = 0;
  let most = 0;
  const other = await start({
    spawn: (...args) => {
      const child = spawn(...args);
      most = Math.max(most, ++live);
      child.on("close", () => (live -= 1));
      return child;
    },
  });
  try {
    await other.healthy();
    const answers = await Promise.all(
      Array.from({ length: 6 }, (_, i) => other.post(`value ${i}`)),
    );
    const refused = answers.filter(({ status }) => status === 503);
    assert.equal(refused.length, 1);
    assert.equal(refused[0].headers.get("retry-after"), "5");
    assert.deepEqual(refused[0].body, { error: "too many calls wait" });
    for (const [i, { status, body }] of answers.entries())
      if (status !== 503) assert.equal(body.faults[0].value, `${i}`);
    assert.equal(most, 1);
  } finally {
    await other.close();
  }
});

test("a call that waits too long gets a 503 and leaves the queue", async () => {
  const other = await start({ limits: { wait: 300 } });
  try {
    await other.healthy();
    const go = join(root, "go");
    let ended = false;
    const first = other.post(`hold ${go}`).then((one) => {
      ended = true;
      return one;
    });
    while (other.pids.length < 2)
      await new Promise((done) => setTimeout(done, 10));
    const { status, headers, body } = await other.post("good");
    // The first call holds the turn until this test lets it go.
    assert.equal(ended, false);
    assert.equal(status, 503);
    assert.equal(headers.get("retry-after"), "5");
    assert.deepEqual(body, { error: "the call waited too long" });
    assert.equal(await other.health(), 200);
    writeFileSync(go, "");
    assert.deepEqual((await first).body.lines, []);
    await goodAfter(other);
    // The first check, the first call and the last one.
    assert.equal(other.pids.length, 3);
  } finally {
    await other.close();
  }
});

test("a stop ends the child that runs", async () => {
  const other = await start();
  await other.healthy();
  const call = other.post("endless").catch((error) => error);
  while (other.pids.length < 2)
    await new Promise((done) => setTimeout(done, 10));
  await other.close();
  assert.ok((await call) instanceof TypeError);
  assert.deepEqual(members(other.pids.at(-1)), []);
  assert.deepEqual(other.fatal, []);
});

test("a gate whose first check fails is never ready", async () => {
  const program = join(root, "broken.mjs");
  writeFileSync(program, 'console.error("no browser"); process.exit(3);');
  const other = await start({ command: [process.execPath, program] });
  try {
    while (!other.fatal.length)
      await new Promise((done) => setTimeout(done, 20));
    assert.deepEqual(other.fatal, [
      `the first check failed: ${CRASH} (exit code 3, 11 bytes on stderr)`,
    ]);
    assert.equal(await other.health(), 503);
  } finally {
    await other.close();
  }
});

test("a child that does not start is a failure of the service", async () => {
  let broken = false;
  const other = await start({
    spawn: (file, ...rest) => spawn(broken ? "/nothing" : file, ...rest),
  });
  try {
    await other.healthy();
    broken = true;
    const { status, body } = await other.post("good");
    assert.equal(status, 500);
    assert.deepEqual(body, { error: "the page was not measured" });
    assert.match(other.log[0], /"result":500,"error":"ENOENT"/);
    broken = false;
    assert.equal((await other.post("good")).status, 200);
  } finally {
    await other.close();
  }
});

test("a child whose parent is gone ends itself", async () => {
  // The child starts as the gate starts it, and its thread holds no answer.
  const child = `import ${JSON.stringify(new URL("group.mjs", import.meta.url).href)};
    import { spawn } from "node:child_process";
    spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], { detached: true });
    process.stdout.write("ready", () => { for (;;) {} });`;
  const program = join(root, "orphan.mjs");
  writeFileSync(program, child);
  const parent = `const { spawn } = require("node:child_process");
    const child = spawn(process.execPath, [${JSON.stringify(program)}, String(process.pid)], { detached: true });
    child.stdout.once("data", () => {
      console.log(child.pid);
      process.kill(process.pid, "SIGKILL");
    });`;
  const { stdout } = spawnSync(process.execPath, ["-e", parent], {
    encoding: "utf8",
  });
  const pid = Number(stdout);
  assert.ok(pid > 0);
  // The limit of this test is the limit of Bazel.
  while (members(pid).length) await new Promise((done) => setTimeout(done, 50));
});

test("a body over 2 MiB gets a 413", async () => {
  const send = (bytes) =>
    fetch(`${gate.origin}/check`, {
      method: "POST",
      headers: { "content-type": "text/html" },
      body: "<b>good</b>".padEnd(bytes),
    });
  assert.equal((await send(LIMITS.body + 1)).status, 413);
  assert.equal((await send(LIMITS.body)).status, 200);
});

test("a wrong request gets its status and one line of JSON", async () => {
  const get = await fetch(`${gate.origin}/check`);
  assert.equal(get.status, 405);
  assert.equal(get.headers.get("allow"), "POST");
  assert.deepEqual(await get.json(), { error: "use POST" });
  assert.equal((await fetch(`${gate.origin}/other`)).status, 404);
  assert.equal((await gate.post("good", { type: "text/json" })).status, 415);
  for (const screens of ["13", "-1", "1.5", "all", ""])
    assert.equal(
      (await gate.post("good", { query: `?screens=${screens}` })).status,
      400,
    );
});

test("a caller that leaves takes no turn", async () => {
  const go = join(root, "leave");
  const before = gate.pids.length;
  const first = gate.post(`hold ${go}`);
  while (gate.pids.length === before)
    await new Promise((done) => setTimeout(done, 10));
  const leaver = request(`${gate.origin}/check`, {
    method: "POST",
    headers: { "content-type": "text/html" },
  });
  leaver.on("error", () => {});
  leaver.end("<b>good</b>");
  await once(leaver, "finish");
  await new Promise((done) => setTimeout(done, 200));
  leaver.destroy();
  await new Promise((done) => setTimeout(done, 200));
  writeFileSync(go, "");
  await first;
  await goodAfter();
  assert.equal(gate.pids.length, before + 2);
});
