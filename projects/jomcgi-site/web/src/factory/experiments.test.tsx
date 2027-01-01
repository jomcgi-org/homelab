import { expect, it } from "vitest";
import type {
  ExperimentRun,
  ExperimentTrial,
} from "../../../../factory-storyboard/schema/types";
import {
  findRuns,
  formatDelta,
  formatSpend,
  gates,
  measureOf,
  newestFirst,
  outcomeLabel,
  outcomeOf,
  outcomes,
  readRunQuery,
  reasonOf,
  runIdIn,
  runsHref,
  stopOf,
  tallyRuns,
  targetsOf,
} from "./experiments";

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
const ids = (runs: ExperimentRun[]) => runs.map(({ id }) => id);

it("reads a question from an address and writes the same address back", () => {
  const query = readRunQuery("?target=discord%2Frender&outcome=failed");
  expect(query).toEqual({ target: "discord/render", outcome: "failed" });
  expect(runsHref(query)).toBe(
    "/factory/experiments?target=discord%2Frender&outcome=failed",
  );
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
  ).toEqual(["pr_merged", "pr_open", "pr_closed", "no_pr", "failed", "failed"]);
  expect(outcomes).toEqual([
    "pr_merged",
    "pr_open",
    "pr_closed",
    "no_pr",
    "failed",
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
  expect(ids(findRuns(runs, { outcome: "failed" }))).toEqual([
    "HOME-2-aaa2",
    "HOME-3-aaa3",
  ]);
  expect(ids(findRuns(runs, { target: "envoy", outcome: "failed" }))).toEqual([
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
    counts: { pr_merged: 1, pr_open: 1, pr_closed: 0, no_pr: 0, failed: 2 },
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
    "PR #12 closed",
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
  ).toEqual({ text: "Stopped" });
  expect(reasonOf(run({ stopReason: "max_trials" }))).toBe("max trials");
  expect(reasonOf(run({ stopReason: "unknown" }))).toBeUndefined();
});

it("names the gate that dropped a trial", () => {
  const trial = (change: Partial<ExperimentTrial>): ExperimentTrial => ({
    trial: 1,
    explorer: "e1",
    hypothesis: "An idea.",
    gate1Status: "pass",
    decision: "kept",
    microdollars: 0,
    ...change,
  });
  expect(gates).toEqual(["Applies", "Gate 1", "Gate 2", "Guards"]);
  expect(stopOf(trial({ decision: "kept" }))).toBeUndefined();
  expect(stopOf(trial({ decision: "rejected_patch" }))).toEqual({
    gate: 0,
    word: "rejected",
  });
  expect(
    stopOf(trial({ decision: "discarded_gate1", gate1FailedCheck: "unit" })),
  ).toEqual({ gate: 1, word: "unit" });
  expect(stopOf(trial({ decision: "discarded_gate1" }))).toEqual({
    gate: 1,
    word: "failed",
  });
  expect(stopOf(trial({ decision: "discarded_no_improvement" }))).toEqual({
    gate: 2,
    word: "no gain",
  });
  expect(stopOf(trial({ decision: "discarded_unconfirmed" }))).toEqual({
    gate: 2,
    word: "unconfirmed",
  });
  expect(stopOf(trial({ decision: "discarded_guard_regression" }))).toEqual({
    gate: 3,
    word: "guard",
  });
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
