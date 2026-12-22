import { expect, it } from "vitest";
import {
  axisLabel,
  cacheSentence,
  coverage,
  elapsed,
  everyWeek,
  firstPassSentence,
  formatClock,
  formatDate,
  formatDay,
  formatInstant,
  median,
  mergeSentence,
  modelSentence,
  roundsSentence,
  shippedSentence,
  weekOpen,
  weekSentence,
  sessionLabel,
  tallyCounts,
  tallyHours,
  tallyTokens,
  tokensSentence,
  weeksAfter,
} from "./data";
import { excerpt } from "./links";

it("tallies durations and counts into fixed columns", () => {
  expect(tallyHours([0.5, 6, 23.9, 24, 500]).map(({ value }) => value)).toEqual(
    [1, 1, 1, 1, 0, 1],
  );
  expect(tallyCounts([1, 3, 3])).toEqual([
    { label: "1", value: 1 },
    { label: "2", value: 0 },
    { label: "3", value: 2 },
  ]);
  expect(tallyCounts([2, 12]).at(-1)).toEqual({ label: "8+", value: 1 });
  expect(tallyCounts([])).toEqual([]);
  expect(median([3, 1, 2])).toBe(2);
  expect(median([1, 2, 3, 4])).toBe(2.5);
  expect(median([])).toBeUndefined();
});

it("words the token measures and what they leave out", () => {
  expect(
    tallyTokens([0, 499_999, 500_000, 4e6]).map((bin) => bin.value),
  ).toEqual([2, 1, 0, 0, 1]);
  // No measured issue is not the same as five empty columns.
  expect(tallyTokens([])).toEqual([]);
  expect(tokensSentence([640_000])).toBe(
    "Coding agents use 640 thousand tokens on a typical merged issue.",
  );
  expect(tokensSentence([])).toBeUndefined();
  const rates = [{ label: "Week of 2026-12-07", value: 92.34 }];
  expect(cacheSentence(rates)).toBe(
    "Coding agents read 92.3% of their input from the cache in the week of 7 Dec.",
  );
  expect(cacheSentence(rates, "2026-12-13T23:59:59Z")).toContain("so far");
  expect(cacheSentence([])).toBeUndefined();
  // The largest named model leads, whatever the size of the rest.
  const rest = { label: "Not recorded", value: 3e9 };
  expect(modelSentence([{ label: "model-a", value: 1e9 }, rest])).toBe(
    "Coding agents spent 25% of 4 billion measured tokens on model-a.",
  );
  expect(modelSentence([rest])).toBeUndefined();
  expect(modelSentence([{ label: "model-a", value: 0 }])).toBeUndefined();
  expect(coverage(4023, 538, "coding run")).toBe(
    "4,023 of 4,561 coding runs measured",
  );
  expect(coverage(0, 1, "coding run")).toBe("0 of 1 coding run measured");
  expect(coverage(0, 0, "coding run")).toBeUndefined();
  // Without a count of what is missing there is no claim to make.
  expect(coverage(4023, undefined, "coding run")).toBeUndefined();
  expect(coverage(undefined, 538, "coding run")).toBeUndefined();
});

it("puts back the weeks that a series skips", () => {
  const first = { label: "Week of 2026-12-21", value: 0 };
  const last = { label: "Week of 2027-01-11", value: 9 };
  expect(everyWeek([first, last])).toEqual([
    first,
    { label: "Week of 2026-12-28", value: null },
    { label: "Week of 2027-01-04", value: null },
    last,
  ]);
  expect(everyWeek([last])).toEqual([last]);
  expect(everyWeek([])).toEqual([]);
  // A label without a date has no place in time, so nothing is put back.
  const plain = [
    { label: "PR 1", value: 1 },
    last,
    { label: "PR 2", value: 2 },
  ];
  expect(everyWeek(plain)).toEqual(plain);
});

it("shortens dates, instants and generated session ids", () => {
  expect(axisLabel("Week of 2026-11-09")).toBe("9 Nov");
  expect(axisLabel("PR #8430")).toBe("PR #8430");
  expect(formatInstant("2026-11-20T04:31:59.348Z")).toBe(
    "20 Nov 2026, 04:31 UTC",
  );
  expect(formatInstant("soon")).toBe("soon");
  expect(sessionLabel(`session-${"ab12".repeat(16)}`)).toBe("ab12ab12");
  expect(sessionLabel("demo-build")).toBe("demo-build");
});

it("writes one sentence for each measure, or none without data", () => {
  expect(shippedSentence(150, 266)).toBe("150 of 266 issues shipped.");
  expect(shippedSentence(0, 0)).toBeUndefined();
  const weeks = [
    { label: "Week of 2026-11-09", value: 18 },
    { label: "Week of 2026-11-16", value: 135 },
  ];
  expect(weekSentence(weeks)).toBe(
    "135 issues merged in the week of 16 Nov, after 18 in the week before.",
  );
  // A week that has not ended at the time of the snapshot is not final.
  expect(weekOpen("Week of 2026-11-16", "2026-11-18T10:00:00Z")).toBe(true);
  expect(weekOpen("Week of 2026-11-16", "2026-11-23T00:00:00Z")).toBe(false);
  expect(weekOpen("PR 1", "2026-11-18T10:00:00Z")).toBe(false);
  expect(weekOpen(undefined, "soon")).toBe(false);
  expect(weekSentence(weeks, "2026-11-18T10:00:00Z")).toBe(
    "135 issues merged so far in the week of 16 Nov, after 18 in the whole week before.",
  );
  expect(firstPassSentence(weeks, "2026-11-18T10:00:00Z")).toBe(
    "135% of PRs passed review the first time so far in the week of 16 Nov.",
  );
  expect(weekSentence(weeks.slice(1))).toBe(
    "135 issues merged in the week of 16 Nov.",
  );
  expect(weekSentence([{ label: "Week of 2026-11-16", value: 1 }])).toBe(
    "1 issue merged in the week of 16 Nov.",
  );
  expect(weekSentence([])).toBeUndefined();
  expect(mergeSentence([6])).toBe("Half of the issues merge within 6 hours.");
  expect(mergeSentence([1])).toBe("Half of the issues merge within 1 hour.");
  expect(mergeSentence([72])).toBe("Half of the issues merge within 3 days.");
  expect(mergeSentence([])).toBeUndefined();
  expect(roundsSentence([1])).toBe("A typical PR takes 1 review round.");
  expect(roundsSentence([2, 7, 5])).toBe("A typical PR takes 5 review rounds.");
  expect(firstPassSentence(weeks)).toBe(
    "135% of PRs passed review the first time in the week of 16 Nov.",
  );
  expect(firstPassSentence([])).toBeUndefined();
});

it("takes the first line of a turn as plain words", () => {
  expect(
    excerpt(
      '\n{"record":1}\n## Pushed [`abc` on `main`](https://example.invalid) **now**\nMore.',
    ),
  ).toBe("Pushed abc on main now");
  expect(excerpt("word ".repeat(100), 20)).toBe("word word word word…");
  expect(excerpt("")).toBe("");
});

it("states days, clock times, elapsed time and the weeks after a series", () => {
  expect(formatDay("2026-11-29T23:07:04Z")).toBe("29 Nov 2026");
  expect(formatDay("soon")).toBe("soon");
  expect(formatDate("2026-11-29T23:07:04Z")).toBe("29 Nov");
  expect(formatDate("soon")).toBe("soon");
  expect(formatClock("2026-11-28T14:28:51Z")).toBe("28 Nov, 14:28 UTC");
  expect(elapsed("2026-11-28T09:09:26Z", "2026-11-29T23:07:04Z")).toBe(
    "38 hours",
  );
  expect(elapsed("2026-11-01T00:00:00Z", "2026-11-04T12:00:00Z")).toBe(
    "3.5 days",
  );
  expect(elapsed("2026-11-01T00:00:00Z", "2026-11-01T00:20:00Z")).toBe(
    "20 minutes",
  );
  expect(elapsed("2026-11-02T00:00:00Z", "2026-11-01T00:00:00Z")).toBe(
    undefined,
  );
  expect(weeksAfter([{ label: "Week of 2026-11-23", value: 44 }], 2)).toEqual([
    "30 Nov",
    "7 Dec",
  ]);
  expect(weeksAfter([{ label: "PR 1", value: 1 }], 2)).toEqual([]);
  expect(weeksAfter([], 2)).toEqual([]);
});

it("states how much of the scope has merged, and since when", async () => {
  const { scopeSentence } = await import("./Charts");
  expect(scopeSentence([])).toBeUndefined();
  expect(
    scopeSentence([
      { date: "2026-11-14", shipped: 5, total: 9 },
      { date: "2026-11-30", shipped: 197, total: 285 },
    ]),
  ).toBe("197 of 285 issues have merged since 14 Nov 2026.");
});
