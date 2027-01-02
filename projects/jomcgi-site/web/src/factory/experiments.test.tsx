import { expect, it } from "vitest";
import type {
  ExperimentRun,
  ExperimentTrial,
} from "../../../../factory-storyboard/schema/types";
import {
  decisions,
  findRuns,
  formatDelta,
  formatExact,
  formatMeasure,
  formatSpend,
  gatesOf,
  guardsOf,
  isPaired,
  isWithoutTrials,
  listName,
  measureOf,
  metricName,
  missingWords,
  newestFirst,
  newestRun,
  outcomeLabel,
  outcomeOf,
  outcomes,
  proposalOf,
  readRunQuery,
  reasonOf,
  recordsOf,
  runIdIn,
  runName,
  runsHref,
  tallyRuns,
  targetsOf,
  trialCounts,
  trialTitle,
} from "./experiments";
import { dataTime } from "./data";

/** A run with a merged pull request. `change` alters it. */
const run = (change: Partial<ExperimentRun> = {}): ExperimentRun => ({
  id: "HOME-1-aaa1",
  issueKey: "HOME-1",
  target: "discord/render",
  contractPath: "projects/factory/discord/render/experiment.yaml",
  metric: "render_ns",
  direction: "min",
  guards: [{ metric: "allocs", maxRegressionPct: 5 }],
  outcome: "pr_merged",
  stopReason: "target_met",
  startedAt: "2026-12-01T09:00:00Z",
  finishedAt: "2026-12-01T10:00:00Z",
  baselineMetrics: { render_ns: 100, allocs: 10 },
  bestMetrics: { render_ns: 80, allocs: 10 },
  trialsSubmitted: 1,
  trialsKept: 1,
  totalMicrodollars: 420_000,
  trials: [],
  prNumber: 12,
  prState: "merged",
  baselineMetric: 100,
  bestMetric: 80,
  deltaPct: -20,
  ...change,
});
/** A trial that was kept. `change` alters it. */
const trial = (change: Partial<ExperimentTrial> = {}): ExperimentTrial => ({
  trial: 1,
  explorer: "e1",
  hypothesis: "An idea.",
  gate1Status: "pass",
  decision: "kept",
  microdollars: 0,
  ...change,
});
const ids = (runs: ExperimentRun[]) => runs.map(({ id }) => id);

it("reads a question from an address and writes the same address back", () => {
  const query = readRunQuery("?target=discord%2Frender&outcome=stopped");
  expect(query).toEqual({ target: "discord/render", outcome: "stopped" });
  expect(runsHref(query)).toBe(
    "/factory/experiments?target=discord%2Frender&outcome=stopped",
  );
  // An old link has the name that the stopped runs had before.
  expect(readRunQuery("?outcome=failed")).toEqual({ outcome: "stopped" });
  // "all", an unknown outcome and an empty target stay out of the address.
  expect(readRunQuery("?outcome=all&target=")).toEqual({});
  expect(readRunQuery("?outcome=baseline_failed")).toEqual({});
  expect(runsHref()).toBe("/factory/experiments");
  expect(runsHref({ outcome: "no_pr" })).toBe(
    "/factory/experiments?outcome=no_pr",
  );
  expect(readRunQuery(`?target=${"x".repeat(300)}`).target).toHaveLength(200);
});

it("puts a failed baseline and a stopped run under one choice", () => {
  expect(
    (
      [
        "pr_merged",
        "pr_open",
        "pr_closed",
        "no_pr",
        "baseline_failed",
        "stopped",
      ] as const
    ).map((outcome) => outcomeOf(run({ outcome }))),
  ).toEqual([
    "pr_merged",
    "pr_open",
    "pr_closed",
    "no_pr",
    "stopped",
    "stopped",
  ]);
  expect(outcomes).toEqual([
    "pr_merged",
    "pr_open",
    "pr_closed",
    "no_pr",
    "stopped",
  ]);
});

it("orders the runs newest first, by the end, the start and then the id", () => {
  const runs = [
    run({ id: "HOME-1-aaa1", finishedAt: "2026-12-01T10:00:00Z" }),
    // A run that did not end has the time of its start.
    run({
      id: "HOME-2-aaa2",
      startedAt: "2026-12-03T09:00:00Z",
      finishedAt: undefined,
    }),
    run({ id: "HOME-3-aaa3", finishedAt: "2026-12-02T10:00:00Z" }),
    // Two runs of one instant: the id decides.
    run({ id: "HOME-10-aaa4", finishedAt: "2026-12-02T10:00:00Z" }),
    // A run with no time comes last.
    run({ id: "HOME-5-aaa5", startedAt: undefined, finishedAt: undefined }),
  ];
  expect(ids(newestFirst(runs))).toEqual([
    "HOME-2-aaa2",
    "HOME-10-aaa4",
    "HOME-3-aaa3",
    "HOME-1-aaa1",
    "HOME-5-aaa5",
  ]);
  // The order of the ledger itself does not change.
  expect(runs[0]!.id).toBe("HOME-1-aaa1");
});

it("finds the runs of a target and of an outcome", () => {
  const runs = [
    run({ id: "HOME-1-aaa1" }),
    run({ id: "HOME-2-aaa2", outcome: "stopped" }),
    run({ id: "HOME-3-aaa3", outcome: "baseline_failed", target: "envoy" }),
    run({ id: "HOME-4-aaa4", outcome: "no_pr", target: "envoy" }),
  ];
  expect(ids(findRuns(runs, {}))).toHaveLength(4);
  expect(ids(findRuns(runs, { outcome: "stopped" }))).toEqual([
    "HOME-2-aaa2",
    "HOME-3-aaa3",
  ]);
  expect(ids(findRuns(runs, { target: "envoy", outcome: "stopped" }))).toEqual([
    "HOME-3-aaa3",
  ]);
  expect(findRuns(runs, { target: "nothing" })).toEqual([]);
  expect(targetsOf(runs)).toEqual(["discord/render", "envoy"]);
});

it("counts the runs of each outcome, the trials and the money", () => {
  expect(
    tallyRuns([
      run(),
      run({ outcome: "pr_open", trialsSubmitted: 4, trialsKept: 2 }),
      run({ outcome: "stopped", trialsSubmitted: 0, trialsKept: 0 }),
      run({ outcome: "baseline_failed", totalMicrodollars: 0 }),
    ]),
  ).toEqual({
    runs: 4,
    counts: { pr_merged: 1, pr_open: 1, pr_closed: 0, no_pr: 0, stopped: 2 },
    kept: 4,
    submitted: 6,
    microdollars: 1_260_000,
  });
  expect(tallyRuns([]).counts.pr_merged).toBe(0);
});

it("writes a sum of money in dollars and cents", () => {
  expect(formatSpend(0)).toBe("$0.00");
  expect(formatSpend(420_000)).toBe("$0.42");
  expect(formatSpend(1_780_000)).toBe("$1.78");
  expect(formatSpend(1_234_560_000)).toBe("$1,234.56");
  // A large sum is short, so that it fits a key number.
  expect(formatSpend(12_345_000_000)).toBe("$12.3K");
});

it("writes a change with its sign, and a dash for no measurement", () => {
  expect(formatDelta(-20)).toBe("−20.0%");
  expect(formatDelta(5)).toBe("+5.0%");
  expect(formatDelta(0)).toBe("0.0%");
  expect(formatDelta(-0.04)).toBe("0.0%");
  expect(formatDelta(undefined)).toBe("–");
  expect(formatDelta(Number.NaN)).toBe("–");
});

it("reads each metric before and after, with the change of the publisher first", () => {
  expect(measureOf(run(), "render_ns")).toEqual({
    before: 100,
    after: 80,
    delta: -20,
  });
  // A guard has no written change: the page works it out.
  expect(
    measureOf(run({ bestMetrics: { render_ns: 80, allocs: 11 } }), "allocs"),
  ).toEqual({ before: 10, after: 11, delta: 10 });
  // The maps can lack the primary metric: its own fields stand in.
  expect(
    measureOf(run({ baselineMetrics: {}, bestMetrics: {} }), "render_ns"),
  ).toEqual({ before: 100, after: 80, delta: -20 });
  // A failed baseline measured nothing.
  expect(
    measureOf(
      run({
        baselineMetrics: {},
        bestMetrics: {},
        baselineMetric: undefined,
        bestMetric: undefined,
        deltaPct: undefined,
      }),
      "render_ns",
    ),
  ).toEqual({ before: undefined, after: undefined, delta: undefined });
  // A baseline of zero has no change in percent, and a name of Object is no
  // metric.
  expect(
    measureOf(run({ baselineMetrics: { allocs: 0 } }), "allocs").delta,
  ).toBeUndefined();
  expect(measureOf(run(), "constructor").before).toBeUndefined();
});

it("ties the words of an outcome to the pull request or to the lack of one", () => {
  expect(outcomeLabel(run())).toEqual({ text: "PR #12 merged", pull: 12 });
  expect(outcomeLabel(run({ outcome: "pr_open" })).text).toBe("PR #12 open");
  expect(outcomeLabel(run({ outcome: "pr_closed" })).text).toBe(
    "PR #12 closed, not merged",
  );
  // The ledger can lack the number of a pull request.
  expect(outcomeLabel(run({ prNumber: undefined }))).toEqual({
    text: "PR merged",
  });
  expect(
    outcomeLabel(run({ outcome: "no_pr", stopReason: "plateau" })),
  ).toEqual({ text: "No PR · plateau" });
  expect(
    outcomeLabel(
      run({ outcome: "baseline_failed", stopReason: "baseline_failed" }),
    ),
  ).toEqual({ text: "Baseline failed" });
  expect(
    outcomeLabel(run({ outcome: "stopped", stopReason: "operator_stop" })),
  ).toEqual({ text: "Stopped · operator stop" });
  // An unknown reason is no reason.
  expect(
    outcomeLabel(run({ outcome: "stopped", stopReason: "unknown" })),
  ).toEqual({ text: "Stopped · reason unavailable" });
  expect(reasonOf(run({ stopReason: "max_trials" }))).toBe("max trials");
  expect(reasonOf(run({ stopReason: "unknown" }))).toBeUndefined();
});

it("gives each gate of a trial the state that the ledger supports", () => {
  const states = (change: Partial<ExperimentTrial>) =>
    Object.values(gatesOf(trial(change)));
  expect(states({})).toEqual(["passed", "passed", "passed", "passed"]);
  expect(
    states({ decision: "rejected_patch", gate1Status: "skipped" }),
  ).toEqual(["failed", "skipped", "skipped", "skipped"]);
  expect(states({ decision: "discarded_gate1", gate1Status: "fail" })).toEqual([
    "passed",
    "failed",
    "skipped",
    "skipped",
  ]);
  // The ledger does not say if a guard ran on these two.
  for (const decision of [
    "discarded_no_improvement",
    "discarded_unconfirmed",
  ] as const)
    expect(states({ decision })).toEqual([
      "passed",
      "passed",
      "failed",
      "unknown",
    ]);
  expect(states({ decision: "discarded_guard_regression" })).toEqual([
    "passed",
    "passed",
    "passed",
    "failed",
  ]);
  // One word of the ledger covers each rejected patch, so no cause is named.
  expect(decisions.rejected_patch.label).toBe("Patch rejected");
  expect(decisions.rejected_patch.why).toContain("does not record the cause");
});

it("counts the submitted trials and the records apart", () => {
  const partial = run({
    trialsSubmitted: 5,
    trialsKept: 3,
    trials: [1, 3, 4, 5].map((number) => trial({ trial: number })),
  });
  expect(recordsOf(partial)).toEqual({ available: 4, missing: [2] });
  expect(trialCounts(partial)).toBe(
    "5 submitted · 3 kept · 4 records available",
  );
  expect(missingWords([2])).toBe("Trial 2 record unavailable in this ledger");
  expect(missingWords([2, 4, 5, 6])).toBe(
    "Trials 2, 4–6 records unavailable in this ledger",
  );
  expect(missingWords([])).toBeUndefined();

  const complete = run({ trials: [trial()] });
  expect(recordsOf(complete)).toEqual({ available: 1, missing: [] });
  expect(trialCounts(complete)).toBe("1 submitted · 1 kept");

  const noRecord = run({ trialsSubmitted: 3, trialsKept: 0, trials: [] });
  expect(recordsOf(noRecord)).toEqual({ available: 0, missing: [1, 2, 3] });
  expect(trialCounts(noRecord)).toBe(
    "3 submitted · 0 kept · 0 records available",
  );
  expect(isWithoutTrials(noRecord)).toBe(false);

  const empty = run({ trialsSubmitted: 0, trialsKept: 0, trials: [] });
  expect(trialCounts(empty)).toBe("0 submitted · 0 kept");
  expect(isWithoutTrials(empty)).toBe(true);
});

it("tells a guard with values from one without, and from one that never ran", () => {
  const two = [
    { metric: "allocs", maxRegressionPct: 5 },
    { metric: "wall_ns", maxRegressionPct: 0 },
  ];
  const groups = (change: Partial<ExperimentRun>) => {
    const { verified, unavailable, ran } = guardsOf(
      run({ guards: two, trials: [trial()], ...change }),
    );
    const names = (guards: ExperimentRun["guards"]) =>
      guards.map(({ metric }) => metric);
    return [names(verified), names(unavailable), ran];
  };
  expect(groups({})).toEqual([["allocs"], ["wall_ns"], true]);
  expect(groups({ baselineMetrics: {}, bestMetrics: {} })).toEqual([
    [],
    ["allocs", "wall_ns"],
    true,
  ]);
  expect(
    groups({
      ...{ baselineMetrics: {}, bestMetrics: {} },
      ...{ trialsSubmitted: 1, trialsKept: 0 },
      trials: [trial({ decision: "rejected_patch", gate1Status: "skipped" })],
    }),
  ).toEqual([[], ["allocs", "wall_ns"], false]);
});

it("marks a proposal that the ledger cut at 500 bytes", () => {
  const whole = "Reuse the input buffer.";
  expect(proposalOf(whole)).toEqual({ text: whole, isExcerpt: false });
  // 500 bytes that end inside a word.
  const cut = `${"word ".repeat(99)}endin`;
  expect(new TextEncoder().encode(cut)).toHaveLength(500);
  expect(proposalOf(cut)).toEqual({
    text: `${"word ".repeat(98)}word…`,
    isExcerpt: true,
  });
  // A cut before a character of more bytes leaves a shorter text.
  expect(proposalOf(cut.slice(0, 498)).isExcerpt).toBe(true);
  expect(proposalOf(cut.slice(0, 496)).isExcerpt).toBe(false);
  // A cut text ends at its last whole part.
  const end = (words: string) => {
    const text = `${"word ".repeat(99)}`.slice(0, 500 - words.length) + words;
    expect(new TextEncoder().encode(text)).toHaveLength(500);
    return proposalOf(text).text.replace(/^.*(?=the same)/, "");
  };
  expect(end(" the same answers (not compiled, tested or ")).toBe(
    "the same answers…",
  );
  expect(end(" the same answers (as f(x) gives) and no more al")).toBe(
    "the same answers (as f(x) gives)…",
  );
  expect(end(" the same answers; with a n")).toBe("the same answers…");
  // A bracket that never closes around the whole text leaves its words.
  expect(proposalOf(`(${"word ".repeat(99)}ends`).text).toMatch(
    /^\(word.*word…$/,
  );
  // A text of this length that ends with its sentence is whole.
  const full = `${"word ".repeat(99)}end.`;
  expect(proposalOf(full)).toEqual({ text: full, isExcerpt: false });
});

// The trials 4 and 9 of PR #11294, as the ledger has them.
it.each([
  [
    "Each warm request inserts one stream into the registry of state.rs and takes one out, so sharing the identity by Arc with the by_handle and by_route keys, linking the streams of a route in a list instead of a BTreeSet, keeping expiries in a lazily pruned heap, and hashing internal stream ids and random charge handles without SipHash should remove at least one net allocation and an estimated 2,000 cycles (about 4-5%) per request with the same cut, tick and lock semantics (not compiled, tested or ",
    "(about 4-5%) per request with the same cut, tick and lock semantics…",
  ],
  [
    "A warm request makes about 18 hash map lookups with short keys, and SipHash is most of the cost of each, so a folded-multiply hash with two secret random numbers per map for the stream registry, tombstones, routes, callers and thread-local memories, plus a direct name comparison in policy maps of at most 4 entries, should remove an estimated 2,000 to 2,500 cycles (about 7%) with no new allocation and no change to a decision; it reuses only the hashing part of trial 4, which failed a guard, and n",
    "it reuses only the hashing part of trial 4, which failed a guard…",
  ],
])("ends a real excerpt at a whole part", (hypothesis, end) => {
  expect(new TextEncoder().encode(hypothesis)).toHaveLength(500);
  const { text, isExcerpt } = proposalOf(hypothesis);
  expect(isExcerpt).toBe(true);
  expect(text.endsWith(end)).toBe(true);
  expect(hypothesis.startsWith(text.slice(0, -1))).toBe(true);
});

it("knows which change is the median of paired runs", () => {
  const values = { baselineMetric: 5003, gate2Metric: 5279 };
  const single = ((5279 - 5003) / 5003) * 100;
  const of = (decision: ExperimentTrial["decision"], deltaPct: number) =>
    isPaired(trial({ decision, ...values, deltaPct }));
  expect(of("kept", 9.025)).toBe(true);
  expect(of("discarded_unconfirmed", 9.025)).toBe(true);
  expect(of("discarded_no_improvement", single)).toBe(false);
  // A guard stops a patch before the paired runs or after them.
  expect(of("discarded_guard_regression", single)).toBe(false);
  expect(of("discarded_guard_regression", 9.025)).toBe(true);
});

it("names a trial with words of its proposal only", () => {
  expect(trialTitle("Reuse the input buffer.")).toBe("Reuse the input buffer");
  expect(
    trialTitle(
      "The scan reads each text twice, so one table for both passes should save 2,000 cycles.",
    ),
  ).toBe("One table for both passes");
  const long = trialTitle(`Keep ${"a long name ".repeat(20)}.`);
  expect(long.length).toBeLessThanOrEqual(73);
  expect(long.endsWith("…")).toBe(true);
});

it("writes the name and the value of a metric for a reader", () => {
  expect(metricName("fast_path_est_cycles")).toBe("Fast path estimated cycles");
  expect(metricName("scan_ns")).toBe("Scan (ns)");
  expect(metricName("tokens")).toBe("Tokens");
  expect(formatMeasure(40188.5)).toBe("40,189");
  expect(formatMeasure(1.25)).toBe("1.25");
  expect(formatExact(40188.5)).toBe("40,188.5");
});

it("names a run and a list for the link back to it", () => {
  expect(runName(run())).toBe("discord/render · PR #12");
  expect(runName(run({ id: "HOME-1-daf581ab1f4f", prNumber: undefined }))).toBe(
    "discord/render · run daf581a",
  );
  expect(listName({})).toBeUndefined();
  expect(listName({ target: "envoy" })).toBe("envoy runs");
  expect(listName({ target: "envoy", outcome: "pr_merged" })).toBe(
    "envoy · PR merged",
  );
});

it("takes the time of the newest run from the ledger", () => {
  expect(newestRun([])).toBeUndefined();
  expect(
    newestRun([
      run(),
      run({ startedAt: undefined, finishedAt: undefined }),
      run({ finishedAt: "2027-01-02T00:22:40Z" }),
    ]),
  ).toBe("2027-01-02T00:22:40Z");
});

it("takes only the form of a run id from an address", () => {
  expect(runIdIn("HOME-900001-abc1")).toBe("HOME-900001-abc1");
  for (const text of [
    "Send money now",
    "<b>",
    "constructor",
    "HOME-1-abc1\nSend",
    `HOME-1-${"a".repeat(60)}`,
    "",
  ])
    expect(runIdIn(text), text).toBeUndefined();
});

it("writes the year of a time only when it is not this year", () => {
  const at = "2027-01-02T00:22:40Z";
  expect(dataTime(at, new Date("2027-03-01T00:00:00Z"))).toBe(
    "2 Jan, 00:22 UTC",
  );
  expect(dataTime(at, new Date("2028-03-01T00:00:00Z"))).toBe(
    "2 Jan 2027, 00:22 UTC",
  );
});
