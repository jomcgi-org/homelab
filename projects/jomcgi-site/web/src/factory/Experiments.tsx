import { Fragment, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { Heading } from "@astryxdesign/core/Heading";
import { Selector } from "@astryxdesign/core/Selector";
import { Tab, TabList } from "@astryxdesign/core/TabList";
import { Mark, Stats, Table } from "@homelab/design-system-react";
import type { ExperimentRun } from "../../../../factory-storyboard/schema/types";
import { Scorecard, To, type Score } from "../components/ExperimentPlots";
import { formatDay, formatInstant, paths, type Snapshot } from "./data";
import {
  directionWords,
  findRuns,
  formatDelta,
  formatExact,
  formatMeasure,
  formatSpend,
  guardLimit,
  guardsOf,
  isWithoutTrials,
  listName,
  measureOf,
  metricName,
  newestFirst,
  outcomeLabel,
  outcomeNames,
  outcomeOf,
  outcomes,
  readRunQuery,
  reasonOf,
  runIdIn,
  runName,
  runsHref,
  runTime,
  shortRun,
  tallyRuns,
  targetsOf,
  trialCounts,
  type RunQuery,
} from "./experiments";
import { recall } from "./memory";
import { Arrow, Trail, useActions } from "./parts";
import { Fact, Trials } from "./Trials";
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
      Each run of the <a href={POST}>optimisation loop</a>: what it measured,
      and the pull request that it opened or why it stopped.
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

/** The key numbers of the runs in the list. A narrow page has them as one line,
 * with the counts of the outcomes inside, so the first run is on its screen. */
function Summary({ runs }: { runs: readonly ExperimentRun[] }) {
  const { counts, kept, submitted, microdollars } = tallyRuns(runs);
  const spend = formatSpend(microdollars);
  return (
    <>
      <Stats
        className="experiments-summary"
        numbers={[
          {
            name: "Runs",
            value: String(runs.length),
            delta: `${counts.no_pr} no PR · ${counts.stopped} stopped`,
          },
          {
            name: "Trials kept",
            value: `${kept}/${submitted}`,
            delta: "of those submitted",
          },
          {
            name: "PRs merged",
            value: String(counts.pr_merged),
            delta: `${counts.pr_open} open · ${counts.pr_closed} closed`,
          },
          { name: "Spend", value: spend, delta: "on models" },
        ]}
      />
      <details className="experiments-brief">
        <summary>
          <span>
            {plural(runs.length, "run")} · {kept}/{submitted} kept · {spend}
          </span>
        </summary>
        <dl className="run-facts">
          {outcomes.map((outcome) => (
            <div key={outcome}>
              <dt>{outcomeNames[outcome]}</dt>
              <dd>{counts[outcome]}</dd>
            </div>
          ))}
        </dl>
      </details>
    </>
  );
}

/** The words of an outcome. The number of its pull request is a link. */
function OutcomeWords({ run }: { run: ExperimentRun }) {
  const { text, pull } = outcomeLabel(run);
  if (pull === undefined)
    return (
      <>
        {text}
        {/* A gain that no pull request carried is a measurement only. */}
        {run.outcome === "no_pr" && run.trialsKept > 0 && " · measured only"}
      </>
    );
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
  { head: "Target and change" },
  { head: "Metric", label: "Metric" },
  { head: "Outcome", label: "Outcome" },
  { head: "Kept", label: "Kept", kind: "number" },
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
  const isFiltered = Boolean(query.target ?? query.outcome);
  const choose = (next: RunQuery) =>
    go(runsHref({ ...query, ...next }), { stay: true });
  const published = new Set(
    snapshot.index.filter(({ state }) => state).map(({ issueKey }) => issueKey),
  );
  return (
    <div className="experiments">
      <ListHead />
      <Summary runs={found} />
      {/* The tools of a list, as in Work: they stay under the bar. */}
      <div className="work-tools experiments-tools">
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
              onChange={(next) => choose({ target: next || undefined })}
            />
          </div>
        )}
        {/* Each outcome is a link, so its list has an address. */}
        <TabList
          className="experiments-outcomes"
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
        {/* The same choice on a narrow page, where the tabs have no room. */}
        <div className="work-fields experiments-outcome">
          <Selector
            label="Outcome"
            isLabelHidden
            size="lg"
            variant="secondary"
            value={query.outcome ?? ""}
            options={[
              { value: "", label: "All outcomes" },
              ...outcomes.map((outcome) => ({
                value: outcome,
                label: `${outcomeNames[outcome]} (${counts[outcome]})`,
              })),
            ]}
            onChange={(next) =>
              choose({
                outcome: outcomes.find((outcome) => outcome === next),
              })
            }
          />
        </div>
        <p className="work-count" role="status">
          {isFiltered
            ? `${found.length} of ${plural(all.length, "run")}`
            : plural(all.length, "run")}
        </p>
        {isFiltered && (
          <a
            className="experiments-clear"
            href={runsHref()}
            aria-label="Clear all filters"
            data-stay=""
          >
            Clear
          </a>
        )}
      </div>
      {found.length ? (
        <Table
          className="experiments-runs"
          label="Runs"
          stack
          columns={columns}
          rows={found.map((run) => {
            const { delta } = measureOf(run, run.metric);
            const at = runTime(run);
            return {
              cells: [
                <a
                  className="run-link"
                  href={paths.run(run.id)}
                  data-select={run.id}
                >
                  {/* The name of the link starts with the words on the page,
                   * so a reader can say what the page shows. */}
                  <span>{run.target}</span>{" "}
                  <span className="run-delta">{formatDelta(delta)}</span>
                  <span className="experiment-sr"> · {shortRun(run)}</span>
                </a>,
                <>
                  <span title={run.metric}>{metricName(run.metric)}</span>{" "}
                  <span className="run-direction">{directionWords(run)}</span>
                </>,
                <OutcomeWords run={run} />,
                `${run.trialsKept}/${run.trialsSubmitted}`,
                formatSpend(run.totalMicrodollars),
                at ? <time dateTime={at}>{formatDay(at)}</time> : "No date",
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
          actions={
            <>
              {query.target && (
                <Button
                  label={`Show all ${query.target} runs`}
                  href={runsHref({ target: query.target })}
                />
              )}
              <Button
                label="Clear all filters"
                variant={query.target ? "secondary" : undefined}
                href={runsHref()}
              />
            </>
          }
        />
      )}
      <p className="run-source">
        Ledger published {formatInstant(snapshot.experiments!.generatedAt)}.
      </p>
    </div>
  );
}

/** The frame of one run: the way back, its name and what stands under it. */
function RunFrame({
  name,
  title,
  tab = name ?? title,
  facts,
  children,
}: {
  /** The last item of the trail. */
  name?: string | undefined;
  title: string;
  /** The name of the page in the tab of the browser. */
  tab?: string;
  facts?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div className="experiment-run" data-title={tab}>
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

/** An instant as the ledger has it, to the second. */
const Stamp = ({ at }: { at: string | undefined }) =>
  at === undefined ? (
    "Not recorded"
  ) : (
    <time dateTime={at}>
      {at.replace("T", " ").replace(/(?:\.\d+)?Z$/, " UTC")}
    </time>
  );
const IssueLink = ({
  run,
  snapshot,
}: {
  run: ExperimentRun;
  snapshot: Snapshot;
}) =>
  snapshot.index.some(
    ({ issueKey, state }) => issueKey === run.issueKey && state,
  ) ? (
    <a href={paths.issue(run.issueKey)}>{run.issueKey}</a>
  ) : (
    run.issueKey
  );
const stopWords = (run: ExperimentRun) => reasonOf(run) ?? "Reason unavailable";

/** What a run decided: the change that it measured, and beside it what became
 * of that change. A measured gain and a merge are two facts. */
function Decision({
  run,
  snapshot,
}: {
  run: ExperimentRun;
  snapshot: Snapshot;
}) {
  const { before, after, delta } = measureOf(run, run.metric);
  const pull = outcomeLabel(run).pull;
  const hasGain = run.trialsKept > 0;
  return (
    <section className="run-decision" aria-label="Result">
      <div>
        <p className="run-metric">
          {metricName(run.metric)}{" "}
          <span className="run-direction">{directionWords(run)}</span>
        </p>
        {delta !== undefined && (
          <p className="run-change">
            {hasGain ? <Mark>{formatDelta(delta)}</Mark> : formatDelta(delta)}
          </p>
        )}
        <p className="run-values">
          {before !== undefined && after !== undefined ? (
            hasGain ? (
              <>
                {formatMeasure(before)} <To /> {formatMeasure(after)}
              </>
            ) : (
              `No trial kept. The value stays at its baseline of ${formatMeasure(before)}.`
            )
          ) : before !== undefined ? (
            `Baseline ${formatMeasure(before)}, no final measurement`
          ) : after !== undefined ? (
            `Final ${formatMeasure(after)}, no baseline`
          ) : (
            "The ledger has no measurement for this run."
          )}
        </p>
        {hasGain && !run.outcome.startsWith("pr_") && (
          <p className="commentary">
            A measured gain only: this run opened no pull request.
          </p>
        )}
      </div>
      <dl className="run-facts">
        <Fact name="Trials">{trialCounts(run)}</Fact>
        <Fact name="Pull request">
          {pull === undefined ? (
            run.outcome.startsWith("pr_") ? (
              "Opened, number not recorded"
            ) : (
              "None opened"
            )
          ) : (
            <a href={paths.pr(pull)}>#{pull}</a>
          )}
        </Fact>
        <Fact name="Merge">
          {{
            pr_merged: "Merged",
            pr_open: "Not merged, still open",
            pr_closed: "Closed without a merge",
          }[run.outcome as string] ?? "Nothing to merge"}
        </Fact>
        <Fact name="Stop reason">{stopWords(run)}</Fact>
        <Fact name="Spend">{formatSpend(run.totalMicrodollars)}</Fact>
        <Fact name="Issue">
          <IssueLink run={run} snapshot={snapshot} />
        </Fact>
      </dl>
    </section>
  );
}

const GuardList = ({ guards }: { guards: ExperimentRun["guards"] }) =>
  guards.map(({ metric, maxRegressionPct }, i) => (
    <Fragment key={metric}>
      {i > 0 && ", "}
      <code>{metric}</code> ({guardLimit(maxRegressionPct)})
    </Fragment>
  ));
/** The guards of the contract. Those with values have a row each. The others
 * share one sentence, because a row of dashes says nothing. */
function Guards({ run }: { run: ExperimentRun }) {
  const { verified, unavailable, ran } = guardsOf(run);
  const kept = run.trialsKept > 0;
  const named = [run.metric, ...run.guards.map(({ metric }) => metric)];
  const others = Object.keys({ ...run.baselineMetrics, ...run.bestMetrics })
    .filter((metric) => !named.includes(metric))
    .sort();
  if (!run.guards.length && !others.length) return null;
  const score = (metric: string, role: string): Score => {
    const { before, after, delta } = measureOf(run, metric);
    const scale = Math.max(before ?? 0, after ?? 0);
    // A run that kept no trial has its baseline only, so it has no bar of a
    // result.
    const drawn =
      kept &&
      before !== undefined &&
      after !== undefined &&
      before >= 0 &&
      after >= 0 &&
      scale > 0;
    return {
      metric,
      role,
      before: before === undefined ? "–" : formatExact(before),
      after: after === undefined ? "–" : formatExact(after),
      delta: formatDelta(delta),
      share: drawn ? (after / scale) * 100 : null,
      ...(drawn ? { base: (before / scale) * 100 } : {}),
    };
  };
  const scores = [
    ...verified.map(({ metric, maxRegressionPct }) =>
      score(
        metric,
        `${kept ? "guard passed" : "guard, baseline only"}, ${guardLimit(maxRegressionPct)}`,
      ),
    ),
    ...others.map((metric) => score(metric, "measured")),
  ];
  return (
    <section aria-labelledby="guards-heading">
      <Heading level={2} id="guards-heading">
        {run.guards.length ? "Guards" : "Other metrics"}
      </Heading>
      {scores.length > 0 && (
        <div className="experiment-figure">
          <Scorecard
            before="Baseline"
            after={
              kept ? `After ${plural(run.trialsKept, "kept trial")}` : "Final"
            }
            scores={scores}
          />
        </div>
      )}
      {unavailable.length > 0 && (
        <p className="run-guards">
          <strong>{ran ? "Values unavailable." : "Guards never ran."}</strong>{" "}
          {ran
            ? "The exported ledger has no value for "
            : "No trial of this run got as far as "}
          <GuardList guards={unavailable} />.
          {ran && kept && " A kept trial passed each guard of its contract."}
        </p>
      )}
    </section>
  );
}

/** What proves the page: names, the contract and the exact times. */
function RunDetails({
  run,
  snapshot,
}: {
  run: ExperimentRun;
  snapshot: Snapshot;
}) {
  const { before, after } = measureOf(run, run.metric);
  return (
    <details className="run-details">
      <summary>Run details</summary>
      <dl className="run-facts">
        <Fact name="Run">{run.id}</Fact>
        <Fact name="Contract">
          <a href={paths.contract(run.contractPath)}>{run.contractPath}</a>
        </Fact>
        <Fact name="Metric">
          <code>{run.metric}</code>
          {before !== undefined && `, baseline ${formatExact(before)}`}
          {after !== undefined && `, best ${formatExact(after)}`}
        </Fact>
        {/* The title is agent-written text: React sets it as text. */}
        {run.prTitle && <Fact name="PR title">{run.prTitle}</Fact>}
        <Fact name="Started">
          <Stamp at={run.startedAt} />
        </Fact>
        <Fact name="Ended">
          <Stamp at={run.finishedAt} />
        </Fact>
        <Fact name="Ledger published">
          <Stamp at={snapshot.experiments?.generatedAt} />
        </Fact>
      </dl>
    </details>
  );
}

/** A run that ended before its first trial: one place for why, when and what
 * the same target did in other runs. */
function NoTrials({
  run,
  snapshot,
}: {
  run: ExperimentRun;
  snapshot: Snapshot;
}) {
  const { before } = measureOf(run, run.metric);
  const related = newestFirst(
    findRuns(snapshot.experiments?.runs ?? [], { target: run.target }),
  ).filter(({ id }) => id !== run.id);
  const shown = related.slice(0, 5);
  return (
    <section className="run-stopped" aria-labelledby="stopped-heading">
      <Heading level={2} id="stopped-heading">
        {run.outcome === "baseline_failed"
          ? "Baseline failed before the first trial"
          : run.outcome === "stopped"
            ? "Stopped before the first trial"
            : "Ended with no trial"}
      </Heading>
      <dl className="run-facts">
        <Fact name="Stop reason">{stopWords(run)}</Fact>
        <Fact name="Started">
          <Stamp at={run.startedAt} />
        </Fact>
        <Fact name="Ended">
          <Stamp at={run.finishedAt} />
        </Fact>
        <Fact name="Spend">{formatSpend(run.totalMicrodollars)}</Fact>
        <Fact name="Metric">
          {metricName(run.metric)},{" "}
          {before === undefined
            ? "not measured"
            : `baseline ${formatMeasure(before)}`}
        </Fact>
        {run.guards.length > 0 && (
          <Fact name="Guards never ran">
            <GuardList guards={run.guards} />
          </Fact>
        )}
        <Fact name="Issue">
          <IssueLink run={run} snapshot={snapshot} />
        </Fact>
      </dl>
      {shown.length > 0 && (
        <>
          <h3 id="related-heading">Other runs on {run.target}</h3>
          <ul className="run-related" aria-labelledby="related-heading">
            {shown.map((other) => {
              const at = runTime(other);
              return (
                <li key={other.id}>
                  <a href={paths.run(other.id)}>{shortRun(other)}</a>{" "}
                  <span>
                    {formatDelta(measureOf(other, other.metric).delta)} ·{" "}
                    {outcomeNames[outcomeOf(other)]}
                    {at && ` · ${formatDay(at)}`}
                  </span>
                </li>
              );
            })}
          </ul>
          {related.length > shown.length && (
            <p>
              <a href={runsHref({ target: run.target })}>
                All {related.length + 1} runs on {run.target}
              </a>
            </p>
          )}
        </>
      )}
    </section>
  );
}

/** The way back to the list that the reader came from, when it was a part of
 * the whole list. The trail has the whole one. */
function Return({ id }: { id: string }) {
  const from = recall().from ?? "";
  const [path = "", search = ""] = from.split("?");
  const name =
    path === paths.experiments ? listName(readRunQuery(search)) : undefined;
  if (!name) return null;
  return (
    <p className="run-return">
      {/* The list opens at the row of this run (factory-page.tsx). */}
      <a href={from} data-return={id}>
        <Arrow to="left" />
        Back to {name}
      </a>
    </p>
  );
}

/** One run: what it decided, its trials, its guards and its records. */
export function RunPage({
  run,
  snapshot,
  hash,
}: {
  run: ExperimentRun;
  snapshot: Snapshot;
  /** The fragment of the address, which can name a trial. */
  hash?: string;
}) {
  return (
    <RunFrame
      name={shortRun(run)}
      title={run.target}
      tab={runName(run)}
      facts={<Return id={run.id} />}
    >
      {isWithoutTrials(run) ? (
        <NoTrials run={run} snapshot={snapshot} />
      ) : (
        <>
          <Decision run={run} snapshot={snapshot} />
          <Trials run={run} hash={hash} />
          <Guards run={run} />
        </>
      )}
      <RunDetails run={run} snapshot={snapshot} />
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
