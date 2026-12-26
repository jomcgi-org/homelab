import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { check, mirrorAge } from "./verify-rollout.mjs";

const url = "https://storyboard.test/data/factory/manifest.json";
const load = async (path) =>
  JSON.parse(await readFile(new URL(`fixtures/${path}`, import.meta.url)));
const manifest = await load("manifest.json");
const count =
  1 +
  ["goals", "issues", "sessions"]
    .map((kind) => Object.keys(manifest[kind]).length)
    .reduce((a, b) => a + b);

// Serve the fixtures. `objects` replaces the bytes of a path; null removes it.
function serve(t, { changes = {}, objects = {} } = {}) {
  t.mock.method(globalThis, "fetch", async (location) => {
    const path = location.toString().slice(new URL(".", url).href.length);
    if (path === "manifest.json")
      return Response.json({ ...manifest, ...changes });
    if (objects[path] === null) return new Response(null, { status: 404 });
    return new Response(
      objects[path] ??
        (await readFile(new URL(`fixtures/${path}`, import.meta.url))),
    );
  });
}

// The path and bytes of a changed object, so that only its content is wrong.
function address(value) {
  const body = JSON.stringify(value);
  const digest = createHash("sha256").update(body).digest("hex");
  return [`objects/${digest}.json`, body];
}

test("accepts the fixtures and names each chart", async (t) => {
  serve(t);
  const summary = await check(url);
  assert.match(
    summary,
    new RegExp(`^${count} objects from ${manifest.generatedAt}\n`),
  );
  for (const name of [
    "shippedPerWeek",
    "tokensPerShippedIssue",
    "weeklyCacheHitRate",
    "tokensByModel",
  ])
    assert.match(summary, new RegExp(`\\b${name} [1-9]`));
});

test("rejects a missing object and changed bytes", async (t) => {
  const [path] = Object.values(manifest.sessions);
  serve(t, { objects: { [path]: null } });
  await assert.rejects(check(url), /objects\/.*: HTTP 404/);
  serve(t, { objects: { [path]: "{}" } });
  await assert.rejects(check(url), /digest mismatch/);
});

test("rejects a story that the site cannot read", async (t) => {
  const story = await load(manifest.story);
  story.stats.usageMeasuredRuns.unit = "sessions";
  const [path, body] = address(story);
  serve(t, { changes: { story: path }, objects: { [path]: body } });
  await assert.rejects(check(url), /invalid story/);
});

test("rejects a token series with no point, not an absent one", async (t) => {
  const names = [
    "tokensPerShippedIssue",
    "weeklyCacheHitRate",
    "tokensByModel",
  ];
  for (const name of names) {
    const story = await load(manifest.story);
    for (const other of names) delete story.charts[other];
    story.charts[name] = [];
    const [path, body] = address(story);
    serve(t, { changes: { story: path }, objects: { [path]: body } });
    const fault = new RegExp(`^token series with no point: ${name}$`);
    await assert.rejects(check(url), { message: fault });
  }
});

test("rejects a valid object of another entry", async (t) => {
  const [first, second] = Object.keys(manifest.issues);
  const swap = (path) => ({
    changes: { issues: { ...manifest.issues, [first]: path } },
  });
  serve(t, swap(manifest.issues[second]));
  await assert.rejects(check(url), new RegExp(`not issue ${first}`));
  serve(t, swap(Object.values(manifest.sessions)[0]));
  await assert.rejects(check(url), /invalid issue/);
});

test("checks the age only when the host has a limit", async (t) => {
  const minute = 60_000;
  serve(t);
  t.mock.timers.enable({ apis: ["Date"] });
  const at = (minutes) =>
    t.mock.timers.setTime(Date.parse(manifest.generatedAt) + minutes * minute);
  at(25 * 60);
  await check(url, mirrorAge);
  for (const minutes of [25 * 60 + 1, -1]) {
    at(minutes);
    await assert.rejects(check(url, mirrorAge), /manifest generated at/);
    await check(url);
  }
});
