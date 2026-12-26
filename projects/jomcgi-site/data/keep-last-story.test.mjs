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
// The clock of each run, 24 hours after the older storyboards below.
const DAY = Date.parse("2026-12-27T10:00:00Z");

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
  globalThis.fetch = async (address) => {
    appendFileSync(ASKS, address + "\\n");
    const reply = replies[address] ?? 404;
    return typeof reply === "number"
      ? new Response("", { status: reply })
      : new Response(reply);
  };
`;

/** One run of the job's snapshot step into a new copy of the site. */
function run(replies, { mode = "refresh", now = DAY } = {}) {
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
/** Rows 2 to 5: the release gets `wanted`, and the line ends with `outcome`. */
function row(site, wanted, outcome, { next = unknown, now = DAY } = {}) {
  for (const mode of ["sync", "refresh"]) {
    const after = run({ ...sections(NEW), ...next, ...site }, { mode, now });
    assert.equal(after.status, 20, after.stderr);
    assert.equal(line(after.stderr), MISFIT + outcome);
    assert.deepEqual(factory(after.files), wanted);
  }
}

test("row 1: a good set is new in a sync and in a refresh", () => {
  for (const mode of ["sync", "refresh"]) {
    const site = live(before.files);
    const after = run({ ...sections(NEW), ...newer, ...site }, { mode });
    assert.equal(after.status, 0, after.stderr);
    assert.deepEqual(factory(after.files), copyOf(newer));
  }
});

test("row 2: a story of exactly 24 hours is kept", () => {
  const kept = "kept the snapshot that the site has";
  row(live(before.files), factory(before.files), kept);
});

test("row 3: a withdrawn name takes the kept story off the site", () => {
  const outcome = (count) =>
    `the new manifest lacks names that the site has (${count}), so copied the new one`;
  const without = (change) => {
    const replies = { ...unknown };
    const manifest = JSON.parse(replies[`${MIRROR}/manifest.json`]);
    change(manifest);
    replies[`${MIRROR}/manifest.json`] = JSON.stringify(manifest);
    return replies;
  };
  const rename = (index, name) => (manifest) => {
    manifest[index]["DEMO-9"] = manifest[index][name];
    delete manifest[index][name];
  };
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
      now: DAY + 1,
    });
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

test("row 4: a story over 24 hours old is not kept", () => {
  const outcome =
    "the snapshot that the site has is over 24 hours old, so copied the new one";
  row(live(before.files), copyOf(unknown), outcome, { now: DAY + 1 });
});

test("row 5: a site without a story that this build can read gets the new one", () => {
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

test("row 6: a failed read of the site stops a refresh and never a sync", () => {
  const site = live(before.files);
  const manifest = `${SITE}/data/factory/manifest.json`;
  const lost = Object.keys(site).filter(
    (address) =>
      address.includes("/objects/") &&
      !(address.replace(`${SITE}/data/factory`, MIRROR) in unknown),
  );
  assert.equal(lost.length, 2);
  for (const [broken, message] of [
    [{ [manifest]: 503 }, /factory\/manifest\.json, attempt 3: 503/],
    [{ [lost[0]]: 404, [lost[1]]: 404 }, /attempt 1: 404/],
    [{ [lost[0]]: "{}" }, /Object digest mismatch/],
  ]) {
    const replies = { ...sections(NEW), ...unknown, ...site, ...broken };
    // run.sh deploys only after 0 and 20.
    const refresh = run(replies);
    assert.equal(refresh.status, 1, refresh.stderr);
    assert.match(refresh.stderr, message);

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
