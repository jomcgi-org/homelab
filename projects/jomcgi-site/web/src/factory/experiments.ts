import type {
  ExperimentRun,
  ExperimentTrial,
} from "../../../../factory-storyboard/schema/types";
import experiments from "../../../../factory-storyboard/schema/v1/experiments.schema.json" with { type: "json" };
import { formatNumber, natural, paths } from "./data";

/* The runs of the optimisation loop, as the explorer reads them: which runs
 * the address asks for, their order, and the words for an outcome, a change
 * and a sum of money. The pages are in Experiments.tsx. */

/** The outcomes that a reader can choose. `failed` holds the runs that ended
 * with no result: the baseline failed, or someone stopped the run. */
export const outcomes = [
  "pr_merged",
  "pr_open",
  "pr_closed",
  "no_pr",
  "failed",
] as const;
export type Outcome = (typeof outcomes)[number];
export const outcomeNames: Record<Outcome, string> = {
  pr_merged: "PR merged",
  pr_open: "PR open",
  pr_closed: "PR closed",
  no_pr: "No PR",
  failed: "Failed or stopped",
};
/** The choice that holds a run. */
export const outcomeOf = ({ outcome }: ExperimentRun): Outcome =>
  outcome === "baseline_failed" || outcome === "stopped" ? "failed" : outcome;

/** The question of an address: one target, one outcome, or all of each. */
export type RunQuery = { target?: string; outcome?: Outcome };

export function readRunQuery(search: string): RunQuery {
  const params = new URLSearchParams(search);
  const query: RunQuery = {};
  const target = params.get("target");
  if (target) query.target = target.slice(0, 200);
  const outcome = outcomes.find((name) => name === params.get("outcome"));
  if (outcome) query.outcome = outcome;
  return query;
}
/** The address of a question. An empty part stays out of it, so one question
 * has one address. */
export function runsHref(query: RunQuery = {}): string {
  const params = new URLSearchParams();
  if (query.target) params.set("target", query.target);
  if (query.outcome) params.set("outcome", query.outcome);
  const search = params.toString();
  return search ? `${paths.experiments}?${search}` : paths.experiments;
}

const time = ({ finishedAt, startedAt }: ExperimentRun) =>
  Date.parse(finishedAt ?? startedAt ?? "");
/** Newest first, by the end of the run or else by its start. A run with no
 * time comes after the others, and the id decides between equal runs. */
export function newestFirst(runs: readonly ExperimentRun[]): ExperimentRun[] {
  return [...runs].sort((a, b) => {
    const [x, y] = [time(a), time(b)];
    const known = Number(!Number.isNaN(y)) - Number(!Number.isNaN(x));
    return known || y - x || natural.compare(b.id, a.id);
  });
}
/** The runs that answer a question, in the order that they came in. A target
 * that no run has gives no run. */
export const findRuns = (
  runs: readonly ExperimentRun[],
  { target, outcome }: RunQuery,
): ExperimentRun[] =>
  runs.filter(
    (run) =>
      (!target || run.target === target) &&
      (!outcome || outcomeOf(run) === outcome),
  );
/** Each target once, in the order of the alphabet. */
export const targetsOf = (runs: readonly ExperimentRun[]): string[] =>
  [...new Set(runs.map(({ target }) => target))].sort(natural.compare);

/** How many runs each outcome holds, with the trials and the money of all. */
export function tallyRuns(runs: readonly ExperimentRun[]) {
  const counts = Object.fromEntries(
    outcomes.map((name) => [name, 0]),
  ) as Record<Outcome, number>;
  let [kept, submitted, microdollars] = [0, 0, 0];
  for (const run of runs) {
    counts[outcomeOf(run)]++;
    kept += run.trialsKept;
    submitted += run.trialsSubmitted;
    microdollars += run.totalMicrodollars;
  }
  return { runs: runs.length, counts, kept, submitted, microdollars };
}

const dollars = new Intl.NumberFormat("en-US", {
  minimumFractionDigits: 2,
  maximumFractionDigits: 2,
});
const roundDollars = new Intl.NumberFormat("en-US", {
  notation: "compact",
  maximumFractionDigits: 1,
});
/** Millionths of a dollar as "$0.42". From $10,000 the sum is short, "$12.3K",
 * so that it fits a key number. */
export const formatSpend = (microdollars: number) =>
  `$${(microdollars >= 10_000_000_000 ? roundDollars : dollars).format(
    microdollars / 1_000_000,
  )}`;

/** A change in percent with its sign, or a dash for no measurement. */
export function formatDelta(percent: number | undefined): string {
  if (percent === undefined || !Number.isFinite(percent)) return "–";
  const text = Math.abs(percent).toFixed(1);
  // A change that rounds to nothing has no sign.
  if (Number(text) === 0) return "0.0%";
  return `${percent < 0 ? "−" : "+"}${text}%`;
}
/** The value of a metric before and after, and its change in percent. The
 * change of the primary metric is the one that the publisher wrote. */
export function measureOf(run: ExperimentRun, metric: string) {
  const own = (values: Record<string, number>) =>
    Object.hasOwn(values, metric) ? values[metric] : undefined;
  const primary = metric === run.metric;
  const before =
    own(run.baselineMetrics) ?? (primary ? run.baselineMetric : undefined);
  const after = own(run.bestMetrics) ?? (primary ? run.bestMetric : undefined);
  const delta =
    (primary ? run.deltaPct : undefined) ??
    (before !== undefined && after !== undefined && before !== 0
      ? ((after - before) / Math.abs(before)) * 100
      : undefined);
  return { before, after, delta };
}
/** A number of a metric as a reader sees it. */
export const formatMeasure = formatNumber;

/** The reason of a stop in words: "max_trials" reads "max trials". A reason
 * that the ledger does not know is no reason. */
export function reasonOf({ stopReason }: ExperimentRun): string | undefined {
  const words = stopReason.replaceAll("_", " ").trim();
  return words && words !== "unknown" ? words : undefined;
}
/** What came of a run, tied to its pull request or to the lack of one: "PR
 * #12 merged", "No PR · plateau", "Baseline failed", "Stopped · operator
 * stop". `pull` is the number of the pull request in those words. */
export function outcomeLabel(run: ExperimentRun): {
  text: string;
  pull?: number;
} {
  const reason = reasonOf(run);
  const why = reason ? ` · ${reason}` : "";
  switch (run.outcome) {
    case "baseline_failed":
      return { text: "Baseline failed" };
    case "stopped":
      return { text: `Stopped${why}` };
    case "no_pr":
      return { text: `No PR${why}` };
    default: {
      const state = run.outcome.slice(3);
      return run.prNumber === undefined
        ? { text: `PR ${state}` }
        : { text: `PR #${run.prNumber} ${state}`, pull: run.prNumber };
    }
  }
}

/** The gates in the order that a patch meets them. */
export const gates = ["Applies", "Gate 1", "Gate 2", "Guards"];
/** The gate that dropped a trial, from 0, and one word for the cause. A kept
 * trial has none. */
export function stopOf(
  trial: ExperimentTrial,
): { gate: number; word: string } | undefined {
  switch (trial.decision) {
    case "rejected_patch":
      return { gate: 0, word: "rejected" };
    case "discarded_gate1":
      return { gate: 1, word: trial.gate1FailedCheck?.trim() || "failed" };
    case "discarded_no_improvement":
      return { gate: 2, word: "no gain" };
    case "discarded_unconfirmed":
      return { gate: 2, word: "unconfirmed" };
    case "discarded_guard_regression":
      return { gate: 3, word: "guard" };
    case "kept":
      return undefined;
  }
}

const runId = new RegExp(
  experiments.definitions.ExperimentRun.properties.id.pattern,
);
/** The text of an address as the id of a run, when it has the form of one. A
 * page without its data writes no other text of the address. */
export const runIdIn = (text: string): string | undefined =>
  text.length <= 48 && runId.test(text) ? text : undefined;
