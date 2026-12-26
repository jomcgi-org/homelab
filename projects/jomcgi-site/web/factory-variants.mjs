// Three invented snapshots of the factory, one for each age that its data can
// have. The tests and the pictures of the Factory pages read them.
//   old    every series ends on 12 December, 18 days before the snapshot
//   mixed  the merges are current, and every other series ends on 12 December
//   fresh  every series is current
// Each number is made up. The counts come from one list of issues, so the
// series, the statistics and the index agree.
import { createHash } from "node:crypto";

export const VARIANTS = ["old", "mixed", "fresh"];
/** The time of each snapshot, a Wednesday. */
export const VARIANT_NOW = "2026-12-30T18:00:00Z";

const DAY = 86_400_000;
const HOUR = 3_600_000;
const FIRST = Date.parse("2026-10-26T00:00:00Z");
/** The merges of each week from the first one, and the days that have one. */
const WEEKS = [
  [9, 7],
  [21, 7],
  [34, 7],
  [29, 7],
  [52, 7],
  [41, 7],
  // The week of 7 December. Its last merge is on Saturday the 12th.
  [33, 6],
  [38, 7],
  [45, 7],
  // The week of the snapshot.
  [12, 2],
];
const ARCHIVE = 7;
/** The share of the PRs of each week that pass their first review. */
const PASSES = [0.33, 0.38, 0.47, 0.45, 0.58, 0.61, 0.7, 0.66, 0.73, 0.75];
const CACHED = [61.2, 68.4, 74.9, 72.1, 83.6, 86.2, 88.7, 87.9, 91.4, 92.6];
const MODELS = [
  ["demo-model-large", 0.62],
  ["demo-model-medium", 0.27],
  ["demo-model-small", 0.09],
  ["Not recorded", 0.02],
];

/** The same numbers from 0 to 1 at each run. */
function dice(seed) {
  let state = seed;
  return () => {
    state = (Math.imul(state, 1_664_525) + 1_013_904_223) >>> 0;
    return state / 2 ** 32;
  };
}
const iso = (time) => new Date(time).toISOString().replace(".000Z", "Z");
const weekOf = (n) => `Week of ${iso(FIRST + n * 7 * DAY).slice(0, 10)}`;
const sum = (numbers) => numbers.reduce((a, b) => a + b, 0);

/** Every merged issue. `own` says that the coders of the factory merged it. */
function merges(variant) {
  const roll = dice(7);
  // A long tail: most values are near the middle, and a few are far over it.
  const tail = (typical, spread) =>
    typical * Math.exp(spread * (roll() + roll() + roll() - 1.5) * 2);
  return WEEKS.slice(0, variant === "old" ? ARCHIVE : undefined).flatMap(
    ([count, days], week) =>
      Array.from({ length: count }, (_, i) => {
        const at =
          FIRST +
          week * 7 * DAY +
          Math.floor((i * days) / count) * DAY +
          Math.floor(8 * HOUR + roll() * 9 * HOUR);
        const passed = i < Math.round(PASSES[week] * count);
        return {
          week,
          own: variant === "fresh" || week < ARCHIVE,
          mergedAt: at,
          hours: Math.round(tail(10 - week / 2, 0.9) * 100) / 100,
          rounds: passed ? 1 : 2 + Math.floor(roll() * roll() * 5),
          tokens: Math.round(tail(1_300_000, 0.7)),
        };
      }),
  );
}

/** The parts of a snapshot, before they are files. */
export function variantParts(variant) {
  const now = Date.parse(VARIANT_NOW);
  const rows = merges(variant).map((row, i) => ({
    ...row,
    key: `DEMO-${100 + i}`,
  }));
  const own = rows.filter((row) => row.own);
  const weeks = [...new Set(rows.map(({ week }) => week))];
  const ownWeeks = [...new Set(own.map(({ week }) => week))];
  const recent = rows.filter(({ mergedAt }) => mergedAt >= now - 7 * DAY);
  const stat = (label, value, unit) => ({ label, value, unit });
  const tokens = sum(own.map((row) => row.tokens));
  const issues = [
    ...rows.map((row, i) => ({
      issueKey: row.key,
      goalId: "reading-list",
      title: `Invented issue ${i + 1}`,
      // One merged issue is still open on the board.
      state: i === rows.length - 1 ? "In review" : "Shipped",
      openedAt: iso(row.mergedAt - row.hours * HOUR),
      mergedAt: iso(row.mergedAt),
      updatedAt: iso(row.mergedAt),
    })),
    ...["Working", "Stopped", "Shipped"].map((state, i) => ({
      issueKey: `DEMO-${900 + i}`,
      goalId: "reading-list",
      title: `Invented issue without a merge ${i + 1}`,
      state,
      openedAt: iso(rows.at(-1).mergedAt - DAY),
      updatedAt: iso(rows.at(-1).mergedAt - DAY / 2),
    })),
  ];
  const shipped = issues.filter(({ state }) => state === "Shipped").length;
  const story = {
    version: 1,
    kind: "story",
    headline: "",
    notice: {
      old: "The data of this page ends on 12 December 2026.",
      mixed:
        "The review, speed and token charts count only the factory's own coders. Their newest data is from 12 December 2026.",
      fresh: "",
    }[variant],
    narrative: [],
    stats: {
      shipped: stat("Shipped", rows.length, "issues"),
      active: stat("In progress", 1, "issues"),
      usageMeasuredRuns: stat("Runs with a token count", 1204, "runs"),
      usageUnmeasuredRuns: stat("Runs without a token count", 37, "runs"),
      usageUnmeasuredIssues: stat(
        "Merged issues without a token total",
        11,
        "issues",
      ),
      ...(recent.length && {
        sevenDayMerges: stat("Merged in seven days", recent.length, "issues"),
      }),
      ...(variant === "fresh" && {
        changeFailureRate: stat(
          "Change failure rate",
          (100 * 2) / recent.length,
          "%",
        ),
        restoreHours: stat("Time to restore", 3.4, "hours"),
      }),
    },
    goals: [
      {
        goalId: "reading-list",
        title: "Return to the reading list",
        chapter: [],
        state: "Working",
        shipped,
        total: issues.length,
      },
    ],
    workInProgress: [],
    recentlyShipped: [],
    issues,
    charts: {
      shippedPerWeek: weeks.map((week) => ({
        label: weekOf(week),
        value: rows.filter((row) => row.week === week).length,
      })),
      issueToMergeHours: own.map(({ key, hours }) => ({
        label: key,
        value: hours,
      })),
      reviewRounds: own.map(({ rounds }, i) => ({
        label: `PR #${900_000 + i}`,
        value: rounds,
      })),
      firstPassReviewRate: ownWeeks.map((week) => {
        const of = own.filter((row) => row.week === week);
        return {
          label: weekOf(week),
          value:
            (100 * of.filter(({ rounds }) => rounds === 1).length) / of.length,
        };
      }),
      tokensPerShippedIssue: own.slice(11).map(({ key, tokens: value }) => ({
        label: key,
        value,
      })),
      weeklyCacheHitRate: ownWeeks.map((week) => ({
        label: weekOf(week),
        value: CACHED[week],
      })),
      tokensByModel: MODELS.map(([label, share]) => ({
        label,
        value: Math.round(share * tokens),
      })),
    },
  };
  const goal = {
    version: 1,
    kind: "goal",
    id: "reading-list",
    title: "Return to the reading list",
    state: "Working",
    chapter: [],
    issueKeys: issues.map(({ issueKey }) => issueKey),
    burnUp: weeks.map((week) => {
      const merged = rows.filter((row) => row.week <= week).length;
      return {
        date: weekOf(week).slice(-10),
        shipped: merged,
        total: merged + 3,
      };
    }),
  };
  return { story, goal };
}

/** The files of a snapshot, by their address. `change` can alter the story, and
 * `changeGoal` the project. */
export function variantFiles(
  variant,
  change = (story) => story,
  changeGoal = (goal) => goal,
) {
  const parts = variantParts(variant);
  const files = new Map();
  const write = (value) => {
    const text = JSON.stringify(value);
    const path = `objects/${createHash("sha256").update(text).digest("hex")}.json`;
    files.set(`/data/factory/${path}`, text);
    return path;
  };
  const story = change(parts.story);
  const manifest = {
    version: 1,
    generatedAt: VARIANT_NOW,
    story: write(story),
    goals: { "reading-list": write(changeGoal(parts.goal)) },
    // The index lists every issue, so no page of these tests reads a record.
    issues: Object.fromEntries(
      story.issues.map((issue) => [
        issue.issueKey,
        `objects/${createHash("sha256").update(issue.issueKey).digest("hex")}.json`,
      ]),
    ),
    sessions: {},
  };
  files.set("/data/factory/manifest.json", JSON.stringify(manifest));
  return files;
}
