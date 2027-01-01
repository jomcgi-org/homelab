// Tests for snapshot.mjs. Run: node snapshot.test.mjs
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import {
  mkdir,
  mkdtemp,
  readFile,
  readdir,
  rm,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { r2Getter, signGet, snapshot } from "./snapshot.mjs";

const SOURCES = JSON.parse(
  readFileSync(new URL("./sources.json", import.meta.url), "utf8"),
);
const STORYBOARD = "https://factory-data.jomcgi.dev/manifest.json";
// The experiment ledger stands beside the manifest.
const LEDGER = "https://factory-data.jomcgi.dev/experiments.json";
const none = () => new Response("", { status: 404 });

test("publishes a small summary and stamps HTML with the upstream forecast timestamp", async () => {
  const root = await mkdtemp(join(tmpdir(), "stars-page-"));
  const out = join(root, "data");
  await mkdir(out);
  const page = join(root, "stars.html");
  await writeFile(
    page,
    "<main><!--stars-summary-->old<!--/stars-summary--></main>",
  );
  const body = Buffer.from(
    JSON.stringify({
      count: 8,
      fetched_at: "2026-11-17T12:00:00Z",
      sites: Array.from({ length: 8 }, (_, i) => ({
        name: `Site <${i}>`,
        lat: 55,
        lon: -4,
        clear_dark_hours: i + 1,
        best_hours: [{ secretInlineMarker: "full-data-stays-out-of-html" }],
      })),
    }),
  );
  const sources = {
    sections: { stars: { bucket: "stars", files: { sites: "sites.json" } } },
  };
  await snapshot(
    sources,
    async () => ({ body, lastModified: "Tue, 17 Nov 2026 15:07:03 GMT" }),
    out,
  );
  const html = await readFile(page, "utf8");
  assert.match(html, /8 dark-sky sites/);
  assert.match(html, /2026-11-17T12:00:00.000Z/);
  assert.equal((html.match(/<li>/g) ?? []).length, 6);
  assert.match(html, /Site &lt;0&gt;/);
  assert.doesNotMatch(html, /full-data-stays-out-of-html|Site &lt;6&gt;/);
  const latest = JSON.parse(
    await readFile(join(out, "stars/latest.json"), "utf8"),
  );
  assert.equal(latest.asOf, "2026-11-17T15:07:03.000Z");
  assert.match(
    latest.files.summary,
    /^\/data\/stars\/v\/summary-[a-f0-9]{12}\.json$/,
  );
  const summaryBody = await readFile(join(root, latest.files.summary), "utf8");
  const summary = JSON.parse(summaryBody);
  assert.equal(summary.asOf, "2026-11-17T12:00:00.000Z");
  assert.equal(summary.snapshotAsOf, latest.generatedAt);
  assert.ok(Number.isFinite(Date.parse(latest.generatedAt)));
  assert.equal(summary.rows.length, 6);
  assert.ok(summaryBody.length < 2048);
  assert.doesNotMatch(summaryBody, /full-data-stays-out-of-html/);
  const embedded = JSON.parse(
    html.match(/id="stars-summary-data">([\s\S]*?)<\/script>/)[1],
  );
  assert.deepEqual(embedded, summary);
  for (const broken of ["<main>broken build</main>", ""]) {
    await writeFile(page, broken);
    await assert.rejects(
      snapshot(sources, async () => ({ body }), out),
      /missing its summary markers/,
    );
  }
});

test("sources name the factory Stars and Hikes manifests", () => {
  assert.match(
    SOURCES.endpoint,
    /^https:\/\/[0-9a-f]{32}\.r2\.cloudflarestorage\.com$/,
  );
  assert.equal(SOURCES.sections.stars.bucket, "factory-public");
  assert.equal(SOURCES.sections.stars.manifest, "stars-forecast/latest.json");
  assert.deepEqual(SOURCES.sections.stars.files, {
    sites: "sites.json",
    historyMap: "history-map.json",
    map: "map.json",
  });
  assert.deepEqual(SOURCES.sections.hikes, {
    bucket: "factory-public",
    manifest: "hikes/latest.json",
  });
});

test("signGet matches AWS SigV4 for a fixed request", () => {
  // Same canonical request and key derivation as the AWS SigV4 spec; region
  // "auto" and service "s3" as R2 uses them.
  const headers = signGet(
    "https://abc.r2.cloudflarestorage.com/stars/sites.json",
    { accessKeyId: "AKID", secretAccessKey: "SECRET" },
    new Date("2026-11-17T12:00:00Z"),
  );
  assert.equal(headers["x-amz-date"], "20261117T120000Z");
  assert.equal(
    headers["x-amz-content-sha256"],
    createHash("sha256").update("").digest("hex"),
  );
  assert.match(
    headers.Authorization,
    /^AWS4-HMAC-SHA256 Credential=AKID\/20261117\/auto\/s3\/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=[0-9a-f]{64}$/,
  );
  // Known answer, computed by an independent SigV4 implementation (Python
  // hmac/hashlib) from the same inputs.
  assert.ok(
    headers.Authorization.endsWith(
      "Signature=9736c8622ac774838ea618508ceb4df1345f0ab86f9c2006048e409a1e7b2df2",
    ),
  );
  // Deterministic: the same inputs give the same signature.
  const again = signGet(
    "https://abc.r2.cloudflarestorage.com/stars/sites.json",
    { accessKeyId: "AKID", secretAccessKey: "SECRET" },
    new Date("2026-11-17T12:00:00Z"),
  );
  assert.equal(headers.Authorization, again.Authorization);
});

test("writes content-named files and a latest.json index per section", async () => {
  const objects = {
    "stars/sites.json": ['{"sites":1}', "Tue, 17 Nov 2026 15:07:03 GMT"],
    "stars/history-map.json": ['{"h":1}', "Tue, 17 Nov 2026 15:07:03 GMT"],
    "stars/map.json": ['{"m":1}', "Tue, 17 Nov 2026 15:07:04 GMT"],
    "stars/walks.json": ['{"walks":[]}', "Tue, 17 Nov 2026 16:20:41 GMT"],
  };
  const get = async (bucket, key) => {
    const [body, lastModified] = objects[`${bucket}/${key}`];
    return { body: Buffer.from(body), lastModified };
  };
  const out = await mkdtemp(join(tmpdir(), "snapshot-"));
  const sources = {
    sections: {
      stars: { bucket: "stars", files: SOURCES.sections.stars.files },
      hikes: { bucket: "stars", files: { walks: "walks.json" } },
    },
  };
  const log = await snapshot(
    sources,
    get,
    out,
    new Date("2026-11-17T16:30:00Z"),
  );
  assert.equal(log.length, 4);

  const stars = JSON.parse(
    await readFile(join(out, "stars", "latest.json"), "utf8"),
  );
  assert.equal(stars.asOf, "2026-11-17T15:07:04.000Z");
  assert.equal(stars.generatedAt, "2026-11-17T16:30:00.000Z");
  const hash = createHash("sha256")
    .update('{"sites":1}')
    .digest("hex")
    .slice(0, 12);
  assert.equal(stars.files.sites, `/data/stars/v/sites-${hash}.json`);
  assert.equal(
    await readFile(join(out, "stars", "v", `sites-${hash}.json`), "utf8"),
    '{"sites":1}',
  );
  assert.deepEqual(stars.sources.walks, undefined);

  const hikes = JSON.parse(
    await readFile(join(out, "hikes", "latest.json"), "utf8"),
  );
  assert.equal(hikes.asOf, "2026-11-17T16:20:41.000Z");
  assert.equal(hikes.generatedAt, stars.generatedAt);
  assert.deepEqual(Object.keys(hikes.files), ["walks"]);
  assert.deepEqual((await readdir(join(out, "hikes", "v"))).length, 1);
  // A successful site refresh advances its own clock, even when the forecast
  // producer has not published another object. Keep the source age and hash.
  await snapshot(sources, get, out, new Date("2026-11-17T17:00:00Z"));
  const refreshed = JSON.parse(
    await readFile(join(out, "hikes", "latest.json"), "utf8"),
  );
  assert.equal(refreshed.generatedAt, "2026-11-17T17:00:00.000Z");
  assert.equal(refreshed.asOf, hikes.asOf);
  assert.deepEqual(refreshed.files, hikes.files);
});

test("a failed object read fails the snapshot", async () => {
  const fetchImpl = async () => new Response("denied", { status: 403 });
  const get = r2Getter(
    SOURCES.endpoint,
    { accessKeyId: "a", secretAccessKey: "b" },
    fetchImpl,
  );
  const out = await mkdtemp(join(tmpdir(), "snapshot-"));
  await assert.rejects(
    snapshot(SOURCES, get, out),
    /GET factory-public\/stars-forecast\/latest.json: 403/,
  );
});

test("a disabled section is skipped without reading its objects", async () => {
  const read = [];
  const get = async (bucket, key) => {
    read.push(`${bucket}/${key}`);
    throw new Error(`unexpected GET ${bucket}/${key}`);
  };
  // A deploy copy: the built pages, with the snapshot's output under data/.
  const dist = await mkdtemp(join(tmpdir(), "snapshot-"));
  const out = join(dist, "data");
  await mkdir(join(dist, ".trips-renderer"), { recursive: true });
  await writeFile(join(dist, ".trips-renderer", "render.mjs"), "");
  const pages = ["trips", "trip", "trip-day", "trip-timeline", "index"];
  for (const name of pages) await writeFile(join(dist, `${name}.html`), "");
  const log = await snapshot(
    { sections: { trips: { ...SOURCES.sections.trips, enabled: false } } },
    get,
    out,
  );
  assert.deepEqual(read, []);
  assert.deepEqual(log, [
    "trips: disabled, not snapshotted",
    "trips: pages removed",
  ]);
  // HOME-261: jomcgi.dev/* would serve the empty templates, so none deploy.
  assert.deepEqual(await readdir(dist), ["index.html"]);
});

test("r2Getter signs each request and returns the body and Last-Modified", async () => {
  const seen = [];
  const fetchImpl = async (url, init) => {
    seen.push([url, init.headers.Authorization]);
    return new Response("{}", {
      status: 200,
      headers: { "last-modified": "Tue, 17 Nov 2026 15:07:03 GMT" },
    });
  };
  const get = r2Getter(
    SOURCES.endpoint,
    { accessKeyId: "a", secretAccessKey: "b" },
    fetchImpl,
  );
  const { body, lastModified } = await get("stars", "sites.json");
  assert.equal(body.toString(), "{}");
  assert.equal(lastModified, "Tue, 17 Nov 2026 15:07:03 GMT");
  assert.equal(seen[0][0], `${SOURCES.endpoint}/stars/sites.json`);
  assert.match(seen[0][1], /^AWS4-HMAC-SHA256 Credential=a\//);
});

test("public manifest copies verified objects and fails on a missing object", async () => {
  const url = "https://factory-data.jomcgi.dev/manifest.json";
  const sources = { sections: {}, httpsManifests: { factory: url } };
  const object = '{"kind":"story"}';
  const path = `objects/${createHash("sha256").update(object).digest("hex")}.json`;
  const manifest = JSON.stringify({
    generatedAt: "2026-11-18T09:00:00Z",
    version: 1,
    story: path,
    goals: {},
    issues: {},
    sessions: {},
  });
  const out = await mkdtemp(join(tmpdir(), "snapshot-"));
  let missing = false;
  const fetchImpl = async (location, options) => {
    assert.equal(options.credentials, "omit");
    if (location === url) return new Response(manifest);
    if (location === LEDGER) return new Response("", { status: 404 });
    assert.equal(location, new URL(path, url).href);
    return new Response(object, { status: missing ? 404 : 200 });
  };
  await snapshot(sources, null, out, undefined, fetchImpl);
  assert.equal(await readFile(join(out, "factory", path), "utf8"), object);
  assert.equal(
    await readFile(join(out, "factory", "manifest.json"), "utf8"),
    manifest,
  );
  missing = true;
  await assert.rejects(
    snapshot(sources, null, out, undefined, fetchImpl),
    /404/,
  );
});

test("rejects a manifest without generatedAt before reading any object", async () => {
  const url = "https://factory-data.jomcgi.dev/manifest.json";
  const manifest = {
    version: 1,
    story: `objects/${"a".repeat(64)}.json`,
    goals: {},
    issues: {},
    sessions: {},
  };
  await assert.rejects(
    snapshot(
      { sections: {}, httpsManifests: { factory: url } },
      null,
      await mkdtemp(join(tmpdir(), "snapshot-")),
      undefined,
      async (location) => {
        assert.equal(location, url);
        return Response.json(manifest);
      },
    ),
    /Invalid storyboard manifest/,
  );
});

test("resolves and authenticates all three Stars manifest payloads", async () => {
  const out = await mkdtemp(join(tmpdir(), "stars-manifest-"));
  const config = SOURCES.sections.stars;
  const body = Buffer.from('{"sites":[]}');
  const hash = createHash("sha256").update(body).digest("hex");
  const files = {
    sites: `stars/sites-${hash}.json`,
    map: `stars/map-${hash}.json`,
    historyMap: `stars/history-map-${hash}.json`,
  };
  const get = async (bucket, key) => {
    assert.equal(bucket, config.bucket);
    if (key === config.manifest)
      return { body: Buffer.from(JSON.stringify({ files })) };
    assert.ok(
      Object.values(files).some((file) => key === `stars-forecast/${file}`),
    );
    return { body };
  };
  const sources = { sections: { stars: config } };
  await snapshot(sources, get, out);
  const index = JSON.parse(await readFile(join(out, "stars/latest.json")));
  assert.equal(
    index.sources.historyMap.key,
    `stars-forecast/${files.historyMap}`,
  );
  await assert.rejects(
    snapshot(
      sources,
      async (b, k) =>
        k === `stars-forecast/${files.map}`
          ? { body: Buffer.from("{}") }
          : get(b, k),
      out,
    ),
    /Digest mismatch/,
  );
});

test("hikes follows the upstream manifest and keeps its index on digest failure", async () => {
  const out = await mkdtemp(join(tmpdir(), "hikes-manifest-"));
  let body = Buffer.from('{"schema_version":2,"walks":[]}');
  const key = `walks-${createHash("sha256").update(body).digest("hex")}.json`;
  // The checked-in source: the manifest and its snapshot share one prefix.
  const sources = { sections: { hikes: SOURCES.sections.hikes } };
  let manifest = { walks: key };
  const get = async (bucket, path) => {
    assert.equal(bucket, "factory-public");
    if (path === "hikes/latest.json")
      return { body: Buffer.from(JSON.stringify(manifest)) };
    assert.equal(path, `hikes/${key}`);
    return { body, lastModified: "Sun, 29 Nov 2026 20:10:01 GMT" };
  };
  await snapshot(sources, get, out);
  const file = join(out, "hikes/latest.json");
  const first = await readFile(file, "utf8");
  const index = JSON.parse(first);
  const published = index.files.walks.replace("/data/", "");
  assert.deepEqual(await readFile(join(out, published)), body);
  assert.deepEqual(index.sources.walks, {
    bucket: "factory-public",
    key: `hikes/${key}`,
    lastModified: "2026-11-29T20:10:01.000Z",
  });
  assert.equal(index.asOf, "2026-11-29T20:10:01.000Z");
  // A manifest key that leaves the prefix is refused before any object read.
  for (const walks of [`../${key}`, `hikes/${key}`, "walks.json", undefined]) {
    manifest = { walks };
    await assert.rejects(snapshot(sources, get, out), /Invalid hikes manifest/);
  }
  manifest = { walks: key };
  body = Buffer.from("{}");
  await assert.rejects(snapshot(sources, get, out), /Digest mismatch/);
  assert.equal(await readFile(file, "utf8"), first);
});

test("a staged HTTPS manifest makes no requests or data directory", async () => {
  const out = await mkdtemp(join(tmpdir(), "staged-manifest-"));
  try {
    await snapshot(
      {
        sections: {},
        httpsManifests: {
          factory: {
            enabled: false,
            url: "https://factory-data.jomcgi.dev/manifest.json",
          },
        },
      },
      null,
      out,
      undefined,
      () => {
        throw new Error("unexpected manifest fetch");
      },
    );
    assert.deepEqual(await readdir(out), []);
  } finally {
    await rm(out, { recursive: true, force: true });
  }
});

const COPY_ONLY = { sections: {}, httpsManifests: { factory: STORYBOARD } };
function storyboard(count) {
  const bodies = new Map();
  const put = (value) => {
    const body = JSON.stringify(value);
    const path = `objects/${createHash("sha256").update(body).digest("hex")}.json`;
    bodies.set(new URL(path, STORYBOARD).href, body);
    return path;
  };
  const manifest = {
    generatedAt: "2026-11-18T09:00:00Z",
    version: 1,
    story: put({ kind: "story" }),
    goals: {},
    issues: {},
    sessions: Object.fromEntries(
      Array.from({ length: count - 1 }, (_, i) => [`s${i}`, put({ i })]),
    ),
  };
  return { bodies, manifest: JSON.stringify(manifest) };
}

test("reads storyboard objects several at a time, never more than sixteen", async () => {
  const { bodies, manifest } = storyboard(40);
  let active = 0;
  let most = 0;
  const out = await mkdtemp(join(tmpdir(), "snapshot-"));
  await snapshot(COPY_ONLY, null, out, undefined, async (location) => {
    if (location === STORYBOARD) return new Response(manifest);
    if (location === LEDGER) return none();
    most = Math.max(most, ++active);
    await new Promise((resolve) => setTimeout(resolve, 5));
    active--;
    return new Response(bodies.get(location));
  });
  assert.equal((await readdir(join(out, "factory/objects"))).length, 40);
  assert.equal(most, 16);
});

/** Copies a storyboard whose `targets` answer the first `times` asks with a
 * failure. Returns the times of the asks for each file, and the error. */
async function copyWith(failure, times, pick) {
  const { bodies, manifest } = storyboard(3);
  bodies.set(STORYBOARD, manifest);
  const targets = pick([...bodies.keys()]);
  const asks = new Map([...bodies.keys()].map((location) => [location, []]));
  const host = async (location, { redirect, signal }) => {
    assert.equal(redirect, "manual");
    signal.throwIfAborted();
    if (location === LEDGER) return none();
    asks.get(location).push(performance.now());
    return targets.includes(location) && asks.get(location).length <= times
      ? failure(signal)
      : new Response(bodies.get(location));
  };
  const out = await mkdtemp(join(tmpdir(), "snapshot-"));
  const error = await snapshot(COPY_ONLY, null, out, undefined, host).then(
    () => null,
    (reason) => reason,
  );
  await rm(out, { recursive: true });
  return { asks: targets.map((location) => asks.get(location)), error };
}
const status = (code) => () => new Response("", { status: code });
const objects = (locations) => locations.filter((l) => l !== STORYBOARD);
const oneObject = (locations) => locations.slice(0, 1);
const theManifest = () => [STORYBOARD];

test("asks three times in all when a failure can pass", async (t) => {
  const log = t.mock.method(console, "error", () => {});
  const limit = AbortSignal.timeout.bind(AbortSignal);
  t.mock.method(AbortSignal, "timeout", (ms) => {
    assert.equal(ms, 15_000);
    return limit(50);
  });
  const failures = {
    "a dropped connection": async () => {
      throw new TypeError("fetch failed", { cause: new Error("reset") });
    },
    "a reply that breaks off": () =>
      new Response(
        new ReadableStream({ pull: (body) => body.error(new Error("cut")) }),
      ),
    "a reply that never comes": (signal) =>
      new Promise((_, reject) => {
        signal.addEventListener("abort", () => reject(signal.reason));
      }),
    429: status(429),
    500: status(500),
    522: status(522),
  };
  await Promise.all(
    Object.entries(failures).map(async ([name, failure]) => {
      const [passes, ...stays] = await Promise.all([
        copyWith(failure, 2, objects),
        copyWith(failure, Infinity, oneObject),
        copyWith(failure, Infinity, theManifest),
      ]);
      assert.equal(passes.error, null, name);
      for (const { error } of stays)
        assert.match(error?.message, /^GET https.*, attempt 3: ./, name);
      // Every file has its own three asks, with a pause before each repeat.
      for (const [first, second, third, ...more] of [
        ...passes.asks,
        ...stays.flatMap(({ asks }) => asks),
      ]) {
        assert.ok(second - first > 390 && third - second > 790, name);
        assert.equal(more.length, 0, name);
      }
    }),
  );
  const lines = log.mock.calls.map(({ arguments: [line] }) => line);
  for (const cause of ["Error: reset", "Error: cut", "429"])
    assert.ok(lines.includes(`GET ${STORYBOARD}, attempt 2: ${cause}`), cause);
});

test("asks once when a failure cannot pass", async () => {
  for (const code of [302, 403, 404]) {
    const { asks, error } = await copyWith(status(code), Infinity, oneObject);
    assert.match(error.message, new RegExp(`: ${code}$`));
    assert.equal(asks[0].length, 1);
  }
  const wrong = await copyWith(() => new Response("{}"), Infinity, oneObject);
  assert.match(wrong.error.message, /digest mismatch/);
  assert.equal(wrong.asks[0].length, 1);
});

const run = (more = {}) => ({
  id: "HOME-7-abc1",
  issueKey: "HOME-7",
  target: "discord/render",
  contractPath: "projects/factory/discord/render/experiment.yaml",
  metric: "render_ns",
  direction: "min",
  guards: [{ metric: "allocs", maxRegressionPct: 5 }],
  outcome: "no_pr",
  stopReason: "plateau",
  baselineMetrics: { render_ns: 100, allocs: 10 },
  bestMetrics: { render_ns: 100, allocs: 10 },
  trialsSubmitted: 0,
  trialsKept: 0,
  totalMicrodollars: 0,
  trials: [],
  ...more,
});
const ledgerOf = (...runs) =>
  JSON.stringify({
    version: 1,
    kind: "experiments",
    generatedAt: "2026-12-07T00:00:00Z",
    runs,
  });

/** Copies a storyboard of one object whose host answers `reply` for the ledger.
 * Returns the log, the lines of `onMisfit` about the ledger, the asks for the
 * ledger and the ledger of the copy, or the error. `before` is a ledger that
 * the copy has. The story of `storyboard` is a misfit with a line of its own. */
async function copyLedger(reply, before) {
  const { bodies, manifest } = storyboard(1);
  const out = await mkdtemp(join(tmpdir(), "snapshot-"));
  const file = join(out, "factory/experiments.json");
  if (before !== undefined) {
    await mkdir(join(out, "factory"), { recursive: true });
    await writeFile(file, before);
  }
  const misfits = [];
  let asks = 0;
  const result = await snapshot(
    COPY_ONLY,
    null,
    out,
    undefined,
    async (location, options) => {
      if (location === STORYBOARD) return new Response(manifest);
      if (location !== LEDGER) return new Response(bodies.get(location));
      asks++;
      assert.equal(options.credentials, "omit");
      assert.equal(options.redirect, "manual");
      return reply();
    },
    {
      onMisfit: (line) => {
        if (line.includes("ledger")) misfits.push(line);
      },
    },
  ).then(
    (log) => ({ log }),
    (error) => ({ error }),
  );
  const ledger = await readFile(file, "utf8").catch(() => null);
  const story = await readFile(join(out, "factory/manifest.json"), "utf8");
  await rm(out, { recursive: true });
  return { ...result, misfits, asks, ledger, story };
}

test("copies the bytes of an experiment ledger that fits the schema", async () => {
  // The bytes of the publisher, and not a second form of the same value.
  const body = `${ledgerOf(run(), run({ id: "HOME-8-abc2", issueKey: "HOME-8" }))}\n`;
  const copy = await copyLedger(() => new Response(body), "old");
  assert.equal(copy.error, undefined);
  assert.equal(copy.ledger, body);
  assert.equal(copy.asks, 1);
  assert.deepEqual(copy.misfits, []);
  assert.ok(copy.log.includes("factory: copied the experiment ledger"));
});

test("a storyboard with no experiment ledger yet is a whole copy", async () => {
  // The publisher writes the ledger at the end of its first cycle with it.
  const copy = await copyLedger(none, "old");
  assert.equal(copy.error, undefined);
  assert.equal(copy.asks, 1);
  // A ledger that a run before left in the copy goes with it.
  assert.equal(copy.ledger, null);
  assert.deepEqual(copy.misfits, []);
  assert.ok(copy.log.includes("factory: no experiment ledger yet"));
  assert.ok(copy.story.includes("generatedAt"));
});

test("a ledger that does not fit the schema is not copied, and the line has no value", async () => {
  const secret = "Words of a trial";
  const rules = {
    "{": "#/definitions/experiments",
    [ledgerOf(run({ patch: secret }))]:
      "#/definitions/ExperimentRun/additionalProperties",
    [ledgerOf(run({ baselineMetrics: { render_ns: secret } }))]:
      "#/definitions/experimentMetrics/patternProperties/type",
    [ledgerOf(run({ outcome: secret }))]:
      "#/definitions/ExperimentRun/properties/outcome/enum",
    // Another document of the storyboard under the name of the ledger.
    [ledgerOf().replace('"experiments"', '"story"')]:
      "#/definitions/experiments/properties/kind/const",
  };
  for (const [body, rule] of Object.entries(rules)) {
    const copy = await copyLedger(() => new Response(body), "old");
    assert.equal(copy.error, undefined, rule);
    assert.equal(copy.ledger, null, rule);
    assert.deepEqual(copy.misfits, [
      "factory: the experiment ledger does not fit the schema of this build, " +
        `first rule ${rule}: copied none`,
    ]);
    assert.ok(!copy.misfits[0].includes(secret));
    // The storyboard of the same run is whole.
    assert.ok(copy.story.includes("generatedAt"), rule);
  }
});

test("a read of the ledger that fails for another cause fails the snapshot", async (t) => {
  t.mock.method(console, "error", () => {});
  for (const [code, asks] of [
    [302, 1],
    [403, 1],
    [500, 3],
  ]) {
    const copy = await copyLedger(() => new Response("", { status: code }));
    assert.match(
      copy.error?.message,
      new RegExp(`^GET ${LEDGER}, attempt ${asks}: ${code}$`),
    );
    assert.equal(copy.asks, asks);
    assert.equal(copy.ledger, null);
  }
});
