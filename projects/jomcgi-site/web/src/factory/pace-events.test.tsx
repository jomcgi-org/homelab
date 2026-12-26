import { render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { overviewFiles, variantFiles } from "../../factory-variants.mjs";
import type { ObjectPath } from "../../../../factory-storyboard/schema/types";
import { createLoader, formatShort, type Tally } from "./data";
import { mergesClaim, rateClaim, weeksComment } from "./measures";
import { type Age, paceOf } from "./overview-text";
import { eventNotes } from "./pace-events";
import { Pages } from "./Pages";
import { mockFiles, replaceObject } from "./test-fixtures";

afterEach(() => void vi.useRealTimers());

const weeks = (first: string, values: readonly number[]): Tally[] =>
  values.map((value, i) => ({
    label: `Week of ${new Date(Date.parse(first) + i * 7 * 86_400_000).toISOString().slice(0, 10)}`,
    value,
  }));
/** The merges of each week on 26 December 2026. */
const TODAY = weeks("2026-11-09", [18, 127, 41, 330, 326, 2, 107]);
const cause = "I retired Factory v1 on 15 Dec.";
const note =
  "The week of 14 Dec misses work because most pull requests did not name the issue they closed";

const emDash = String.fromCharCode(0x2014);

/** A page on a day, with the weeks of today. */
async function show(path: "/factory" | "/factory/metrics", now: string) {
  vi.useFakeTimers({ toFake: ["Date"], now: Date.parse(now) });
  const files =
    path === "/factory" ? overviewFiles("fresh") : variantFiles("fresh");
  const address = "/data/factory/manifest.json";
  const manifest = JSON.parse(files.get(address)!) as { story: ObjectPath };
  const story = JSON.parse(files.get(`/data/factory/${manifest.story}`)!);
  files.set(address, JSON.stringify({ ...manifest, generatedAt: now }));
  await replaceObject(files, manifest.story, {
    ...story,
    charts: { ...story.charts, shippedPerWeek: TODAY },
  });
  mockFiles(files);
  const snapshot = await createLoader()(new AbortController().signal, path);
  const { container } = render(<Pages snapshot={snapshot} path={path} />);
  const text = (selector: string) =>
    container
      .querySelector(
        `section:has([id="${path === "/factory" ? "pace" : "speed"}"]) figure`,
      )!
      .querySelector(selector)?.textContent;
  return { container, text };
}

describe.each([
  {
    day: "2026-12-26T12:00:00Z",
    claim: "2 issues merged in the week of 14 Dec",
    line: `That week misses work. ${cause}`,
    more: "The highest week was the week of 30 Nov, with 330. The week of 21 Dec has 107 so far.",
    caption: `hollow: a week that has not ended · ${note}`,
  },
  {
    day: "2026-12-30T12:00:00Z",
    claim: "107 issues merged in the week of 21 Dec",
    line: `The week before counts 2 and misses work. ${cause}`,
    more: "The highest week was the week of 30 Nov, with 330.",
    caption: note,
  },
])("on $day", ({ day, claim, line, more, caption }) => {
  it("the overview says why the week of 14 December is low", async () => {
    const { container, text } = await show("/factory", day);
    expect(text(".claim")).toBe(claim);
    expect(text(".comment")).toBe(line);
    expect(text(".source")).toBe(
      `Merged issues by week, from Monday · ${caption}`,
    );
    expect(container.textContent).not.toMatch(/week before had|HOME-/);
    expect(container.textContent).not.toContain(emDash);
  });

  it("Metrics says the same, and makes no comparison", async () => {
    const { container, text } = await show("/factory/metrics", day);
    // The comment stands in the caption or under it.
    const words = text("figcaption")!;
    expect(words.startsWith(claim)).toBe(true);
    expect(container.textContent).toMatch(
      new RegExp(`${claim} ?${line} ${more}`),
    );
    const source = text(".source")!;
    expect(source).toMatch(/^Merged issues by week · 9 Nov to \d+ Dec 2026 · /);
    expect(source.endsWith(` · ${caption}`)).toBe(true);
    expect(container.textContent).not.toMatch(/\d (more|fewer) than/);
    expect(container.textContent).not.toContain(emDash);
  });
});

const age = (now: string): Age => ({
  start: now,
  end: now,
  isLate: false,
  now,
});

it("keeps the words of a pace with no event", () => {
  // The same counts, seven weeks earlier.
  const points = weeks("2026-09-21", [18, 127, 41, 330, 326, 2, 107]);
  const now = "2026-11-07T12:00:00Z";
  const pace = paceOf(points, age(now))!;
  expect(pace.comment).toBe("The week before had 326.");
  expect(pace.source).toBe(
    "Merged issues by week, from Monday · hollow: a week that has not ended",
  );
  expect(
    paceOf(weeks("2026-10-12", [40, 90, 12]), age("2026-10-30T12:00:00Z"))!
      .comment,
  ).toBe("The most of any week so far.");

  const merges = { last: now, old: false };
  const claim = (values: number[], first = "2026-10-12", at = now) =>
    mergesClaim(weeks(first, values), merges, at)!.join("");
  expect(mergesClaim(points, merges, now)!.join("")).toBe(
    "2 issues merged in the week of 26 Oct, 324 fewer than the week before",
  );
  expect(claim([38, 45])).toBe(
    "45 issues merged in the week of 19 Oct, 7 more than the week before",
  );
  expect(claim([45, 45])).toBe(
    "45 issues merged in the week of 19 Oct, as in the week before",
  );
  expect(weeksComment(points, now, formatShort)).toBe(
    "The highest week was the week of 12 Oct, with 330. The week of 2 Nov has 107 so far.",
  );
  expect(eventNotes(points, now)).toEqual([]);

  // Two weeks after the event, only the caption has it.
  const later = "2027-01-06T12:00:00Z";
  expect(claim([2, 107, 90, 4], "2026-12-14", later)).toBe(
    "90 issues merged in the week of 28 Dec, 17 fewer than the week before",
  );
  expect(
    paceOf(weeks("2026-12-14", [2, 107, 90, 4]), age(later))!.comment,
  ).toBe("The week before had 107.");
  expect(eventNotes(weeks("2026-12-14", [2, 107]), later)).toEqual([note]);
});

it("does not give the words of the merges to a rate", () => {
  const rates = weeks("2026-12-07", [61, 65.8, 73.3]);
  const now = "2026-12-30T12:00:00Z";
  const percent = (value: number) => `${formatShort(value)}%`;
  expect(weeksComment(rates, now, percent)).not.toMatch(/misses work/);
  expect(
    rateClaim(rates, { last: now, old: false }, now, ["PRs", "passed"])!.join(
      "",
    ),
  ).toBe(
    "73.3% of PRs passed in the week of 21 Dec, up from 65.8% the week before",
  );
});

it("gives no count to a week that has no point", () => {
  const points = weeks("2026-12-07", [326, 2, 107]).filter((_, i) => i !== 1);
  const now = "2026-12-30T12:00:00Z";
  const line = `The week before misses work. ${cause}`;
  expect(paceOf(points, age(now))!.comment).toBe(line);
  expect(weeksComment(points, now, formatShort)).toMatch(
    new RegExp(`^${line}`),
  );
  expect(eventNotes(points, now)).toEqual([note]);
});

it("keeps the last day of data that ended", () => {
  const end = "2026-12-26T12:00:00Z";
  const late = { ...age("2027-01-02T12:00:00Z"), end, isLate: true };
  expect(paceOf(TODAY, late)!.comment).toBe(
    `That week misses work. ${cause} The data ends on 26 Dec 2026.`,
  );
});

it("waits for data from 15 Dec even when the week of 14 Dec is visible", () => {
  const series = weeks("2026-12-14", [2]);
  const before = paceOf(series, age("2026-12-14T23:59:59Z"))!;
  expect(before.annotation).toBeUndefined();
  expect(before.comment).toBeUndefined();
  expect(before.source).not.toContain("misses work");
  const on = paceOf(series, age("2026-12-15T00:00:00Z"))!;
  expect(on.annotation).toEqual({ index: 0, text: "T3 from 15 Dec" });
  const after = paceOf(weeks("2026-12-21", [107]), age("2026-12-31"))!;
  expect(after.annotation).toBeUndefined();
  expect(after.comment).toBeUndefined();
});
