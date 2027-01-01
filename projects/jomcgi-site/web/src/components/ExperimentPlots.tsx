import { Fragment, type ReactNode } from "react";
import { Mark } from "@homelab/design-system-react";
import "./experiment-plots.css";

// The figures of an experiment: its result, its contract, its trials, its
// sandboxes and its noise. Text is HTML. A mark is an SVG shape with a place in
// percent and a height in px, so the HTML of the server is the page at each
// width and no script measures a box. Astryx has no such plot, and the Figure
// of the house kit cannot stand in the body of a post (post-classes.test.tsx).

const classes = (...names: (string | undefined | false)[]) =>
  names.filter(Boolean).join(" ");

/** An arrow or a cross with the size and the colour of the text beside it. The
 * text fonts of the site have neither glyph. */
function Glyph({ shape, says }: { shape: "to" | "stop"; says?: string }) {
  return (
    <>
      <svg className="experiment-glyph" viewBox="0 0 16 16" aria-hidden="true">
        <path
          d={
            shape === "to"
              ? "M2.5 8h11M9 3.5 13.5 8 9 12.5"
              : "M3.5 3.5l9 9M12.5 3.5l-9 9"
          }
        />
      </svg>
      {says !== undefined && <span className="experiment-sr">{says}</span>}
    </>
  );
}

/** An arrow between two values, which a screen reader gets as "to". */
export const To = () => <Glyph shape="to" says=" to " />;

/** A figure with its claim above and its source line below. */
export function ExperimentFigure({
  claim,
  source,
  className,
  children,
}: {
  /** The finding, with its key numbers. */
  claim: ReactNode;
  /** The source, the metric, the units and the dates. */
  source: ReactNode;
  className?: string;
  children: ReactNode;
}) {
  return (
    <figure className={classes("experiment-figure", className)}>
      <figcaption className="experiment-claim">{claim}</figcaption>
      {children}
      <p className="experiment-source">{source}</p>
    </figure>
  );
}

export type Score = {
  metric: string;
  /** What the contract does with the metric, such as "primary". */
  role: string;
  /** The values before and after. The second one has the unit. */
  before: string;
  after: string;
  delta: string;
  /** The value after as a share of the scale, in percent. Null is a metric with
   * no measurement: it has its words and no bars. */
  share: number | null;
  /** The value before as a share of the scale, when the value after is the
   * larger one and is the scale. Without it the value before is the scale. */
  base?: number;
  /** The number of the claim gets the marker of the house. */
  key?: boolean;
};

/** Each metric before and after, on one scale from zero: the larger of its two
 * values. */
export function Scorecard({
  scores,
  before,
  after,
  note,
}: {
  scores: Score[];
  /** The name of the outlined bar. */
  before: string;
  /** The name of the filled bar. */
  after: string;
  note?: ReactNode;
}) {
  return (
    <div className="experiment-scores">
      {/* A card with no bar has no key for one. */}
      {scores.some(({ share }) => share !== null) && (
        <p className="experiment-legend">
          <span className="experiment-swatch" data-role="context" />
          {before}
          <span className="experiment-swatch" data-role="focal" />
          {after}
        </p>
      )}
      {scores.map(
        ({ metric, role, before, after, delta, share, base, key }) => (
          <div className="experiment-score" key={metric}>
            <p className="experiment-score-name">
              <code>{metric}</code> <span>{role}</span>
            </p>
            <p className="experiment-score-values">
              {before} <To /> {after}
            </p>
            <p className="experiment-delta">
              {key ? <Mark>{delta}</Mark> : delta}
            </p>
            {share !== null && (
              <svg
                className="experiment-bars"
                width="100%"
                height="28"
                aria-hidden="true"
              >
                <rect
                  className="experiment-bar"
                  data-role="context"
                  x="0"
                  y="2"
                  width={`${base ?? 100}%`}
                  height="10"
                />
                <rect
                  className="experiment-bar"
                  data-role="focal"
                  x="0"
                  y="16"
                  width={`${share}%`}
                  height="10"
                />
              </svg>
            )}
          </div>
        ),
      )}
      {note !== undefined && (
        <p className="commentary experiment-note">{note}</p>
      )}
    </div>
  );
}

export type Clause = { code: string; note: ReactNode };

/** A line of code that can break after a slash. The rest of a long line hangs
 * under its first word: the depth is the indent, and two more for a list item. */
function Line({ text, end }: { text: string; end: string }) {
  const [, indent = "", item = ""] = /^( *)(- )?/.exec(text)!;
  return (
    <span
      className="experiment-line"
      data-depth={indent.length + item.length || undefined}
    >
      {text.split(/(?<=\/)/).map((part, i) => (
        <Fragment key={i}>
          {i > 0 && <wbr />}
          {part}
        </Fragment>
      ))}
      {end}
    </span>
  );
}

/** The parts of a contract file, each beside one note. */
export function Contract({ clauses }: { clauses: Clause[] }) {
  return (
    <div className="experiment-contract">
      {clauses.map(({ code, note }) => {
        const lines = code.split("\n");
        return (
          <div className="experiment-clause" key={code}>
            <p className="commentary experiment-note">{note}</p>
            <pre className="experiment-code">
              <code>
                {lines.map((line, i) => (
                  <Line
                    key={i}
                    text={line}
                    end={i < lines.length - 1 ? "\n" : ""}
                  />
                ))}
              </code>
            </pre>
          </div>
        );
      })}
    </div>
  );
}

export type LedgerTrial = {
  /** The number of the trial in its run. Without it, the row counts from 1. */
  number?: number;
  explorer: string;
  idea: string;
  /** The gate that dropped the patch, from 0, and one word for the cause. */
  stop?: { gate: number; word: string };
  /** The value that the benchmark gate measured, if it ran. */
  measured?: number | undefined;
};

const whole = (value: number) => Math.round(value).toLocaleString("en-US");
/** A value on a scale from zero. A scale of nothing has no length. */
const share = (value: number, of: number) =>
  `${(of > 0 ? (Math.max(0, value) / of) * 100 : 0).toFixed(1)}%`;

/** A zero-based bar of the best value so far. A kept trial fills it. */
function Best({
  value,
  max,
  kept,
  missed,
  label,
}: {
  /** The best value so far. A ledger with no baseline has none at first. */
  value: number | undefined;
  max: number;
  kept: boolean;
  /** A better value that a later gate dropped. */
  missed?: number | undefined;
  label: ReactNode;
}) {
  return (
    <span className="experiment-ledger-best">
      <svg
        className="experiment-bars"
        width="100%"
        height="12"
        aria-hidden="true"
      >
        {value !== undefined && (
          <rect
            className="experiment-bar"
            data-role={kept ? "focal" : "context"}
            x="0"
            y="1"
            width={share(value, max)}
            height="10"
          />
        )}
        {missed !== undefined && (
          <circle
            className="experiment-point"
            data-role="context"
            cx={share(missed, max)}
            cy="6"
            r="3.5"
          />
        )}
      </svg>
      <span className="experiment-ledger-value" data-kept={kept || undefined}>
        {label}
      </span>
    </span>
  );
}

/** Each trial in order, with the gate that stopped it and the best so far. */
export function TrialLedger({
  gates,
  baseline,
  trials,
  tally,
  className,
  format = whole,
}: {
  /** The names of the gates, in the order that a patch meets them. */
  gates: string[];
  /** The value before the first trial. A run with no such measurement has no
   * row for it, and no bar before its first kept trial. */
  baseline: number | undefined;
  trials: LedgerTrial[];
  /** The counts of the run, under the rows. */
  tally: ReactNode;
  /** A class for the list of the trials. */
  className?: string;
  /** A value as a reader sees it. The default is a whole number. */
  format?: (value: number) => string;
}) {
  let best = baseline;
  const rows = trials.map((trial) => {
    const kept = !trial.stop && trial.measured !== undefined;
    if (kept) best = trial.measured;
    return { ...trial, kept, best };
  });
  // One scale for each bar and each point: the largest value of the ledger. A
  // metric that a run makes larger has values over its baseline.
  const max = Math.max(
    baseline ?? 0,
    ...trials.map(({ measured }) => measured ?? 0),
  );
  return (
    <div className="experiment-ledger">
      <div
        className="experiment-ledger-row experiment-ledger-head"
        aria-hidden="true"
      >
        <span>#</span>
        <span>Explorer</span>
        <span>Idea</span>
        {gates.map((gate) => (
          <span key={gate}>{gate}</span>
        ))}
        <span>Best so far</span>
      </div>
      {baseline !== undefined && (
        <div className="experiment-ledger-row experiment-ledger-base">
          <span className="experiment-ledger-idea">Baseline</span>
          <Best
            value={baseline}
            max={max}
            kept={false}
            label={format(baseline)}
          />
        </div>
      )}
      <ol className={classes("experiment-ledger-rows", className)}>
        {rows.map(
          ({ number, explorer, idea, stop, measured, kept, best }, i) => (
            <li
              className="experiment-ledger-row"
              data-kept={kept || undefined}
              key={i}
            >
              <span className="experiment-ledger-id">{number ?? i + 1}</span>
              <span className="experiment-ledger-who">{explorer}</span>
              <span className="experiment-ledger-idea">{idea}</span>
              {gates.map((gate, at) => {
                const state =
                  !stop || at < stop.gate
                    ? kept && at === gates.length - 1
                      ? "kept"
                      : "pass"
                    : at === stop.gate
                      ? "stop"
                      : undefined;
                return (
                  <span
                    className="experiment-gate"
                    data-state={state}
                    key={gate}
                  >
                    {state === "stop" && (
                      <>
                        <span className="experiment-sr">{gate}: </span>
                        <Glyph shape="stop" /> {stop!.word}
                      </>
                    )}
                    {(state === "pass" || state === "kept") && (
                      <span className="experiment-sr">{gate}: pass</span>
                    )}
                  </span>
                );
              })}
              <Best
                value={best}
                max={max}
                kept={kept}
                missed={kept ? undefined : measured}
                label={
                  kept && best !== undefined
                    ? format(best)
                    : measured !== undefined && `${format(measured)} not kept`
                }
              />
            </li>
          ),
        )}
      </ol>
      <p className="experiment-ledger-tally">{tally}</p>
    </div>
  );
}

export type Compartment = { name: ReactNode; detail?: ReactNode };
export type Boundary = {
  name: ReactNode;
  /** Three compartments, and the one thing that crosses each wall. */
  parts: [Compartment, Compartment, Compartment];
  crossings: [ReactNode, ReactNode];
};

/** Rows of compartments. Only a crossing has the colour of the claim. */
export function BoundaryRows({ rows }: { rows: Boundary[] }) {
  return (
    <div className="experiment-boundary">
      {rows.map(({ name, parts, crossings }, row) => (
        <div className="experiment-boundary-row" key={row}>
          <p className="experiment-boundary-name">{name}</p>
          <ol className="experiment-flow">
            {parts.map((part, i) => (
              <Fragment key={i}>
                <li className="experiment-box">
                  <b>{part.name}</b>
                  {part.detail !== undefined && <span>{part.detail}</span>}
                </li>
                {crossings[i] !== undefined && (
                  <li className="experiment-crossing">
                    <span>{crossings[i]}</span>
                    <span className="experiment-arrow" aria-hidden="true" />
                  </li>
                )}
              </Fragment>
            ))}
          </ol>
        </div>
      ))}
    </div>
  );
}

export type NoiseDot = {
  /** The change from the baseline of the row, in percent. */
  at: number;
  /** The text beside the dot. A dot without one has no text. */
  label?: string;
  /** The side of the text. The default is the right. */
  side?: "left" | "right";
  /** A number of the claim: bold, and it stays on a narrow figure. */
  key?: boolean;
};
export type NoiseRow = {
  name: ReactNode;
  /** What a screen reader gets for the row. */
  label: string;
  dots: NoiseDot[];
  /** A baseline has hollow dots. */
  baseline?: boolean;
};
export type NoiseGroup = { name: ReactNode; rows: NoiseRow[] };

/** Repeated runs as dots on one scale of change. A wide row is a noisy one. */
export function NoisePlot({
  domain,
  ticks,
  axis,
  groups,
}: {
  domain: [number, number];
  ticks: number[];
  /** The name of the scale. */
  axis: ReactNode;
  groups: NoiseGroup[];
}) {
  const x = (value: number) =>
    `${(((value - domain[0]) / (domain[1] - domain[0])) * 100).toFixed(2)}%`;
  const signed = (value: number) =>
    value === 0 ? "0" : `${value < 0 ? "−" : "+"}${Math.abs(value)}%`;
  return (
    <div className="experiment-noise">
      {groups.map((group, i) => (
        <Fragment key={i}>
          <p className="experiment-noise-group">{group.name}</p>
          {group.rows.map(({ name, label, dots, baseline }) => {
            const ends = dots.map(({ at }) => at);
            const [low, high] = [Math.min(...ends), Math.max(...ends)];
            return (
              <div className="experiment-noise-row" key={label}>
                <p className="experiment-noise-name">{name}</p>
                <svg
                  className="experiment-strip"
                  width="100%"
                  height="28"
                  role="img"
                  aria-label={label}
                >
                  <line
                    className="experiment-zero"
                    x1={x(0)}
                    x2={x(0)}
                    y1="0"
                    y2="28"
                  />
                  {baseline && low < high && (
                    <>
                      <line
                        className="experiment-range"
                        x1={x(low)}
                        x2={x(high)}
                        y1="14"
                        y2="14"
                      />
                      {[low, high].map((end) => (
                        <line
                          className="experiment-range"
                          key={end}
                          x1={x(end)}
                          x2={x(end)}
                          y1="6"
                          y2="22"
                        />
                      ))}
                    </>
                  )}
                  {dots.map(({ at }) => (
                    <circle
                      className="experiment-point"
                      data-role={baseline ? "context" : "focal"}
                      key={at}
                      cx={x(at)}
                      cy="14"
                      r="5"
                    />
                  ))}
                  {dots.map(
                    ({ at, label, side, key }) =>
                      label !== undefined && (
                        <text
                          className="experiment-value"
                          data-key={key || undefined}
                          key={at}
                          x={x(at)}
                          dx={side === "left" ? -11 : 11}
                          y="19"
                          textAnchor={side === "left" ? "end" : "start"}
                        >
                          {label}
                        </text>
                      ),
                  )}
                </svg>
              </div>
            );
          })}
        </Fragment>
      ))}
      <div className="experiment-noise-row">
        <p className="experiment-noise-name experiment-noise-axis">{axis}</p>
        <svg
          className="experiment-strip"
          width="100%"
          height="24"
          aria-hidden="true"
        >
          {ticks.map((tick) => (
            <g key={tick}>
              <line
                className="experiment-zero"
                x1={x(tick)}
                x2={x(tick)}
                y1="0"
                y2="5"
              />
              <text
                className="experiment-tick"
                x={x(tick)}
                y="19"
                textAnchor="middle"
              >
                {signed(tick)}
              </text>
            </g>
          ))}
        </svg>
      </div>
    </div>
  );
}
