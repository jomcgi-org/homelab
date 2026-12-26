import {
  area,
  Chart,
  ChartAxis,
  ChartGrid,
  line,
  useChart,
  xPixel,
} from "@astryxdesign/charts";
import "@astryxdesign/charts/charts.css";
import type { BurnPoint } from "../../../../factory-storyboard/schema/types";
import { Floor } from "../DashboardPlot";
import { axisLabel, formatShort } from "./data";

/** Each line ends in a dot and its name, so the plot needs no legend. */
function EndLabels({ last }: { last: BurnPoint }) {
  const { xScale, yScale } = useChart();
  const x = xPixel({ date: axisLabel(last.date) }, "date", xScale);
  const shipped = yScale(last.shipped);
  // Keep the two labels apart when the lines meet.
  const scope = Math.min(yScale(last.total), shipped - 18);
  return (
    <g className="burn-up-ends">
      <text x={x + 12} y={scope} dominantBaseline="middle">
        <tspan>{formatShort(last.total)}</tspan> scope
      </text>
      <text x={x + 12} y={shipped} dominantBaseline="middle">
        <tspan>{formatShort(last.shipped)}</tspan> merged
      </text>
    </g>
  );
}

/** The two series, in the order of the table: Merged, then Scope. */
const series = [
  ["shipped", "merged"],
  ["total", "scope"],
] as const;
/** The place of each day on the two lines, which an answer finds. The last day
 * has a dot. That of Merged is on top, because the two are one place when all the
 * work is merged. */
function Days({ points }: { points: BurnPoint[] }) {
  const { xScale, yScale } = useChart();
  return (
    <g>
      {points.flatMap((point, i) =>
        [1, 0].map((k) => {
          const [key, role] = series[k]!;
          return (
            <circle
              key={`${i} ${key}`}
              data-mark={point === points.at(-1) ? "point" : "place"}
              data-index={i}
              data-series={k}
              data-role={role}
              cx={xPixel({ date: axisLabel(point.date) }, "date", xScale)}
              cy={yScale(point[key])}
              r={point === points.at(-1) ? 4 : 0}
            />
          );
        }),
      )}
    </g>
  );
}

export default function BurnUpPlot({ points }: { points: BurnPoint[] }) {
  return (
    <Chart
      aria-hidden="true"
      data={points.map((point) => ({ ...point, date: axisLabel(point.date) }))}
      xKey="date"
      series={[
        line("total", {
          label: "Scope",
          color: "var(--color-border-emphasized)",
          strokeWidth: 2,
          curve: "linear",
        }),
        area("shipped", {
          label: "Merged",
          color: "var(--color-text-primary)",
          opacity: 0.08,
          curve: "linear",
        }),
      ]}
      height={230}
      margin={{ right: 104, left: 44 }}
      yBaseline="auto"
      grid={
        <>
          <ChartGrid horizontal tickCount={4} />
          <Floor />
        </>
      }
      axes={
        <>
          <ChartAxis
            position="left"
            tickCount={4}
            tickFormat={(value) => formatShort(Number(value))}
          />
          {/* Astryx leaves out the dates that have no room. */}
          <ChartAxis position="bottom" />
        </>
      }
    >
      <Days points={points} />
      <EndLabels last={points.at(-1)!} />
    </Chart>
  );
}
