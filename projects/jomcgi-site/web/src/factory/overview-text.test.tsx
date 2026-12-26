import { afterEach, expect, it, vi } from "vitest";
import type { Entry } from "./data";
import {
  ageOf,
  countsOf,
  inWork,
  lastFact,
  meaning,
  outcome,
  paceOf,
  period,
  remainder,
  scopeOf,
  shares,
  squareFacts,
} from "./overview-text";
import { overviewSnapshot } from "./test-fixtures";

afterEach(() => void vi.useRealTimers());

const NOW = Date.parse("2026-12-25T12:00:00Z");
const entry = (state: Entry["state"], more: Partial<Entry> = {}): Entry => ({
  ...{ issueKey: "DEMO-1", goalId: "library", title: "x", state },
  ...more,
});
const ageAt = (end: string, clock = NOW) =>
  ageOf(
    {
      index: [
        entry("Shipped", { openedAt: "2026-11-14T08:00:00Z", updatedAt: end }),
      ],
      manifest: { generatedAt: end } as never,
    },
    clock,
  );
const late = ageAt("2026-12-12T21:40:00Z");
const current = ageAt("2026-12-25T10:00:00Z");
const week = (day: string, value: number) => ({
  ...{ label: `Week of 2026-${day}`, value },
});

it("calls data late 48 hours after its newest event", () => {
  expect(ageAt("2026-12-23T12:00:00Z").isLate).toBe(false);
  expect(ageAt("2026-12-23T11:59:59Z").isLate).toBe(true);
  // The snapshot is old and the clock of the reader is wrong: the later of the
  // two times counts.
  expect(ageAt("2026-12-23T12:00:00Z", 0).isLate).toBe(false);
  expect(
    ageOf(
      { index: [], manifest: { generatedAt: "2026-12-25T12:00:00Z" } as never },
      NOW,
    ),
  ).toEqual({
    isLate: true,
    now: "2026-12-25T12:00:00.000Z",
  });
});

it("names the days of the data", () => {
  expect(period(late)).toBe("14 Nov to 12 Dec 2026");
  expect(period({ ...late, start: "2025-11-14T08:00:00Z" })).toBe(
    "14 Nov 2025 to 12 Dec 2026",
  );
  expect(period({ ...late, start: late.end })).toBe("12 Dec 2026");
  expect(period({ isLate: true, now: "" })).toBeUndefined();
});

it("gives shares that add up, with no false zero and no false whole", () => {
  expect(shares([1018, 257, 92])).toEqual(["74%", "19%", "7%"]);
  expect(shares([1, 1, 1])).toEqual(["34%", "33%", "33%"]);
  expect(shares([999, 1])).toEqual(["over 99%", "under 1%"]);
  expect(shares([5, 0])).toEqual(["100%", "0%"]);
  expect(shares([0, 0])).toEqual(["0%", "0%"]);
});

it("says what became of the issues", () => {
  const counts = { shipped: 74, stopped: 19, open: 7, total: 100, unread: 0 };
  const words = (age: typeof late, more = {}) => {
    const { lead, rest } = outcome({ ...counts, ...more }, age);
    return lead + rest;
  };
  expect(words(current)).toBe("74% shipped, 19% stopped and 7% are in work");
  expect(words(late)).toBe(
    "74% shipped, 19% stopped and 7% were in work on 12 Dec 2026",
  );
  expect(words(late, { stopped: 0, open: 0 })).toBe("100% shipped");
  expect(remainder(counts, current)).toBe("19% stopped and 7% are in work.");
  expect(remainder({ ...counts, stopped: 0, open: 0 }, late)).toBe(
    "Every issue shipped.",
  );
  expect([inWork(late), inWork(current)]).toEqual([
    "In work on 12 Dec 2026",
    "In work now",
  ]);
});

it("counts only the issues whose record loaded", () => {
  expect(
    countsOf([
      entry("Shipped"),
      entry("Stopped"),
      entry("Working"),
      entry("In review"),
      entry(undefined),
    ]),
  ).toEqual({ shipped: 1, stopped: 1, open: 2, total: 4, unread: 1 });
});

it("says once how shipped and merged differ", () => {
  const mergedAt = "2026-12-01T10:00:00Z";
  const both = entry("Shipped", { mergedAt });
  expect(meaning([both, entry("Shipped"), entry("Stopped")])).toBe(
    "An issue is shipped when its work is done, and merged when a pull request that closes it has merged. The counts differ: 2 shipped, 1 merged.",
  );
  expect(meaning([both])).toMatch(/Here both counts are 1\.$/);
});

it("leads the pace with the newest complete week", () => {
  const weeks = [week("12-07", 40), week("12-14", 90), week("12-21", 12)];
  const pace = paceOf(weeks, current)!;
  expect(pace.claim).toEqual({
    lead: "90 issues",
    rest: " merged in the week of 14 Dec",
  });
  expect(pace.comment).toBe(
    "That week misses work: Factory v2 replaced the first version on 15 Dec.",
  );
  // The week that has not ended is hollow, and does not lead.
  expect([pace.focal, pace.open]).toEqual([1, 2]);
  expect(pace.source).toMatch(
    / · hollow: a week that has not ended · The week of 14 Dec misses work: most of its pull requests did not name the issue that they close$/,
  );
  expect(pace.fact).toBe("12 so far this week");

  // Late data: the week of 7 December has only six days.
  const old = paceOf(
    [week("11-23", 300), week("11-30", 90), week("12-07", 80)],
    late,
  )!;
  expect(old.claim).toEqual({
    lead: "90 issues",
    rest: " merged in the week of 30 Nov",
  });
  expect(old.comment).toBe(
    "The week before had 300. The data ends on 12 Dec 2026.",
  );
  expect([old.focal, old.open]).toEqual([1, 2]);
  expect(old.fact).toBeUndefined();
  expect(old.source).toMatch(
    / · hollow: the week of 7 Dec, with data to 12 Dec$/,
  );

  // One week, which has not ended: it is hollow, and no column leads.
  const one = paceOf([week("12-21", 1)], current)!;
  expect(one.claim).toEqual({
    lead: "1 issue",
    rest: " merged in the week of 21 Dec so far",
  });
  expect([one.focal, one.open]).toEqual([undefined, 0]);
  expect(paceOf([], current)).toBeUndefined();
});

it("says how much of a project has merged", () => {
  const points = [
    { date: "2026-11-14", shipped: 5, total: 9 },
    { date: "2026-12-12", shipped: 843, total: 1367 },
  ];
  const words = (age: typeof late) => {
    const { lead, rest } = scopeOf(points, age)!;
    return lead + rest;
  };
  expect(words(current)).toBe(
    "843 of 1,367 issues have merged since 14 Nov 2026",
  );
  expect(words(late)).toBe(
    "843 of 1,367 issues merged from 14 Nov to 12 Dec 2026",
  );
  expect(scopeOf([], late)).toBeUndefined();
});

it("gives a row and a square only the facts on record", () => {
  const times = {
    openedAt: "2026-11-14T08:00:00Z",
    updatedAt: "2026-11-16T08:00:00Z",
  };
  const mergedAt = "2026-11-15T08:00:00Z";
  expect(lastFact(entry("Shipped", { ...times, mergedAt }))).toBe(
    "merged 15 Nov",
  );
  expect(lastFact(entry("Shipped", times))).toBe("last activity 16 Nov");
  expect(lastFact(entry("Stopped"))).toBeUndefined();
  expect(squareFacts(entry("Shipped", { ...times, mergedAt }))).toEqual([
    "opened 14 Nov",
    "merged 15 Nov",
  ]);
  expect(squareFacts(entry("Stopped", times))).toEqual([
    "opened 14 Nov",
    "last activity 16 Nov",
  ]);
  expect(squareFacts(entry("Shipped", { mergedAt }))).toEqual([
    "merged 15 Nov",
  ]);
});

it("reads the age of each variant", async () => {
  const ends = [];
  for (const name of ["old", "mixed", "fresh"] as const) {
    const age = ageOf(await overviewSnapshot(name));
    ends.push([age.end!.slice(0, 10), age.isLate]);
  }
  expect(ends).toEqual([
    ["2026-12-12", true],
    ["2026-12-29", false],
    ["2026-12-30", false],
  ]);
});
