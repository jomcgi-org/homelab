import type { ReactNode } from "react";
import "./perf-loop-figures.css";

// The drawings of an optimisation loop: its architecture, its result and the
// noise of two benchmarks. RatchetChart.tsx has the path of the ratchet. Each drawing is an SVG with a fixed
// viewBox, in a wide and a narrow layout. A container query of the figure
// shows one of the two, so the server HTML is the page at each width, no
// script measures a box and a label keeps its size on a phone. Astryx has no
// such drawing, and the Figure of the house kit cannot stand in the body of a
// post (post-classes.test.tsx).

const classes = (...names: (string | undefined | false)[]) =>
  names.filter(Boolean).join(" ");

/** A coordinate with at most one decimal. */
export const n = (value: number) => String(Math.round(value * 10) / 10);

/** A count with a comma for each thousand. */
export const count = (value: number) =>
  Math.round(value).toLocaleString("en-US");

/** A change in percent with its sign, such as "−7.2%". */
export const signed = (value: number, digits = 1) =>
  (value > 0 ? "+" : value < 0 ? "−" : "") +
  Math.abs(value).toFixed(digits) +
  "%";

type Side = "up" | "down" | "left" | "right";

/** The head of an arrow, with its tip at a point. */
export function Head({
  x,
  y,
  to,
  role,
  big,
}: {
  x: number;
  y: number;
  to: Side;
  role?: "focal";
  /** The head of the one heavy arrow of a drawing. */
  big?: boolean;
}) {
  const [l, w] = big ? [14, 7] : [9, 4.5];
  const points = {
    right: [x - l, y - w, x, y, x - l, y + w],
    left: [x + l, y - w, x, y, x + l, y + w],
    down: [x - w, y - l, x, y, x + w, y - l],
    up: [x - w, y + l, x, y, x + w, y + l],
  }[to];
  return (
    <polygon
      className="opt-head"
      data-role={role}
      points={points.map(n).join(" ")}
    />
  );
}

/** A cross with its centre at a point: a patch that the loop dropped. */
export function Cross({ x, y, r = 4.5 }: { x: number; y: number; r?: number }) {
  return (
    <path
      className="opt-cross"
      d={`M${n(x - r)} ${n(y - r)}l${n(2 * r)} ${n(2 * r)}M${n(x + r)} ${n(y - r)}l${n(-2 * r)} ${n(2 * r)}`}
    />
  );
}

/** One line of text in a drawing. */
export function T({
  x,
  y,
  at = "start",
  kind,
  halo,
  children,
}: {
  x: number;
  y: number;
  at?: "start" | "middle" | "end";
  kind?: "strong" | "muted" | "tick" | "on" | "note" | "value" | "total";
  /** A label on a line gets an edge in the colour of the ground. */
  halo?: boolean;
  children: ReactNode;
}) {
  return (
    <text
      className="opt-t"
      data-kind={kind}
      data-halo={halo || undefined}
      x={n(x)}
      y={n(y)}
      textAnchor={at}
    >
      {children}
    </text>
  );
}

/** A name of code in a line of text of a drawing. */
export const Code = ({ children }: { children: string }) => (
  <tspan className="opt-code">{children}</tspan>
);
const C = Code;

/** A figure with its claim above and its source line below. */
export function OptFigure({
  claim,
  action,
  source,
  className,
  children,
}: {
  /** The finding with its key numbers, or the question of a diagram. */
  claim: ReactNode;
  /** The link to what the figure shows, beside its claim. */
  action?: { name: string; href: string };
  /** The source, the metric, the units and the dates. */
  source: ReactNode;
  className?: string;
  children: ReactNode;
}) {
  return (
    <figure className={classes("opt-figure", className)}>
      <figcaption className="opt-claim">{claim}</figcaption>
      {action && (
        <a className="opt-action" href={action.href}>
          {action.name}
        </a>
      )}
      {children}
      <p className="opt-source">{source}</p>
    </figure>
  );
}

// ---------------------------------------------------------------------------
// The loop.

type Box = { x: number; y: number; w: number; h: number };

/** A part of the loop: a box with one or two short lines, in its centre. */
function Node({
  box,
  name,
  says,
}: {
  box: Box;
  name: ReactNode;
  says?: ReactNode;
}) {
  const [cx, cy] = [box.x + box.w / 2, box.y + box.h / 2];
  return (
    <>
      <rect
        className="opt-box"
        x={n(box.x)}
        y={n(box.y)}
        width={n(box.w)}
        height={n(box.h)}
        rx="3"
      />
      <T x={cx} y={says ? cy - 4 : cy + 6} at="middle" kind="strong">
        {name}
      </T>
      {says && (
        <T x={cx} y={cy + 17} at="middle">
          {says}
        </T>
      )}
    </>
  );
}

const LOOP_LABEL =
  "The loop. Two untrusted explorers, e1 and e2, hold no credentials and edit " +
  "only the files of editable_paths. They share dead ends over ate-mesh. A " +
  "patch bundle crosses the trust boundary to the offline evaluator, whose " +
  "tests, TLA+ specs and evaluator code are locked. Gate 1 checks correctness " +
  "with unit tests, conformance and TLA+ specs; a failure is discarded. Gate " +
  "2 benchmarks with Cachegrind and paired A/B runs under wall-time and " +
  "allocation guards; no gain or a guard hit does not advance best_sha, " +
  "though measured non-winners can still enter the Pareto archive. A confirmed " +
  "gain moves the ratchet, a Pareto archive with best_sha. The controller " +
  "hands explorers the next staged base (best_sha or an archive parent), the " +
  "hotspot profile and the read-only trial history; author-apply rebases stale " +
  "patches during grading. The kept patches stack into 1 PR, which goes " +
  "through PR review and the merge queue.";

const GATES = [
  ["Gate 1", "tests & TLA+", "discard"],
  ["Gate 2", "Cachegrind + guards", "no advance"],
] as const;

function LoopWide() {
  const e1 = { x: 24, y: 64, w: 128, h: 40 };
  const e2 = { x: 24, y: 144, w: 128, h: 40 };
  const g1 = { x: 304, y: 92, w: 168, h: 64 };
  const g2 = { x: 524, y: 92, w: 196, h: 64 };
  const ratchet = { x: 772, y: 92, w: 136, h: 64 };
  const pr = { x: 960, y: 92, w: 120, h: 64 };
  const [mid, wall, bus, back, join] = [124, 232, 8, 32, 184];
  const up = ratchet.x + ratchet.w / 2;
  return (
    <svg
      className="opt-art"
      data-from="69"
      viewBox="0 0 1104 246"
      role="img"
      aria-label={LOOP_LABEL}
    >
      {/* The one boundary of the drawing. */}
      <path className="opt-wall" d={`M${wall} 8V214`} />
      <T x={wall} y={236} at="middle" kind="muted">
        trust boundary
      </T>

      {/* The way back: the next base and the profile for each explorer. */}
      <path
        className="opt-flow"
        d={`M${up} ${ratchet.y}V${back}H${bus}V${e2.y + 20}H${e2.x - 8}M${bus} ${e1.y + 20}H${e1.x - 8}`}
      />
      <Head x={e1.x} y={e1.y + 20} to="right" />
      <Head x={e2.x} y={e2.y + 20} to="right" />
      <T x={(wall + up) / 2} y={back - 10} at="middle">
        next base + profile
      </T>

      {/* The path of a patch that wins. */}
      <path
        className="opt-flow"
        data-role="focal"
        d={`M${e1.x + e1.w} ${e1.y + 20}H${join}V${e2.y + 20}H${e2.x + e2.w}M${join} ${mid}H${g1.x - 8}M${g1.x + g1.w} ${mid}H${g2.x - 8}M${g2.x + g2.w} ${mid}H${ratchet.x - 8}M${ratchet.x + ratchet.w} ${mid}H${pr.x - 8}`}
      />
      <Head x={g1.x} y={mid} to="right" role="focal" />
      <Head x={g2.x} y={mid} to="right" role="focal" />
      <Head x={ratchet.x} y={mid} to="right" role="focal" />
      <Head x={pr.x} y={mid} to="right" role="focal" />
      <T x={wall + 12} y={mid - 10}>
        patch
      </T>

      {/* The soft link of the two explorers. */}
      <path
        className="opt-flow"
        data-role="soft"
        d={`M48 ${e1.y + e1.h}V${e2.y}`}
      />
      <T x={60} y={mid + 5}>
        <C>ate-mesh</C>
      </T>
      <T x={e1.x} y={210} kind="strong">
        Explorers
      </T>
      <T x={e1.x} y={230} kind="muted">
        editable files only
      </T>

      <Node box={e1} name={<C>e1</C>} />
      <Node box={e2} name={<C>e2</C>} />
      <Node box={g1} name={GATES[0][0]} says={GATES[0][1]} />
      <Node box={g2} name={GATES[1][0]} says={GATES[1][1]} />
      <Node box={ratchet} name="Ratchet" says={<C>best_sha</C>} />
      <Node box={pr} name="1 PR" />

      {/* What a gate stops. */}
      {[g1, g2].map((gate, i) => {
        const x = gate.x + gate.w / 2;
        const foot = gate.y + gate.h;
        return (
          <g key={i}>
            <path
              className="opt-flow"
              data-role="drop"
              d={`M${x} ${foot}V${foot + 26}`}
            />
            <Cross x={x} y={foot + 34} />
            <T x={x + 14} y={foot + 39} kind="muted">
              {GATES[i]![2]}
            </T>
          </g>
        );
      })}
    </svg>
  );
}

function LoopNarrow() {
  const e1 = { x: 24, y: 46, w: 72, h: 40 };
  const e2 = { x: 184, y: 46, w: 72, h: 40 };
  const g1 = { x: 40, y: 186, w: 200, h: 60 };
  const g2 = { x: 40, y: 278, w: 200, h: 60 };
  const ratchet = { x: 40, y: 370, w: 200, h: 60 };
  const pr = { x: 40, y: 462, w: 200, h: 44 };
  const [bus, back, wall, join, chain] = [8, 32, 128, 106, 140];
  const into1 = e1.x + e1.w / 2;
  const into2 = e2.x + e2.w / 2;
  return (
    <svg
      className="opt-art"
      data-until="69"
      viewBox="0 0 340 514"
      role="img"
      aria-label={LOOP_LABEL}
    >
      <path className="opt-wall" d={`M0 ${wall}H340`} />
      <T x={340} y={wall - 10} at="end" kind="muted">
        trust boundary
      </T>

      <T x={e1.x} y={18} kind="strong">
        Explorers
      </T>
      <T x={340} y={18} at="end" kind="muted">
        editable files only
      </T>

      <path
        className="opt-flow"
        d={`M${ratchet.x} ${ratchet.y + 30}H${bus}V${back}H${into2}V${e2.y - 8}M${into1} ${back}V${e1.y - 8}`}
      />
      <Head x={into1} y={e1.y} to="down" />
      <Head x={into2} y={e2.y} to="down" />
      <T x={bus + 10} y={wall + 24}>
        next base
      </T>
      <T x={bus + 10} y={wall + 43}>
        + profile
      </T>

      <path
        className="opt-flow"
        data-role="focal"
        d={`M${e1.x + e1.w / 2} ${e1.y + e1.h}V${join}H${e2.x + e2.w / 2}V${e2.y + e2.h}M${chain} ${join}V${g1.y - 8}M${chain} ${g1.y + g1.h}V${g2.y - 8}M${chain} ${g2.y + g2.h}V${ratchet.y - 8}M${chain} ${ratchet.y + ratchet.h}V${pr.y - 8}`}
      />
      <Head x={chain} y={g1.y} to="down" role="focal" />
      <Head x={chain} y={g2.y} to="down" role="focal" />
      <Head x={chain} y={ratchet.y} to="down" role="focal" />
      <Head x={chain} y={pr.y} to="down" role="focal" />
      <T x={chain + 12} y={wall + 30}>
        patch
      </T>

      <path
        className="opt-flow"
        data-role="soft"
        d={`M${e1.x + e1.w} ${e1.y + 20}H${e2.x}`}
      />
      <T x={chain} y={e1.y + 12} at="middle">
        <C>ate-mesh</C>
      </T>

      <Node box={e1} name={<C>e1</C>} />
      <Node box={e2} name={<C>e2</C>} />
      <Node box={g1} name={GATES[0][0]} says={GATES[0][1]} />
      <Node box={g2} name={GATES[1][0]} says={GATES[1][1]} />
      <Node box={ratchet} name="Ratchet" says={<C>best_sha</C>} />
      <Node box={pr} name="1 PR" />

      {[g1, g2].map((gate, i) => {
        const y = gate.y + gate.h / 2;
        const x = gate.x + gate.w;
        return (
          <g key={i}>
            <path
              className="opt-flow"
              data-role="drop"
              d={`M${x} ${y}H${x + 42}`}
            />
            <Cross x={x + 51} y={y} />
            <T x={x + 51} y={y + 26} at="middle" kind="muted">
              {GATES[i]![2]}
            </T>
          </g>
        );
      })}
    </svg>
  );
}

/** The loop as a drawing: explorers, the boundary, two gates and the ratchet. */
export function LoopDiagram() {
  return (
    <>
      <LoopWide />
      <LoopNarrow />
    </>
  );
}

// ---------------------------------------------------------------------------
// The metrics of the result.

export type Metric = {
  name: string;
  before: string;
  /** The value after, with its unit. */
  after: string;
  delta: string;
};

/** The metrics after the run: before, after and the change. The changes stand in
 * one column on a phone and in one row on a wide page, so a reader compares
 * them at once. */
export function MetricStrip({
  metrics,
  note,
}: {
  metrics: Metric[];
  note?: ReactNode;
}) {
  return (
    <div className="opt-metrics">
      {metrics.map(({ name, before, after, delta }) => (
        <p className="opt-metric" key={name}>
          <span className="opt-metric-name">{name}</span>{" "}
          <span className="opt-metric-values">
            {before}
            {/* The arrow is a drawing: not each font of the house has one. */}
            <svg className="opt-to" viewBox="0 0 16 16" aria-hidden="true">
              <path d="M2.5 8h11M9 3.5 13.5 8 9 12.5" />
            </svg>
            <span className="opt-sr"> to </span>
            {after}
          </span>{" "}
          <strong className="opt-metric-delta">{delta}</strong>
        </p>
      ))}
      {note !== undefined && <p className="opt-note">{note}</p>}
    </div>
  );
}

// ---------------------------------------------------------------------------
// Signal against noise.

export type NoiseRow = {
  name: ReactNode;
  /** The change in percent. */
  at: number;
  /** The words beside the mark, when they are not the change itself. */
  says?: string;
};

type NoiseProps = {
  /** The ends of the scale, in percent. */
  domain: [number, number];
  ticks: number[];
  noisy: {
    name: string;
    /** The runs of the baseline against their median. */
    baseline: { name: string; runs: number[] };
    /** One patch, from its first run to the median of its paired runs. */
    flip: { name: string; from: number; to: number };
  };
  exact: { name: string; rows: NoiseRow[] };
  label: string;
};

const pp = (value: number) => value.toFixed(1) + " pp";

function NoiseArt({
  domain,
  ticks,
  noisy,
  exact,
  label,
  wide,
}: NoiseProps & { wide: boolean }) {
  // The wide drawing has a name beside each row, and the narrow one above it.
  const [left, right] = wide ? [214, 690] : [6, 334];
  const x = (value: number) =>
    left + ((right - left) * (value - domain[0])) / (domain[1] - domain[0]);
  const at = wide
    ? { band: 50, base: 70, flip: 120, end: 142, head: 182, row: 178 }
    : { band: 50, base: 68, flip: 122, end: 156, head: 192, row: 188 };
  // On the narrow drawing a change left of zero has its name above its mark.
  const above = (change: number) => !wide && change < -1;
  let cursor = at.row;
  const rows = exact.rows.map((row) => (cursor += above(row.at) ? 48 : 32));
  const axis = cursor + 24;
  const name = (y: number, children: ReactNode, over = !wide) => (
    <T x={0} y={over ? y - 18 : y + 5}>
      {children}
    </T>
  );
  const [low, high] = [
    Math.min(...noisy.baseline.runs),
    Math.max(...noisy.baseline.runs),
  ];
  const { from, to } = noisy.flip;
  return (
    <svg
      className="opt-art"
      data-from={wide ? "44" : undefined}
      data-until={wide ? undefined : "44"}
      viewBox={`0 0 ${wide ? 704 : 340} ${axis + 32}`}
      role="img"
      aria-label={label}
    >
      {/* The scale: one zero line through both benchmarks. */}
      <path className="opt-axis" d={`M${left} ${axis}H${right}`} />
      {ticks.map((tick) => (
        <g key={tick}>
          <path
            className={tick ? "opt-axis" : "opt-zero"}
            d={`M${n(x(tick))} ${tick ? axis : at.band}V${tick ? axis + 5 : axis}`}
          />
          <T x={x(tick)} y={axis + 21} at="middle" kind="tick">
            {tick ? signed(tick, 0) : "0"}
          </T>
        </g>
      ))}

      {/* The noisy benchmark. Its baseline alone spreads over the band. */}
      <T x={0} y={18} kind="strong">
        {noisy.name}
      </T>
      <rect
        className="opt-band"
        x={n(x(low))}
        y={at.band}
        width={n(x(high) - x(low))}
        height={at.end - at.band}
      />
      <T x={(x(low) + x(high)) / 2} y={at.band - 8} at="middle" kind="note">
        baseline jitter · {pp(high - low)}
      </T>
      {wide && name(at.base, noisy.baseline.name)}
      {noisy.baseline.runs.map((run) => (
        <circle
          key={run}
          className="opt-dot"
          data-role="hollow"
          cx={n(x(run))}
          cy={at.base}
          r="5"
        />
      ))}

      {/* The one arrow: a patch flips from a gain to a loss. */}
      {name(wide ? at.flip : at.flip + 2, noisy.flip.name)}
      <path
        className="opt-flow"
        data-role="bold"
        d={`M${n(x(from))} ${at.flip}H${n(x(to) - 10)}`}
      />
      <Head x={x(to)} y={at.flip} to="right" role="focal" big />
      <circle
        className="opt-dot"
        data-role="focal"
        cx={n(x(from))}
        cy={at.flip}
        r="6"
      />
      <T x={(x(from) + x(to)) / 2} y={at.flip - 16} at="middle" kind="value">
        {pp(to - from)} <tspan className="opt-plain">flip</tspan>
      </T>
      <T
        x={wide ? x(from) - 12 : 0}
        y={wide ? at.flip + 5 : at.flip + 26}
        at={wide ? "end" : "start"}
        kind="value"
      >
        {signed(from)}
      </T>
      <T
        x={wide ? x(to) + 10 : x(to)}
        y={wide ? at.flip + 5 : at.flip + 26}
        at={wide ? "start" : "end"}
        kind="value"
      >
        {signed(to)}
      </T>

      {/* The exact benchmark: each run of the baseline is the same point. */}
      <T x={0} y={at.head} kind="strong">
        {exact.name}
      </T>
      {exact.rows.map(({ name: words, at: change, says }, i) => {
        const y = rows[i]!;
        const far = Math.abs(x(change) - x(0)) > 12;
        // A label stands on the side of its change.
        const before = change < -1;
        return (
          <g key={i}>
            {name(y, words, above(change))}
            {far && (
              <path
                className="opt-stem"
                d={`M${n(x(0))} ${y}H${n(x(change))}`}
              />
            )}
            <circle
              className="opt-dot"
              data-role="ink"
              cx={n(x(change))}
              cy={y}
              r="5.5"
            />
            <T
              x={before ? x(change) - 11 : x(change) + 11}
              y={y + 5}
              at={before ? "end" : "start"}
              kind={far || says ? "value" : undefined}
            >
              {says ?? signed(change, Math.abs(change) < 1 ? 2 : 1)}
            </T>
          </g>
        );
      })}
    </svg>
  );
}

/** Two benchmarks on one scale of change: one whose baseline spreads, and one
 * that repeats. The zero line runs through both. */
export function NoiseChart(props: NoiseProps) {
  return (
    <>
      <NoiseArt {...props} wide />
      <NoiseArt {...props} wide={false} />
    </>
  );
}
