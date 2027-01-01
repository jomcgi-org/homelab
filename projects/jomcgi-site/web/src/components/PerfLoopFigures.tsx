import type { ReactNode } from "react";
import "./perf-loop-figures.css";

// The drawings of an optimisation loop: its architecture, the path of its
// ratchet and the noise of two benchmarks. Each drawing is an SVG with a fixed
// viewBox, in a wide and a narrow layout. A container query of the figure
// shows one of the two, so the server HTML is the page at each width, no
// script measures a box and a label keeps its size on a phone. Astryx has no
// such drawing, and the Figure of the house kit cannot stand in the body of a
// post (post-classes.test.tsx).

const classes = (...names: (string | undefined | false)[]) =>
  names.filter(Boolean).join(" ");

/** A coordinate with at most one decimal. */
const n = (value: number) => String(Math.round(value * 10) / 10);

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
function Head({
  x,
  y,
  to,
  role,
}: {
  x: number;
  y: number;
  to: Side;
  role?: "focal" | "soft";
}) {
  const [l, w] = [9, 4.5];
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
function Cross({ x, y, r = 4.5 }: { x: number; y: number; r?: number }) {
  return (
    <path
      className="opt-cross"
      d={`M${n(x - r)} ${n(y - r)}l${n(2 * r)} ${n(2 * r)}M${n(x + r)} ${n(y - r)}l${n(-2 * r)} ${n(2 * r)}`}
    />
  );
}

/** One line of text in a drawing. */
function T({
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
  kind?: "strong" | "muted" | "tick" | "note" | "value" | "total";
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
  source,
  className,
  children,
}: {
  /** The finding with its key numbers, or the question of a diagram. */
  claim: ReactNode;
  /** The source, the metric, the units and the dates. */
  source: ReactNode;
  className?: string;
  children: ReactNode;
}) {
  return (
    <figure className={classes("opt-figure", className)}>
      <figcaption className="opt-claim">{claim}</figcaption>
      {children}
      <p className="opt-source">{source}</p>
    </figure>
  );
}

// ---------------------------------------------------------------------------
// The loop.

type Box = { x: number; y: number; w: number; h: number };

/** A part of the loop: a box with its lines of text. */
function Node({ box, children }: { box: Box; children: ReactNode }) {
  return (
    <>
      <rect
        className="opt-box"
        x={n(box.x)}
        y={n(box.y)}
        width={n(box.w)}
        height={n(box.h)}
        rx="2"
      />
      {children}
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

function LoopWide() {
  const e1 = { x: 24, y: 140, w: 150, h: 56 };
  const e2 = { x: 24, y: 264, w: 150, h: 56 };
  const g1 = { x: 308, y: 176, w: 180, h: 108 };
  const g2 = { x: 538, y: 176, w: 184, h: 108 };
  const ratchet = { x: 776, y: 176, w: 150, h: 108 };
  const pr = { x: 982, y: 176, w: 118, h: 108 };
  const [mid, wall, bus, back, join] = [230, 246, 10, 92, 198];
  const up = ratchet.x + ratchet.w / 2;
  return (
    <svg
      className="opt-art"
      data-from="69"
      viewBox="0 0 1104 440"
      role="img"
      aria-label={LOOP_LABEL}
    >
      {/* The one boundary of the drawing. */}
      <rect
        className="opt-wall-tint"
        x={wall - 7}
        y="64"
        width="14"
        height="328"
      />
      <path className="opt-wall" d={`M${wall} 64V392`} />
      <T x={wall} y={414} at="middle" kind="strong">
        trust boundary
      </T>
      <T x={wall} y={433} at="middle" kind="muted">
        patch bundle in · score &amp; profile out
      </T>

      <T x={24} y={26} kind="strong">
        Untrusted explorers
      </T>
      <T x={24} y={46} kind="muted">
        zero credentials · <C>editable_paths</C> only
      </T>
      <T x={g1.x} y={26} kind="strong">
        Offline evaluator and controller
      </T>
      <T x={g1.x} y={46} kind="muted">
        tests, TLA+ specs &amp; evaluator locked
      </T>

      {/* The way back: the new base and what the explorers may read. */}
      <path
        className="opt-flow"
        d={`M${up} ${ratchet.y}V${back}H${bus}V${e2.y + 28}H${e2.x - 2}M${bus} ${e1.y + 28}H${e1.x - 2}`}
      />
      <Head x={e1.x} y={e1.y + 28} to="right" />
      <Head x={e2.x} y={e2.y + 28} to="right" />
      <T x={g1.x} y={back - 10} halo>
        next base + hotspot profile · read-only trial history
      </T>

      {/* The path of a patch that wins. */}
      <path
        className="opt-flow"
        data-role="focal"
        d={`M${e1.x + e1.w} ${e1.y + 28}H${join}V${e2.y + 28}H${e2.x + e2.w}M${join} ${mid}H${g1.x - 8}M${g1.x + g1.w} ${mid}H${g2.x - 8}M${g2.x + g2.w} ${mid}H${ratchet.x - 8}M${ratchet.x + ratchet.w} ${mid}H${pr.x - 8}`}
      />
      <Head x={g1.x} y={mid} to="right" role="focal" />
      <Head x={g2.x} y={mid} to="right" role="focal" />
      <Head x={ratchet.x} y={mid} to="right" role="focal" />
      <Head x={pr.x} y={mid} to="right" role="focal" />
      <T x={(join + g1.x) / 2} y={mid - 10} at="middle" halo>
        patch bundle
      </T>
      <T x={(g1.x + g1.w + g2.x) / 2 - 2} y={mid - 10} at="middle">
        pass
      </T>
      <T x={(g2.x + g2.w + ratchet.x) / 2 - 2} y={mid - 10} at="middle">
        gain
      </T>
      <T x={(ratchet.x + ratchet.w + pr.x) / 2 - 2} y={mid - 10} at="middle">
        stack
      </T>

      {/* The soft link of the two explorers. */}
      <path
        className="opt-flow"
        data-role="soft"
        d={`M60 ${e1.y + e1.h + 9}V${e2.y - 9}`}
      />
      <Head x={60} y={e1.y + e1.h + 1} to="up" role="soft" />
      <Head x={60} y={e2.y - 1} to="down" role="soft" />
      <T x={74} y={227}>
        <C>ate-mesh</C>
      </T>
      <T x={74} y={245} kind="muted">
        share dead ends
      </T>

      <Node box={e1}>
        <T x={e1.x + 14} y={e1.y + 34} kind="strong">
          Explorer <C>e1</C>
        </T>
      </Node>
      <Node box={e2}>
        <T x={e2.x + 14} y={e2.y + 34} kind="strong">
          Explorer <C>e2</C>
        </T>
      </Node>
      <Node box={g1}>
        <T x={g1.x + 14} y={g1.y + 26} kind="muted">
          Gate 1
        </T>
        <T x={g1.x + 14} y={g1.y + 48} kind="strong">
          Correctness
        </T>
        <T x={g1.x + 14} y={g1.y + 72}>
          unit, conformance,
        </T>
        <T x={g1.x + 14} y={g1.y + 90}>
          TLA+ specs
        </T>
      </Node>
      <Node box={g2}>
        <T x={g2.x + 14} y={g2.y + 26} kind="muted">
          Gate 2
        </T>
        <T x={g2.x + 14} y={g2.y + 48} kind="strong">
          Benchmark
        </T>
        <T x={g2.x + 14} y={g2.y + 72}>
          Cachegrind, paired A/B
        </T>
        <T x={g2.x + 14} y={g2.y + 90}>
          wall-time + alloc guards
        </T>
      </Node>
      <Node box={ratchet}>
        <T x={ratchet.x + 14} y={ratchet.y + 26} kind="muted">
          Controller
        </T>
        <T x={ratchet.x + 14} y={ratchet.y + 48} kind="strong">
          Ratchet
        </T>
        <T x={ratchet.x + 14} y={ratchet.y + 72}>
          Pareto archive
        </T>
        <T x={ratchet.x + 14} y={ratchet.y + 90}>
          <C>best_sha</C>
        </T>
      </Node>
      <Node box={pr}>
        <T x={pr.x + 14} y={pr.y + 40} kind="strong">
          1 stacked PR
        </T>
        <T x={pr.x + 14} y={pr.y + 64}>
          PR review,
        </T>
        <T x={pr.x + 14} y={pr.y + 82}>
          merge queue
        </T>
      </Node>

      {/* What a gate stops from advancing. */}
      {(
        [
          [g1, "fail", "discard"],
          [g2, "no gain or guard hit", "no advance"],
        ] as const
      ).map(([gate, why, outcome]) => {
        const x = gate.x + gate.w / 2;
        const foot = gate.y + gate.h;
        return (
          <g key={why}>
            <path
              className="opt-flow"
              data-role="drop"
              d={`M${x} ${foot}V${foot + 44}`}
            />
            <Cross x={x} y={foot + 52} />
            <T x={x + 12} y={foot + 27}>
              {why}
            </T>
            <T x={x} y={foot + 78} at="middle" kind="muted">
              {outcome}
            </T>
          </g>
        );
      })}
    </svg>
  );
}

function LoopNarrow() {
  const e1 = { x: 32, y: 90, w: 92, h: 44 };
  const e2 = { x: 244, y: 90, w: 92, h: 44 };
  const g1 = { x: 32, y: 282, w: 208, h: 62 };
  const g2 = { x: 32, y: 380, w: 208, h: 84 };
  const ratchet = { x: 32, y: 500, w: 208, h: 62 };
  const pr = { x: 32, y: 598, w: 208, h: 62 };
  const [bus, back, wall, down, chain] = [8, 74, 196, 78, 132];
  const to2 = e2.x + e2.w / 2;
  return (
    <svg
      className="opt-art"
      data-until="69"
      viewBox="0 0 340 664"
      role="img"
      aria-label={LOOP_LABEL}
    >
      <rect
        className="opt-wall-tint"
        x="0"
        y={wall - 7}
        width="340"
        height="14"
      />
      <path className="opt-wall" d={`M0 ${wall}H340`} />
      <T x={340} y={wall - 12} at="end" kind="strong">
        trust boundary
      </T>
      <T x={340} y={wall + 23} at="end" kind="muted">
        patch bundle in · score &amp; profile out
      </T>

      <T x={0} y={18} kind="strong">
        Untrusted explorers
      </T>
      <T x={0} y={38} kind="muted">
        zero credentials · <C>editable_paths</C> only
      </T>
      <T x={92} y={246} kind="strong">
        Offline evaluator and controller
      </T>
      <T x={92} y={266} kind="muted">
        tests, TLA+ specs &amp; evaluator locked
      </T>

      <path
        className="opt-flow"
        d={`M${ratchet.x} ${ratchet.y + 31}H${bus}V${back}H${to2}V${e2.y - 2}M${down} ${back}V${e1.y - 2}`}
      />
      <Head x={down} y={e1.y} to="down" />
      <Head x={to2} y={e2.y} to="down" />
      <T x={24} y={back - 10}>
        next base + hotspot profile
      </T>

      <path
        className="opt-flow"
        data-role="focal"
        d={`M${to2} ${e2.y + e2.h}V158H${down}M${down} ${e1.y + e1.h}V${g1.y - 8}M${chain} ${g1.y + g1.h}V${g2.y - 8}M${chain} ${g2.y + g2.h}V${ratchet.y - 8}M${chain} ${ratchet.y + ratchet.h}V${pr.y - 8}`}
      />
      <Head x={down} y={g1.y} to="down" role="focal" />
      <Head x={chain} y={g2.y} to="down" role="focal" />
      <Head x={chain} y={ratchet.y} to="down" role="focal" />
      <Head x={chain} y={pr.y} to="down" role="focal" />
      <T x={down + 10} y={181}>
        patch bundle
      </T>
      <T x={chain + 10} y={g1.y + g1.h + 22}>
        pass
      </T>
      <T x={chain + 10} y={g2.y + g2.h + 22}>
        gain
      </T>
      <T x={chain + 10} y={ratchet.y + ratchet.h + 22}>
        stack
      </T>

      <path
        className="opt-flow"
        data-role="soft"
        d={`M${e1.x + e1.w + 9} 112H${e2.x - 9}`}
      />
      <Head x={e1.x + e1.w + 1} y={112} to="left" role="soft" />
      <Head x={e2.x - 1} y={112} to="right" role="soft" />
      <T x={184} y={104} at="middle">
        <C>ate-mesh</C>
      </T>
      <T x={184} y={130} at="middle" kind="muted">
        share dead ends
      </T>

      <Node box={e1}>
        <T x={e1.x + e1.w / 2} y={e1.y + 27} at="middle">
          explorer <C>e1</C>
        </T>
      </Node>
      <Node box={e2}>
        <T x={e2.x + e2.w / 2} y={e2.y + 27} at="middle">
          explorer <C>e2</C>
        </T>
      </Node>
      <Node box={g1}>
        <T x={g1.x + 14} y={g1.y + 26} kind="strong">
          Gate 1 · Correctness
        </T>
        <T x={g1.x + 14} y={g1.y + 48}>
          unit, conformance, TLA+
        </T>
      </Node>
      <Node box={g2}>
        <T x={g2.x + 14} y={g2.y + 26} kind="strong">
          Gate 2 · Benchmark
        </T>
        <T x={g2.x + 14} y={g2.y + 48}>
          Cachegrind, paired A/B
        </T>
        <T x={g2.x + 14} y={g2.y + 68}>
          wall-time + alloc guards
        </T>
      </Node>
      <Node box={ratchet}>
        <T x={ratchet.x + 14} y={ratchet.y + 26} kind="strong">
          Ratchet
        </T>
        <T x={ratchet.x + 14} y={ratchet.y + 48}>
          Pareto archive · <C>best_sha</C>
        </T>
      </Node>
      <Node box={pr}>
        <T x={pr.x + 14} y={pr.y + 26} kind="strong">
          1 stacked PR
        </T>
        <T x={pr.x + 14} y={pr.y + 48}>
          PR review + merge queue
        </T>
      </Node>

      {(
        [
          [g1, ["fail"], "discard"],
          [g2, ["no gain or", "guard hit"], "no advance"],
        ] as const
      ).map(([gate, why, outcome]) => {
        const y = gate.y + gate.h / 2;
        const x = gate.x + gate.w;
        return (
          <g key={why[0]}>
            <path
              className="opt-flow"
              data-role="drop"
              d={`M${x} ${y}H${x + 52}`}
            />
            <Cross x={x + 61} y={y} />
            {why.map((line, i) => (
              <T key={line} x={x + 8} y={y - 9 - 17 * (why.length - 1 - i)}>
                {line}
              </T>
            ))}
            <T x={x + 61} y={y + 24} at="middle" kind="muted">
              {outcome}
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
// The path of the ratchet.

export type RatchetTrial = {
  explorer: string;
  /** The value of the metric, when Gate 2 measured the patch. */
  value?: number;
  /** What a kept patch did, in one to four words, on the wide drawing. */
  label?: ReactNode;
  /** The same in a line of the key of the narrow drawing. */
  detail: ReactNode;
  /** Why the loop dropped the patch, in one or two short lines. A patch
   * without it moved the ratchet. */
  stop?: string[];
  /** For a dropped patch with a value: the note beside its mark. */
  callout?: [string, string];
};

type Scale = {
  x: (slot: number) => number;
  y: (value: number) => number;
};

/** The steps of the ratchet: the best value holds until a patch is kept. */
function steps(
  baseline: number,
  trials: RatchetTrial[],
  { x, y }: Scale,
  end: number,
) {
  let d = `M${n(x(0))} ${n(y(baseline))}`;
  trials.forEach(({ value, stop }, i) => {
    if (value !== undefined && !stop) d += `H${n(x(i + 1))}V${n(y(value))}`;
  });
  return d + `H${n(end)}`;
}

const kept = ({ value, stop }: RatchetTrial) => value !== undefined && !stop;

/** The mark of a patch that was measured and dropped: hollow, with a cross. */
function Dropped({ x, y, r = 6 }: { x: number; y: number; r?: number }) {
  return (
    <>
      <circle
        className="opt-dot"
        data-role="hollow"
        cx={n(x)}
        cy={n(y)}
        r={r}
      />
      <Cross x={x} y={y} r={r * 0.42} />
    </>
  );
}

type RatchetProps = {
  /** The name of the metric, which is on a scale from zero. */
  metric: string;
  /** The top of the scale. */
  max: number;
  ticks: number[];
  baseline: number;
  trials: RatchetTrial[];
  /** The whole change, such as "−57.4%". */
  total: string;
  label: string;
};

function RatchetWide({
  metric,
  max,
  ticks,
  baseline,
  trials,
  total,
  label,
}: RatchetProps) {
  const [left, right, top, bottom] = [64, 1040, 40, 400];
  const slot = (right - left) / (trials.length + 1);
  const scale: Scale = {
    x: (i) => left + slot * (i + 0.5),
    y: (value) => bottom - ((bottom - top) * value) / max,
  };
  const { x, y } = scale;
  const last = trials.findLast(kept)!;
  const rule = right + 20;
  return (
    <svg
      className="opt-art"
      data-from="69"
      viewBox="0 0 1104 470"
      role="img"
      aria-label={label}
    >
      <T x={0} y={18} kind="muted">
        <C>{metric}</C> for each request
      </T>
      {ticks.map((tick) => (
        <g key={tick}>
          <path
            className={tick ? "opt-grid" : "opt-axis"}
            d={`M${left} ${n(y(tick))}H${right}`}
          />
          <T x={left - 8} y={y(tick) + 4} at="end" kind="tick">
            {count(tick)}
          </T>
        </g>
      ))}

      {/* The baseline, and the whole change against it. */}
      <path className="opt-ref" d={`M${n(x(0))} ${n(y(baseline))}H${rule}`} />
      <path
        className="opt-flow"
        d={`M${rule} ${n(y(baseline))}V${n(y(last.value!) - 8)}M${rule - 5} ${n(y(baseline))}h10`}
      />
      <Head x={rule} y={y(last.value!)} to="down" />
      <T
        x={rule - 12}
        y={(y(baseline) + y(last.value!)) / 2 + 2}
        at="end"
        kind="total"
      >
        {total}
      </T>
      <T x={left + 8} y={y(baseline) + 22} kind="value">
        {count(baseline)} <tspan className="opt-plain">baseline</tspan>
      </T>

      <path className="opt-step" d={steps(baseline, trials, scale, right)} />
      <circle
        className="opt-dot"
        data-role="start"
        cx={n(x(0))}
        cy={n(y(baseline))}
        r="5.5"
      />

      {trials.map((trial, i) => {
        const at = x(i + 1);
        const name = `T${i + 1}`;
        const stop = trial.stop;
        return (
          <g key={name}>
            <T x={at} y={bottom + 22} at="middle" kind="strong">
              {name} <tspan className="opt-plain">· {trial.explorer}</tspan>
            </T>
            {stop ? (
              stop.map((line, row) => (
                <T key={line} x={at} y={bottom + 42 + 17 * row} at="middle">
                  {row === 0 && "× "}
                  {line}
                </T>
              ))
            ) : (
              <T x={at} y={bottom + 42} at="middle" kind="muted">
                kept
              </T>
            )}
            {kept(trial) && (
              <>
                <circle
                  className="opt-dot"
                  data-role="focal"
                  cx={n(at)}
                  cy={n(y(trial.value!))}
                  r="6"
                />
                {/* A label stands above its step, to the right of the drop. The
                 * last one has a neighbour there, so it stands below. */}
                <T
                  x={at + 12}
                  y={y(trial.value!) + (trial === last ? 28 : -34)}
                  kind="value"
                >
                  {count(trial.value!)}
                </T>
                <T
                  x={at + 12}
                  y={y(trial.value!) + (trial === last ? 47 : -15)}
                  kind="note"
                >
                  <tspan className="opt-name">{name}</tspan> {trial.label}
                </T>
              </>
            )}
            {stop && trial.value !== undefined && (
              <>
                <path
                  className="opt-leader"
                  d={`M${n(at)} ${n(y(trial.value) + 7)}V${n(y(trial.value) + 76)}`}
                />
                <Dropped x={at} y={y(trial.value)} />
                <T x={at + 10} y={y(trial.value) + 56} kind="value">
                  {count(trial.value)}{" "}
                  <tspan className="opt-plain">{trial.callout?.[0]}</tspan>
                </T>
                <T x={at + 10} y={y(trial.value) + 75} kind="note">
                  <tspan className="opt-name">{name}</tspan>{" "}
                  {trial.callout?.[1]}
                </T>
              </>
            )}
          </g>
        );
      })}
      <T x={x(0)} y={bottom + 22} at="middle" kind="strong">
        Baseline
      </T>
    </svg>
  );
}

function RatchetNarrow({
  metric,
  max,
  ticks,
  baseline,
  trials,
  total,
  label,
}: RatchetProps) {
  const [left, right, top, bottom] = [34, 334, 34, 334];
  const slot = (right - left) / (trials.length + 1);
  const scale: Scale = {
    x: (i) => left + slot * (i + 0.5),
    y: (value) => bottom - ((bottom - top) * value) / max,
  };
  const { x, y } = scale;
  const first = trials.find(kept)!;
  const last = trials.findLast(kept)!;
  const rule = right - 6;
  return (
    <svg
      className="opt-art"
      viewBox="0 0 340 384"
      role="img"
      aria-label={label}
    >
      <T x={0} y={16} kind="muted">
        <C>{metric}</C> for each request
      </T>
      {ticks.map((tick) => (
        <g key={tick}>
          <path
            className={tick ? "opt-grid" : "opt-axis"}
            d={`M${left} ${n(y(tick))}H${right}`}
          />
          <T x={left - 6} y={y(tick) + 4} at="end" kind="tick">
            {tick ? `${tick / 1000}k` : "0"}
          </T>
        </g>
      ))}

      <path className="opt-ref" d={`M${n(x(0))} ${n(y(baseline))}H${rule}`} />
      <path
        className="opt-flow"
        d={`M${rule} ${n(y(baseline))}V${n(y(last.value!) - 8)}M${rule - 5} ${n(y(baseline))}h10`}
      />
      <Head x={rule} y={y(last.value!)} to="down" />
      <T
        x={rule - 10}
        y={(y(baseline) + y(first.value!)) / 2 + 26}
        at="end"
        kind="total"
      >
        {total}
      </T>
      <T x={x(1) + 10} y={y(baseline) + 22} kind="value">
        {count(baseline)} <tspan className="opt-plain">baseline</tspan>
      </T>
      <T x={x(1) + 10} y={y(first.value!) - 10} kind="value">
        {count(first.value!)}
      </T>
      <T x={right} y={y(last.value!) + 24} at="end" kind="value">
        {count(last.value!)}
      </T>

      <path className="opt-step" d={steps(baseline, trials, scale, right)} />
      <circle
        className="opt-dot"
        data-role="start"
        cx={n(x(0))}
        cy={n(y(baseline))}
        r="4.5"
      />

      <T x={x(0)} y={bottom + 20} at="middle" kind="tick">
        base
      </T>
      {trials.map((trial, i) => {
        const at = x(i + 1);
        const name = `T${i + 1}`;
        return (
          <g key={name}>
            <T x={at} y={bottom + 20} at="middle" kind="tick">
              {name}
            </T>
            {kept(trial) ? (
              <>
                <circle
                  className="opt-dot"
                  data-role="focal"
                  cx={n(at)}
                  cy={n(y(trial.value!))}
                  r="5"
                />
                <circle
                  className="opt-dot"
                  data-role="key"
                  cx={n(at)}
                  cy={bottom + 38}
                  r="4"
                />
              </>
            ) : trial.value !== undefined ? (
              <>
                <path
                  className="opt-leader"
                  d={`M${n(at)} ${n(y(trial.value) + 6)}V${n(y(trial.value) + 52)}`}
                />
                <Dropped x={at} y={y(trial.value)} r={5} />
                <T x={at} y={y(trial.value) + 69} at="middle" kind="value">
                  {name}{" "}
                  <tspan className="opt-plain">{trial.callout?.[0]}</tspan>
                </T>
                <T x={at} y={y(trial.value) + 88} at="middle" kind="note">
                  {trial.callout?.[1]}
                </T>
                <Dropped x={at} y={bottom + 38} r={5} />
              </>
            ) : (
              <Cross x={at} y={bottom + 38} r={4} />
            )}
          </g>
        );
      })}
    </svg>
  );
}

/** The mark of a trial in the key: kept, measured and dropped, or dropped. */
function KeyMark({ trial }: { trial: RatchetTrial }) {
  return (
    <svg className="opt-key-mark" viewBox="0 0 16 16" aria-hidden="true">
      {kept(trial) ? (
        <circle className="opt-dot" data-role="key" cx="8" cy="8" r="4.5" />
      ) : trial.value !== undefined ? (
        <Dropped x={8} y={8} r={5.5} />
      ) : (
        <Cross x={8} y={8} r={4} />
      )}
    </svg>
  );
}

/** The best value after each trial, as a path of steps on a scale from zero.
 * A patch that was measured and dropped has a hollow mark at its own value. */
export function RatchetChart(props: RatchetProps) {
  return (
    <>
      <RatchetWide {...props} />
      <div className="opt-ratchet" data-until="69">
        <RatchetNarrow {...props} />
        <ol className="opt-key">
          {props.trials.map((trial, i) => (
            <li key={i} data-state={kept(trial) ? "kept" : "dropped"}>
              <span className="opt-key-name">T{i + 1}</span>
              <KeyMark trial={trial} />
              <span>
                {trial.value !== undefined && (
                  <strong>{count(trial.value)} </strong>
                )}
                {trial.detail}
              </span>
            </li>
          ))}
        </ol>
      </div>
    </>
  );
}

// ---------------------------------------------------------------------------
// The metrics of the result.

export type Metric = {
  name: string;
  /** What the contract does with the metric, such as "primary". */
  role: string;
  before: string;
  /** The value after, with its unit. */
  after: string;
  delta: string;
  /** The value after as a share of the value before, in percent. */
  share: number;
  /** The metric of the claim has the focal colour. */
  key?: boolean;
};

/** Each metric after the run as a bar on the scale of its own baseline. */
export function MetricStrip({
  metrics,
  note,
}: {
  metrics: Metric[];
  note?: ReactNode;
}) {
  return (
    <>
      <div className="opt-metrics">
        {metrics.map(({ name, role, before, after, delta, share, key }) => (
          <div className="opt-metric" key={name}>
            <p className="opt-metric-name">
              <code>{name}</code> <span>{role}</span>
            </p>
            <p className="opt-metric-delta">{delta}</p>
            <svg
              className="opt-bar"
              width="100%"
              height="12"
              aria-hidden="true"
            >
              <rect
                className="opt-bar-base"
                x="0.75"
                y="0.75"
                width="99.6%"
                height="10.5"
              />
              <rect
                className="opt-bar-now"
                data-role={key ? "focal" : "context"}
                x="0"
                y="0"
                width={`${share}%`}
                height="12"
              />
            </svg>
            <p className="opt-metric-values">
              {before}
              <svg className="opt-to" viewBox="0 0 16 16" aria-hidden="true">
                <path d="M2.5 8h11M9 3.5 13.5 8 9 12.5" />
              </svg>
              <span className="opt-sr"> to </span>
              {after}
            </p>
          </div>
        ))}
      </div>
      {note !== undefined && <p className="opt-note">{note}</p>}
    </>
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
    first: { name: string; at: number };
    paired: { name: string; runs: number[]; median: number };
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
  const pitch = wide ? 42 : 52;
  const drop = wide ? 0 : 21;
  let cursor = 0;
  /** The next row: the line of its name and the line of its marks. */
  const row = (gap = pitch) => {
    cursor += gap;
    return { name: cursor - drop, y: cursor };
  };
  const head1 = 18;
  cursor = wide ? 22 : 26;
  const base = row();
  const first = row(wide ? pitch + 6 : pitch + 8);
  const paired = row(wide ? pitch + 2 : pitch + 18);
  const bandEnd = paired.y + 34;
  const head2 = bandEnd + (wide ? 36 : 34);
  cursor = head2 + (wide ? 2 : 8);
  const rows = exact.rows.map(() => row());
  const axis = cursor + 24;
  const [low, high] = [
    Math.min(...noisy.baseline.runs),
    Math.max(...noisy.baseline.runs),
  ];
  const swing = noisy.paired.median - noisy.first.at;
  const name = (at: { name: number }, children: ReactNode) => (
    <T x={0} y={at.name + (wide ? 5 : 0)}>
      {children}
    </T>
  );
  return (
    <svg
      className="opt-art"
      data-from={wide ? "44" : undefined}
      data-until={wide ? undefined : "44"}
      viewBox={wide ? `0 0 704 ${axis + 22}` : `0 0 340 ${axis + 22}`}
      role="img"
      aria-label={label}
    >
      {ticks.map((tick) => (
        <g key={tick}>
          <path
            className={tick ? "opt-grid" : "opt-zero"}
            d={`M${n(x(tick))} ${wide ? 30 : 34}V${axis}`}
          />
          <T x={x(tick)} y={axis + 16} at="middle" kind="tick">
            {tick ? signed(tick, 0) : "0%"}
          </T>
        </g>
      ))}

      {/* The noisy benchmark. Its baseline alone spreads over the band. */}
      <T x={0} y={head1} kind="strong">
        {noisy.name}
      </T>
      <rect
        className="opt-band"
        x={n(x(low))}
        y={base.y - 14}
        width={n(x(high) - x(low))}
        height={bandEnd - base.y + 14}
      />
      <path
        className="opt-flow"
        data-role="drop"
        d={`M${n(x(low))} ${base.y - 8}V${base.y + 8}M${n(x(high))} ${base.y - 8}V${base.y + 8}M${n(x(low))} ${base.y}H${n(x(high))}`}
      />
      {name(base, noisy.baseline.name)}
      {noisy.baseline.runs.map((run) => (
        <circle
          key={run}
          className="opt-dot"
          data-role="hollow"
          cx={n(x(run))}
          cy={base.y}
          r="5"
        />
      ))}
      <T x={x(low) - 10} y={base.y + 5} at="end">
        {signed(low)}
      </T>
      <T x={x(high) + 10} y={base.y + 5}>
        {signed(high)}
      </T>
      <T
        x={(x(low) + x(high)) / 2}
        y={wide ? base.y - 22 : base.name}
        at="middle"
        kind="note"
      >
        baseline jitter, {pp(high - low)}
      </T>

      {name(first, noisy.first.name)}
      {name(paired, noisy.paired.name)}
      <path
        className="opt-flow"
        data-role="drop"
        d={`M${n(x(Math.min(...noisy.paired.runs)))} ${paired.y}H${n(x(Math.max(...noisy.paired.runs)))}`}
      />
      {/* The swing from the first run to the median of the paired runs. */}
      <path
        className="opt-flow"
        data-role="focal"
        d={`M${n(x(noisy.first.at))} ${first.y}H${n(x(noisy.paired.median))}V${paired.y - 16}`}
      />
      <Head
        x={x(noisy.paired.median)}
        y={paired.y - 7}
        to="down"
        role="focal"
      />
      <T
        x={wide ? (x(noisy.first.at) + x(noisy.paired.median)) / 2 : x(0) - 10}
        y={wide ? first.y - 10 : first.y + 24}
        at={wide ? "middle" : "end"}
        kind="value"
      >
        {pp(swing)} <tspan className="opt-plain">reversal</tspan>
      </T>
      <circle
        className="opt-dot"
        data-role="focal"
        cx={n(x(noisy.first.at))}
        cy={first.y}
        r="6"
      />
      <T
        x={wide ? x(noisy.first.at) - 12 : x(noisy.first.at) - 28}
        y={wide ? first.y + 5 : first.y + 24}
        at={wide ? "end" : "start"}
        kind="value"
      >
        {signed(noisy.first.at)}
      </T>
      {noisy.paired.runs.map((run) =>
        run === noisy.paired.median ? null : (
          <g key={run}>
            <circle
              className="opt-dot"
              data-role="hollow"
              cx={n(x(run))}
              cy={paired.y}
              r="5"
            />
            <T
              x={run < noisy.paired.median ? x(run) - 10 : x(run)}
              y={run < noisy.paired.median ? paired.y + 5 : paired.y + 24}
              at={run < noisy.paired.median ? "end" : wide ? "start" : "middle"}
            >
              {signed(run)}
            </T>
          </g>
        ),
      )}
      <circle
        className="opt-dot"
        data-role="focal"
        cx={n(x(noisy.paired.median))}
        cy={paired.y}
        r="6"
      />
      <T
        x={x(noisy.paired.median) - (wide ? 6 : 0)}
        y={paired.y + 24}
        at="end"
        kind="value"
      >
        <tspan className="opt-plain">median</tspan>{" "}
        {signed(noisy.paired.median)}
      </T>

      {/* The exact benchmark: each run of the baseline is the same point. */}
      <T x={0} y={head2} kind="strong">
        {exact.name}
      </T>
      {exact.rows.map(({ name: words, at, says }, i) => {
        const place = rows[i]!;
        const far = Math.abs(x(at) - x(0)) > 12;
        // A label stands on the side of its change. On the narrow drawing
        // long words do not fit on the right of zero.
        const before = at < -1 || (!wide && says !== undefined);
        return (
          <g key={i}>
            {name(place, words)}
            {far && (
              <path
                className="opt-stem"
                d={`M${n(x(0))} ${place.y}H${n(x(at))}`}
              />
            )}
            <circle
              className="opt-dot"
              data-role="ink"
              cx={n(x(at))}
              cy={place.y}
              r="5.5"
            />
            <T
              x={before ? x(at) - 11 : x(at) + 11}
              y={place.y + 5}
              at={before ? "end" : "start"}
              kind={far || says ? "value" : undefined}
            >
              {says ?? signed(at, Math.abs(at) < 1 ? 2 : 1)}
            </T>
          </g>
        );
      })}
    </svg>
  );
}

/** Two benchmarks on one scale of change: one whose baseline spreads, and one
 * that repeats. The scale and the zero line run through both. */
export function NoiseChart(props: NoiseProps) {
  return (
    <>
      <NoiseArt {...props} wide />
      <NoiseArt {...props} wide={false} />
    </>
  );
}
