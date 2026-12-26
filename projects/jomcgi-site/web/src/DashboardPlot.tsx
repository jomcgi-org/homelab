import {
  bar,
  Chart,
  ChartAxis,
  ChartGrid,
  isBandScale,
  line,
  useChart,
  type SeriesDef,
} from "@astryxdesign/charts";
import "@astryxdesign/charts/charts.css";
import type { ChartPoint } from "./DashboardChart";

/** The widths in px of a value's characters, rounded up, and of the gap between values.
 * dashboard-chart.css sets the size and weight. */
const digitWidth = 8;
const otherWidths: Record<string, number> = { ".": 4, ",": 4, "%": 12 };
const valueGap = 2;
/** The mean width of a character of an axis name in px, and the least gap
 * between two names. */
const nameWidth = 6.5;
const nameGap = 6;
const textWidth = (text: string) =>
  [...text].reduce((sum, char) => sum + (otherWidths[char] ?? digitWidth), 0);

/** The values that have room, from the last column back, so the newest value
 * always shows. The value of the claim comes first when there is one. Each
 * value takes the room of the widest one, so the values that are left out have
 * a regular rhythm. */
function fitValues<Value extends { x: number; text: string; focal?: boolean }>(
  values: readonly Value[],
  width: number,
): Value[] {
  const lead = values.findIndex(({ focal }) => focal);
  if (lead >= 0) return fitAround(values, lead, width);
  const half = Math.max(0, ...values.map(({ text }) => textWidth(text))) / 2;
  const fitting: Value[] = [];
  let free = width;
  for (const value of [...values].reverse()) {
    // The last value can be wider than the room around its column.
    const x = Math.min(value.x, width - half);
    if (x - half < 0 || x + half > free) continue;
    fitting.unshift({ ...value, x });
    free = x - half - valueGap;
  }
  return fitting;
}

/** The value of the claim always shows, and each n-th value at its two sides. */
function fitAround<Value extends { x: number; text: string }>(
  values: readonly Value[],
  lead: number,
  width: number,
): Value[] {
  const widest = Math.max(...values.map(({ text }) => textWidth(text)));
  const gaps = values.slice(1).map(({ x }, index) => x - values[index]!.x);
  const every = Math.ceil((widest + valueGap) / Math.min(width, ...gaps));
  return values.flatMap((value, index) => {
    if (index !== lead && (index - lead) % every) return [];
    const half = textWidth(value.text) / 2;
    const x = Math.min(Math.max(value.x, half), width - half);
    return [{ ...value, x }];
  });
}

/** The columns carry their values, so the plot needs no value axis or grid. */
function CapValues({
  format,
  focal,
  room = 6,
}: {
  format: (value: number) => string;
  focal?: number;
  /** The room between a value and its mark, in px. */
  room?: number;
}) {
  const { data, width, xScale, yScale } = useChart();
  if (!isBandScale(xScale)) return null;
  const values = data.flatMap((row) => {
    if (row.value === null) return [];
    const slot = String(row.slot);
    const value = Number(row.value);
    const x = (xScale(slot) ?? 0) + xScale.bandwidth() / 2;
    return [
      {
        slot,
        x,
        y: yScale(value) - room,
        text: format(value),
        focal: Number(slot) === focal,
      },
    ];
  });
  return (
    <g className="dashboard-chart-values">
      {fitValues(values, width).map(({ slot, x, y, text, focal }) => (
        <text
          key={slot}
          x={x}
          y={y}
          textAnchor="middle"
          data-mark="value"
          data-index={slot}
          data-role={focal ? "focal" : undefined}
        >
          {text}
        </text>
      ))}
    </g>
  );
}

/** The role of a mark: the one of the claim, one that can still change, or
 * another one. dashboard-chart.css gives each its look. */
const roleOf = (index: number, focal?: number, open?: number) =>
  index === focal ? "focal" : index === open ? "open" : "context";

/** Columns that a style and a script can address, each with its role. */
function columns(
  unit: string,
  widest: number,
  focal?: number,
  open?: number,
): SeriesDef {
  const series = bar("value", { label: unit, color: "var(--color-context)" });
  let wide = 0;
  const resolve = series.resolve;
  series.resolve = (context, stack, group) => {
    const { xScale } = context;
    wide = isBandScale(xScale) ? Math.min(widest, xScale.bandwidth()) : 0;
    return resolve(context, stack, group);
  };
  series.render = (points) => (
    <g>
      {points
        .filter(({ px, py }) => Number.isFinite(px) && Number.isFinite(py))
        .map(({ px, py, py0, dataIndex }) => (
          <rect
            key={dataIndex}
            data-mark="column"
            data-index={dataIndex}
            data-role={roleOf(dataIndex, focal, open)}
            x={px - wide / 2}
            y={py}
            width={wide}
            height={py0 - py}
          />
        ))}
    </g>
  );
  return series;
}

/** A line with one path for each run of weeks, so a gap has no line. */
function rate(unit: string, open?: number): SeriesDef {
  const series = line("value", { label: unit, color: "var(--data-focal)" });
  series.render = (points) => {
    const paths: { open: boolean; at: string[] }[] = [];
    points.forEach(({ px, py, dataIndex }, index) => {
      if (!Number.isFinite(py)) return;
      const before = points[index - 1];
      const at = `${px},${py}`;
      const isOpen = dataIndex === open;
      if (!before || !Number.isFinite(before.py))
        paths.push({ open: isOpen, at: [at] });
      // The way to a week that has not ended is a part of its own.
      else if (isOpen)
        paths.push({ open: true, at: [`${before.px},${before.py}`, at] });
      else paths.at(-1)!.at.push(at);
    });
    return (
      <g>
        {paths
          .filter(({ at }) => at.length > 1)
          .map(({ open, at }) => (
            <path
              key={at[0]}
              data-mark="line"
              data-role={open ? "open" : "focal"}
              d={`M${at.join("L")}`}
            />
          ))}
      </g>
    );
  };
  return series;
}

/** The point of each week. It stands over the line, and no edge cuts it. */
function Points({ focal, open }: { focal?: number; open?: number }) {
  const { data, xScale, yScale } = useChart();
  if (!isBandScale(xScale)) return null;
  return (
    <g>
      {data.flatMap(({ slot, value }, index) =>
        value === null
          ? []
          : [
              <circle
                key={index}
                data-mark="point"
                data-index={index}
                data-role={
                  index === focal ? "focal" : index === open ? "open" : "line"
                }
                cx={(xScale(String(slot)) ?? 0) + xScale.bandwidth() / 2}
                cy={yScale(Number(value))}
                r={index === focal ? 6 : 4}
              />,
            ],
      )}
    </g>
  );
}

/** The names under the marks: each one that has room, counted from the mark of
 * the claim, so that one always has its name. */
function Names({
  focal = 0,
  count,
  labelFor,
}: {
  focal?: number;
  count: number;
  labelFor: (index: number) => string;
}) {
  const { width } = useChart();
  const names = Array.from({ length: count }, (_, index) => labelFor(index));
  const widest = Math.max(...names.map((name) => name.length * nameWidth));
  const every = Math.max(1, Math.ceil((widest + nameGap) / (width / count)));
  return (
    <ChartAxis
      position="bottom"
      animated={false}
      maxTicks={count}
      tickFormat={(slot) =>
        (Number(slot) - focal) % every ? "" : names[Number(slot)]!
      }
    />
  );
}

/** Put a note under its tick, keeping the words inside the plot at either end. */
function Annotation({ index, text }: { index: number; text: string }) {
  const { height, width, xScale } = useChart();
  if (!isBandScale(xScale)) return null;
  const x = (xScale(String(index)) ?? 0) + xScale.bandwidth() / 2;
  const half = textWidth(text) / 2;
  const centre = Math.max(half, Math.min(x, width - half));
  return (
    <text
      className="dashboard-chart-note"
      x={centre}
      y={height + 40}
      textAnchor="middle"
    >
      {text}
    </text>
  );
}

/** Where the hair of an answer stands: the foot of the plot, over its grid. */
export function Floor() {
  const { width, height } = useChart();
  return <path data-mark="floor" fill="none" d={`M0 ${height}H${width}`} />;
}

/** The place of each week without a measurement. The answer says the words of
 * its row there. An empty slot after the series has no row, and no place. */
function Gaps({ count }: { count: number }) {
  const { data, xScale } = useChart();
  if (!isBandScale(xScale)) return null;
  return (
    <g>
      {data
        .slice(0, count)
        .map(({ slot, value }, index) =>
          value === null ? (
            <circle
              key={index}
              data-mark="place"
              fill="none"
              data-index={index}
              cx={(xScale(String(slot)) ?? 0) + xScale.bandwidth() / 2}
            />
          ) : null,
        )}
    </g>
  );
}

export type PlotForm = "columns" | "bins" | "line";

export default function DashboardPlot({
  points,
  unit,
  minimum = 0,
  maximum,
  slots = 0,
  slotLabels = [],
  annotation,
  form = "columns",
  focal,
  open,
  height = 176,
  formatValue,
  formatLabel = (label) => label,
}: {
  points: readonly ChartPoint[];
  unit: string;
  /** Where the scale of a line starts. */
  minimum?: number;
  maximum: number;
  slots?: number;
  slotLabels?: readonly string[];
  annotation?: { index: number; text: string };
  /** A count for each period, a distribution, or a rate over time. */
  form?: PlotForm;
  /** The place of the mark that the claim is about. */
  focal?: number;
  /** The place of a period that has not ended. */
  open?: number;
  height?: number;
  formatValue: (value: number) => string;
  formatLabel?: (label: string) => string;
}) {
  // Consecutive measurements can share a label. Keep each in its own slot.
  // Empty slots after a short series keep each column the same width as
  // the series grows.
  const data = Array.from(
    { length: Math.max(points.length, slots) },
    (_, index) => ({
      slot: String(index),
      value: points[index]?.value ?? null,
    }),
  );
  // An empty slot can carry the name of the period it waits for.
  const labelFor = (index: number) => {
    const point = points[index];
    return point
      ? formatLabel(point.label)
      : (slotLabels[index - points.length] ?? "");
  };
  const isLine = form === "line";
  // Half of the scale has a name at its two ends, and all of it also between.
  const ticks = minimum ? 1 : 2;
  return (
    <Chart
      aria-hidden="true"
      data={data}
      xKey="slot"
      series={[
        isLine
          ? rate(unit, open)
          : columns(unit, form === "bins" ? 128 : 64, focal, open),
      ]}
      height={height}
      margin={{
        top: 24,
        right: 0,
        left: isLine ? 44 : 0,
        bottom: annotation ? 48 : 32,
      }}
      yDomain={[minimum, maximum]}
      grid={
        <>
          {isLine && <ChartGrid horizontal tickCount={ticks} />}
          <Floor />
        </>
      }
      axes={
        <>
          {isLine && (
            <ChartAxis
              position="left"
              tickCount={ticks}
              animated={false}
              tickFormat={(value) => formatValue(Number(value))}
            />
          )}
          <Names focal={focal} count={data.length} labelFor={labelFor} />
          {annotation && <Annotation {...annotation} />}
        </>
      }
    >
      <Gaps count={points.length} />
      {isLine && <Points focal={focal} open={open} />}
      <CapValues
        format={formatValue}
        focal={focal}
        room={isLine ? 12 : undefined}
      />
    </Chart>
  );
}
