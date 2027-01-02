import type {
  ExperimentRun,
  ExperimentTrial,
} from "../../../../factory-storyboard/schema/types";
import experiments from "../../../../factory-storyboard/schema/v1/experiments.schema.json" with { type: "json" };
import { formatNumber, natural, paths } from "./data";

/* The runs of the optimisation loop, as the explorer reads them: which runs
 * the address asks for, their order, and the words for an outcome, a change
 * and a sum of money. The pages are in Experiments.tsx. */

/** The outcomes that a reader can choose. `no_pr` is a run that ended by itself
 * and opened no pull request. `stopped` holds the runs that did not get to their
 * end: the baseline failed, or something stopped the run. */
export const outcomes = [
  "pr_merged",
  "pr_open",
  "pr_closed",
  "no_pr",
  "stopped",
] as const;
export type Outcome = (typeof outcomes)[number];
export const outcomeNames: Record<Outcome, string> = {
  pr_merged: "PR merged",
  pr_open: "PR open",
  pr_closed: "PR closed",
  no_pr: "No PR",
  stopped: "Stopped",
};
/** The choice that holds a run. */
export const outcomeOf = ({ outcome }: ExperimentRun): Outcome =>
  outcome === "baseline_failed" || outcome === "stopped" ? "stopped" : outcome;

/** The question of an address: one target, one outcome, or all of each. */
export type RunQuery = { target?: string; outcome?: Outcome };

export function readRunQuery(search: string): RunQuery {
  const params = new URLSearchParams(search);
  const query: RunQuery = {};
  const target = params.get("target");
  if (target) query.target = target.slice(0, 200);
  const asked = params.get("outcome");
  // An old link has "failed" for the runs that are under "stopped" now.
  const outcome = outcomes.find(
    (name) => name === (asked === "failed" ? "stopped" : asked),
  );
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

/** The end of a run, or else its start. The ledger can lack both. */
export const runTime = ({ finishedAt, startedAt }: ExperimentRun) =>
  finishedAt ?? startedAt;
const time = (run: ExperimentRun) => Date.parse(runTime(run) ?? "");
/** The time of the newest run in the ledger. The issues of the snapshot have a
 * time of their own: `newestEvent` in data.ts. */
export function newestRun(runs: readonly ExperimentRun[]): string | undefined {
  const [first] = newestFirst(runs);
  return first && runTime(first);
}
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
/** A number of a metric as a reader sees it: a large one has no decimals. */
export const formatMeasure = (value: number) =>
  formatNumber(Math.abs(value) >= 1000 ? Math.round(value) : value);
const exact = new Intl.NumberFormat("en-GB", { maximumFractionDigits: 12 });
/** The same number as the ledger has it. */
export const formatExact = (value: number) => exact.format(value);

const units: Record<string, string> = { ns: "ns", us: "µs", ms: "ms" };
const words: Record<string, string> = {
  est: "estimated",
  pr: "PR",
  alloc: "allocation",
  allocs: "allocations",
};
/** The name of a metric in words: "fast_path_est_cycles" reads "Fast path
 * estimated cycles", and "scan_ns" reads "Scan (ns)". */
export function metricName(metric: string): string {
  const parts = metric.split("_").filter(Boolean);
  const unit =
    parts.length > 1 && Object.hasOwn(units, parts.at(-1)!)
      ? units[parts.pop()!]
      : undefined;
  const text = parts
    .map((part) => (Object.hasOwn(words, part) ? words[part]! : part))
    .join(" ");
  return `${text.charAt(0).toUpperCase()}${text.slice(1)}${unit ? ` (${unit})` : ""}`;
}
export const directionWords = ({ direction }: ExperimentRun) =>
  direction === "min" ? "lower is better" : "higher is better";

/** What the ledger has of the trials of a run. The run counts the trials that
 * it submitted, and the ledger can have fewer records. */
export function recordsOf(run: ExperimentRun) {
  const numbers = new Set(run.trials.map(({ trial }) => trial));
  const missing: number[] = [];
  for (let n = 1; n <= run.trialsSubmitted; n++)
    if (!numbers.has(n)) missing.push(n);
  return { available: numbers.size, missing };
}
/** "9 submitted · 5 kept", and the count of the records when some are missing. */
export function trialCounts(run: ExperimentRun): string {
  const { available, missing } = recordsOf(run);
  return [
    `${run.trialsSubmitted} submitted`,
    `${run.trialsKept} kept`,
    ...(missing.length
      ? [`${available} ${available === 1 ? "record" : "records"} available`]
      : []),
  ].join(" · ");
}
/** Numbers in order, with each row of neighbours as one range. */
export function rangesOf(numbers: readonly number[]): [number, number][] {
  const ranges: [number, number][] = [];
  for (const n of numbers) {
    const last = ranges.at(-1);
    if (last && n === last[1] + 1) last[1] = n;
    else ranges.push([n, n]);
  }
  return ranges;
}
export const rangeText = ([from, to]: [number, number]) =>
  from === to ? String(from) : `${from}–${to}`;
/** Names the trials with no record. It says nothing of what they did. */
export function missingWords(missing: readonly number[]): string | undefined {
  if (!missing.length) return undefined;
  const one = missing.length === 1;
  return `Trial${one ? "" : "s"} ${rangesOf(missing).map(rangeText).join(", ")} ${
    one ? "record" : "records"
  } unavailable in this ledger`;
}

/** A guard of the contract with its limit: "scan_ns (≤5% regression)". */
export const guardLimit = (limit: number) =>
  `${limit === 0 ? "" : "≤"}${formatNumber(limit)}% regression`;
/** The guards of a run in the groups that the ledger can tell apart: those with
 * a value before and after, and those without. With `ran` false, no trial got
 * as far as a guard. */
export function guardsOf(run: ExperimentRun) {
  const hasValues = ({ metric }: { metric: string }) => {
    const { before, after } = measureOf(run, metric);
    return before !== undefined && after !== undefined;
  };
  return {
    verified: run.guards.filter(hasValues),
    unavailable: run.guards.filter((guard) => !hasValues(guard)),
    ran:
      run.trialsKept > 0 ||
      recordsOf(run).missing.length > 0 ||
      run.trials.some(({ gate2Metric }) => gate2Metric !== undefined),
  };
}
/** A run that ended before its first trial, so it has no result to show. */
export const isWithoutTrials = (run: ExperimentRun) =>
  run.trialsSubmitted === 0 && run.trials.length === 0;

/* The factory cuts the text of a proposal at this number of bytes
 * (maxHypothesisBytes in factory/v2/worker/experiment/log.go). A cut inside a
 * character of more bytes ends some bytes before it. */
const HYPOTHESIS_BYTES = 500;
/** Words that start a part of a sentence, so a text cannot end with one. */
const OPEN_WORD =
  /(?:^|\s)(?:a|about|an|and|as|at|because|but|by|for|from|if|in|into|more|no|not|of|on|or|so|than|that|the|to|when|which|while|with)$/i;
/** The place of the first bracket that the text opens and does not close. */
function openBracket(text: string): number {
  const open: number[] = [];
  for (let i = 0; i < text.length; i++)
    if (text[i] === "(") open.push(i);
    else if (text[i] === ")") open.pop();
  return open[0] ?? -1;
}
/** The start of a cut text, up to its last whole part: with no half word, no
 * open bracket and no word or mark that waits for more. */
function wholeStart(cut: string): string {
  const marks = /[\s,;:–—-]+$/;
  let text = cut.replace(/(\s)\S*$/, "$1");
  const at = openBracket(text);
  // A bracket around the whole text stays, or there would be no text.
  if (at > 0) text = text.slice(0, at);
  text = text.replace(marks, "");
  while (OPEN_WORD.test(text))
    text = text.replace(OPEN_WORD, "").replace(marks, "");
  return text;
}
/** The text of a proposal, and whether it reaches the cap of the ledger with no
 * end of a sentence. Such a text ends at its last whole part, with "…". */
export function proposalOf(hypothesis: string): {
  text: string;
  isExcerpt: boolean;
} {
  const bytes = new TextEncoder().encode(hypothesis).length;
  const isExcerpt =
    bytes > HYPOTHESIS_BYTES - 4 &&
    bytes <= HYPOTHESIS_BYTES &&
    !/[.!?…]["'”’)\]]*\s*$/.test(hypothesis);
  if (!isExcerpt) return { text: hypothesis, isExcerpt };
  return { text: `${wholeStart(hypothesis)}…`, isExcerpt };
}

/** Splits at each comma, semicolon or end of a sentence that is not inside
 * brackets. */
function clausesOf(text: string): string[] {
  const clauses: string[] = [];
  let [depth, start] = [0, 0];
  for (let i = 0; i < text.length; i++) {
    if (text[i] === "(") depth++;
    else if (text[i] === ")") depth = Math.max(0, depth - 1);
    else if (!depth && /^[,;.]\s/.test(text.slice(i, i + 2))) {
      clauses.push(text.slice(start, i));
      start = i + 2;
    }
  }
  return [...clauses, text.slice(start)];
}
const TITLE = 72;
/** A short name for a trial, from the words of its proposal and no others: the
 * change that it makes, without the cause before it and the gain after it. */
export function trialTitle(hypothesis: string): string {
  const clauses = clausesOf(
    proposalOf(hypothesis)
      .text.replace(/\s+/g, " ")
      .replace(/[\s.…]+$/, "")
      .trim(),
  );
  // "The scan reads each text, so one table …": the change comes after "so". A
  // clause that starts with a metric is the gain.
  const so = clauses.findIndex(
    (clause, i) => i > 0 && /^so (?!that\b|[a-z0-9]+_)/.test(clause),
  );
  let title = "";
  for (const clause of clauses.slice(Math.max(so, 0))) {
    title += title ? `, ${clause}` : clause.replace(/^(?:If|so)\s+/, "");
    if (title.length >= 24) break;
  }
  const gain = title.search(/\s(?:should|reduces|lowers|saves|cuts)\s/);
  if (gain >= 12) title = title.slice(0, gain);
  if (title.length > TITLE) {
    title = title.slice(0, TITLE).replace(/\s+\S*$/, "");
    // A bracket that the cut left open goes too.
    if (title.lastIndexOf("(") > title.lastIndexOf(")"))
      title = title.slice(0, title.lastIndexOf("("));
    title = `${title.replace(/[\s,;:–-]+$/, "")}…`;
  }
  return title.charAt(0).toUpperCase() + title.slice(1);
}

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
      return { text: `Stopped${why || " · reason unavailable"}` };
    case "no_pr":
      return { text: `No PR${why}` };
    default: {
      const state =
        { pr_merged: "merged", pr_open: "open" }[run.outcome as string] ??
        "closed, not merged";
      return run.prNumber === undefined
        ? { text: `PR ${state}` }
        : { text: `PR #${run.prNumber} ${state}`, pull: run.prNumber };
    }
  }
}

export type GateState = "passed" | "failed" | "skipped" | "unknown";
/** What a decision says in a row of the trials, and why in its detail. A word of
 * the ledger covers each rejected patch, so the page names no cause for it. */
export const decisions: Record<
  ExperimentTrial["decision"],
  { label: string; why?: string }
> = {
  kept: { label: "Kept" },
  rejected_patch: {
    label: "Patch rejected",
    why: "The factory rejected the patch before Gate 1. The ledger does not record the cause.",
  },
  discarded_gate1: {
    label: "Gate 1 failed",
    why: "The patch failed a correctness check, so it has no measurement.",
  },
  discarded_no_improvement: {
    label: "No improvement",
    why: "The measured change did not reach the smallest gain that the contract accepts.",
  },
  discarded_unconfirmed: {
    label: "Unconfirmed",
    why: "The first measurement was a gain, and the paired runs did not confirm it.",
  },
  discarded_guard_regression: {
    label: "Guard regression",
    why: "A guard metric went over its limit. The ledger does not record which guard.",
  },
};
/** The state of each gate, in the order that a patch meets them. */
export function gatesOf({ decision, gate1Status }: ExperimentTrial): {
  patch: GateState;
  gate1: GateState;
  gate2: GateState;
  guards: GateState;
} {
  const gate1 = { pass: "passed", fail: "failed", skipped: "skipped" } as const;
  const [gate2, guards] = {
    kept: ["passed", "passed"],
    rejected_patch: ["skipped", "skipped"],
    discarded_gate1: ["skipped", "skipped"],
    // The ledger does not say if the guards ran before the patch was dropped.
    discarded_no_improvement: ["failed", "unknown"],
    discarded_unconfirmed: ["failed", "unknown"],
    discarded_guard_regression: ["passed", "failed"],
  }[decision] as [GateState, GateState];
  return {
    patch: decision === "rejected_patch" ? "failed" : "passed",
    gate1: gate1[gate1Status],
    gate2,
    guards,
  };
}

/** Whether the change of a trial is the median of the changes in its paired runs,
 * which the two medians beside it do not give. A kept and an unconfirmed patch
 * had paired runs. A guard can stop a patch before them or after them, so there
 * a change that is not the one between the two values tells
 * (factory/v2/worker/experiment/evaluate.go). */
export function isPaired(trial: ExperimentTrial): boolean {
  const { decision, baselineMetric, gate2Metric, deltaPct } = trial;
  if (decision === "kept" || decision === "discarded_unconfirmed") return true;
  if (
    decision !== "discarded_guard_regression" ||
    baselineMetric === undefined ||
    gate2Metric === undefined ||
    deltaPct === undefined
  )
    return false;
  const single =
    ((gate2Metric - baselineMetric) / Math.abs(baselineMetric)) * 100;
  return Math.abs(deltaPct - single) > 1e-6;
}

/** A run in the words of a link: its target, and its pull request or the start
 * of its own id. */
export const runName = (run: ExperimentRun) =>
  `${run.target} · ${shortRun(run)}`;
export const shortRun = ({ id, prNumber }: ExperimentRun) =>
  prNumber === undefined
    ? `run ${id.split("-").at(-1)!.slice(0, 7)}`
    : `PR #${prNumber}`;
/** The list that a reader came from, when it was not the whole list. */
export function listName({ target, outcome }: RunQuery): string | undefined {
  if (!target && !outcome) return undefined;
  if (!outcome) return `${target} runs`;
  return `${target ?? "runs"} · ${outcomeNames[outcome]}`;
}

const runId = new RegExp(
  experiments.definitions.ExperimentRun.properties.id.pattern,
);
/** The text of an address as the id of a run, when it has the form of one. A
 * page without its data writes no other text of the address. */
export const runIdIn = (text: string): string | undefined =>
  text.length <= 48 && runId.test(text) ? text : undefined;
