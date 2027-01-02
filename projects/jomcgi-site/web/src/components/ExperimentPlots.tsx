import { Fragment, type ReactNode, type SVGProps } from "react";
import { Mark } from "@homelab/design-system-react";
import { stairScale, trialHash, type StairStep } from "./staircase";
import "./experiment-plots.css";

// The figures of an experiment: its result, its contract, its trials, its
// sandboxes and its noise. Text is HTML. A mark is an SVG shape with a place in
// percent and a height in px, so the HTML of the server is the page at each
// width and no script measures a box. Astryx has no such plot, and the Figure
// of the house kit cannot stand in the body of a post (post-classes.test.tsx).

const classes = (...names: (string | undefined | false)[]) =>
  names.filter(Boolean).join(" ");

/** An arrow between two values, which a screen reader gets as "to". It has the
 * size and the colour of the text beside it, whose fonts have no such glyph. */
export const To = () => (
  <>
    <svg className="experiment-glyph" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M2.5 8h11M9 3.5 13.5 8 9 12.5" />
    </svg>
    <span className="experiment-sr"> to </span>
  </>
);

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

/** The height of the plot, and the lines of its scale in it. */
const STEPS = { height: 208, top: 12, bottom: 196 };
const axis = new Intl.NumberFormat("en-GB", {
  notation: "compact",
  maximumFractionDigits: 2,
});
const stepKeys = [
  ["kept", "kept"],
  ["dropped", "measured, not kept"],
  ["unmeasured", "not measured"],
  ["missing", "no record"],
] as const;

/** The mark of a trial: a dot for a kept one, a hollow dot for a value that was
 * not kept, and a cross for no measurement. A missing record has no mark. */
function StepMark({
  state,
  x,
  y,
}: {
  state: StairStep["state"];
  x: string;
  y: number;
}) {
  if (state === "missing") return null;
  if (state !== "unmeasured")
    return (
      <circle
        className="experiment-point"
        data-role={state === "kept" ? "focal" : "context"}
        cx={x}
        cy={y}
        r="5"
      />
    );
  return (
    <svg className="experiment-cross" x={x} y={y}>
      <path d="M-4-4 4 4M4-4-4 4" />
    </svg>
  );
}

/** The best value after each trial, as a path of steps. Each trial has a column
 * as high as the plot, which is a link to `#trial-N`. */
export function TrialSteps({
  baseline,
  steps,
  selected,
  format,
  label,
  nameOf,
  onSelect,
}: {
  /** The value before the first trial, when the run has one. */
  baseline: number | undefined;
  /** From `stairSteps`. */
  steps: readonly StairStep[];
  /** The number of the trial that the page shows. */
  selected?: number | undefined;
  /** A value as a reader sees it. */
  format: (value: number) => string;
  /** What a screen reader gets for the plot. */
  label: string;
  /** What it gets for the column of one trial. */
  nameOf: (step: StairStep) => string;
  /** A plain press on a column. Without it, the link goes to its fragment. */
  onSelect?: (number: number) => void;
}) {
  const values = [baseline, ...steps.map(({ value }) => value)].filter(
    (value) => value !== undefined,
  );
  if (!values.length) return null;
  const scale = stairScale(values);
  const slot = 100 / (steps.length + 1);
  const x = (number: number) => `${(slot * (number + 0.5)).toFixed(3)}%`;
  const y = (value: number) =>
    Math.round(
      (STEPS.top +
        ((scale.max - value) / (scale.max - scale.min)) *
          (STEPS.bottom - STEPS.top)) *
        10,
    ) / 10;

  // The best value holds until a trial is kept. To a trial with no record the
  // line is broken, and there it ends: nobody can tell what was kept. The next
  // kept trial starts a new line.
  const lines: ReactNode[] = [];
  const line = (key: string, ends: SVGProps<SVGLineElement>, broken = false) =>
    lines.push(
      <line
        className="experiment-step"
        data-broken={broken || undefined}
        key={key}
        {...ends}
      />,
    );
  let best = baseline;
  for (const { number, state, value, best: after } of steps) {
    if (best !== undefined)
      line(
        `to-${number}`,
        { x1: x(number - 1), x2: x(number), y1: y(best), y2: y(best) },
        state === "missing",
      );
    if (state === "kept" && best !== undefined)
      line(`at-${number}`, {
        ...{ x1: x(number), x2: x(number) },
        ...{ y1: y(best), y2: y(value!) },
      });
    best = after;
  }
  if (best !== undefined)
    line("end", {
      ...{ x1: x(steps.length), x2: "100%" },
      ...{ y1: y(best), y2: y(best) },
    });

  const lastKept = steps.findLast(({ state }) => state === "kept")?.value;
  /** A value beside the line, on the side where the line does not go. */
  const words = (value: number, end?: boolean) => (
    <text
      className="experiment-value"
      data-key
      x={end ? "100%" : x(0)}
      y={
        end
          ? y(value) > STEPS.height - 32
            ? y(value) - 9
            : y(value) + 20
          : y(value) + (baseline! >= (lastKept ?? 0) ? 20 : -9)
      }
      textAnchor={end ? "end" : "start"}
    >
      {format(value)}
    </text>
  );
  const keys = stepKeys.filter(([key]) =>
    steps.some(({ state }) => state === key),
  );
  // A long run has a number at each second column, or at each third one.
  const every = Math.ceil((steps.length + 1) / 16);
  return (
    <div className="experiment-steps">
      <p className="experiment-legend">
        {keys.map(([state, name]) => (
          <span key={state}>
            <svg
              className="experiment-step-key"
              width="16"
              height="16"
              aria-hidden="true"
            >
              {state === "missing" ? (
                <line
                  className="experiment-step"
                  data-broken=""
                  x1="0"
                  x2="16"
                  y1="8"
                  y2="8"
                />
              ) : (
                <StepMark state={state} x="8" y={8} />
              )}
            </svg>
            {name}
          </span>
        ))}
      </p>
      <svg
        className="experiment-strip experiment-steps-axis"
        height={STEPS.height}
        aria-hidden="true"
      >
        {scale.ticks.map((tick) => (
          <text
            className="experiment-tick"
            key={tick}
            x="100%"
            y={y(tick) + 5}
            textAnchor="end"
          >
            {axis.format(tick)}
          </text>
        ))}
      </svg>
      <div className="experiment-steps-plot">
        <ol className="experiment-steps-trials">
          <li>
            <span className="experiment-steps-base">base</span>
          </li>
          {steps.map((step) => (
            <li key={step.number}>
              <a
                href={`#${trialHash(step.number)}`}
                aria-label={nameOf(step)}
                aria-current={step.number === selected || undefined}
                onClick={(event) => {
                  if (
                    !onSelect ||
                    event.button !== 0 ||
                    event.metaKey ||
                    event.ctrlKey ||
                    event.shiftKey ||
                    event.altKey
                  )
                    return;
                  event.preventDefault();
                  onSelect(step.number);
                }}
              >
                {step.number % every ? "" : step.number}
              </a>
            </li>
          ))}
        </ol>
        <svg
          className="experiment-strip"
          width="100%"
          height={STEPS.height}
          role="img"
          aria-label={label}
        >
          {scale.ticks.map((tick) => (
            <line
              className="experiment-grid"
              data-axis={tick === scale.min || undefined}
              key={tick}
              x1="0"
              x2="100%"
              y1={y(tick)}
              y2={y(tick)}
            />
          ))}
          {lines}
          {baseline !== undefined && (
            <circle
              className="experiment-point"
              data-role="focal"
              cx={x(0)}
              cy={y(baseline)}
              r="5"
            />
          )}
          {steps.map(({ number, state, value }) => (
            <StepMark
              key={number}
              state={state}
              x={x(number)}
              y={value === undefined ? STEPS.bottom : y(value)}
            />
          ))}
          {baseline !== undefined && words(baseline)}
          {best !== undefined && best !== baseline && words(best, true)}
        </svg>
      </div>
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
