import { afterEach, expect, it, vi } from "vitest";
import { concurrency, createLoader, entryOf, fillStats, retry } from "./data";
import {
  fixtureFiles,
  fixtureManifest,
  indexedFiles,
  mockFiles,
  replaceObject,
} from "./test-fixtures";

const delays = retry.delays;
afterEach(() => {
  retry.delays = delays;
});
const objectReads = (fetch: ReturnType<typeof mockFiles>) =>
  fetch.mock.calls.map(([url]) => url.replace("/data/factory/", ""));

it("fills repeated, zero and fractional stats and uses a dash for unknown keys", () => {
  expect(
    fillStats(
      "{{stat:zero}} / {{stat:hours}} / {{stat:zero}} / {{stat:missing}} / {{stat:constructor}}",
      {
        zero: { label: "Zero", value: 0, unit: "issues" },
        hours: { label: "Hours", value: 12.5, unit: "hours" },
      },
    ),
  ).toBe("0 / 12.5 / 0 / – / –");
});

it("loads the manifest first, verifies each object, and reuses immutable objects", async () => {
  const fetch = mockFiles();
  const load = createLoader();
  const signal = new AbortController().signal;
  const snapshot = await load(signal);
  expect(fetch.mock.calls[0]![0]).toBe("/data/factory/manifest.json");
  // The manifest, its ten objects, and the ledger of the experiments.
  expect(fetch).toHaveBeenCalledTimes(12);
  expect(snapshot.story?.kind).toBe("story");
  expect(snapshot.experiments?.runs).toHaveLength(6);
  expect(snapshot.goals["reading-list"]?.kind).toBe("goal");
  expect(snapshot.issues["DEMO-104"]?.kind).toBe("issue");
  expect(snapshot.sessions["demo-build"]?.kind).toBe("session");
  // The next load reads the manifest again, and the ledger with it: the
  // ledger has no hash in its name, so only a read shows a change.
  const next = await load(signal);
  expect(fetch).toHaveBeenCalledTimes(14);
  expect(fetch.mock.calls.slice(12).map(([url]) => url)).toEqual([
    "/data/factory/manifest.json",
    "/data/factory/experiments.json",
  ]);
  expect(next.experiments).toEqual(snapshot.experiments);
  // A move on the page keeps the manifest, and so the ledger.
  const moved = await load(signal, "/factory/experiments", next);
  expect(fetch).toHaveBeenCalledTimes(14);
  expect(moved.experiments).toBe(next.experiments);
});

it("clears the experiment ledger on 404 or invalid data, and keeps it only on transient failures", async () => {
  const files = fixtureFiles();
  let transient = false;
  const fetch = vi.fn(async (input: string | URL | Request) => {
    const url = typeof input === "string" ? input : input.toString();
    if (transient && url === "/data/factory/experiments.json")
      return new Response("unavailable", { status: 503 });
    const body = files.get(url);
    return body === undefined
      ? new Response("not found", { status: 404 })
      : new Response(body, {
          status: 200,
          headers: { "content-type": "application/json" },
        });
  });
  vi.stubGlobal("fetch", fetch);
  const load = createLoader();
  const signal = new AbortController().signal;
  const first = await load(signal, "/factory/experiments");
  expect(first.experiments?.runs).toHaveLength(6);
  // A page that does not show the ledger does not read it, and keeps what the
  // loader has.
  const reads = () =>
    fetch.mock.calls.filter(([url]) => url === "/data/factory/experiments.json")
      .length;
  const work = await load(signal, "/factory/work");
  expect(reads()).toBe(1);
  expect(work.experiments).toBe(first.experiments);
  // A transient 503 retries and keeps the last loaded ledger on the page.
  transient = true;
  const duringOutage = await load(
    signal,
    "/factory/experiments/HOME-900001-abc1",
  );
  expect(reads()).toBeGreaterThan(1);
  expect(duringOutage.experiments).toBe(first.experiments);
  transient = false;
  // A 404 (e.g. after withdrawal) clears the cache immediately.
  files.delete("/data/factory/experiments.json");
  const missing = await load(signal, "/factory/experiments/HOME-900001-abc1");
  expect(missing.experiments).toBeNull();
  // Malformed JSON or a schema mismatch also clears the cache.
  files.set("/data/factory/experiments.json", '{"version":1,"kind":"story"}');
  expect((await load(signal, "/factory/experiments")).experiments).toBeNull();
  files.set("/data/factory/experiments.json", "{not json");
  expect((await load(signal, "/factory/experiments")).experiments).toBeNull();
});

it("isolates missing, malformed, wrongly addressed and mismatched objects", async () => {
  const files = fixtureFiles();
  const manifest = fixtureManifest();
  files.delete(`/data/factory/${manifest.goals["reading-list"]!}`);
  await replaceObject(files, manifest.issues["DEMO-101"]!, {
    version: 1,
    kind: "issue",
    key: "DEMO-101",
  });
  files.set(`/data/factory/${manifest.sessions["demo-build"]!}`, "broken JSON");
  const other = JSON.parse(
    files.get(`/data/factory/${manifest.issues["DEMO-102"]!}`)!,
  );
  await replaceObject(files, manifest.issues["DEMO-102"]!, {
    ...other,
    key: "DEMO-999",
  });
  mockFiles(files);
  const snapshot = await createLoader()(new AbortController().signal);
  expect(snapshot.goals["reading-list"]).toBeNull();
  expect(snapshot.issues["DEMO-101"]).toBeNull();
  expect(snapshot.issues["DEMO-102"]).toBeNull();
  expect(snapshot.sessions["demo-build"]).toBeNull();
  expect(snapshot.story?.headline).toBe("A reading list that keeps your place");
  expect(snapshot.issues["DEMO-104"]?.state).toBe("Shipped");
});

it("retries failed objects even when the manifest stays the same", async () => {
  const files = fixtureFiles();
  const path = `/data/factory/${fixtureManifest().sessions["demo-build"]!}`;
  const saved = files.get(path)!;
  files.delete(path);
  mockFiles(files);
  const load = createLoader();
  expect(
    (await load(new AbortController().signal)).sessions["demo-build"],
  ).toBeNull();
  files.set(path, saved);
  expect(
    (await load(new AbortController().signal)).sessions["demo-build"]?.turns
      .length,
  ).toBe(28);
});

it("rejects invalid manifests without following their object paths", async () => {
  const files = fixtureFiles();
  files.set(
    "/data/factory/manifest.json",
    JSON.stringify({
      ...fixtureManifest(),
      story: "https://example.invalid/secret.json",
    }),
  );
  const fetch = mockFiles(files);
  await expect(createLoader()(new AbortController().signal)).rejects.toThrow(
    "Manifest not available",
  );
  expect(fetch).toHaveBeenCalledTimes(1);
});

it("lists the issues from the story's index and reads an issue only for its page", async () => {
  const fetch = mockFiles(await indexedFiles());
  const manifest = fixtureManifest();
  const issuePaths = new Set<string>(Object.values(manifest.issues));
  const issueReads = () =>
    objectReads(fetch).filter((path) => issuePaths.has(path));
  const load = createLoader();
  const signal = new AbortController().signal;
  const overview = await load(signal, "/factory");
  // The manifest, the story, the two goals and the shipped issue that the page
  // follows.
  expect(fetch).toHaveBeenCalledTimes(5);
  const shipped = manifest.issues["DEMO-104"]!;
  expect(overview.index.map(({ issueKey }) => issueKey)).toEqual([
    "DEMO-101",
    "DEMO-102",
    "DEMO-103",
    "DEMO-104",
    "DEMO-105",
  ]);
  expect(overview.index[3]).toMatchObject({
    title: "Open a saved reading list",
    state: "Shipped",
  });
  expect(overview.index[3]!.mergedAt).toBeDefined();
  expect(Object.keys(overview.issues)).toEqual(["DEMO-104"]);
  const work = await load(signal, "/factory/work", overview);
  expect(work.issues).toEqual({});
  expect(issueReads()).toEqual([shipped]);
  // An issue's page reads that issue and the sessions in its history.
  const page = await load(signal, "/factory/issues/DEMO-104", overview);
  expect(Object.keys(page.issues)).toEqual(["DEMO-104"]);
  expect(Object.keys(page.sessions).sort()).toEqual([
    "demo-build",
    "demo-correction",
  ]);
  expect(issueReads()).toEqual([shipped]);
  // A transcript's page reads its session, then that session's issue.
  const transcript = await createLoader()(
    signal,
    "/factory/sessions/demo-correction",
  );
  expect(Object.keys(transcript.sessions)).toEqual(["demo-correction"]);
  expect(Object.keys(transcript.issues)).toEqual(["DEMO-104"]);
  // An issue the manifest does not publish is not read.
  const absent = await load(signal, "/factory/issues/DEMO-999", overview);
  expect(absent.issues).toEqual({});
});

it("keeps the origin that an entry of the index names", async () => {
  mockFiles(
    await indexedFiles(([first, second, ...others]) => [
      { ...(first as object), origin: "factory" },
      { ...(second as object), origin: "session" },
      ...others,
    ]),
  );
  const { index } = await createLoader()(
    new AbortController().signal,
    "/factory/work",
  );
  expect(index.map(({ origin }) => origin)).toEqual([
    "factory",
    "session",
    undefined,
    undefined,
    undefined,
  ]);
});

it("reads every issue when the story has no index or its index does not match", async () => {
  const manifest = fixtureManifest();
  const count = async (files: Map<string, string>) => {
    const fetch = mockFiles(files);
    const snapshot = await createLoader()(
      new AbortController().signal,
      "/factory",
    );
    const paths = new Set<string>(Object.values(manifest.issues));
    return {
      snapshot,
      reads: objectReads(fetch).filter((path) => paths.has(path)).length,
    };
  };
  const plain = await count(fixtureFiles());
  expect(plain.reads).toBe(5);
  expect(plain.snapshot.index).toHaveLength(5);
  expect(plain.snapshot.index[3]).toEqual(
    entryOf(plain.snapshot.issues["DEMO-104"]!),
  );
  // An index that leaves an issue out, names one twice or names one the
  // manifest does not publish cannot stand for the records.
  for (const change of [
    (entries: unknown[]) => entries.slice(1),
    (entries: unknown[]) => [...entries.slice(1), entries[1]],
    (entries: unknown[]) => [
      ...entries.slice(1),
      { ...(entries[0] as object), issueKey: "DEMO-999" },
    ],
  ]) {
    const { reads, snapshot } = await count(await indexedFiles(change));
    expect(reads).toBe(5);
    expect(Object.keys(snapshot.issues)).toHaveLength(5);
  }
});

it("keeps the key and project of an issue whose record did not load", async () => {
  const files = fixtureFiles();
  const manifest = fixtureManifest();
  // The story's lists name DEMO-101; nothing but the goal names DEMO-105.
  const lost = ["DEMO-101", "DEMO-105"];
  for (const key of lost)
    files.delete(`/data/factory/${manifest.issues[key]!}`);
  mockFiles(files);
  const snapshot = await createLoader()(
    new AbortController().signal,
    "/factory",
  );
  expect(snapshot.issues["DEMO-105"]).toBeNull();
  expect(snapshot.index.filter((entry) => !entry.state)).toEqual(
    lost.map((issueKey) => ({ issueKey, goalId: "reading-list" })),
  );
});

it("tries a read again when the host is busy, and once past the cache when the object is missing", async () => {
  retry.delays = [1, 1];
  const fetch = mockFiles();
  const respond = fetch.getMockImplementation()!;
  const manifest = fixtureManifest();
  const busy = `/data/factory/${manifest.issues["DEMO-104"]!}`;
  const dropped = `/data/factory/${manifest.issues["DEMO-102"]!}`;
  const gone = `/data/factory/${manifest.issues["DEMO-103"]!}`;
  const seen = new Map<string, number>();
  fetch.mockImplementation(async (url) => {
    const attempt = (seen.get(url) ?? 0) + 1;
    seen.set(url, attempt);
    if (url === busy && attempt === 1)
      return new Response("Slow down", { status: 429 });
    if (url === dropped && attempt < 3) throw new TypeError("network");
    if (url === gone) return new Response("Not found", { status: 404 });
    return respond(url);
  });
  const snapshot = await createLoader()(
    new AbortController().signal,
    "/factory",
  );
  expect(snapshot.issues["DEMO-104"]?.state).toBe("Shipped");
  expect(seen.get(busy)).toBe(2);
  expect(snapshot.issues["DEMO-102"]?.state).toBe("In review");
  expect(seen.get(dropped)).toBe(3);
  expect(snapshot.issues["DEMO-103"]).toBeNull();
  // Once with the browser cache, once past it.
  expect(seen.get(gone)).toBe(2);
});

it("gives up after the last wait and reports the record as not loaded", async () => {
  retry.delays = [1];
  const fetch = mockFiles();
  const respond = fetch.getMockImplementation()!;
  const busy = `/data/factory/${fixtureManifest().issues["DEMO-104"]!}`;
  fetch.mockImplementation(async (url) =>
    url === busy ? new Response("Slow down", { status: 429 }) : respond(url),
  );
  const snapshot = await createLoader()(
    new AbortController().signal,
    "/factory",
  );
  expect(snapshot.issues["DEMO-104"]).toBeNull();
  // Both reads can use the browser cache: only a 404 is read past it.
  const calls = fetch.mock.calls as unknown as [string, RequestInit][];
  expect(
    calls.filter(([url]) => url === busy).map(([, init]) => init.cache),
  ).toEqual(["force-cache", "force-cache"]);
});

it("never has more object reads in flight than the limit", async () => {
  const files = fixtureFiles();
  const manifest = fixtureManifest();
  const issues = Object.fromEntries(
    Array.from({ length: 40 }, (_, index) => [
      `DEMO-${200 + index}`,
      `objects/${index.toString(16).padStart(64, "0")}.json`,
    ]),
  );
  files.set(
    "/data/factory/manifest.json",
    JSON.stringify({ ...manifest, issues }),
  );
  const fetch = mockFiles(files);
  const respond = fetch.getMockImplementation()!;
  let flying = 0;
  let most = 0;
  fetch.mockImplementation(async (url) => {
    most = Math.max(most, ++flying);
    await new Promise((resolve) => setTimeout(resolve, 2));
    flying--;
    return respond(url);
  });
  const snapshot = await createLoader()(
    new AbortController().signal,
    "/factory",
  );
  expect(Object.keys(snapshot.issues)).toHaveLength(40);
  expect(most).toBe(concurrency);
  vi.unstubAllGlobals();
});

it("reads past a stored 404 from an edge server that a deploy had not reached", async () => {
  // A browser cache per the Fetch standard: "no-store" skips it, "force-cache"
  // takes any stored answer, fresh or not, and "reload" always asks the edge.
  // The edge's 404 is storable: `public, max-age=0, must-revalidate` and an ETag.
  const fetch = mockFiles();
  const respond = fetch.getMockImplementation()!;
  const story = `/data/factory/${fixtureManifest().story}`;
  const stored = new Map<string, Response>();
  let behind = true;
  let asked = 0;
  const read = async (url: string, init?: RequestInit) => {
    if (init?.cache === "force-cache" && stored.has(url))
      return stored.get(url)!.clone();
    if (url === story) asked++;
    const response =
      behind && url === story
        ? new Response("Not found", { status: 404 })
        : await respond(url);
    if (init?.cache !== "no-store") stored.set(url, response.clone());
    return response;
  };
  fetch.mockImplementation(read as typeof respond);
  const signal = new AbortController().signal;
  const during = await createLoader()(signal, "/factory");
  expect(during.story).toBeNull();
  behind = false;
  asked = 0;
  // The good answer replaces the 404, so a later visit needs no request.
  for (const _visit of ["next", "later"]) {
    const { story } = await createLoader()(signal, "/factory");
    expect(story).not.toBeNull();
    expect(asked).toBe(1);
  }
});

it.each([
  [
    [503, 404],
    [15, 30, 30],
  ],
  [
    [404, 429],
    [15, 15, 30],
  ],
  [
    [503, 503, 404],
    [15, 30, 60, 60],
  ],
])(
  "loads an object after the answers %j, with limits of %j seconds",
  async (answers, limits) => {
    retry.delays = [1, 1];
    const fetch = mockFiles();
    const respond = fetch.getMockImplementation()!;
    const story = `/data/factory/${fixtureManifest().story}`;
    const timeout = vi.spyOn(AbortSignal, "timeout");
    const given: number[] = [];
    fetch.mockImplementation(async (url) => {
      if (url !== story) return respond(url);
      const status = answers[given.push(timeout.mock.lastCall![0] / 1000) - 1];
      return status ? new Response("", { status }) : respond(url);
    });
    const snapshot = await createLoader()(
      new AbortController().signal,
      "/factory",
    );
    expect(snapshot.story).not.toBeNull();
    expect(given).toEqual(limits);
  },
);

it("reads again when a read hangs or breaks off, with twice the time", async () => {
  retry.delays = [1, 1];
  const fetch = mockFiles();
  const respond = fetch.getMockImplementation()!;
  const hung = AbortSignal.abort(new DOMException("hung", "TimeoutError"));
  const timeout = vi.spyOn(AbortSignal, "timeout").mockReturnValueOnce(hung);
  let broken = 0;
  const read = async (url: string, init: RequestInit) => {
    init.signal!.throwIfAborted();
    if (url.includes("objects/") || broken++) return respond(url);
    const body = new ReadableStream({
      pull: (rest) => rest.error(new TypeError("network")),
    });
    return new Response(body);
  };
  fetch.mockImplementation(read as typeof respond);
  const { story } = await createLoader()(
    new AbortController().signal,
    "/factory",
  );
  expect(story).not.toBeNull();
  const limits = timeout.mock.calls.map(([ms]) => ms);
  expect(limits.slice(0, 4)).toEqual([15_000, 30_000, 60_000, 15_000]);
});

it("stops when the page goes", async () => {
  retry.delays = [1, 1];
  const page = new AbortController();
  const fetch = vi.fn(
    (_url: string, init: RequestInit) =>
      new Promise((_resolve, reject) =>
        init.signal!.addEventListener("abort", () =>
          reject(init.signal!.reason),
        ),
      ),
  );
  vi.stubGlobal("fetch", fetch);
  const read = createLoader()(page.signal, "/factory");
  await vi.waitFor(() => expect(fetch).toHaveBeenCalledOnce());
  page.abort(new Error("the page went"));
  await expect(read).rejects.toThrow("the page went");
  expect(fetch).toHaveBeenCalledOnce();
});
