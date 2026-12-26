import {
  area,
  Chart,
  ChartAxis,
  ChartGrid,
  ChartSwatch,
  line,
  swatchVariantForType,
  useChart,
  xPixel,
} from "@astryxdesign/charts";
import "@astryxdesign/charts/charts.css";
import { HStack, VStack } from "@astryxdesign/core/Layout";
import { Text } from "@astryxdesign/core/Text";
import type { BurnPoint } from "../../../../factory-storyboard/schema/types";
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
      <circle cx={x} cy={yScale(last.total)} r="4" data-series="scope" />
      <circle cx={x} cy={shipped} r="4" data-series="shipped" />
      <text x={x + 12} y={scope} dominantBaseline="middle">
        <tspan>{formatShort(last.total)}</tspan> scope
      </text>
      <text x={x + 12} y={shipped} dominantBaseline="middle">
        <tspan>{formatShort(last.shipped)}</tspan> merged
      </text>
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
        // One series draws the wash and its line, so the tooltip lists it once.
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
      grid={<ChartGrid horizontal tickCount={4} />}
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
      tooltip={{
        // The card of Astryx prints a number without its separators.
        render: (date, values) => (
          <VStack gap={1}>
            <Text type="body" weight="semibold">
              {String(date)}
            </Text>
            {values.map(({ key, color, type, label, value }) => (
              <HStack key={key} gap={2} vAlign="center">
                <ChartSwatch
                  color={color}
                  variant={swatchVariantForType(type)}
                />
                <Text type="supporting">{label}</Text>
                <Text type="supporting" weight="semibold">
                  {formatShort(Number(value))}
                </Text>
              </HStack>
            ))}
          </VStack>
        ),
      }}
    >
      <EndLabels last={points.at(-1)!} />
    </Chart>
  );
}
