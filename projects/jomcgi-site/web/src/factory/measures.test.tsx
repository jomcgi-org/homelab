import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import {
  VARIANT_NOW,
  VARIANTS,
  variantFiles,
  variantParts,
  type Variant,
} from "../../factory-variants.mjs";
import type { Stat, Story } from "../../../../factory-storyboard/schema/types";
import { createLoader, type Tally } from "./data";
import {
  ageOf,
  agesOf,
  failureNumbers,
  hoursClaim,
  mergesClaim,
  modelsClaim,
  pageClaim,
  pageLede,
  period,
  quantile,
  rateClaim,
  roundsClaim,
  shortTime,
  speedNumbers,
  tokensClaim,
  tokensComment,
  weeksComment,
  type Age,
  type Claim,
} from "./measures";
import { Pages } from "./Pages";
import { mockFiles } from "./test-fixtures";

beforeEach(() => window.history.replaceState(null, "", "/factory/metrics"));

const text = (claim?: Claim) => claim?.join("");
const now = VARIANT_NOW;
const current: Age = { last: "2026-12-29T12:00:00Z", old: false };
const archive: Age = { last: "2026-12-12T12:00:00Z", old: true };
const weeks = (values: readonly number[], first = "2026-12-07"): Tally[] =>
  values.map((value, index) => ({
    label: `Week of ${new Date(Date.parse(first) + index * 7 * 86_400_000).toISOString().slice(0, 10)}`,
    value,
  }));
const stat = (value: number): Stat => ({ label: "x", value, unit: "%" });

describe("the age of a series", () => {
  it("is old when its newest point is over 14 days before the snapshot", () => {
    const at = (last: string) => ageOf([last], undefined, now).old;
    expect(at("2026-12-16T18:00:00Z")).toBe(false);
    expect(at("2026-12-16T17:59:59Z")).toBe(true);
  });

  it("takes the newest merge, and the end of a last week without one", () => {
    expect(
      ageOf(
        ["2026-12-09T10:00:00Z", undefined, "2026-12-12T09:00:00Z"],
        "Week of 2026-12-07",
        now,
      ),
    ).toEqual({ last: "2026-12-12T09:00:00.000Z", old: true });
    // The issues of the last week are not in the index.
    expect(
      ageOf(["2026-12-05T10:00:00Z"], "Week of 2026-12-07", now).last,
    ).toBe("2026-12-13T23:59:59.999Z");
    // A week that has not ended ends at the snapshot, and so does a merge
    // with a wrong clock.
    expect(ageOf([], "Week of 2026-12-28", now)).toEqual({
      last: "2026-12-30T18:00:00.000Z",
      old: false,
    });
    expect(ageOf(["2027-01-01T00:00:00Z"], undefined, now)).toEqual({
      old: false,
    });
    expect(ageOf([], undefined, now)).toEqual({ old: false });
  });
});

it("writes the claim of the page for old, current and no data", () => {
  const points = weeks([30, 12]);
  expect(text(pageClaim(points, current))).toBe("42 issues merged since 7 Dec");
  expect(text(pageClaim(points, archive))).toBe(
    "42 issues merged from 7 Dec to 12 Dec",
  );
  expect(text(pageClaim([], current))).toBe("No issue has merged yet");
  expect(text(pageClaim(weeks([0]), current))).toBe("No issue has merged yet");
});

it("says in the lede which numbers stop, and when", () => {
  const all = "How fast the factory works, what it costs and how often it is";
  const lede = (merges: Age, reviews: Age, tokens: Age, cost = true) =>
    pageLede(
      {
        merges,
        reviews,
        tokens,
        issueTokens: tokens,
        retired: false,
        uploaded: false,
      },
      cost,
    );
  expect(lede(current, current, current)).toBe(`${all} right the first time.`);
  expect(lede(archive, archive, archive)).toBe(
    `${all} right the first time. The data stops on 12 Dec.`,
  );
  expect(lede(current, archive, archive)).toBe(
    `${all} right the first time. The times, the reviews and the cost stop on 12 Dec.`,
  );
  const earlier = { last: "2026-12-10T12:00:00Z", old: true };
  expect(lede(current, archive, earlier)).toBe(
    `${all} right the first time. The times and the reviews stop on 12 Dec. The cost stops on 10 Dec.`,
  );
  // Without a token series the page makes no claim about the cost.
  expect(lede(current, archive, archive, false)).toBe(
    "How fast the factory works and how often it is right the first time. The times and the reviews stop on 12 Dec.",
  );
});

it("makes its claim about the last week that has ended", () => {
  const claim = (values: number[], age = current) =>
    text(mergesClaim(weeks(values, "2026-12-14"), age, now));
  expect(claim([38, 45, 12])).toBe("45 issues merged in the week of 21 Dec");
  expect(claim([45, 38, 12])).toBe("38 issues merged in the week of 21 Dec");
  expect(claim([45, 45])).toBe("45 issues merged in the week of 21 Dec");
  expect(claim([1])).toBe("1 issue merged in the week of 14 Dec");
  // The first week leads before it ends.
  expect(text(mergesClaim(weeks([1], "2026-12-28"), current, now))).toBe(
    "1 issue merged so far in the week of 28 Dec",
  );
  expect(text(mergesClaim(weeks([41, 33], "2026-11-30"), archive, now))).toBe(
    "33 issues merged in the last week with data (to 12 Dec), 8 fewer than the week before",
  );
  expect(mergesClaim([], current, now)).toBeUndefined();
});

it("writes a rate against the measurement before it", () => {
  const words = ["PRs", "passed review the first time"] as const;
  const claim = (points: Tally[], age = current) =>
    text(rateClaim(points, age, now, words));
  expect(claim(weeks([65.8, 73.3], "2026-12-14"))).toBe(
    "73.3% of PRs passed review the first time in the week of 21 Dec, up from 65.8% the week before",
  );
  expect(claim(weeks([61, 57.2], "2026-11-30"), archive)).toBe(
    "57.2% of PRs passed review the first time in the last week with data (to 12 Dec), down from 61% the week before",
  );
  // The week between them has no measurement.
  const [first, , last] = weeks([61, 0, 73], "2026-12-07");
  expect(claim([first!, last!])).toBe(
    "73% of PRs passed review the first time in the week of 21 Dec, up from 61% in the week of 7 Dec",
  );
  expect(claim([])).toBeUndefined();
});

it("compares a week with the weeks before it", () => {
  const comment = (values: number[], first = "2026-12-07") =>
    weeksComment(weeks(values, first), now, String);
  expect(comment([52, 38, 45, 12])).toBe(
    "The highest week was the week of 7 Dec, with 52. The week of 28 Dec has 12 so far.",
  );
  expect(comment([30, 41, 45])).toBe(
    "No earlier week was higher. The 2 earlier weeks had an average of 36.",
  );
  expect(comment([30, 41])).toBe("The data has one week before it.");
  expect(comment([30])).toBe("It is the first week in the data.");
  expect(comment([])).toBeUndefined();
});

it("writes the middle of each set for old, current and no data", () => {
  expect(text(hoursClaim([1, 6, 72], current))).toBe(
    "Half of the issues merge within 6 hours",
  );
  expect(text(hoursClaim([72], archive))).toBe(
    "To 12 Dec, half of the issues merged within 3 days",
  );
  expect(text(hoursClaim([0.5], current))).toBe(
    "Half of the issues merge within 30 minutes",
  );
  expect(text(tokensClaim([640_000], current))).toBe(
    "Half of the merged issues use up to 640 thousand tokens",
  );
  expect(text(tokensClaim([1_200_000], archive))).toBe(
    "To 12 Dec, half of the merged issues used up to 1.2 million tokens",
  );
  expect(text(roundsClaim([1], current))).toBe(
    "A typical PR takes 1 review round",
  );
  expect(text(roundsClaim([2, 7, 5], archive))).toBe(
    "To 12 Dec, a typical PR took 5 review rounds",
  );
  for (const claim of [hoursClaim, tokensClaim, roundsClaim])
    expect(claim([], current)).toBeUndefined();
});

it("leads with the largest model that has a name", () => {
  const rest = { label: "Not recorded", value: 3e9 };
  const models = [rest, { label: "model-a", value: 1e9 }];
  expect(text(modelsClaim(models, current))).toBe(
    "model-a used 25% of 4 billion tokens",
  );
  expect(text(modelsClaim(models, archive))).toBe(
    "To 12 Dec, model-a used 25% of 4 billion tokens",
  );
  expect(modelsClaim([rest], current)).toBeUndefined();
  expect(
    modelsClaim([{ label: "model-a", value: 0 }], current),
  ).toBeUndefined();
});

it("says how far the tokens go over the middle", () => {
  const many = Array.from({ length: 20 }, (_, n) => (n + 1) * 1e6);
  expect(tokensComment(many)).toBe(
    "One issue in ten used more than 18 million, and the largest used 20 million.",
  );
  expect(tokensComment([1e6, 3e6])).toBe(
    "The largest of the 2 issues used 3 million.",
  );
  expect(tokensComment([1e6])).toBe(
    "The data has one issue with a full count.",
  );
  expect(tokensComment([])).toBeUndefined();
  expect(quantile([3, 1, 2, 4], 0.25)).toBe(1);
  expect(quantile([], 0.5)).toBeUndefined();
});

it("writes a time as a number with a short unit", () => {
  expect([0.001, 0.5, 9.44, 47.9, 60].map(shortTime)).toEqual([
    "1 min",
    "30 min",
    "9.4 h",
    "47.9 h",
    "2.5 d",
  ]);
});

it("keeps a quiet line for each 7-day measure that has no data", () => {
  const hours = Array.from({ length: 20 }, (_, n) => n + 1);
  const speed = speedNumbers({ sevenDayMerges: stat(14) }, hours, current);
  expect(speed.numbers.map(({ name, value }) => `${name} ${value}`)).toEqual([
    "Deploy frequency 2",
    "Nine issues in ten 18 h",
  ]);
  expect(speed.missing).toBeUndefined();
  const quiet = speedNumbers({}, hours, archive);
  expect(quiet.missing).toBe("Deploy frequency: no data for the last 7 days.");
  expect(quiet.numbers.map(({ note }) => note)).toEqual(
    Array(2).fill("merged within this time, to 12 Dec"),
  );
  // Under ten issues there is no share to speak of.
  expect(speedNumbers({}, [6], current).numbers).toEqual([]);

  const failure = (rate?: number, restore?: number) =>
    failureNumbers({
      ...(rate !== undefined && { changeFailureRate: stat(rate) }),
      ...(restore !== undefined && { restoreHours: stat(restore) }),
    });
  const both = failure(5.4, 3.4);
  expect(both.numbers.map(({ value }) => value)).toEqual(["5.4%", "3.4 h"]);
  expect(both.missing).toBeUndefined();
  // A rate of zero is a measurement, and it leaves nothing to restore.
  expect(failure(0).numbers.map(({ value }) => value)).toEqual(["0%"]);
  expect(failure(0).missing).toBe(
    "Time to restore: no merged issue needed a revert.",
  );
  expect(failure(5).missing).toBe(
    "Time to restore: no data for the last 7 days.",
  );
  expect(failure(undefined, 3).missing).toBe(
    "Change failure rate: no data for the last 7 days.",
  );
  expect(failure().missing).toBe(
    "Change failure rate and time to restore: no data for the last 7 days.",
  );
});

it("names the dates of a series", () => {
  expect(period("Week of 2026-10-26", archive)).toBe("26 Oct to 12 Dec 2026");
  expect(period(undefined, archive)).toBe("to 12 Dec 2026");
  expect(period("Week of 2026-12-12", archive)).toBe("12 Dec 2026");
  expect(period(undefined, { old: false })).toBeUndefined();
});

/** The page of an invented snapshot. */
async function metrics(variant: Variant, change?: (story: Story) => Story) {
  mockFiles(variantFiles(variant, change));
  const snapshot = await createLoader()(
    new AbortController().signal,
    "/factory/metrics",
  );
  const { container } = render(
    <Pages snapshot={snapshot} path="/factory/metrics" />,
  );
  const all = (selector: string) =>
    [...container.querySelectorAll(selector)].map(
      ({ textContent }) => textContent,
    );
  return { container, all };
}

describe("the page of each age of the data", () => {
  it.each([
    [
      "old",
      "219 issues merged from 26 Oct to 12 Dec",
      ["Speed, to 12 Dec", "Cost, to 12 Dec", "Quality, to 12 Dec"],
      ["9.2 h", "1.2m", "69.7%"],
    ],
    [
      "mixed",
      "314 issues merged since 26 Oct",
      ["Speed", "Cost, to 12 Dec", "Quality, to 12 Dec"],
      ["5.3", "1.2m", "69.7%"],
    ],
    [
      "fresh",
      "314 issues merged since 26 Oct",
      ["Speed", "Cost", "Quality"],
      ["8 h", "1.2m", "73.3%"],
    ],
  ] as const)(
    "%s: puts the day on a number of an archive, and on no other",
    async (variant, claim, names, values) => {
      const { all, container } = await metrics(variant);
      expect(all("h1")).toEqual([claim]);
      expect(all(".metrics-keys dt")).toEqual(names);
      expect(all(".metrics-keys .value")).toEqual(values);
      // Each key number goes to its chapter, which can take the focus.
      for (const link of container.querySelectorAll(".metrics-keys a")) {
        const chapter = container.querySelector(link.getAttribute("href")!);
        expect(chapter?.textContent).toBe(link.textContent);
        expect(chapter?.getAttribute("tabindex")).toBe("-1");
      }
    },
  );

  it.each(VARIANTS)(
    "%s: each chapter has one lead figure and one comment",
    async (variant) => {
      const { container, all } = await metrics(variant);
      const sections = [...container.querySelectorAll("section")].filter(
        (section) => section.querySelector("h2[id]"),
      );
      expect(sections).toHaveLength(3);
      for (const section of sections) {
        expect(section.querySelectorAll("[data-tall]")).toHaveLength(1);
        expect(section.querySelectorAll("figure > .comment")).toHaveLength(1);
        // The lead figure comes first, with the comment under its claim.
        const [lead] = section.querySelectorAll("figure");
        expect(lead?.querySelector("[data-tall]")).not.toBeNull();
        expect(lead?.querySelector(".claim + .comment")).not.toBeNull();
      }
      // Seven measures, each with one marked claim and its table.
      expect(all("figure figcaption em")).toHaveLength(7);
      expect(all("figure table caption")).toHaveLength(7);
      expect(container.textContent).not.toMatch(/\bnow\b|NaN|undefined/);
    },
  );

  it("dates the claims of the two old chapters of a mixed snapshot", async () => {
    const { all } = await metrics("mixed");
    const [merged, ...others] = all("figure figcaption");
    expect(merged).toContain("in the week of 21 Dec");
    expect(merged).not.toContain("12 Dec");
    expect(others).toHaveLength(6);
    for (const claim of others) {
      expect(claim).toMatch(/to 12 Dec/i);
      expect(claim).not.toMatch(/ so far| takes | merge | use /);
    }
  });

  it("says nothing of an archive in a fresh snapshot", async () => {
    const { container, all } = await metrics("fresh");
    expect(all(".metrics-none")).toEqual([]);
    expect(container.textContent).not.toMatch(/to 12 Dec|stop|last week with/i);
  });

  it("has the 7-day measures in their chapters", async () => {
    const chapterOf = (name: string) =>
      screen.getByText(name).closest("section")?.querySelector("[id]")?.id;
    await metrics("fresh");
    expect(chapterOf("Deploy frequency")).toBe("speed");
    expect(chapterOf("Change failure rate")).toBe("quality");
    expect(chapterOf("Time to restore")).toBe("quality");
  });

  it("draws no zero for a page without a measurement", async () => {
    const { container, all } = await metrics("fresh", (story) => ({
      ...story,
      stats: {},
      charts: {
        shippedPerWeek: [],
        issueToMergeHours: [],
        reviewRounds: [],
        firstPassReviewRate: [],
      },
    }));
    expect(all("h1")).toEqual(["No issue has merged yet"]);
    expect(all("figure")).toEqual([]);
    expect(container.querySelector(".metrics-keys")).toBeNull();
    expect(all(".metrics-none")).toEqual([
      "Merged per week: no measurements yet.",
      "Issue-to-merge time: no measurements yet.",
      "Deploy frequency: no data for the last 7 days.",
      "The data has no count of tokens yet.",
      "First-pass review rate: no measurements yet.",
      "Review rounds per PR: no measurements yet.",
      "Change failure rate and time to restore: no data for the last 7 days.",
    ]);
  });
});

// The last v1 run falls inside the week of 14 Dec. Only the aggregates can
// advance after that run. Keep the v1 run counts in both snapshots.
function atRetirement(story: Story, upload: boolean) {
  const { charts } = story;
  const last = charts.tokensPerShippedIssue!.at(-1)!;
  story.issues!.find(({ issueKey }) => issueKey === last.label)!.mergedAt =
    "2026-12-15T10:00:00Z";
  charts.firstPassReviewRate.push(...weeks([68], "2026-12-14"));
  charts.weeklyCacheHitRate!.push(
    ...weeks(upload ? [83, 94, 91] : [83], "2026-12-14"),
  );
  if (upload)
    charts.tokensByModel = [
      { label: "demo-model-large", value: 3e9 },
      { label: "Not recorded", value: 1e9 },
    ];
  return story;
}

it.each([false, true])(
  "dates per-issue and aggregate costs separately with T3 uploads = %s",
  async (upload) => {
    const { all, container } = await metrics("mixed", (story) =>
      atRetirement(story, upload),
    );
    const lede = all("header .lede")[0]!;
    expect(lede).toContain("I retired Factory v1 on 15 Dec.");
    expect(lede).toContain(
      "Only v1 recorded lead times, reviews and tokens per issue.",
    );
    expect(all(".metrics-keys dt")).toEqual([
      "Speed",
      upload ? "Cost" : "Cost, to 15 Dec",
      "Quality, to 15 Dec",
    ]);
    expect(all(".metrics-keys .value")[1]).toBe(upload ? "4bn" : "1.2m");
    const section = (id: string) =>
      container.querySelector(`#${id}`)!.closest("section")!;
    expect(section("speed").textContent).toContain(
      "GitHub pull requests still show which issues merged",
    );
    expect(section("quality").textContent).toContain(
      "transcripts or review records for T3 sessions",
    );
    const cost = section("cost");
    const [issues, cache, models] = [...cost.querySelectorAll("figure")].map(
      (figure) => figure.textContent!,
    );
    expect(issues).toContain("To 15 Dec, half of the merged issues used");
    expect(issues).toContain("to 15 Dec 2026");
    expect(all("figure .claim").at(-1)).toContain(
      "To 15 Dec, a typical PR took",
    );
    if (upload) {
      expect(lede).toContain(
        "T3 uploads add token totals and cache hit rates.",
      );
      expect(cost.textContent).toContain("data to 30 Dec");
      expect(cache).toContain(
        "94% of the input came from the cache in the week of 21 Dec",
      );
      expect(models).toContain("75% of 4 billion tokens");
      for (const aggregate of [cache, models]) {
        expect(aggregate).toContain("masked T3 totals");
        expect(aggregate).toContain("to 30 Dec 2026");
        expect(aggregate).not.toMatch(/coding runs measured|to 15 Dec 2026 ·/);
      }
    } else {
      expect(lede).not.toContain("T3 uploads");
      expect(cost.textContent).toContain("data to 15 Dec");
      for (const aggregate of [cache, models]) {
        expect(aggregate).toContain("coding runs measured");
        expect(aggregate).toContain("to 15 Dec 2026");
      }
    }
  },
);

it("treats v1 as final before the 14-day archive threshold", () => {
  const story = atRetirement(variantParts("mixed").story, false);
  const ages = agesOf(story, story.issues!, "2026-12-26T12:00:00Z");
  expect(ages.merges.old).toBe(false);
  expect(ages.reviews.old).toBe(true);
  expect(ages.issueTokens.old).toBe(true);
  expect(ages.tokens.old).toBe(true);
  expect(ages.uploaded).toBe(false);
});
