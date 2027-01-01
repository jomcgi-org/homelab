import type { ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { Heading } from "@astryxdesign/core/Heading";
import { Selector } from "@astryxdesign/core/Selector";
import { Tab, TabList } from "@astryxdesign/core/TabList";
import { Stats, Table } from "@homelab/design-system-react";
import type { ExperimentRun } from "../../../../factory-storyboard/schema/types";
import {
  ExperimentFigure,
  Scorecard,
  To,
  TrialLedger,
  type Score,
} from "../components/ExperimentPlots";
import { LinkRow, LinkRows, PullRequestGlyph } from "../components/LinkRow";
import { formatDay, formatInstant, paths, type Snapshot } from "./data";
import {
  findRuns,
  formatDelta,
  formatMeasure,
  formatSpend,
  gates,
  measureOf,
  newestFirst,
  outcomeLabel,
  outcomeNames,
  outcomes,
  readRunQuery,
  reasonOf,
  runIdIn,
  runsHref,
  stopOf,
  tallyRuns,
  targetsOf,
  type RunQuery,
} from "./experiments";
import { Trail, useActions } from "./parts";
import "./experiments.css";

/* The explorer of the experiments: each run of the optimisation loop, and the
 * trials of one run. The list is a console, so nothing draws. */

const plural = (count: number, noun: string) =>
  `${count} ${noun}${count === 1 ? "" : "s"}`;
const POST = "/blog/perf-loop";

/** The head of the list. Its sentence says what a run is, and where the loop
 * is explained. */
const ListHead = () => (
  <header
    className="factory-lead page-lead experiments-lead"
    data-title="Experiments"
  >
    <Heading level={1}>Experiments</Heading>
    <p className="commentary">
      Each run of the <a href={POST}>optimisation loop</a> on one target: what
      it measured, and the pull request that it opened or the reason that it
      stopped.
    </p>
  </header>
);
/** The list before its data. */
export const ExperimentsPending = ({ children }: { children?: ReactNode }) => (
  <div className="experiments">
    <ListHead />
    {children}
  </div>
);

/** The key numbers of the whole ledger: runs, pull requests, runs with no pull
 * request, and money. */
function Summary({ runs }: { runs: readonly ExperimentRun[] }) {
  const { counts, kept, submitted, microdollars } = tallyRuns(runs);
  const without = counts.no_pr + counts.failed;
  return (
    <Stats
      className="experiments-summary"
      numbers={[
        {
          name: "Runs",
          value: String(runs.length),
          delta: `${kept} of ${plural(submitted, "trial")} kept`,
        },
        {
          name: "PRs merged",
          value: String(counts.pr_merged),
          delta: `${counts.pr_open} open · ${counts.pr_closed} closed`,
        },
        {
          name: "Runs with no PR",
          value: String(without),
          delta: `${counts.failed} failed or stopped`,
        },
        { name: "Total spend", value: formatSpend(microdollars) },
      ]}
    />
  );
}

/** What the list holds, in words. */
function listSentence(count: number, { target, outcome }: RunQuery) {
  const kind = outcome
    ? {
        pr_merged: "with a merged PR",
        pr_open: "with an open PR",
        pr_closed: "with a closed PR",
        no_pr: "with no PR",
        failed: "that failed or stopped",
      }[outcome]
    : "";
  return [plural(count, "run"), target && `on ${target}`, kind]
    .filter(Boolean)
    .join(" ")
    .concat(count > 1 ? ", newest first." : ".");
}

/** The words of an outcome. The number of its pull request is a link. */
function OutcomeWords({ run }: { run: ExperimentRun }) {
  const { text, pull } = outcomeLabel(run);
  if (pull === undefined) return text;
  const [before, after] = text.split(`#${pull}`);
  return (
    <>
      {before}
      <a href={paths.pr(pull)} aria-label={`#${pull}, pull request on GitHub`}>
        #{pull}
      </a>
      {after}
    </>
  );
}

const columns = [
  { head: "Target" },
  // A name with its change, and a sentence: on a narrow page each has a line
  // of its own.
  { head: "Metric", label: "Metric", kind: "prose" },
  { head: "Outcome", label: "Outcome", kind: "prose" },
  { head: "Trials kept", label: "Trials kept" },
  { head: "Spend", label: "Spend", kind: "number" },
  { head: "Date", label: "Date" },
  { head: "Issue", label: "Issue" },
] as const;

/** The list of the runs. The address holds the choice of a target and of an
 * outcome, so a link, a reload and the Back button return to the same list. */
export function ExperimentsPage({
  snapshot,
  search,
}: {
  snapshot: Snapshot;
  /** The query part of the address. */
  search: string;
}) {
  const { go } = useActions();
  const all = snapshot.experiments?.runs ?? [];
  if (!all.length)
    return (
      <ExperimentsPending>
        <EmptyState
          headingLevel={2}
          title="No runs yet"
          description={
            snapshot.experiments
              ? "The ledger of the experiments has no run."
              : "The published snapshot has no ledger of the experiments yet."
          }
          actions={<Button label="Read how the loop works" href={POST} />}
        />
      </ExperimentsPending>
    );
  const asked = readRunQuery(search);
  const targets = targetsOf(all);
  // A target that no run has is no choice.
  const query: RunQuery = {
    ...asked,
    target: targets.find((name) => name === asked.target),
  };
  const ofTarget = findRuns(all, { target: query.target });
  const { counts } = tallyRuns(ofTarget);
  const found = newestFirst(findRuns(all, query));
  const published = new Set(
    snapshot.index.filter(({ state }) => state).map(({ issueKey }) => issueKey),
  );
  return (
    <div className="experiments">
      <ListHead />
      <Summary runs={all} />
      {/* The tools of a list, as in Work: they stay under the bar. */}
      <div className="work-tools">
        {/* Each outcome is a link, so its list has an address. */}
        <TabList
          value={query.outcome ?? "all"}
          onChange={() => {}}
          aria-label="Outcome"
          overflow="scroll"
        >
          <Tab
            value="all"
            label="All"
            href={runsHref({ target: query.target })}
            endContent={<span className="tab-count">{ofTarget.length}</span>}
            data-stay=""
          />
          {outcomes.map((outcome) => (
            <Tab
              key={outcome}
              value={outcome}
              label={outcomeNames[outcome]}
              href={runsHref({ target: query.target, outcome })}
              endContent={<span className="tab-count">{counts[outcome]}</span>}
              data-stay=""
            />
          ))}
        </TabList>
        {targets.length > 1 && (
          <div className="work-fields">
            <Selector
              label="Target"
              isLabelHidden
              size="lg"
              variant="secondary"
              value={query.target ?? ""}
              options={[
                { value: "", label: "All targets" },
                ...targets.map((name) => ({ value: name, label: name })),
              ]}
              onChange={(next) =>
                go(runsHref({ ...query, target: next || undefined }), {
                  stay: true,
                })
              }
            />
          </div>
        )}
        <p className="work-count" role="status">
          {listSentence(found.length, query)}
        </p>
      </div>
      {found.length ? (
        <Table
          className="experiments-runs"
          label="Runs"
          stack
          columns={columns}
          rows={found.map((run) => {
            const { delta } = measureOf(run, run.metric);
            const at = run.finishedAt ?? run.startedAt;
            return {
              cells: [
                <a
                  href={paths.run(run.id)}
                  aria-label={`${run.target}, run ${run.id}`}
                  data-select={run.id}
                >
                  {run.target}
                </a>,
                <>
                  <code>{run.metric}</code> {formatDelta(delta)}
                </>,
                <OutcomeWords run={run} />,
                `${run.trialsKept} of ${run.trialsSubmitted}`,
                formatSpend(run.totalMicrodollars),
                at ? <time dateTime={at}>{formatDay(at)}</time> : "–",
                published.has(run.issueKey) ? (
                  <a href={paths.issue(run.issueKey)}>{run.issueKey}</a>
                ) : (
                  run.issueKey
                ),
              ],
            };
          })}
        />
      ) : (
        <EmptyState
          headingLevel={2}
          title="No run matches"
          description="No run of the ledger has this target and this outcome."
          actions={<Button label="Show all runs" href={runsHref()} />}
        />
      )}
    </div>
  );
}

/** The frame of one run: the way back, its name and what stands under it. */
function RunFrame({
  name,
  title,
  facts,
  children,
}: {
  /** The last item of the trail. */
  name?: string | undefined;
  title: string;
  facts?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div className="experiment-run" data-title={name ?? title}>
      <Trail experiments {...(name ? { current: name } : {})} />
      <header className="factory-lead record-lead">
        <Heading level={1}>{title}</Heading>
        {facts}
      </header>
      {children}
    </div>
  );
}
/** A run before its data. Any text can stand in an address, so only a text
 * with the form of a run id shows. */
export const RunPending = ({
  id,
  children,
}: {
  id: string;
  children?: ReactNode;
}) => (
  <RunFrame name={runIdIn(id)} title={runIdIn(id) ?? "Experiment run"}>
    {children}
  </RunFrame>
);

/** The words of a change: "fell 20.0%", "rose 4.5%", or nothing for no change. */
function changeWords(delta: number | undefined) {
  const text = formatDelta(delta);
  if (delta === undefined || text === "–" || text === "0.0%") return undefined;
  return `${delta < 0 ? "fell" : "rose"} ${text.slice(1)}`;
}

/** Each metric of the contract before and after, on one scale from zero. */
function Result({ run }: { run: ExperimentRun }) {
  const named = [run.metric, ...run.guards.map(({ metric }) => metric)];
  const others = Object.keys({ ...run.baselineMetrics, ...run.bestMetrics })
    .filter((metric) => !named.includes(metric))
    .sort();
  const limits = new Map(
    run.guards.map(({ metric, maxRegressionPct }) => [
      metric,
      maxRegressionPct,
    ]),
  );
  const primary = measureOf(run, run.metric);
  const scores = [...new Set([...named, ...others])].map((metric): Score => {
    const { before, after, delta } = measureOf(run, metric);
    const scale = Math.max(before ?? 0, after ?? 0);
    // A run that kept no trial has its baseline only, so it has no bar of a
    // result.
    const drawn =
      run.trialsKept > 0 &&
      before !== undefined &&
      after !== undefined &&
      before >= 0 &&
      after >= 0;
    const limit = limits.get(metric);
    return {
      metric,
      role:
        metric === run.metric
          ? `primary, ${run.direction === "min" ? "lower" : "higher"} is better`
          : limit !== undefined
            ? `guard, ${formatMeasure(limit)}% limit`
            : "measured",
      before: before === undefined ? "–" : formatMeasure(before),
      after: after === undefined ? "–" : formatMeasure(after),
      delta: formatDelta(delta),
      share: drawn && scale > 0 ? (after / scale) * 100 : null,
      ...(drawn && scale > 0 ? { base: (before / scale) * 100 } : {}),
      // The marker is for a change that the run kept.
      key:
        metric === run.metric &&
        run.trialsKept > 0 &&
        changeWords(delta) !== undefined,
    };
  });
  if (primary.before === undefined && primary.after === undefined)
    return (
      <p className="experiment-none commentary">
        {run.outcome === "baseline_failed"
          ? "The baseline did not pass its gates, so this run measured nothing."
          : "The ledger has no measurement for this run."}
      </p>
    );
  const change = changeWords(primary.delta);
  const kept = run.trialsKept;
  return (
    <ExperimentFigure
      claim={
        change &&
        primary.before !== undefined &&
        primary.after !== undefined ? (
          <>
            <code>{run.metric}</code> {change}, from{" "}
            {formatMeasure(primary.before)} to {formatMeasure(primary.after)}
          </>
        ) : primary.before !== undefined && primary.after !== undefined ? (
          <>
            <code>{run.metric}</code> stayed at its baseline of{" "}
            {formatMeasure(primary.before)}
          </>
        ) : (
          <>
            <code>{run.metric}</code> comparison is incomplete
            {primary.before !== undefined
              ? ` (baseline ${formatMeasure(primary.before)}, no final measurement)`
              : primary.after !== undefined
                ? ` (final ${formatMeasure(primary.after)}, no baseline)`
                : ""}
          </>
        )
      }
      source={
        <>Run {run.id} · each metric of the contract, on a scale from zero</>
      }
    >
      <Scorecard
        before="Baseline"
        after={kept ? `After ${plural(kept, "kept trial")}` : "No trial kept"}
        scores={scores}
      />
    </ExperimentFigure>
  );
}

/** Why the gates dropped a trial, for the claim of the ledger, in the order of
 * the gates. */
const dropWords = {
  rejected_patch: "rejected",
  discarded_gate1: "failed gate 1",
  discarded_no_improvement: "with no gain",
  discarded_unconfirmed: "unconfirmed",
  discarded_guard_regression: "over a guard",
};

/** Each trial in order, with the gate that stopped it. */
function Trials({ run }: { run: ExperimentRun }) {
  const trials = [...run.trials].sort((a, b) => a.trial - b.trial);
  if (!trials.length)
    return (
      <p className="experiment-none commentary">
        {run.trialsSubmitted
          ? `The ledger has no record of the ${plural(run.trialsSubmitted, "trial")} of this run.`
          : "No explorer submitted a trial in this run."}
      </p>
    );
  const baseline =
    measureOf(run, run.metric).before ??
    trials.find((trial) => trial.baselineMetric !== undefined)?.baselineMetric;
  const kept = trials.filter(({ decision }) => decision === "kept").length;
  const dropped = Object.entries(dropWords)
    .map(([decision, words]) => {
      const count = trials.filter((trial) => trial.decision === decision);
      return count.length ? `${count.length} ${words}` : "";
    })
    .filter(Boolean);
  const reason = reasonOf(run);
  return (
    <ExperimentFigure
      claim={`${plural(trials.length, "trial")}, ${kept || "none"} kept${
        dropped.length ? `: ${dropped.join(", ")}` : ""
      }`}
      source={
        <>
          Run {run.id} · <code>{run.metric}</code> of each trial, on a scale
          from zero
        </>
      }
    >
      <TrialLedger
        gates={gates}
        baseline={baseline}
        format={formatMeasure}
        trials={trials.map((trial) => ({
          number: trial.trial,
          // A worker id like "exp-HOME-2828-e1" is wide for the Explorer column.
          explorer: trial.explorer.replace(/^exp-[A-Za-z]+-\d+-/, ""),
          idea: trial.hypothesis,
          stop: stopOf(trial),
          measured: trial.gate2Metric,
        }))}
        tally={
          <>
            {run.trialsSubmitted} submitted · {run.trialsKept} kept
            {run.prNumber !== undefined && (
              <>
                {" "}
                <To /> PR #{run.prNumber}
              </>
            )}
            {reason && ` · stop reason: ${reason}`}
          </>
        }
      />
    </ExperimentFigure>
  );
}

/** One run: what came of it, its records, its result and its trials. */
export function RunPage({
  run,
  snapshot,
}: {
  run: ExperimentRun;
  snapshot: Snapshot;
}) {
  const { text, pull } = outcomeLabel(run);
  const reason = reasonOf(run);
  // Why the run ended, when the first words do not say it.
  const ending = reason
    ? `stop reason: ${reason}`
    : {
        stopped: "the run was stopped",
        baseline_failed: "the baseline failed",
      }[run.outcome as string];
  const published = snapshot.index.some(
    ({ issueKey, state }) => issueKey === run.issueKey && state,
  );
  const { startedAt, finishedAt } = run;
  const stamp = (at: string) => <time dateTime={at}>{formatInstant(at)}</time>;
  return (
    <RunFrame
      name={run.id}
      title={run.target}
      facts={
        <p className="facts">
          <strong>
            {run.outcome.startsWith("pr_") ? text : "No PR opened"}
          </strong>
          {ending && ` · ${ending}`}
        </p>
      }
    >
      <div className="record-facts">
        <p className="standing">
          Run {run.id} for{" "}
          {published ? (
            <a href={paths.issue(run.issueKey)}>{run.issueKey}</a>
          ) : (
            run.issueKey
          )}{" "}
          followed the contract{" "}
          <a href={paths.contract(run.contractPath)}>{run.contractPath}</a>.
          {startedAt && finishedAt ? (
            <>
              {" "}
              It ran from {stamp(startedAt)} to {stamp(finishedAt)}
            </>
          ) : startedAt ? (
            <> It started at {stamp(startedAt)}</>
          ) : finishedAt ? (
            <> It ended at {stamp(finishedAt)}</>
          ) : (
            " It"
          )}
          {startedAt || finishedAt ? " and spent " : " spent "}
          {formatSpend(run.totalMicrodollars)}.
        </p>
        {pull !== undefined && (
          <LinkRows label="Pull request">
            <LinkRow
              href={paths.pr(pull)}
              icon={PullRequestGlyph}
              // The title is agent-written text: React sets it as text.
              label={
                run.prTitle
                  ? `#${pull} ${run.prTitle}`
                  : `Pull request #${pull}`
              }
              description={
                <span className="pull-facts">
                  {
                    {
                      pr_open: "Open",
                      pr_merged: "Merged",
                      pr_closed: "Closed",
                    }[run.outcome as string]
                  }
                </span>
              }
            />
          </LinkRows>
        )}
      </div>
      <section aria-labelledby="result-heading">
        <Heading level={2} id="result-heading">
          Result
        </Heading>
        <Result run={run} />
      </section>
      <section aria-labelledby="trials-heading">
        <Heading level={2} id="trials-heading">
          Trials
        </Heading>
        <Trials run={run} />
      </section>
    </RunFrame>
  );
}

/** An address of a run that the ledger does not have. */
export function NoRun({ id, snapshot }: { id: string; snapshot: Snapshot }) {
  return (
    <div className="experiment-run">
      <Trail experiments />
      <EmptyState
        headingLevel={1}
        title="No published run"
        description={
          snapshot.experiments
            ? `The ledger of the experiments has no run ${runIdIn(id) ?? "at this address"}. It may be private, or the address may be wrong.`
            : "The published snapshot has no ledger of the experiments yet."
        }
        actions={<Button label="All experiments" href={paths.experiments} />}
      />
    </div>
  );
}
