import { type Strokes, useDraw } from "@homelab/design-system-react";
import { formatClock, formatDate } from "./data";
import { scaleOf, type Way } from "./way";

/** The time from one mark of the draw to the next, and the time of a mark. The
 * longest way draws in 1,000 ms. */
const beat = 70;
const mark = 160;

const strokes: Strokes = (part, { out }) =>
  [...part.querySelectorAll<SVGElement>("[data-step]")].map((each) => {
    const { step, grows } = each.dataset;
    const isLine = grows === "x" || grows === "y";
    return {
      mark: each,
      frames: isLine
        ? { transform: [`scale${grows.toUpperCase()}(0)`, "none"] }
        : { transform: ["scale(0)", "none"] },
      time: isLine ? beat : mark,
      // The line goes down to its row, then along it to the mark.
      delay: Math.max(
        0,
        Number(step) * beat - (isLine ? (grows === "y" ? beat : beat / 2) : 0),
      ),
      easing: out,
    };
  });

/** The clock of a step. The day stands with it when the day is another one. */
const clock = (at: string, before?: string) => {
  const time = formatClock(at).replace(/ UTC$/, "");
  return before && formatDate(before) === formatDate(at)
    ? time.slice(time.indexOf(",") + 2)
    : time;
};

/** The way of an issue: one row for each step, and its place in time from the
 * opening to the merge. The marks are those of the unit plot. An answer keeps the
 * ink of its row. */
export function WayPlot({ way }: { way: Way }) {
  const start = Date.parse(way.from);
  const span = Math.max(1, Date.parse(way.to) - start);
  const at = (time: string) => (100 * (Date.parse(time) - start)) / span;
  const { steps } = way;
  const scale = [{ label: "0", share: 0 }, ...scaleOf(way)];
  const row = 100 / steps.length;
  const middle = (i: number) => (i + 0.5) * row;
  const percent = (value: number) => `${Number(value.toFixed(2))}%`;
  return (
    <div className="issue-way" ref={useDraw<HTMLDivElement>(strokes)}>
      {/* A table with the layout of a grid can lose its roles in a browser. */}
      <table className="way-steps" role="table">
        <caption>The steps of {way.key}, in UTC</caption>
        <thead role="rowgroup">
          <tr role="row">
            <th role="columnheader">Step</th>
            <th role="columnheader">Start</th>
          </tr>
        </thead>
        <tbody role="rowgroup">
          {steps.map(({ kind, name, note, from }, i) => (
            <tr key={i} role="row" data-kind={kind}>
              <th role="rowheader">{name}</th>
              <td role="cell">
                <time dateTime={from}>{clock(from, steps[i - 1]?.from)}</time>
                {note && `, ${note}`}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <div className="way-track">
        <svg aria-hidden="true" width="100%" height="100%">
          {scale.map(({ label, share }) => (
            <line
              key={label}
              className="way-scale"
              x1={percent(100 * share)}
              x2={percent(100 * share)}
              y1="0"
              y2="100%"
            />
          ))}
          {steps.map(({ from }, i) => {
            const before = steps[i - 1];
            if (!before) return null;
            const [x, y] = [at(before.to), middle(i)];
            return (
              <g key={i} className="way-line">
                <line
                  data-step={i}
                  data-grows="y"
                  x1={percent(x)}
                  x2={percent(x)}
                  y1={percent(middle(i - 1))}
                  y2={percent(y)}
                />
                <line
                  data-step={i}
                  data-grows="x"
                  x1={percent(x)}
                  x2={percent(at(from))}
                  y1={percent(y)}
                  y2={percent(y)}
                />
              </g>
            );
          })}
          {steps.map(({ kind, from, to }, i) => {
            const width = at(to) - at(from);
            // A short step is a square, as wide as the others.
            const isBar = width > 4;
            return (
              <g key={i} transform={`translate(${isBar ? 0 : -6} -6)`}>
                <rect
                  className="way-mark"
                  data-mark="row"
                  data-index={i}
                  data-kind={kind}
                  data-step={i}
                  data-grows={isBar ? "x" : undefined}
                  x={percent(at(from))}
                  y={percent(middle(i))}
                  width={isBar ? percent(width) : 12}
                  height={12}
                />
              </g>
            );
          })}
        </svg>
        <svg className="way-times" aria-hidden="true" width="100%">
          {scale.map(({ label, share }) => (
            <text
              key={label}
              x={percent(100 * share)}
              y="1.2em"
              textAnchor={
                share < 0.06 ? "start" : share > 0.98 ? "end" : "middle"
              }
            >
              {label}
            </text>
          ))}
        </svg>
      </div>
    </div>
  );
}
