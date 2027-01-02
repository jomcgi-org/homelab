import type { Group } from "../api";
import { roughMoney } from "../format";
import { useWidth } from "./ui";

const barHeight = 13;

/** Two bars for each group, from one zero line, with the value at each end. */
export function BarChart({
  groups,
  title,
}: {
  groups: Group[];
  title: string;
}) {
  const [box, width] = useWidth(720);
  const narrow = width < 560;
  const labelWidth = narrow ? 0 : 170;
  const valueWidth = 140;
  const head = narrow ? 22 : 0;
  const rowHeight = head + 2 * barHeight + 2 + 16;
  const height = groups.length * rowHeight;
  const most = Math.max(
    1,
    ...groups.flatMap((g) => [
      g.totals.estimatePence,
      g.totals.actualCostPence,
    ]),
  );
  const scale = (pence: number) =>
    (pence / most) * (width - labelWidth - valueWidth);
  return (
    <div className="plot" ref={box}>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        width={width}
        height={height}
        role="img"
        aria-label={`${title}. The table below has the values.`}
      >
        {groups.map((group, i) => {
          const y = i * rowHeight + head + 4;
          const { estimatePence, actualCostPence } = group.totals;
          return (
            <g key={group.key || group.name}>
              <text
                className="bar-name"
                x={narrow ? 0 : labelWidth - 12}
                y={narrow ? y - 7 : y + barHeight + 6}
                textAnchor={narrow ? "start" : "end"}
              >
                {group.name}
              </text>
              <rect
                className="estimate"
                x={labelWidth}
                y={y}
                width={scale(estimatePence)}
                height={barHeight}
              />
              <text
                className="bar-value"
                x={labelWidth + scale(estimatePence) + 6}
                y={y + barHeight - 1.5}
              >
                {roughMoney(estimatePence)}
                {i === 0 && " estimated"}
              </text>
              <rect
                className="actual"
                x={labelWidth}
                y={y + barHeight + 2}
                width={scale(actualCostPence)}
                height={barHeight}
              />
              <text
                className="bar-value"
                x={labelWidth + scale(actualCostPence) + 6}
                y={y + 2 * barHeight + 1}
              >
                {roughMoney(actualCostPence)}
                {i === 0 && " spent"}
              </text>
            </g>
          );
        })}
        <line
          className="axis"
          x1={labelWidth}
          x2={labelWidth}
          y1={0}
          y2={height}
        />
      </svg>
    </div>
  );
}
