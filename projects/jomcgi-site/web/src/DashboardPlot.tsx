import {
  bar,
  Chart,
  ChartAxis,
  isBandScale,
  useChart,
} from "@astryxdesign/charts";
import "@astryxdesign/charts/charts.css";
import type { ChartPoint } from "./DashboardChart";

const maximumBarWidth = 48;
/** The widths in px of a value's characters, rounded up, and of the gap between values.
 * dashboard-chart.css sets the size and weight. */
const digitWidth = 8;
const otherWidths: Record<string, number> = { ".": 4, ",": 4, "%": 12 };
const valueGap = 2;
const textWidth = (text: string) =>
  [...text].reduce((sum, char) => sum + (otherWidths[char] ?? digitWidth), 0);

/** The values that have room, from the last column back, so the newest value
 * always shows. Each value takes the room of the widest one, so the values
 * that are left out have a regular rhythm. */
function fitValues<Value extends { x: number; text: string }>(
  values: readonly Value[],
  width: number,
): Value[] {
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

/** The columns carry their values, so the plot needs no value axis or grid. */
function CapValues({ format }: { format: (value: number) => string }) {
  const { data, width, xScale, yScale } = useChart();
  if (!isBandScale(xScale)) return null;
  const values = data.flatMap((row) => {
    if (row.value === null) return [];
    const slot = String(row.slot);
    const value = Number(row.value);
    const x = (xScale(slot) ?? 0) + xScale.bandwidth() / 2;
    return [{ slot, x, y: yScale(value) - 6, text: format(value) }];
  });
  return (
    <g className="dashboard-chart-values">
      {fitValues(values, width).map(({ slot, x, y, text }) => (
        <text key={slot} x={x} y={y} textAnchor="middle">
          {text}
        </text>
      ))}
    </g>
  );
}

export default function DashboardPlot({
  points,
  unit,
  maximum,
  slots = 0,
  slotLabels = [],
  formatValue,
  formatLabel = (label) => label,
}: {
  points: readonly ChartPoint[];
  unit: string;
  maximum: number;
  slots?: number;
  slotLabels?: readonly string[];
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
  const labelFor = (slot: unknown) => {
    const point = points[Number(slot)];
    return point
      ? formatLabel(point.label)
      : (slotLabels[Number(slot) - points.length] ?? "");
  };
  const valueBars = bar("value", {
    label: unit,
    radius: 0,
    color: "var(--color-accent)",
  });
  const resolve = valueBars.resolve;
  valueBars.resolve = (context, stack, group) => {
    const { xScale } = context;
    if (!isBandScale(xScale) || xScale.bandwidth() <= maximumBarWidth) {
      return resolve(context, stack, group);
    }
    // Increase both paddings to keep the original step and band centers.
    const extraPadding = (xScale.bandwidth() - maximumBarWidth) / xScale.step();
    const cappedScale = xScale
      .copy()
      .paddingInner(xScale.paddingInner() + extraPadding)
      .paddingOuter(xScale.paddingOuter() + extraPadding / 2);
    return resolve({ ...context, xScale: cappedScale }, stack, group);
  };

  return (
    <Chart
      aria-hidden="true"
      data={data}
      xKey="slot"
      series={[valueBars]}
      height={176}
      margin={{ top: 24, right: 0, left: 0 }}
      yDomain={[0, maximum]}
      axes={<ChartAxis position="bottom" tickFormat={labelFor} />}
    >
      <CapValues format={formatValue} />
    </Chart>
  );
}
