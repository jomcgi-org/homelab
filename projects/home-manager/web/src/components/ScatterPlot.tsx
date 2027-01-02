import { useMemo, useState, type KeyboardEvent } from "react";
import type { Task } from "../api";
import { costRange, duration, moneyRange, roughMoney } from "../format";
import { useWidth } from "./ui";

export type XAxis = "cost" | "time";
export type YAxis = "score" | "urgency";

/** What a mark says: a form and a hue together. */
export type Kind = "urgent" | "quick" | "other";
export const kindOf = (task: Task): Kind =>
  task.urgency === 4 || task.overdue
    ? "urgent"
    : task.effortMinutes !== null && task.effortMinutes <= 60
      ? "quick"
      : "other";

export const xOf = (task: Task, axis: XAxis): number | null => {
  if (axis === "time")
    return task.effortMinutes === null ? null : task.effortMinutes / 60;
  const cost = costRange(task);
  return cost === null ? null : (cost[0] + cost[1]) / 200;
};
const yOf = (task: Task, axis: YAxis) =>
  axis === "score" ? task.priorityScore : task.urgency;

/**
 * The smallest scale that shows at least 4 of 5 tasks. One large job must not
 * press all others against the axis.
 */
export function scaleFor(
  tasks: Task[],
  axis: XAxis,
  scales: readonly number[],
): number | null {
  const values = tasks.flatMap((task) => xOf(task, axis) ?? []);
  const enough = (scale: number) =>
    values.filter((v) => v <= scale).length >= 0.8 * values.length;
  return scales.find(enough) ?? null;
}

/** Even steps from zero to the first one at or above max. */
export function ticksTo(max: number, most: number): number[] {
  const raw = Math.max(max, Number.EPSILON) / most;
  const power = 10 ** Math.floor(Math.log10(raw));
  const step =
    [1, 2, 2.5, 5, 10].map((m) => m * power).find((s) => s >= raw * 0.999) ??
    10 * power;
  const n = Math.max(1, Math.ceil(max / step - 1e-9));
  return Array.from({ length: n + 1 }, (_, i) =>
    Number((i * step).toPrecision(12)),
  );
}

interface Mark {
  tasks: Task[];
  x: number;
  y: number;
  kind: Kind;
  label: string;
}
interface Box {
  x: number;
  y: number;
  w: number;
  h: number;
}
const overlaps = (a: Box, b: Box) =>
  a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h;

const radius = 6;
const charWidth = 7; // Source Sans 3 at 14 px, a little over the mean

export function MarkShape({
  kind,
  x,
  y,
  r = radius,
}: {
  kind: Kind;
  x: number;
  y: number;
  r?: number;
}) {
  if (kind === "urgent")
    return <circle className="mark urgent" cx={x} cy={y} r={r + 0.5} />;
  if (kind === "quick")
    return (
      <path
        className="mark quick"
        d={`M${x} ${y - r - 1.5}l${r + 1.5} ${r + 1.5}l${-r - 1.5} ${r + 1.5}l${-r - 1.5} ${-r - 1.5}z`}
      />
    );
  return <circle className="mark other" cx={x} cy={y} r={r - 1} />;
}

/**
 * Each task by what it costs and how much it matters. Tasks at one place share
 * a mark with a number. A press opens the task, or lists the tasks of the mark.
 */
export function ScatterPlot({
  tasks,
  xAxis,
  yAxis,
  xMax,
  fits,
  title,
  onOpen,
}: {
  tasks: Task[];
  xAxis: XAxis;
  yAxis: YAxis;
  /** The end of the scale, in pounds or hours. Without it, all tasks fit. */
  xMax: number | null;
  /** The ids of the plan. null: no plan, so each mark has full strength. */
  fits: ReadonlySet<string> | null;
  title: string;
  onOpen: (id: string) => void;
}) {
  const [box, width] = useWidth(720);
  const height = width < 560 ? 340 : 440;
  const left = 46;
  const right = 14;
  const top = 12;
  const bottom = 46;
  const innerW = width - left - right;
  const innerH = height - top - bottom;

  const { marks, xTicks, yTicks, labels, corners, sx, sy } = useMemo(() => {
    const points = tasks.flatMap((task) => {
      const x = xOf(task, xAxis);
      return x === null || (xMax !== null && x > xMax) ? [] : [{ task, x }];
    });
    const most = xMax ?? Math.max(1, ...points.map((p) => p.x));
    const xTicks = ticksTo(most, width < 560 ? 4 : 7);
    const yTicks = yAxis === "score" ? [0, 25, 50, 75, 100] : [0, 1, 2, 3, 4];
    const sx = (v: number) => left + (v / xTicks.at(-1)!) * innerW;
    const sy = (v: number) => top + innerH - (v / yTicks.at(-1)!) * innerH;

    const marks: Mark[] = [];
    for (const { task, x } of points) {
      const px = sx(x);
      const py = sy(yOf(task, yAxis));
      const near = marks.find((m) => Math.hypot(m.x - px, m.y - py) < 11);
      if (near) near.tasks.push(task);
      else
        marks.push({ tasks: [task], x: px, y: py, kind: "other", label: "" });
    }
    for (const mark of marks) {
      const kinds = mark.tasks.map(kindOf);
      mark.kind = kinds.includes("urgent")
        ? "urgent"
        : kinds.every((k) => k === "quick")
          ? "quick"
          : "other";
      const first = mark.tasks[0]!.title;
      mark.label =
        mark.tasks.length > 1
          ? `${mark.tasks.length} tasks`
          : first.length > 24
            ? `${first.slice(0, 23).trimEnd()}…`
            : first;
    }
    marks.sort((a, b) => a.x - b.x || a.y - b.y);

    // Label the marks from the top down, where the words touch nothing.
    const taken: Box[] = marks.map((m) => ({
      x: m.x - 8,
      y: m.y - 8,
      w: 16,
      h: 16,
    }));
    const half = left + innerW / 2 - 6;
    const corners = [
      { words: "Do first", end: half, y: top + 15 },
      { words: "Plan it", end: width - right - 2, y: top + 15 },
      { words: "Fill in", end: half, y: top + innerH - 8 },
      { words: "Later", end: width - right - 2, y: top + innerH - 8 },
    ].filter(({ words, end, y }) => {
      const w = words.length * (charWidth + 1);
      const box = { x: end - w, y: y - 14, w, h: 18 };
      if (taken.some((t) => overlaps(t, box))) return false;
      taken.push(box);
      return true;
    });
    const labels: { mark: Mark; x: number; y: number }[] = [];
    for (const mark of [...marks].sort(
      (a, b) =>
        Number(b.kind === "urgent") - Number(a.kind === "urgent") || a.y - b.y,
    )) {
      const w = mark.label.length * charWidth;
      const place = [mark.x + 15, mark.x - 15 - w]
        .map((x) => ({ x, y: mark.y - 9, w, h: 18 }))
        .find(
          (b) =>
            b.x >= left + 2 &&
            b.x + b.w <= width - 2 &&
            !taken.some((t) => overlaps(t, b)),
        );
      if (!place) continue;
      taken.push(place);
      labels.push({ mark, x: place.x, y: mark.y + 5 });
    }
    return { marks, xTicks, yTicks, labels, corners, sx, sy };
  }, [tasks, xAxis, yAxis, xMax, width, innerW, innerH]);

  const [active, setActive] = useState<string | null>(null);
  const keyOf = (mark: Mark) => mark.tasks[0]!.id;
  const shown = marks.find((m) => keyOf(m) === active);
  const stop = shown ? marks.indexOf(shown) : 0;

  const press = (mark: Mark) => {
    setActive(keyOf(mark));
    if (mark.tasks.length === 1) onOpen(mark.tasks[0]!.id);
  };
  const onKeyDown = (event: KeyboardEvent, mark: Mark, index: number) => {
    if (event.key === "Enter" || event.key === " ") {
      event.preventDefault();
      press(mark);
      return;
    }
    const step = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[
      event.key
    ];
    if (!step) return;
    event.preventDefault();
    const next = marks[(index + step + marks.length) % marks.length]!;
    setActive(keyOf(next));
    event.currentTarget.parentElement
      ?.querySelectorAll<SVGGElement>("[role=button]")
      .item(marks.indexOf(next))
      .focus();
  };
  const xName = (v: number) =>
    xAxis === "cost" ? roughMoney(v * 100) : `${v} h`;
  const middle = { x: left + innerW / 2, y: sy(yTicks.at(-1)! / 2) };
  const urgencyTicks = ["", "Low", "Norm.", "High", "Urg."];

  return (
    <div className="plot" ref={box}>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        width={width}
        height={height}
        role="group"
        aria-label={title}
      >
        {yTicks.map((v) => (
          <g key={v}>
            <line
              className={v === 0 ? "axis" : "grid"}
              x1={left}
              x2={width - right}
              y1={sy(v)}
              y2={sy(v)}
            />
            <text
              className="tick-text"
              x={left - 8}
              y={sy(v) + 4}
              textAnchor="end"
            >
              {yAxis === "score" ? v : urgencyTicks[v]}
            </text>
          </g>
        ))}
        {xTicks.map((v, i) => (
          <text
            key={v}
            className="tick-text"
            x={sx(v)}
            y={top + innerH + 18}
            textAnchor={i === xTicks.length - 1 ? "end" : "middle"}
          >
            {xName(v)}
          </text>
        ))}
        <line className="axis" x1={left} x2={left} y1={top} y2={top + innerH} />
        <line
          className="quadrant"
          x1={middle.x}
          x2={middle.x}
          y1={top}
          y2={top + innerH}
        />
        <line
          className="quadrant"
          x1={left}
          x2={width - right}
          y1={middle.y}
          y2={middle.y}
        />
        {corners.map(({ words, end, y }) => (
          <text key={words} className="corner" x={end} y={y} textAnchor="end">
            {words}
          </text>
        ))}
        <text
          className="axis-name"
          x={left + innerW / 2}
          y={height - 6}
          textAnchor="middle"
        >
          {xAxis === "cost"
            ? "Cost, middle of the estimate"
            : "Hands-on time, hours"}
        </text>
        {labels.map(({ mark, x, y }) => (
          <text
            key={keyOf(mark)}
            className={
              fits && !mark.tasks.some((t) => fits.has(t.id))
                ? "mark-label faded"
                : "mark-label"
            }
            x={x}
            y={y}
          >
            {mark.label}
          </text>
        ))}
        {marks.map((mark, index) => {
          const inPlan = fits && mark.tasks.some((t) => fits.has(t.id));
          return (
            <g
              key={keyOf(mark)}
              role="button"
              tabIndex={index === stop ? 0 : -1}
              className={fits && !inPlan ? "point faded" : "point"}
              aria-label={
                mark.tasks.length > 1
                  ? `${mark.tasks.length} tasks: ${mark.tasks.map((t) => t.title).join(", ")}`
                  : describe(mark.tasks[0]!)
              }
              onClick={() => press(mark)}
              onFocus={() => setActive(keyOf(mark))}
              onPointerEnter={(event) => {
                if (event.pointerType === "mouse") setActive(keyOf(mark));
              }}
              onKeyDown={(event) => onKeyDown(event, mark, index)}
            >
              <circle className="hit" cx={mark.x} cy={mark.y} r={16} />
              {(inPlan || mark === shown) && (
                <circle
                  className={inPlan ? "ring" : "ring thin"}
                  cx={mark.x}
                  cy={mark.y}
                  r={11}
                />
              )}
              <MarkShape kind={mark.kind} x={mark.x} y={mark.y} />
            </g>
          );
        })}
      </svg>
      <div className="readout" aria-live="polite">
        {shown ? (
          shown.tasks.map((task) => (
            <button key={task.id} type="button" onClick={() => onOpen(task.id)}>
              {describe(task)}
            </button>
          ))
        ) : (
          <p className="note">Select a mark to see its task.</p>
        )}
      </div>
    </div>
  );
}

function describe(task: Task): string {
  const cost = costRange(task);
  return [
    task.title,
    `priority ${task.priorityScore}`,
    cost ? moneyRange(...cost) : "no cost",
    task.effortMinutes === null ? "no time" : duration(task.effortMinutes),
  ].join(", ");
}
