import { useLayoutEffect, type ReactNode } from "react";
import { Heading } from "@astryxdesign/core/Heading";
import type {
  ExperimentRun,
  ExperimentTrial,
} from "../../../../factory-storyboard/schema/types";
import { ExperimentFigure, TrialSteps } from "../components/ExperimentPlots";
import {
  stairScale,
  stairSteps,
  trialHash,
  trialIn,
  type StairStep,
} from "../components/staircase";
import { paths } from "./data";
import {
  decisions,
  directionWords,
  formatDelta,
  formatExact,
  formatMeasure,
  formatSpend,
  gatesOf,
  guardLimit,
  isPaired,
  measureOf,
  metricName,
  missingWords,
  proposalOf,
  rangesOf,
  rangeText,
  recordsOf,
  trialTitle,
  type GateState,
} from "./experiments";
import { useExpanded } from "./memory";
import { Arrow, useActions } from "./parts";

/* The trials of one run: the steps of its best value, then one short row for
 * each trial, which opens to all that the ledger has of it. The address names
 * the trial that the chart and the list show: `#trial-4` is the trial with the
 * number 4, which is not always the fourth row. */

/** The first value of a run, which its first trial can have too. */
const baselineOf = (run: ExperimentRun) =>
  measureOf(run, run.metric).before ??
  run.trials.find(({ baselineMetric }) => baselineMetric !== undefined)
    ?.baselineMetric;

/** A name and its value, in a list of facts. */
export const Fact = ({
  name,
  children,
}: {
  name: string;
  children: ReactNode;
}) => (
  <div>
    <dt>{name}</dt>
    <dd>{children}</dd>
  </div>
);
/** The state of a gate, then what the ledger adds to it. */
const Gate = ({
  name,
  state,
  children,
}: {
  name: string;
  state: GateState;
  children?: ReactNode;
}) => (
  <Fact name={name}>
    <strong>{state}</strong>
    {children}
  </Fact>
);

/** All that the ledger has of one trial. */
function TrialDetail({
  run,
  trial,
}: {
  run: ExperimentRun;
  trial: ExperimentTrial;
}) {
  const { text, isExcerpt } = proposalOf(trial.hypothesis);
  const gates = gatesOf(trial);
  const { gate2Metric, baselineMetric, deltaPct } = trial;
  const { why } = decisions[trial.decision];
  return (
    <div className="trial-detail-parts">
      <div>
        <h3>Proposal</h3>
        <p>{text}</p>
        {isExcerpt && (
          <p className="trial-note">
            Excerpt. The stored text reaches the 500-byte cap of the ledger, so
            its end can be missing.
          </p>
        )}
        {why && (
          <>
            <h3>Why it was not kept</h3>
            <p>{why}</p>
          </>
        )}
      </div>
      <dl className="run-facts">
        {/* A worker id like "exp-HOME-2828-e1" has the run in it. */}
        <Fact name="Explorer">
          {trial.explorer.replace(/^exp-[A-Za-z]+-\d+-/, "")}
        </Fact>
        <Fact name="Trial cost">{formatSpend(trial.microdollars)}</Fact>
        <Gate name="Patch application" state={gates.patch} />
        <Gate name="Gate 1, correctness" state={gates.gate1}>
          {trial.gate1FailedCheck && <> · {trial.gate1FailedCheck}</>}
        </Gate>
        <Gate name="Gate 2, performance" state={gates.gate2}>
          {gate2Metric !== undefined && <> · {formatExact(gate2Metric)}</>}
          {baselineMetric !== undefined && (
            <>
              {" "}
              (baseline {formatExact(baselineMetric)}
              {deltaPct !== undefined &&
                ` · ${isPaired(trial) ? "paired change" : "change"} ${formatDelta(deltaPct)}`}
              )
            </>
          )}
        </Gate>
        {run.guards.length > 0 && (
          <Gate name="Guards" state={gates.guards}>
            {" "}
            ·{" "}
            {run.guards.map(({ metric, maxRegressionPct }, i) => (
              <span key={metric}>
                {i > 0 && ", "}
                <code>{metric}</code> ({guardLimit(maxRegressionPct)})
              </span>
            ))}
          </Gate>
        )}
      </dl>
    </div>
  );
}

/** A value of a row. A narrow row has no heads over its columns, so its best
 * value has its name beside it. */
const Value = ({
  name,
  isNameHidden,
  value,
}: {
  name: string;
  isNameHidden?: boolean;
  value?: number;
}) => (
  <span
    className="trial-value"
    title={value === undefined ? undefined : formatExact(value)}
  >
    <span className={isNameHidden ? "experiment-sr" : "trial-value-name"}>
      {name}{" "}
    </span>
    {value === undefined ? "—" : formatMeasure(value)}
  </span>
);

function TrialRow({
  run,
  trial,
  best,
  isSelected,
  onToggle,
}: {
  run: ExperimentRun;
  trial: ExperimentTrial;
  best: number | undefined;
  isSelected: boolean;
  onToggle: (open: boolean) => void;
}) {
  const id = trialHash(trial.trial);
  const [open, setOpen] = useExpanded(id, isSelected);
  // The chart and the address open a row too. The row is open before the page
  // goes to it.
  useLayoutEffect(() => {
    if (isSelected && !open) setOpen(true);
    // A reader can close the row that the address names.
  }, [isSelected]);
  return (
    <li
      className="trial-row"
      data-kept={trial.decision === "kept" || undefined}
      data-selected={isSelected || undefined}
    >
      <button
        type="button"
        id={id}
        aria-expanded={open}
        aria-controls={`${id}-detail`}
        onClick={() => {
          setOpen(!open);
          onToggle(!open);
        }}
      >
        <span className="trial-number">
          <span className="experiment-sr">Trial </span>
          {trial.trial}
        </span>
        <span className="trial-title">{trialTitle(trial.hypothesis)}</span>
        <span className="trial-decision">
          {decisions[trial.decision].label}
        </span>
        <Value name="Measured" isNameHidden value={trial.gate2Metric} />
        <Value name="Best" value={best} />
        <Arrow to="down" />
      </button>
      {open && (
        <div
          className="trial-detail"
          id={`${id}-detail`}
          role="region"
          aria-label={`Trial ${trial.trial}`}
        >
          <TrialDetail run={run} trial={trial} />
        </div>
      )}
    </li>
  );
}

/** What a reader gets for an address of a trial that the page does not have. */
function missingNotice(run: ExperimentRun, asked: number) {
  const { trialsSubmitted } = run;
  if (asked <= trialsSubmitted)
    return `The run submitted trial ${asked}, and this ledger has no record of it. Its proposal, its decision and its value are not known.`;
  return `This run has no trial ${asked}. It submitted ${trialsSubmitted} ${
    trialsSubmitted === 1 ? "trial" : "trials"
  }.`;
}

const stepWords = (run: ExperimentRun, step: StairStep) => {
  const trial = run.trials.find(({ trial }) => trial === step.number);
  return [
    `Trial ${step.number}: ${
      trial ? decisions[trial.decision].label.toLowerCase() : "no record"
    }`,
    step.value !== undefined && `measured ${formatMeasure(step.value)}`,
  ]
    .filter(Boolean)
    .join(", ");
};

/** The trials of a run that submitted one or more. */
export function Trials({ run, hash }: { run: ExperimentRun; hash?: string }) {
  const { go } = useActions();
  const asked = trialIn(hash);
  const { missing, available } = recordsOf(run);
  const trials = [...run.trials].sort((a, b) => a.trial - b.trial);
  const selected = trials.find(({ trial }) => trial === asked)?.trial;
  const baseline = baselineOf(run);
  const steps = stairSteps(
    trials.map(({ trial, decision, gate2Metric }) => ({
      number: trial,
      value: gate2Metric,
      kept: decision === "kept",
    })),
    run.trialsSubmitted,
    baseline,
  );
  const bestAfter = new Map(steps.map(({ number, best }) => [number, best]));
  const measured = [baseline, ...steps.map(({ value }) => value)].filter(
    (value) => value !== undefined,
  );
  const start = measured.length ? stairScale(measured).min : 0;

  /** Names a trial in the address, in the same step of the history. */
  const name = (number?: number) =>
    go(
      paths.run(run.id) + (number === undefined ? "" : `#${trialHash(number)}`),
      { replace: true, stay: true },
    );
  const choose = (number: number) => {
    name(number);
    // The row is open in the next frame. It comes into view and no further.
    window.requestAnimationFrame(() =>
      document
        .getElementById(trialHash(number))
        ?.closest(".trial-row, .trial-absent")
        ?.scrollIntoView?.({ block: "nearest" }),
    );
  };

  // The rows in the order of their numbers, with a line for each gap.
  const rows = [
    ...trials.map((trial) => ({ at: trial.trial, trial })),
    ...rangesOf(missing).map((range) => ({ at: range[0], range })),
  ].sort((a, b) => a.at - b.at);
  // After a gap the last best value can be unknown.
  const last = steps.at(-1)?.best;
  const absent = asked !== undefined && selected === undefined && (
    // The address names this line, so the page goes to it.
    <p
      className="trial-absent"
      id={trialHash(asked)}
      aria-labelledby={trialHash(asked)}
      role="status"
      tabIndex={-1}
    >
      {missingNotice(run, asked)}
    </p>
  );
  return (
    <section aria-labelledby="trials-heading">
      <Heading level={2} id="trials-heading">
        Trials
      </Heading>
      {missing.length > 0 && (
        <p className="trial-counts">{missingWords(missing)}.</p>
      )}
      {available > 0 && (
        <>
          {measured.length > 0 && (
            <ExperimentFigure
              className="trial-steps"
              claim={`${metricName(run.metric)}, best value after each trial`}
              source={`${directionWords(run)} · scale from ${
                start === 0 ? "zero" : `${formatMeasure(start)}, not from zero`
              }`.replace(/^./, (first) => first.toUpperCase())}
            >
              <TrialSteps
                baseline={baseline}
                steps={steps}
                selected={asked}
                format={formatMeasure}
                label={
                  baseline !== undefined && last !== undefined
                    ? `The best value goes from ${formatMeasure(baseline)} to ${formatMeasure(last)} in ${run.trialsSubmitted} trials.`
                    : `The values of ${run.trialsSubmitted} trials.`
                }
                nameOf={(step) => stepWords(run, step)}
                onSelect={choose}
              />
            </ExperimentFigure>
          )}
          {absent}
          <div className="trial-list">
            <div className="trial-head" aria-hidden="true">
              <span>#</span>
              <span>Change</span>
              <span>Decision</span>
              <span className="trial-value">Measured</span>
              <span className="trial-value">Best retained</span>
            </div>
            {baseline !== undefined && (
              <div className="trial-base">
                <span className="trial-title">Baseline</span>
                <Value name="Best" value={baseline} />
              </div>
            )}
            <ol className="trial-rows">
              {rows.map((row) =>
                "trial" in row ? (
                  <TrialRow
                    key={row.at}
                    run={run}
                    trial={row.trial}
                    best={bestAfter.get(row.at)}
                    isSelected={row.at === selected}
                    onToggle={(open) => {
                      if (open) name(row.at);
                      else if (row.at === selected) name();
                    }}
                  />
                ) : (
                  <li className="trial-missing" key={`gap-${row.at}`}>
                    <span className="trial-number">{rangeText(row.range)}</span>
                    <span>Record unavailable in this ledger</span>
                  </li>
                ),
              )}
            </ol>
          </div>
        </>
      )}
      {available === 0 && absent}
    </section>
  );
}
