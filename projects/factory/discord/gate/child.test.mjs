// The parent with a made-up child, so no browser runs here.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { EventEmitter, once } from "node:events";
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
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

const pause = (time) => new Promise((done) => setTimeout(done, time));
/** The numbers in this list that are live processes. */
const alive = (pids) =>
  pids.filter((pid) => {
    try {
      const stat = readFileSync(`/proc/${pid}/stat`, "latin1");
      return !/^\) [ZX]/.test(stat.slice(stat.lastIndexOf(")")));
    } catch {
      return false;
    }
  });

const command = [process.execPath, join(import.meta.dirname, "fake.mjs")];

/** Starts a gate with made-up children, and keeps their process ids. */
async function start({ spawn: make = spawn, ...options } = {}) {
  const pids = [];
  const log = [];
  const fatal = [];
  const gate = createGate({
    folder: root,
    command,
    log: (line) => log.push(line),
    fatal: (message) => fatal.push(message),
    spawn: (...args) => {
      const child = make(...args);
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
      while ((await health()) !== 200) {
        assert.deepEqual(fatal, []);
        await new Promise((done) => setTimeout(done, 20));
      }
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

/**
 * A folder in the place of /proc, for a made-up system. It has each live child,
 * and `memory(n)` gives the memory of the child n in MiB: the fields `resident`
 * and `shared` of its statm, and what it `grows` the memory of the system.
 * `meminfo` makes the text of that file from the memory in use.
 */
function system(name, memory, { meminfo = MEMINFO } = {}) {
  const proc = join(root, name);
  mkdirSync(proc);
  const use = (mib) => {
    const text = meminfo(mib);
    if (text !== null) writeFileSync(join(proc, "meminfo"), text);
  };
  const statm = (pid, { resident, shared = 0 }) => {
    const pages = [9e6, resident * 256, shared * 256, 0, 0, 0, 0];
    mkdirSync(join(proc, `${pid}`), { recursive: true });
    writeFileSync(join(proc, `${pid}`, "statm"), `${pages.join(" ")}\n`);
  };
  const IDLE = 500;
  use(IDLE);
  let count = 0;
  return {
    proc,
    use,
    statm,
    limits: { every: 5 },
    spawn: (...args) => {
      const child = spawn(...args);
      const one = memory(++count);
      statm(child.pid, one);
      writeFileSync(
        join(proc, `${child.pid}`, "stat"),
        `${child.pid} (node) S 1 ${child.pid}${" 0".repeat(20)}`,
      );
      use(IDLE + (one.grows ?? 0));
      child.once("exit", () => {
        rmSync(join(proc, `${child.pid}`), { recursive: true });
        use(IDLE);
      });
      return child;
    },
  };
}
const MEMINFO = (mib) =>
  `MemTotal:        3145728 kB\nMemFree:         ${String((3072 - mib) * 1024).padStart(8)} kB\nMemAvailable:           0 kB\n`;
/** The lines of a log, without the time of each. */
const untimed = (log) =>
  log.map((line) => {
    const { ms, ...rest } = JSON.parse(line);
    if ("run" in rest || "result" in rest) assert.ok(Number.isSafeInteger(ms));
    return rest;
  });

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
    `${LIGHT} not-measured: html: the answer is too long (limit: 24 MiB)`,
  ],
  ...[
    "states",
    "json",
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
    "picturesLong",
    "omittedText",
    "omittedMany",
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

// A complete answer is the result, and nothing after it counts.
for (const name of ["second", "late", "stays"])
  test(`a child that does "${name}" gave its answer`, async () => {
    const other = await start({ limits: { call: 20_000 } });
    try {
      await other.healthy();
      await other.post(name).then(({ status, body }) => {
        assert.equal(status, 200);
        assert.deepEqual(body.lines, []);
        assert.equal(body.screens.length, 1);
      });
      await goodAfter(other);
    } finally {
      await other.close();
    }
  });

test("an answer says how many pictures it does not have", async () => {
  const { body } = await gate.post("omitted");
  assert.equal(body.screens.length, 1);
  assert.equal(body.omitted, 3);
});

test("the pictures of an answer go from the top of each state", () => {
  const { choose, STATES } = answer;
  const screens = STATES.flatMap((state) =>
    [0, 1, 2].map((index) => ({ ...state, index, png: Buffer.alloc(300) })),
  );
  const chosen = (list, limits) =>
    choose(list, limits).map((one) => [
      STATES.findIndex(
        ({ width, theme }) => width === one.width && theme === one.theme,
      ),
      one.index,
    ]);
  // 300 bytes have 400 characters. Six pictures have room.
  assert.deepEqual(chosen(screens, { png: 400, pictures: 2_799 }), [
    [0, 0],
    [0, 1],
    [1, 0],
    [1, 1],
    [2, 0],
    [3, 0],
  ]);
  assert.equal(chosen(screens, { png: 400, pictures: 4_800 }).length, 12);
  assert.equal(chosen(screens, { png: 399, pictures: 4_800 }).length, 0);
  // A large picture takes the later ones of its state with it, and no other.
  screens[4].png = Buffer.alloc(303);
  assert.deepEqual(
    chosen(screens, { png: 400, pictures: 4_800 }).filter(
      ([state]) => state === 1,
    ),
    [[1, 0]],
  );
  assert.equal(chosen(screens, { png: 400, pictures: 4_800 }).length, 10);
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
    omitted: 0,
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
    // The child must start and write its states in this time.
    const other = await start({ limits: { call: 20_000 } });
    try {
      await other.healthy();
      const begin = performance.now();
      const { status, body } = await other.post(name);
      assert.ok(performance.now() - begin >= 19_900);
      assert.equal(status, 200);
      const state = name === "endless" ? "390 dark" : LIGHT;
      assert.deepEqual(body, {
        faults: body.faults,
        lines: [
          `${state} time-limit: html: not finished (limit: 20 s for the page)`,
        ],
        screens: [],
        omitted: 0,
      });
      assert.equal(await other.health(), 200);
      await goodAfter(other);
    } finally {
      await other.close();
    }
  });

test("a process that left the group ends with the child", async () => {
  const other = await start({ limits: { call: 20_000 } });
  try {
    await other.healthy();
    const file = join(root, "session");
    const { body } = await other.post(`session ${file}`);
    assert.match(body.lines[0], /time-limit/);
    const pid = Number(readFileSync(file, "utf8"));
    assert.ok(pid > 0);
    assert.deepEqual(alive([pid]), []);
    await goodAfter(other);
  } finally {
    await other.close();
  }
});

test("a child that the signal to its group misses ends too", async () => {
  const other = await start({
    limits: { call: 5_000 },
    // The child is in the group of this test, so it leads none.
    spawn: (file, args, options) =>
      spawn(file, args, { ...options, detached: false }),
  });
  try {
    await other.healthy();
    const { status, body } = await other.post("endless");
    assert.equal(status, 200);
    assert.match(body.lines[0], /time-limit/);
    assert.deepEqual(alive(other.pids), []);
    assert.deepEqual(other.fatal, []);
  } finally {
    await other.close();
  }
});

test("a process that does not end stops the service at one deadline", async () => {
  const proc = join(root, "proc");
  mkdirSync(proc);
  // The second run of the start check has the limit of a call too.
  const call = 5_000;
  const close = 4_000;
  let deaf = false;
  const other = await start({
    proc,
    limits: { call, close },
    spawn: (...args) => {
      const child = spawn(...args);
      if (deaf) {
        // This list says that the child lives, and its end makes no event.
        const fields = `S 1 ${child.pid}${" 0".repeat(20)}`;
        mkdirSync(join(proc, String(child.pid)));
        writeFileSync(
          join(proc, String(child.pid), "stat"),
          `${child.pid} (node) ${fields}`,
        );
        const emit = child.emit;
        child.emit = (name, ...rest) =>
          name !== "exit" &&
          name !== "close" &&
          emit.call(child, name, ...rest);
      }
      return child;
    },
  });
  try {
    await other.healthy();
    deaf = true;
    const begin = performance.now();
    await other.post("endless");
    const time = performance.now() - begin;
    assert.deepEqual(other.fatal, ["a process of a check did not end"]);
    // The waits share the deadline, so they take it once and not three times.
    assert.ok(time >= call + close - 100 && time < call + 2 * close);
  } finally {
    await other.close();
  }
});

test("a call takes less than the 45 seconds that its caller waits", () => {
  const { upload, uploads, wait, call, close } = LIMITS;
  const sum = (upload + uploads + wait + call + close) / 1_000;
  assert.ok(sum < 45, `${sum}`);
  const readme = readFileSync(new URL("README.md", import.meta.url), "utf8");
  assert.ok(readme.includes(`${sum} seconds at most`), `${sum}`);
});

test("the start check has room in the time of the startup probe", () => {
  const { start, call, close } = LIMITS;
  const sum = (start + call + 2 * close) / 1_000;
  assert.ok(sum < 180, `${sum}`);
  const readme = readFileSync(new URL("README.md", import.meta.url), "utf8");
  assert.ok(readme.includes(`take ${sum} seconds at most`), `${sum}`);
});

test("the documented worst case of the memory is the sum of the limits", () => {
  const FILES = 220; // what run 1 leaves in the temporary folder
  const sum = PARENT + FILES + (LIMITS.memory + LIMITS.shared) / MIB;
  assert.ok(sum < 3_072, `${sum}`);
  const readme = readFileSync(new URL("README.md", import.meta.url), "utf8");
  assert.ok(readme.includes(`${sum.toLocaleString("en")} MiB`), `${sum}`);
});

test("a child that writes single bytes takes no more than the bytes", async () => {
  let child;
  const other = await start({
    spawn: (...args) => {
      child = spawn(...args);
      return child;
    },
  });
  try {
    await other.healthy();
    const first = child;
    const call = other.post("endless");
    while (child === first) await pause(10);
    await once(child.stdout, "data"); // the states
    const memory = () => {
      const { heapUsed, arrayBuffers } = process.memoryUsage();
      return heapUsed + arrayBuffers;
    };
    const before = memory();
    const byte = Buffer.from("x");
    for (let i = 0; i < 3e6; i++) child.stdout.emit("data", byte);
    const grown = memory() - before;
    assert.ok(grown < 64 * MIB, `${Math.round(grown / MIB)} MiB`);
    child.stdout.emit("data", Buffer.from("\n"));
    assert.match((await call).body.lines[0], /the answer has a wrong shape/);
  } finally {
    await other.close();
  }
});

test("a spawn without streams is a failure of the service", async () => {
  let full = false;
  const other = await start({
    spawn: (...args) => {
      if (!full) return spawn(...args);
      // What Node gives when the process has no free file.
      const child = new EventEmitter();
      process.nextTick(() =>
        child.emit("error", Object.assign(new Error(), { code: "EMFILE" })),
      );
      return child;
    },
  });
  try {
    await other.healthy();
    full = true;
    assert.equal((await other.post("good")).status, 500);
    full = false;
    assert.equal((await other.post("good")).status, 200);
    // The two runs of the start check have the first lines.
    assert.match(other.log[2], /"result":500,"error":"EMFILE"/);
    assert.deepEqual(other.fatal, []);
  } finally {
    await other.close();
  }
});

/** The largest memory of the parent with the largest answers, in MiB. */
const PARENT = 640;
test(`the parent has less than ${PARENT} MiB for the largest answer`, async (t) => {
  // The parent alone, so the memory of this test does not count.
  const program = join(root, "parent.mjs");
  writeFileSync(
    program,
    `import { createGate } from ${JSON.stringify(new URL("gate.mjs", import.meta.url).href)};
    const gate = createGate({
      folder: ".",
      command: ${JSON.stringify(command)},
      limits: { wait: 120_000, call: 120_000, start: 120_000 },
      log() {},
    });
    gate.server.listen(0, "127.0.0.1", () => console.log(gate.server.address().port));`,
  );
  const parent = spawn(process.execPath, [program], {
    stdio: ["ignore", "pipe", "inherit"],
  });
  try {
    const [port] = await once(parent.stdout, "data");
    const url = `http://127.0.0.1:${Number(port)}`;
    while ((await fetch(`${url}/healthz`)).status !== 200) await pause(20);
    let held = 0;
    for (let i = 0; i < 5; i++) {
      let running = true;
      const call = fetch(`${url}/check?screens=12`, {
        method: "POST",
        headers: { "content-type": "text/html" },
        body: "<b>largest</b>",
      })
        .then((response) => response.arrayBuffer())
        .finally(() => (running = false));
      while (running) {
        const begin = performance.now();
        await (await fetch(`${url}/healthz`)).text();
        held = Math.max(held, performance.now() - begin);
      }
      const body = JSON.parse(Buffer.from(await call).toString("utf8"));
      assert.equal(body.faults.length, answer.FAULTS);
      assert.equal(body.screens.length, 48);
    }
    const status = readFileSync(`/proc/${parent.pid}/status`, "utf8");
    const most = Number(/^VmHWM:\s+(\d+) kB/m.exec(status)[1]) / 1024;
    t.diagnostic(
      `${Math.round(most)} MiB, and /healthz waited ${Math.round(held)} ms`,
    );
    assert.ok(most < PARENT, `${Math.round(most)} MiB`);
  } finally {
    parent.kill("SIGKILL");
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
    const { ms, memory, ...rest } = JSON.parse(line);
    assert.equal(typeof ms, "number");
    assert.equal(typeof memory, rest.result === 415 ? "undefined" : "number");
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

test("without the shared part, the resident sum ends no child", async () => {
  // gVisor gives such a sum for each check of a browser.
  const other = await start(
    system("honest", () => ({ resident: 6_000, grows: 300 })),
  );
  try {
    await other.healthy();
    await goodAfter(other);
    const run = {
      measure: "system",
      memory: 300,
      resident: 6_000,
      processes: 1,
    };
    assert.deepEqual(untimed(other.log), [
      { run: 1, ...run },
      { run: 2, ...run },
      { bytes: 11, faults: 0, result: "checked", stderr: 0, memory: 300 },
    ]);
  } finally {
    await other.close();
  }
});

test("without the shared part, the growth of the system ends a child", async () => {
  const most = (LIMITS.memory + LIMITS.shared) / MIB;
  const grows = [300, 300, most + 1, most];
  const other = await start(
    system("growth", (n) => ({ resident: 10, grows: grows[n - 1] })),
  );
  try {
    await other.healthy();
    const { status, body } = await other.post("endless");
    assert.equal(status, 200);
    assert.deepEqual(body.faults.length, 1);
    assert.match(
      body.lines[0],
      /^390 \w+ memory-limit: html: stopped \(limit: 768 MiB\)$/,
    );
    await goodAfter(other);
    const calls = untimed(other.log).slice(2);
    assert.deepEqual(
      calls.map(({ result, memory }) => [result, memory]),
      [
        ["memory-limit", most + 1],
        ["checked", most],
      ],
    );
  } finally {
    await other.close();
  }
});

test("a stop for memory in run 2 of the start check ends the watch", async () => {
  const other = await start(
    system("wrong", (n) => ({ resident: 10, grows: n === 1 ? 300 : 2_000 })),
  );
  try {
    await other.healthy();
    await goodAfter(other);
    await goodAfter(other);
    const [first, second, event, ...calls] = untimed(other.log);
    assert.deepEqual([first.run, first.memory], [1, 300]);
    assert.deepEqual([second.run, second.memory], [2, 2_000]);
    assert.deepEqual(event, {
      event: "no memory watch",
      memory: 2_000,
      limit: 1_536,
    });
    assert.deepEqual(
      calls.map(({ result, memory }) => [result, memory]),
      [
        ["checked", 2_000],
        ["checked", 2_000],
      ],
    );
  } finally {
    await other.close();
  }
});

for (const [measure, large, small, used] of [
  ["system", { resident: 9_000, grows: 2_500 }, { resident: 10 }, 2_500],
  [
    "processes",
    { resident: 9_000, shared: 100 },
    { resident: 200, shared: 100 },
    8_900,
  ],
])
  test(`run 1 has no limit for the measure "${measure}"`, async () => {
    // The watch is there after it: the third child is over the limit too.
    const other = await start(
      system(`run-1-${measure}`, (n) => (n === 2 ? small : large)),
    );
    try {
      await other.healthy();
      const [first, second] = untimed(other.log);
      assert.deepEqual([first.measure, first.memory], [measure, used]);
      assert.equal(second.measure, measure);
      const { body } = await other.post("endless");
      assert.match(body.lines[0], /memory-limit/);
      assert.ok(!other.log.some((line) => line.includes("event")));
    } finally {
      await other.close();
    }
  });

for (const [name, meminfo] of [
  ["no meminfo", () => null],
  ["no MemTotal", (mib) => MEMINFO(mib).replace("MemTotal", "Other")],
  ["no MemFree", (mib) => MEMINFO(mib).replace("MemFree", "Other")],
  ["no number", (mib) => MEMINFO(mib).replace(/MemFree: *\d+/, "MemFree: x")],
  [
    "no finite number",
    (mib) => MEMINFO(mib).replace("3145728", "9".repeat(400)),
  ],
])
  test(`a system with ${name} and no shared part has no watch`, async () => {
    const other = await start(
      system(name, () => ({ resident: 6_000, grows: 2_500 }), { meminfo }),
    );
    try {
      await other.healthy();
      await goodAfter(other);
      const lines = untimed(other.log);
      assert.deepEqual(
        lines.filter(({ event }) => event),
        [{ event: "no memory watch" }],
      );
      assert.equal(lines.at(-1).memory, 0);
    } finally {
      await other.close();
    }
  });

test("a system that tells the shared part never uses meminfo", async () => {
  // This meminfo ends each child that the watch judges by it.
  const fake = system("linux", () => ({
    resident: 400,
    shared: 100,
    grows: 2_500,
  }));
  const other = await start(fake);
  try {
    await other.healthy();
    await goodAfter(other);
    const run = {
      measure: "processes",
      memory: 300,
      resident: 400,
      processes: 1,
    };
    assert.deepEqual(untimed(other.log).slice(0, 2), [
      { run: 1, ...run },
      { run: 2, ...run },
    ]);
    // A child keeps its measure when its shared part goes away.
    const go = join(root, "keep");
    const call = other.post(`hold ${go}`);
    while (other.pids.length < 4) await pause(5);
    await pause(200);
    fake.statm(other.pids.at(-1), { resident: 700 });
    await pause(200);
    writeFileSync(go, "");
    assert.deepEqual((await call).body.lines, []);
    assert.equal(JSON.parse(other.log.at(-1)).memory, 700);
  } finally {
    await other.close();
  }
});

test("the shared part of the parent alone tells that this is Linux", async () => {
  // A process that just started can have none.
  const fake = system("early", () => ({ resident: 400, grows: 2_500 }));
  fake.statm(process.pid, { resident: 90, shared: 40 });
  const other = await start(fake);
  try {
    await other.healthy();
    await goodAfter(other);
    const lines = untimed(other.log);
    assert.equal(lines[0].measure, "processes");
    assert.deepEqual(
      lines.map(({ memory }) => memory),
      [400, 400, 400],
    );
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
    // The first call holds the turn until one of the others is refused.
    const go = join(root, "six");
    const first = other.post(`hold ${go}`);
    while (other.pids.length < 3) await pause(10);
    const calls = Array.from({ length: 5 }, (_, i) => other.post(`value ${i}`));
    const refused = await Promise.race(calls);
    assert.equal(refused.status, 503);
    assert.equal(refused.headers.get("retry-after"), "5");
    assert.deepEqual(refused.body, { error: "too many calls wait" });
    writeFileSync(go, "");
    assert.equal((await first).status, 200);
    const answers = await Promise.all(calls);
    assert.equal(answers.filter(({ status }) => status === 503).length, 1);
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
    while (other.pids.length < 3)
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
    // The two runs of the start check, the first call and the last one.
    assert.equal(other.pids.length, 4);
  } finally {
    await other.close();
  }
});

test("a stop ends the child that runs", async () => {
  const other = await start();
  await other.healthy();
  const call = other.post("endless").catch((error) => error);
  while (other.pids.length < 3)
    await new Promise((done) => setTimeout(done, 10));
  await other.close();
  assert.ok((await call) instanceof TypeError);
  assert.deepEqual(members(other.pids.at(-1)), []);
  assert.deepEqual(other.fatal, []);
});

for (const run of [1, 2])
  test(`a gate whose start check fails in run ${run} is never ready`, async () => {
    const program = join(root, `broken-${run}.mjs`);
    writeFileSync(program, 'console.error("no browser"); process.exit(3);');
    let runs = 0;
    const other = await start({
      spawn: (file, args, options) =>
        ++runs === run
          ? spawn(file, [program], options)
          : spawn(file, args, options),
    });
    try {
      while (!other.fatal.length) {
        assert.equal(await other.health(), 503);
        await pause(20);
      }
      assert.deepEqual(other.fatal, [
        `the first check failed in run ${run}: ${CRASH} (exit code 3, 11 bytes on stderr)`,
      ]);
      assert.equal(await other.health(), 503);
      assert.equal(runs, run);
      assert.equal(other.log.length, run);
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
    // The two runs of the start check have the first lines.
    assert.match(other.log[2], /"result":500,"error":"ENOENT"/);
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

test("a caller that leaves before its check takes no turn", async () => {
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
