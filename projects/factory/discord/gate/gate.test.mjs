// The program itself, with a real browser. child.test.mjs has the parent alone.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import {
  cpSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
} from "node:fs";
import { createServer } from "node:http";
import { createServer as createListener } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { after, before, test } from "node:test";
import { artifactPolicy } from "../../../shared/design-system/check/policy.mjs";
import { STATES } from "./answer.mjs";
import { startChild } from "./child.mjs";
import { createGate, LIMITS } from "./gate.mjs";
import { members, memoryOf } from "./processes.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");
const KIT_PAGE = read(
  "../../../shared/design-system/kit/pages/report-text.html",
);

// The browser unpacks into this folder, which is new for each run.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "gate-"));
const unpacked = join(root, "render-gate");

const WORKER = join(import.meta.dirname, "worker.mjs");

const page = (body, head = "") =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Test</title>${head}</head><body><p>Words</p>${body}</body></html>`;
const script = (code) => page(`<script>${code}</script>`);
const LIB = "https://artifact.jomcgi.dev/_lib/";
const MIB = 1024 * 1024;

let program;
let origin;
let idle; // the files that a browser leaves after a good end
const log = [];
const RUNS = 2; // the lines of the start check
let calls = 0;

async function get(path) {
  const response = await fetch(origin + path);
  return { status: response.status, body: await response.json() };
}
async function post(html, query = "") {
  calls += 1;
  const response = await fetch(`${origin}/check${query}`, {
    method: "POST",
    headers: { "content-type": "text/html; charset=utf-8" },
    body: html,
  });
  return { status: response.status, body: await response.json() };
}

before(async () => {
  const listener = createListener().listen(0, "127.0.0.1");
  await once(listener, "listening");
  const { port } = listener.address();
  listener.close();
  origin = `http://127.0.0.1:${port}`;
  program = spawn(process.execPath, [join(import.meta.dirname, "main.mjs")], {
    env: { ...process.env, PORT: String(port), TMPDIR: root },
    stdio: ["ignore", "pipe", "inherit"],
  });
  createInterface(program.stdout).on("line", (line) => log.push(line));
  let seen = 0; // answers before the first check ended
  for (;;) {
    assert.equal(program.exitCode, null, "the program ended");
    const status = await get("/healthz").then(
      (one) => one.status,
      () => null, // not listening yet
    );
    if (status === 200) break;
    if (status === 503) seen += 1;
    await new Promise((done) => setTimeout(done, 50));
  }
  assert.ok(seen > 0);
  idle = readdirSync(unpacked).sort();
});
after(async () => {
  if (program?.exitCode === null && !program.signalCode) {
    program.kill("SIGKILL");
    await once(program, "exit");
  }
  rmSync(root, { recursive: true, force: true });
});

const names = ({ faults }) => [...new Set(faults.map(({ check }) => check))];

/**
 * Each run of the start check and each call has one line in the log. The line
 * can come after the answer.
 */
async function logged() {
  while (log.length < RUNS + calls)
    await new Promise((done) => setTimeout(done, 20));
  assert.equal(log.length, RUNS + calls);
  return log;
}

/**
 * The processes of this machine that run the browser of this test or a child,
 * also one that lost its parent and its group.
 */
const strays = () =>
  readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .filter((pid) => {
      try {
        return (
          readlinkSync(`/proc/${pid}/exe`).includes(unpacked) ||
          readFileSync(`/proc/${pid}/cmdline`, "utf8").includes(WORKER)
        );
      } catch {
        return false; // It ended, or it is of another user.
      }
    });

/**
 * The program runs on, nothing of the last page is alive or in the folder, and
 * a clean page has its normal answer.
 */
async function cleanAfter() {
  assert.equal(program.exitCode ?? program.signalCode, null);
  assert.deepEqual(members(program.pid), [program.pid]);
  assert.deepEqual(strays(), []);
  assert.deepEqual(readdirSync(unpacked).sort(), idle);
  const { status, body } = await post(page(""), "?screens=1");
  assert.equal(status, 200);
  assert.deepEqual(body.lines, []);
  assert.equal(body.screens.length, STATES.length);
}

test("the policy is the value of the edge file", () => {
  const values = read("../../../home-cluster/platform/edge/chart/values.yaml");
  const policy = read("policy.txt");
  assert.equal(policy, artifactPolicy(values));
  // The gate depends on these, so a change of the edge must show here.
  assert.match(policy, /^sandbox allow-scripts\b/);
  const parts = policy.split(";").map((part) => part.trim());
  for (const name of [
    "default-src",
    "connect-src",
    "frame-src",
    "form-action",
    "base-uri",
  ])
    assert.ok(parts.includes(`${name} 'none'`), name);
});

test("the start check runs twice, and Linux has the measure of the processes", async () => {
  const lines = (await logged()).slice(0, RUNS).map((line) => JSON.parse(line));
  for (const [index, line] of lines.entries()) {
    const { run, measure, ...numbers } = line;
    assert.equal(run, index + 1);
    assert.equal(measure, "processes");
    assert.deepEqual(Object.keys(numbers), [
      "ms",
      "memory",
      "resident",
      "processes",
    ]);
    for (const value of Object.values(numbers))
      assert.ok(Number.isSafeInteger(value) && value > 0, JSON.stringify(line));
    assert.ok(line.memory < line.resident);
  }
  assert.ok(lines[1].memory * MIB <= LIMITS.memory);
});

test("a page of the kit has no fault and gives its windows", async (t) => {
  const times = [];
  let body;
  for (let i = 0; i < 3; i++) {
    const begin = performance.now();
    ({ body } = await post(KIT_PAGE));
    times.push(Math.round(performance.now() - begin));
  }
  t.diagnostic(`three calls: ${times.join(", ")} ms`);
  assert.deepEqual(body.lines, []);
  assert.deepEqual(body.faults, []);
  for (const { width, theme } of STATES) {
    const height = width === 390 ? 844 : 900;
    const screens = body.screens.filter(
      (screen) => screen.width === width && screen.theme === theme,
    );
    const [{ of }] = screens;
    assert.equal(screens.length, Math.min(of, LIMITS.defaultScreens));
    for (const [index, screen] of screens.entries()) {
      assert.equal(screen.index, index);
      assert.equal(screen.of, of);
      const png = Buffer.from(screen.png, "base64");
      assert.equal(png.toString("latin1", 1, 4), "PNG");
      assert.equal(png.readUInt32BE(16), width);
      const tall = png.readUInt32BE(20);
      if (index === of - 1) assert.ok(tall > 0 && tall <= height);
      else assert.equal(tall, height);
    }
  }
});

// The gate serves the frozen files of house-3, so this is the proof that a page
// that a model copies from the tool `template` can be stored.
test("each page of the tool template has no fault", async (t) => {
  const folder = new URL("../artifacts/house-3/", import.meta.url);
  const files = readdirSync(folder).filter((name) => name.endsWith(".html"));
  assert.deepEqual(files.sort(), [
    "charts.html",
    "console.html",
    "decision.html",
    "explainer.html",
    "report.html",
  ]);
  for (const file of files) {
    const html = readFileSync(new URL(file, folder), "utf8");
    assert.ok(html.includes(`href="${LIB}house-3.css"`), file);
    const begin = performance.now();
    const { status, body } = await post(html, "?screens=1");
    t.diagnostic(`${file}: ${Math.round(performance.now() - begin)} ms`);
    assert.equal(status, 200, file);
    assert.deepEqual(body.lines, [], file);
    assert.deepEqual(body.faults, [], file);
    assert.equal(body.screens.length, STATES.length, file);
  }
});

// The browser refuses a file whose content does not have the hash of its tag.
// With no style sheet, the page has no font and a label of a chart has no contrast.
for (const [file, checks] of [
  ["house-3.css", ["fonts", "console", "contrast"]],
  ["house-3.js", ["console"]],
])
  test(`a wrong hash of ${file} is a fault`, async (t) => {
    const good = read("../artifacts/house-3/report.html");
    const tag = `${LIB}${file}" integrity="sha384-`;
    const at = good.indexOf(tag) + tag.length;
    assert.ok(at > tag.length);
    const other = good[at] === "A" ? "B" : "A";
    const { status, body } = await post(
      good.slice(0, at) + other + good.slice(at + 1),
      "?screens=0",
    );
    t.diagnostic(body.lines.slice(0, 12).join("\n"));
    assert.equal(status, 200);
    assert.deepEqual(names(body), checks);
    for (const state of STATES)
      assert.ok(
        body.faults.some(
          (one) =>
            one.check === "console" &&
            one.state.width === state.width &&
            one.state.theme === state.theme &&
            /integrity/.test(one.value),
        ),
        JSON.stringify(body.faults),
      );
  });

test("a planted fault comes back with its line", async () => {
  const { status, body } = await post(
    page('<p class="small" style="font-size: 13px">Small words</p>'),
    "?screens=0",
  );
  assert.equal(status, 200);
  assert.deepEqual(body.screens, []);
  assert.deepEqual(
    body.faults,
    STATES.map((state) => ({
      check: "type-floor",
      state,
      element: 'p.small "Small words"',
      value: "13 px",
      limit: "14 px",
      count: 1,
    })),
  );
  assert.equal(
    body.lines[0],
    '390 light type-floor: p.small "Small words": 13 px (limit: 14 px)',
  );
});

test("a state that does not end keeps the states before it", async () => {
  const { status, body } = await post(
    // One query only: each one stays in the memory while the loop runs.
    script(`const dark = matchMedia("(prefers-color-scheme: dark)").matches;
      while (dark) {}`),
    "?screens=1",
  );
  assert.equal(status, 200);
  assert.deepEqual(body.lines, [
    "390 dark time-limit: html: not finished (limit: 10 s for one state)",
  ]);
  assert.deepEqual(
    body.screens.map(({ width, theme }) => [width, theme]),
    [[390, "light"]],
  );
  await cleanAfter();
});

test("a page gets no answer from another host", async () => {
  let asked = 0;
  const outside = createServer((_, response) => {
    asked += 1;
    response.end("secret");
  });
  outside.listen(0, "127.0.0.1");
  await once(outside, "listening");
  const url = `http://127.0.0.1:${outside.address().port}/a.png`;
  try {
    // The policy stops the image, the filter stops the library file, and no
    // window opens.
    const { body } = await post(
      page(
        `<img alt="Outside" src="${url}"><script src="${LIB}none.js"></script><script>window.open("${url}?window")</script>`,
      ),
    );
    assert.deepEqual(names(body), ["csp", "network", "popup"]);
    assert.equal(asked, 0);
  } finally {
    outside.close();
  }
});

test("a prefetch of a page makes no connection", async () => {
  let connections = 0;
  const outside = createListener((socket) => {
    connections += 1;
    socket.destroy();
  });
  outside.listen(0, "127.0.0.1");
  await once(outside, "listening");
  const urls = [`http://127.0.0.1:${outside.address().port}/next`];
  const rules = {
    prefetch: [{ source: "list", urls, eagerness: "immediate" }],
  };
  try {
    const { status } = await post(
      page(`<script type="speculationrules">${JSON.stringify(rules)}</script>`),
    );
    assert.equal(status, 200);
    await cleanAfter();
    assert.equal(connections, 0);
  } finally {
    outside.close();
  }
});

// A report value of the page. The library builds its faults with this push.
const planted = (value) =>
  script(`const push = Array.prototype.push;
    Array.prototype.push = function (...items) {
      for (const one of items)
        if (one && typeof one === "object" && "element" in one) { ${value}; }
      return push.apply(this, items);
    };`).replace("<p>Words</p>", '<p style="font-size: 9px">Words</p>');
const SHARED = "let d = ['x']; for (let i = 0; i < 40; i++) d = [d, d];";

// Each of these pages is a failure of the page, so it has a name and a 200. A
// slow machine can stop a page at another limit, so some have more names.
for (const [name, html, ...faults] of [
  [
    "a library name of 300 letters",
    page(`<script src="${LIB}${"a".repeat(300)}"></script>`),
    ["network"],
  ],
  [
    "a library name with a NUL",
    page(`<script src="${LIB}%00"></script>`),
    ["network"],
  ],
  [
    "a refresh",
    page('<meta http-equiv="refresh" content="0;url=about:blank">'),
    ["navigation"],
  ],
  ["a reload", script("location.reload()"), ["navigation"]],
  [
    "a page that removes its root",
    script("document.documentElement.remove()"),
    ["not-measured"],
  ],
  [
    "a page that removes a function of the browser",
    script("requestAnimationFrame = null"),
    ["not-measured"],
  ],
  [
    "a window that opens",
    script('const w = open("about:blank"); new w.RTCPeerConnection()'),
    ["console", "popup"],
  ],
  ["a page that never ends", script("for (;;) {}"), ["time-limit"]],
  [
    "a page of 130,000 lines",
    page("<br>".repeat(130_000)),
    ["page-height"],
    ["memory-limit"],
    ["time-limit"],
  ],
  [
    "a page that fills the memory",
    script("const a = []; for (;;) a.push(new Uint8Array(1e8).fill(1));"),
    ["memory-limit"],
  ],
  [
    "a page that fills the memory with drawings",
    script(`const a = [];
      for (;;) {
        const c = document.createElement("canvas");
        c.width = c.height = 2000;
        c.getContext("2d").fillRect(0, 0, 2000, 2000);
        document.body.append(c);
        a.push(c);
      }`),
    ["memory-limit"],
  ],
  [
    "a console error with 100,001 values",
    script("console.error(...Array(100001).fill(0))"),
    ["crash"],
  ],
  [
    "a console message with 100,001 values",
    script("console.log(...Array(100001).fill(0))"),
    ["crash"],
  ],
  [
    "an element of lists that share their items",
    planted(`${SHARED} one.element = d`),
    ["time-limit"],
    ["memory-limit"],
    ["crash"],
  ],
  [
    "a count of lists that share their items",
    planted(`${SHARED} one.count = d`),
    ["not-measured"],
    ["time-limit"],
    ["memory-limit"],
    ["crash"],
  ],
  [
    "a count that is a large integer type",
    planted("one.count = 10n"),
    ["not-measured"],
  ],
  [
    "a count that holds itself",
    planted("const l = []; l[0] = l; one.count = l"),
    ["not-measured"],
  ],
  [
    "a count that is a long text",
    planted('one.count = "9".repeat(5e7)'),
    ["not-measured"],
    ["memory-limit"],
  ],
  [
    "a loop of bad calls to a binding",
    script('for (;;) __playwright__binding__("x")'),
    ["crash"],
    ["memory-limit"],
    ["time-limit"],
  ],
])
  test(`${name} is a named fault, and the next call works`, async (t) => {
    const { pid } = program;
    const begin = performance.now();
    const { status, body } = await post(html);
    const time = performance.now() - begin;
    t.diagnostic(
      `${body.lines?.[0]?.slice(0, 120)} after ${Math.round(time)} ms`,
    );
    assert.equal(status, 200);
    assert.ok(
      faults.some((allowed) => `${allowed}` === `${names(body)}`),
      `${names(body)}`,
    );
    assert.ok(time < LIMITS.call + LIMITS.close);
    await cleanAfter();
    assert.equal(program.pid, pid);
    await logged();
  });

test("a page of 100,000 px gives its first windows", async () => {
  const { status, body } = await post(
    page('<div style="height: 100000px"></div>'),
  );
  assert.equal(status, 200);
  assert.deepEqual(names(body), ["page-height"]);
  assert.equal(body.faults.length, STATES.length);
  assert.equal(body.faults[0].limit, "30000 px");
  assert.equal(body.screens.length, STATES.length * LIMITS.defaultScreens);
  for (const { width, png } of body.screens)
    assert.equal(Buffer.from(png, "base64").readUInt32BE(16), width);
  await cleanAfter();
});

test("a page that leaves much memory does not count against the next", async () => {
  const { status, body } = await post(
    script("globalThis.a = new Uint8Array(3e8).fill(1);"),
  );
  assert.equal(status, 200);
  assert.deepEqual(body.lines, []);
  await cleanAfter();
});

test("a page just under the height limit is under the memory limit", async () => {
  const { status, body } = await post(
    page(
      '<div style="height: 29900px; background: linear-gradient(#fff, #888)"></div>',
    ),
    "?screens=12",
  );
  assert.equal(status, 200);
  assert.deepEqual(body.lines, []);
  assert.equal(body.screens.length, STATES.length * LIMITS.screens);
});

test("a flood of messages fills no memory of the service and no log", async (t) => {
  // The service has no more than the answer and its own code.
  const MOST = 256 * MIB;
  let most = 0;
  const watch = setInterval(() => {
    const { resident, shared } = memoryOf([program.pid]);
    most = Math.max(most, resident - shared);
  }, 50);
  const { status, body } = await post(
    script(
      `for (let i = 0; ; i++) console.error("Private" + i + "x".repeat(1e6));`,
    ),
  );
  clearInterval(watch);
  t.diagnostic(`the service had ${Math.round(most / MIB)} MiB`);
  assert.equal(status, 200);
  assert.ok(["memory-limit", "time-limit"].includes(names(body).at(-1)));
  assert.ok(JSON.stringify(body).length < MIB);
  assert.ok(most > 0 && most < MOST);
  await cleanAfter();
  assert.doesNotMatch((await logged()).join(), /Private|xxx/);
});

/** The report of one child for the files of a folder. */
async function direct(html, { folder = import.meta.dirname, ...rest } = {}) {
  process.env.TMPDIR = unpacked;
  const request = {
    folder,
    html,
    screens: 1,
    png: LIMITS.png,
    pictures: LIMITS.pictures,
    timeout: LIMITS.state,
    ...rest.request,
  };
  const child = startChild(request, {
    command: [process.execPath, WORKER],
    limits: LIMITS,
    call: LIMITS.start,
    unwatched: () => assert.fail("no memory watch"),
    ...rest.options,
  });
  return (await child.done).report;
}

test("pictures that are too large are left out, and the report stays", async () => {
  // Noise has no smaller form. A window of 1360 px has 5 MiB in base64, and
  // one of 390 px has 1.3 MiB.
  const { status, body } = await post(
    page(
      `<canvas width="1360" height="2700" style="display: block"></canvas>
      <script>
        const context = document.querySelector("canvas").getContext("2d");
        const image = context.createImageData(1360, 2700);
        const words = new Uint32Array(image.data.buffer);
        let word = 1;
        for (let i = 0; i < words.length; i++) {
          word = (Math.imul(word, 1664525) + 1013904223) | 0;
          words[i] = (word >>> 8) | 0xff000000;
        }
        context.putImageData(image, 0, 0);
      </script>`,
    ),
  );
  assert.equal(status, 200);
  assert.deepEqual(names(body), ["overflow"]);
  assert.ok(body.screens.length > 0 && body.omitted > 0);
  for (const { width, png } of body.screens) {
    assert.equal(width, 390);
    assert.ok(png.length <= LIMITS.png);
  }
  const all = body.screens.reduce((sum, { png }) => sum + png.length, 0);
  assert.ok(all <= LIMITS.pictures);
  await cleanAfter();
});

test("the answer of a child reaches the caller", async (t) => {
  // This shows the time that the end of the browser adds to a call.
  process.env.TMPDIR = unpacked;
  let complete;
  const gate = createGate({
    folder: import.meta.dirname,
    log() {},
    spawn: (...args) => {
      const child = spawn(...args);
      let states = 0;
      child.stdout.on("data", (chunk) => {
        for (const byte of chunk) if (byte === 10) states += 1;
        if (states > STATES.length) complete ??= performance.now();
      });
      return child;
    },
  });
  gate.server.listen(0, "127.0.0.1");
  await once(gate.server, "listening");
  const url = `http://127.0.0.1:${gate.server.address().port}`;
  try {
    while ((await fetch(`${url}/healthz`)).status !== 200)
      await new Promise((done) => setTimeout(done, 50));
    const times = [];
    for (let i = 0; i < 5; i++) {
      complete = undefined;
      const response = await fetch(`${url}/check`, {
        method: "POST",
        headers: { "content-type": "text/html" },
        body: KIT_PAGE,
      });
      assert.deepEqual((await response.json()).faults, []);
      times.push(Math.round(performance.now() - complete));
    }
    t.diagnostic(`from the answer line to the reply: ${times.join(", ")} ms`);
    assert.ok(Math.max(...times) < LIMITS.close);
  } finally {
    await gate.close();
  }
});

test("the limit of the call names the state that ran", async () => {
  // Light must end in this time, also on a slow machine.
  const report = await direct(
    script(`const dark = matchMedia("(prefers-color-scheme: dark)").matches;
      while (dark) {}`),
    { request: { timeout: 60_000 }, options: { call: 15_000 } },
  );
  assert.deepEqual(report, {
    faults: [
      {
        check: "time-limit",
        state: { width: 390, theme: "dark" },
        element: "html",
        value: "not finished",
        limit: "15 s for the page",
        count: 1,
      },
    ],
    screens: [],
    omitted: 0,
  });
});

test("a page that links the kit needs each font family of the kit", async () => {
  const folder = join(root, "files");
  mkdirSync(folder);
  for (const name of ["lib", "policy.txt"])
    cpSync(join(import.meta.dirname, name), join(folder, name), {
      recursive: true,
      dereference: true,
    });
  // The fonts of the frozen stylesheet count too.
  for (const name of ["kit.css", "house-3.css"]) {
    const mono = readFileSync(join(folder, "lib", name), "utf8").match(
      /url\("(jetbrains-mono[^"]+)"\)/,
    )[1];
    rmSync(join(folder, "lib", mono), { force: true });
    const link = `<link rel="stylesheet" href="${LIB}${name}">`;
    const { faults } = await direct(page("", link), { folder });
    const fonts = faults.filter(({ check }) => check === "fonts");
    assert.deepEqual(
      fonts.map(({ value }) => value),
      STATES.map(() => "JetBrains Mono did not load"),
    );
  }
  const text = page("<p>https://…/_lib/kit.css</p>");
  assert.deepEqual((await direct(text, { folder })).faults, []);
});

test("a stop ends the child that runs, and the program ends with 0", async () => {
  const call = post(script("for (;;) {}")).catch((error) => error);
  let group;
  do {
    await new Promise((done) => setTimeout(done, 20));
    group = members(program.pid);
  } while (group.length < 4); // the program, a child and its browser
  const ended = once(program, "exit");
  program.kill("SIGTERM");
  assert.deepEqual(await ended, [0, null]);
  assert.ok((await call) instanceof TypeError);
  for (const pid of group) assert.deepEqual(members(pid), []);
  assert.deepEqual(strays(), []);
});
