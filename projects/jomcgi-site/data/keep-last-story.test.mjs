// Runs main.mjs as the deploy Job does, with a stub for the network, and
// checks which Factory snapshot the release gets (HOME-2714). The tests named
// "row N" hold the rows of the table in ../README.md "Kept Factory story".
// ../run_test.sh holds what a sync and a refresh make of the exit code.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { brokenRule } from "./broken-rule.mjs";

const MAIN = fileURLToPath(new URL("./main.mjs", import.meta.url));
const { endpoint } = JSON.parse(
  readFileSync(new URL("./sources.json", import.meta.url), "utf8"),
);
const R2 = `${endpoint}/factory-public`;
const MIRROR = "https://factory-data.jomcgi.dev";
const SITE = "https://next.jomcgi.dev";
const SECRET = "Words of an object";
const MINUTE = 60 * 1000;
const HOUR = 60 * MINUTE;
// The generatedAt of the older storyboards below, and the clock of each run:
// the last moment at which a run keeps them.
const MADE = Date.parse("2026-12-26T10:00:00Z");
const LIMIT = MADE + 23 * HOUR;

const sha256 = (body) => createHash("sha256").update(body).digest("hex");
const story = (more = {}) => ({
  version: 1,
  kind: "story",
  headline: "A story",
  notice: "",
  narrative: [],
  stats: {},
  goals: [],
  workInProgress: [],
  recentlyShipped: [],
  charts: {
    shippedPerWeek: [],
    issueToMergeHours: [],
    reviewRounds: [],
    firstPassReviewRate: [],
  },
  ...more,
});
const goal = {
  version: 1,
  kind: "goal",
  id: "demo",
  title: "Demo",
  state: "Working",
  chapter: [],
  issueKeys: ["DEMO-1", "DEMO-2"],
  burnUp: [],
};
const issue = (number, title = "An issue") => ({
  version: 1,
  kind: "issue",
  key: `DEMO-${number}`,
  goalId: "demo",
  title,
  state: "Working",
  description: "",
  timeline: [],
});
const session = {
  version: 1,
  kind: "session",
  id: "one",
  issueKey: "DEMO-1",
  goalId: "demo",
  title: "A session",
  state: "Working",
  turns: [],
};

/** The replies of the mirror for one storyboard: an address and a body each. */
function mirror(minute, documents) {
  const replies = {};
  const put = (value) => {
    const body = JSON.stringify(value);
    const path = `objects/${sha256(body)}.json`;
    replies[`${MIRROR}/${path}`] = body;
    return path;
  };
  const [first, ...issues] = documents;
  replies[`${MIRROR}/manifest.json`] = JSON.stringify({
    version: 1,
    generatedAt: `2026-12-26T10:${minute}:00Z`,
    story: put(first),
    goals: { demo: put(goal) },
    issues: Object.fromEntries(issues.map((item) => [item.key, put(item)])),
    sessions: { one: put(session) },
  });
  return replies;
}

/** The replies of R2 for Stars and Hikes, with `fetched` in both. */
function sections(fetched) {
  const sites = JSON.stringify({ fetched_at: fetched, sites: [] });
  const walks = JSON.stringify({
    schema_version: 2,
    fetched_at: fetched,
    walks: [],
  });
  const replies = {
    [`${R2}/hikes/walks-${sha256(walks)}.json`]: walks,
    [`${R2}/hikes/latest.json`]: JSON.stringify({
      walks: `walks-${sha256(walks)}.json`,
    }),
  };
  const files = {};
  for (const [name, stem] of [
    ["sites", "sites"],
    ["historyMap", "history-map"],
    ["map", "map"],
  ]) {
    files[name] = `stars/${stem}-${sha256(sites)}.json`;
    replies[`${R2}/stars-forecast/${files[name]}`] = sites;
  }
  replies[`${R2}/stars-forecast/latest.json`] = JSON.stringify({ files });
  return replies;
}

/** What the live site serves after a deploy of `files`. */
const live = (files) =>
  Object.fromEntries(
    Object.entries(files).map(([path, body]) => [`${SITE}/data/${path}`, body]),
  );

const STUB = `
  import { appendFileSync, readFileSync } from "node:fs";
  const { REPLIES, ASKS } = process.env;
  const replies = JSON.parse(readFileSync(REPLIES, "utf8"));
  const now = Number(process.env.NOW);
  globalThis.Date = class extends Date {
    constructor(...parts) {
      super(...(parts.length ? parts : [now]));
    }
    static now() {
      return now;
    }
  };
  // A read that gets no answer ends after its time limit, here 300 times sooner.
  const timeout = AbortSignal.timeout.bind(AbortSignal);
  AbortSignal.timeout = (limit) => timeout(limit / 300);
  globalThis.fetch = async (address, { signal } = {}) => {
    appendFileSync(ASKS, address + "\\n");
    const reply = replies[address] ?? 404;
    if (reply === "no answer")
      return new Promise((_, reject) => {
        const open = setInterval(() => {}, 1000);
        signal.addEventListener("abort", () => {
          clearInterval(open);
          reject(signal.reason);
        });
      });
    return typeof reply === "number"
      ? new Response("", { status: reply })
      : new Response(reply);
  };
`;

/** One run of the job's snapshot step into a new copy of the site. */
function run(replies, { mode = "refresh", now = LIMIT } = {}) {
  const root = mkdtempSync(join(tmpdir(), "keep-"));
  try {
    const dist = join(root, "dist");
    const env = {
      ...process.env,
      REPLIES: join(root, "replies.json"),
      ASKS: join(root, "asks"),
      SITE_ORIGIN: SITE,
      MODE: mode,
      NOW: String(now),
      R2_ACCESS_KEY_ID: "id",
      R2_SECRET_ACCESS_KEY: "key",
    };
    mkdirSync(dist);
    writeFileSync(
      join(dist, "hikes.html"),
      "<!--hikes-summary:start--><!--hikes-summary:end-->",
    );
    writeFileSync(env.REPLIES, JSON.stringify(replies));
    writeFileSync(join(root, "stub.mjs"), STUB);
    const { status, stdout, stderr } = spawnSync(
      process.execPath,
      ["--import", join(root, "stub.mjs"), MAIN, join(dist, "data")],
      { env, encoding: "utf8" },
    );
    assert.ok(existsSync(join(dist, "data")), stderr);
    const files = {};
    for (const entry of readdirSync(join(dist, "data"), {
      recursive: true,
      withFileTypes: true,
    }))
      if (entry.isFile()) {
        const path = join(entry.parentPath, entry.name);
        files[path.slice(join(dist, "data/").length)] = readFileSync(
          path,
          "utf8",
        );
      }
    const asks = readFileSync(env.ASKS, "utf8").trim().split("\n");
    const hikes = readFileSync(join(dist, "hikes.html"), "utf8");
    return { status, stdout, stderr, files, asks, hikes };
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

const factory = (files) =>
  Object.fromEntries(
    Object.entries(files).filter(([path]) => path.startsWith("factory/")),
  );
/** The Factory files that a copy of the mirror's replies must hold. */
const copyOf = (replies) =>
  Object.fromEntries(
    Object.entries(replies).map(([address, body]) => [
      address.replace(MIRROR, "factory"),
      body,
    ]),
  );
const line = (stderr) => {
  const lines = stderr
    .split("\n")
    .filter((text) => text.startsWith("factory:"));
  assert.equal(lines.length, 1, stderr);
  assert.ok(!stderr.includes(SECRET), stderr);
  return lines[0];
};

const OLD = "2026-12-26T09:00:00Z";
const NEW = "2026-12-26T12:00:00Z";
const good = mirror("00", [story(), issue(1), issue(2)]);
const newer = mirror("30", [story({ notice: "New" }), issue(1), issue(2, "B")]);
const unknown = mirror("30", [
  story({ later: SECRET }),
  issue(1),
  issue(2, "B"),
]);

test("a story with an unknown field keeps the snapshot of the site", () => {
  const before = run({ ...sections(OLD), ...good });
  assert.equal(before.status, 0, before.stderr);
  assert.deepEqual(factory(before.files), copyOf(good));

  const after = run({ ...sections(NEW), ...unknown, ...live(before.files) });
  assert.equal(after.status, 20, after.stderr);
  assert.equal(
    line(after.stderr),
    "factory: 1 of 5 new objects do not fit the schema of this build " +
      "(story 1), first rule #/definitions/story/additionalProperties: " +
      "kept the snapshot that the site has",
  );
  assert.doesNotMatch(after.stdout, /factory: copied/);
  assert.deepEqual(factory(after.files), factory(before.files));

  // Stars and Hikes of the same run are new.
  for (const name of ["stars", "hikes"]) {
    const { files } = JSON.parse(after.files[`${name}/latest.json`]);
    const [path] = Object.values(files);
    assert.match(after.files[path.slice("/data/".length)], new RegExp(NEW));
  }
  assert.ok(after.hikes.includes("2026-12-26T12:00:00.000Z"));

  // The job reads from the site only what the new set does not have.
  const reads = after.asks.filter((address) => address.startsWith(SITE));
  const changed = Object.keys(copyOf(good)).filter(
    (path) => path === "factory/manifest.json" || !(path in copyOf(unknown)),
  );
  assert.equal(changed.length, 3);
  assert.deepEqual(
    reads.sort(),
    changed.map((path) => `${SITE}/data/${path}`).sort(),
  );
});

test("a good set replaces the snapshot and reads nothing from the site", () => {
  const before = run({ ...sections(OLD), ...good });
  const after = run({ ...sections(NEW), ...newer, ...live(before.files) });
  assert.equal(after.status, 0, after.stderr);
  assert.deepEqual(factory(after.files), copyOf(newer));
  assert.match(after.stdout, /^factory: copied 5 objects$/m);
  assert.doesNotMatch(after.stderr, /^factory:/m);
  assert.ok(!after.asks.some((address) => address.startsWith(SITE)));
});

test("the line counts each kind and names the first rule", () => {
  const before = run({ ...sections(OLD), ...good });
  const next = mirror("30", [
    story(),
    { ...issue(1), title: 7 },
    { ...issue(2), state: SECRET },
  ]);
  const after = run({ ...sections(NEW), ...next, ...live(before.files) });
  assert.equal(after.status, 20, after.stderr);
  assert.equal(
    line(after.stderr),
    "factory: 2 of 5 new objects do not fit the schema of this build " +
      "(issue 2), first rule #/definitions/issue/properties/title/type: " +
      "kept the snapshot that the site has",
  );
  assert.deepEqual(factory(after.files), factory(before.files));
});

const MISFIT =
  "factory: 1 of 5 new objects do not fit the schema of this build " +
  "(story 1), first rule #/definitions/story/additionalProperties: ";
const before = run({ ...sections(OLD), ...good });
/** One row in both modes: the release gets `wanted`, and the line ends with
 * `outcome`. Returns the two runs. */
function row(site, wanted, outcome, { next = unknown, now = LIMIT } = {}) {
  return ["sync", "refresh"].map((mode) => {
    const after = run({ ...sections(NEW), ...next, ...site }, { mode, now });
    assert.equal(after.status, 20, after.stderr);
    assert.equal(line(after.stderr), MISFIT + outcome);
    assert.deepEqual(factory(after.files), wanted);
    return after;
  });
}
const SITE_MANIFEST = `${SITE}/data/factory/manifest.json`;
const siteReads = ({ asks }) =>
  asks.filter((address) => address.startsWith(SITE));

test("row 1: a good set is new in a sync and in a refresh", () => {
  for (const mode of ["sync", "refresh"]) {
    const site = live(before.files);
    const after = run({ ...sections(NEW), ...newer, ...site }, { mode });
    assert.equal(after.status, 0, after.stderr);
    assert.deepEqual(factory(after.files), copyOf(newer));
  }
});

test("row 2: a story of exactly 23 hours is kept", () => {
  const kept = "kept the snapshot that the site has";
  row(live(before.files), factory(before.files), kept);
});

/** The replies of the mirror for `unknown` after a change of its manifest. */
function without(change) {
  const replies = { ...unknown };
  const manifest = JSON.parse(replies[`${MIRROR}/manifest.json`]);
  change(manifest);
  replies[`${MIRROR}/manifest.json`] = JSON.stringify(manifest);
  return replies;
}
const rename = (index, name) => (manifest) => {
  manifest[index]["DEMO-9"] = manifest[index][name];
  delete manifest[index][name];
};

test("row 3: a withdrawn name takes the kept story off the site", () => {
  const outcome = (count) =>
    `the new manifest lacks names that the site has (${count}), so copied the new one`;
  const renameId = (index, name) => (manifest) => {
    manifest[index].other = manifest[index][name];
    delete manifest[index][name];
  };
  for (const [change, count] of [
    [renameId("goals", "demo"), 1],
    [rename("issues", "DEMO-2"), 1],
    [renameId("sessions", "one"), 1],
    [
      (manifest) => {
        rename("issues", "DEMO-1")(manifest);
        renameId("sessions", "one")(manifest);
      },
      2,
    ],
  ]) {
    const next = without(change);
    row(live(before.files), copyOf(next), outcome(count), { next });
    // The age changes nothing here.
    row(live(before.files), copyOf(next), outcome(count), {
      next,
      now: LIMIT + 1,
    });
    // The names come before the objects: a site that has only its manifest
    // gives the same result, and the job asks for no object of the site.
    const site = { [SITE_MANIFEST]: live(before.files)[SITE_MANIFEST] };
    for (const after of row(site, copyOf(next), outcome(count), { next }))
      assert.deepEqual(siteReads(after), [SITE_MANIFEST]);
  }
});

test("a new name does not stop the keep", () => {
  const next = mirror("30", [
    story({ later: SECRET }),
    issue(1),
    issue(2, "B"),
    issue(3),
  ]);
  const after = run({ ...sections(NEW), ...next, ...live(before.files) });
  assert.match(line(after.stderr), /: kept the snapshot that the site has$/);
  assert.deepEqual(factory(after.files), factory(before.files));
});

test("row 4: a story over 23 hours old is not kept", () => {
  const outcome =
    "the snapshot that the site has is over 23 hours old, so copied the new one";
  for (const now of [LIMIT + 1, MADE + 72 * HOUR])
    row(live(before.files), copyOf(unknown), outcome, { now });
});

test("row 5: a story dated after the run is not kept, except for 5 minutes", () => {
  const site = live(before.files);
  const outcome =
    "the snapshot that the site has is dated after now, so copied the new one";
  for (const now of [MADE - 365 * 24 * HOUR, MADE - 5 * MINUTE - 1])
    row(site, copyOf(unknown), outcome, { now });
  const kept = "kept the snapshot that the site has";
  for (const now of [MADE - 4 * MINUTE, MADE - 5 * MINUTE])
    row(site, factory(before.files), kept, { now });
});

test("row 6: a site without a story that this build can read gets the new one", () => {
  const outcome =
    "the site has no snapshot that this build can read, so copied the new one";
  row({}, copyOf(unknown), outcome);
  // After a rollback, the site can have a story that the older build rejects.
  const old = mirror("00", [story({ later: "Old" }), issue(1), issue(2)]);
  row(live(copyOf(old)), copyOf(unknown), outcome);
  const manifest = `${SITE}/data/factory/manifest.json`;
  for (const body of ["<html>", "{}"])
    row({ ...live(before.files), [manifest]: body }, copyOf(unknown), outcome);
});

test("row 7: a failed read of the manifest of the site copies the new set", () => {
  const manifest = `${SITE}/data/factory/manifest.json`;
  const next = without(rename("issues", "DEMO-2"));
  const outcome =
    "the read of the snapshot that the site has failed, so copied the new one";
  const late = "TimeoutError: The operation was aborted due to timeout";
  for (const [reply, tries, reason] of [
    [403, 1, "403"],
    [302, 1, "302"],
    [503, 3, "503"],
    ["no answer", 3, late],
  ]) {
    const site = { ...live(before.files), [manifest]: reply };
    for (const { stderr } of row(site, copyOf(next), outcome, { next }))
      // The log has one line for each try, with the address and the reason.
      assert.deepEqual(
        stderr.split("\n").filter((text) => text.startsWith("GET ")),
        Array.from(
          { length: tries },
          (_, index) => `GET ${manifest}, attempt ${index + 1}: ${reason}`,
        ),
      );
    const after = run({ ...sections(NEW), ...next, ...site });
    const { issues } = JSON.parse(after.files["factory/manifest.json"]);
    assert.deepEqual(Object.keys(issues).sort(), ["DEMO-1", "DEMO-9"]);
    // No other address of the site is read.
    const reads = after.asks.filter((address) => address.startsWith(SITE));
    assert.deepEqual(reads, Array(tries).fill(manifest));
  }
});

test("row 8: a failed read of an object of the site stops a refresh and never a sync", () => {
  const site = live(before.files);
  const lost = Object.keys(site).filter(
    (address) =>
      address.includes("/objects/") &&
      !(address.replace(`${SITE}/data/factory`, MIRROR) in unknown),
  );
  assert.equal(lost.length, 2);
  for (const [broken, message] of [
    [{ [lost[0]]: 404, [lost[1]]: 404 }, /attempt 1: 404/],
    [{ [lost[0]]: "{}" }, /Object digest mismatch/],
  ]) {
    const replies = { ...sections(NEW), ...unknown, ...site, ...broken };
    // run.sh deploys only after 0 and 20.
    const refresh = run(replies);
    assert.equal(refresh.status, 1, refresh.stderr);
    assert.match(refresh.stderr, message);
    const said =
      `${MISFIT}the read of the snapshot that the site has failed, ` +
      "so copied none";
    assert.equal(line(refresh.stderr), said);
    // The line of the log stands before the fault.
    assert.ok(
      refresh.stderr.indexOf(said) < refresh.stderr.search(/^Error: /m),
    );

    const sync = run(replies, { mode: "sync" });
    assert.equal(sync.status, 20, sync.stderr);
    assert.equal(
      line(sync.stderr),
      `${MISFIT}the read of the snapshot that the site has failed, ` +
        "so copied the new one",
    );
    // No object of the other set is left over.
    assert.deepEqual(factory(sync.files), copyOf(unknown));
  }
});

test("names each kind of rule, and no value", () => {
  const entry = { label: "A", value: 1 };
  const charts = (firstPassReviewRate) =>
    story({ charts: { ...story().charts, firstPassReviewRate } });
  const event = { kind: "opened", at: "2026-12-26T10:00:00Z", text: "" };
  const at = "#/definitions";
  for (const [kind, value, rule] of [
    ["story", story(), null],
    ["goal", goal, null],
    ["issue", { ...issue(1), timeline: [event] }, null],
    ["session", session, null],
    ["story", [], `${at}/story/type`],
    [
      "story",
      { ...story(), version: 2 },
      `${at}/story/properties/version/const`,
    ],
    ["story", { ...story(), charts: undefined }, `${at}/story/required`],
    ["story", story({ headline: "5 issues" }), `${at}/narrative/pattern`],
    [
      "story",
      story({ stats: { "bad key": { ...entry, unit: "goals" } } }),
      `${at}/story/properties/stats/propertyNames/pattern`,
    ],
    [
      "story",
      story({ stats: { ok: { ...entry, unit: "days" } } }),
      `${at}/stat/properties/unit/enum`,
    ],
    [
      "story",
      charts([{ ...entry, value: 101 }]),
      `${at}/ratePoint/properties/value/maximum`,
    ],
    [
      "story",
      charts([{ ...entry, value: -1 }]),
      `${at}/ratePoint/properties/value/minimum`,
    ],
    [
      "goal",
      { ...goal, issueKeys: ["DEMO-1", "DEMO-1"] },
      `${at}/goal/properties/issueKeys/uniqueItems`,
    ],
    [
      "issue",
      { ...issue(1), timeline: [{ ...event, later: 1 }] },
      `${at}/event/oneOf`,
    ],
  ])
    assert.equal(brokenRule(kind, JSON.stringify(value)), rule);
  assert.equal(brokenRule("goal", "{"), `${at}/goal`);
  // A body that is nested too deep to compare is a misfit, not a fault.
  const deep = "[".repeat(1e5) + "]".repeat(1e5);
  const nested = JSON.stringify(goal).replace('["DEMO-1","DEMO-2"]', deep);
  assert.match(brokenRule("goal", nested), /^#\/definitions\//);
});

// The experiment ledger stands beside the manifest of the mirror. It is no
// object of the story, so the table of the story has no row for it.
const ledger = (runs) =>
  JSON.stringify({
    version: 1,
    kind: "experiments",
    generatedAt: "2026-12-26T10:00:00Z",
    runs,
  });
const LEDGER = `${MIRROR}/experiments.json`;

test("the release gets the experiment ledger with the story", () => {
  const body = ledger([]);
  const after = run({ ...sections(NEW), ...newer, [LEDGER]: body });
  assert.equal(after.status, 0, after.stderr);
  assert.deepEqual(factory(after.files), {
    ...copyOf(newer),
    "factory/experiments.json": body,
  });
  assert.match(after.stdout, /^factory: copied the experiment ledger$/m);
  // A mirror with no ledger yet gives a whole release without one.
  const first = run({ ...sections(NEW), ...newer });
  assert.equal(first.status, 0, first.stderr);
  assert.deepEqual(factory(first.files), copyOf(newer));
  assert.match(first.stdout, /^factory: no experiment ledger yet$/m);
  assert.equal(first.asks.filter((address) => address === LEDGER).length, 1);
});

test("a ledger that does not fit leaves the release without one, and a person sees it", () => {
  for (const mode of ["sync", "refresh"]) {
    const after = run(
      {
        ...sections(NEW),
        ...newer,
        [LEDGER]: ledger([{ id: "HOME-1-a", hypothesis: SECRET }]),
        // The ledger that the site has is never read.
        ...live({ "factory/experiments.json": ledger([]) }),
      },
      { mode },
    );
    assert.equal(after.status, 20, after.stderr);
    assert.equal(
      line(after.stderr),
      "factory: the experiment ledger does not fit the schema of this build, " +
        "first rule #/definitions/ExperimentRun/required: copied none",
    );
    // The story of the same run is new.
    assert.deepEqual(factory(after.files), copyOf(newer));
    assert.match(after.stdout, /^factory: copied 5 objects$/m);
    assert.ok(!after.asks.some((address) => address.startsWith(SITE)));
  }
});

test("a kept story still gets the new ledger", () => {
  const body = ledger([]);
  const after = run({
    ...sections(NEW),
    ...unknown,
    [LEDGER]: body,
    ...live(before.files),
  });
  assert.equal(after.status, 20, after.stderr);
  assert.match(line(after.stderr), /kept the snapshot that the site has$/);
  assert.deepEqual(factory(after.files), {
    ...factory(before.files),
    "factory/experiments.json": body,
  });
});
