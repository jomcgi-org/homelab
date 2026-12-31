import { useEffect, useRef, useState, type ReactNode } from "react";
import "./experiment-plots.css";

// Keep type and strokes at their CSS size as the available width changes.
// Astryx has no paired dot plot or branch diagram. Its chart wrapper needs
// inline styles, which the site's content security policy forbids.
function Drawing({
  height,
  label,
  children,
}: {
  height: number;
  label: string;
  children: (width: number) => ReactNode;
}) {
  const ref = useRef<SVGSVGElement>(null);
  const [width, setWidth] = useState(320);
  useEffect(() => {
    const observer = new ResizeObserver(([entry]) => {
      if (entry?.contentRect.width) setWidth(entry.contentRect.width);
    });
    observer.observe(ref.current!);
    return () => observer.disconnect();
  }, []);
  return (
    <svg
      ref={ref}
      className="experiment-drawing"
      role="img"
      aria-label={label}
      width="100%"
      height={height}
      viewBox={`0 0 ${width} ${height}`}
    >
      {children(width)}
    </svg>
  );
}

export type Sample = { name: string; base: number; trial?: number };

/** The first reading and its repeats stay on the same scale. */
export function PairedPlot({
  rows,
  domain,
  ticks,
  unit,
  reference,
  summary,
}: {
  rows: Sample[];
  domain: [number, number];
  ticks: number[];
  unit: string;
  reference: number;
  summary?: string;
}) {
  const label = rows
    .map(
      ({ name, base, trial }) =>
        `${name}: baseline ${base}${trial == null ? "" : `, patch ${trial}`}`,
    )
    .join(". ");
  return (
    <Drawing height={230} label={`${unit}. ${label}.`}>
      {(width) => {
        const x = (v: number) =>
          58 + ((width - 68) * (v - domain[0])) / (domain[1] - domain[0]);
        return (
          <>
            {ticks.map((tick) => (
              <g key={tick}>
                <line
                  x1={x(tick)}
                  x2={x(tick)}
                  y1="16"
                  y2="202"
                  className="experiment-grid"
                />
                <text
                  x={x(tick)}
                  y="222"
                  textAnchor="middle"
                  className="experiment-tick"
                >
                  {tick}
                </text>
              </g>
            ))}
            <text y="222" className="experiment-tick">
              {unit}
            </text>
            <line
              x1={x(reference)}
              x2={x(reference)}
              y1="10"
              y2="202"
              className="experiment-guide"
              strokeDasharray="3 4"
            />
            {summary && (
              <text
                x={width / 2}
                textAnchor="middle"
                y="181"
                className="experiment-key"
              >
                {summary}
              </text>
            )}
            {rows.map(({ name, base, trial }, i) => {
              const y = 34 + i * 48;
              return (
                <g key={name}>
                  <text y={y + (trial == null ? 5 : -2)}>{name}</text>
                  {trial != null && (
                    <text y={y + 15} className="experiment-key">
                      {trial < base ? "−" : "+"}
                      {Math.abs((trial / base - 1) * 100).toFixed(1)}%
                    </text>
                  )}
                  {trial != null && (
                    <line
                      className="experiment-path experiment-trace"
                      pathLength="1"
                      x1={x(base)}
                      x2={x(trial)}
                      y1={y}
                      y2={y}
                    />
                  )}
                  <circle
                    className="experiment-base"
                    cx={x(base)}
                    cy={y}
                    r="4"
                  />
                  <text textAnchor="middle" x={x(base)} y={y - 11}>
                    {base}
                  </text>
                  {trial != null && (
                    <>
                      <circle
                        className="experiment-dot"
                        cx={x(trial)}
                        cy={y}
                        r="5"
                      />
                      <text
                        className="experiment-key"
                        textAnchor="middle"
                        x={x(trial)}
                        y={y + 19}
                      >
                        {trial}
                      </text>
                    </>
                  )}
                </g>
              );
            })}
          </>
        );
      }}
    </Drawing>
  );
}

type Trial = {
  explorer: string;
  kept: boolean;
  result: string;
  before: number;
  best: number;
  measured?: number | undefined;
};

const rounded = (v: number) => Math.round(v).toLocaleString("en-US");

/** The two lanes identify the author. Only accepted commits move the line. */
export function BranchPlot({
  trials,
  step,
}: {
  trials: Trial[];
  step: number;
}) {
  const first = trials[0]!.before;
  const last = trials[trials.length - 1]!.best;
  const current = trials[step]!;
  const authors = [...new Set(trials.map((t) => t.explorer))];
  const label = trials
    .slice(0, step + 1)
    .map(
      ({ explorer, result, measured }, i) =>
        `Trial ${i + 1}, ${explorer}. ${result}${measured == null ? "" : ` at ${measured} cycles`}.`,
    )
    .join(" ");
  return (
    <Drawing
      height={252}
      label={`Estimated cycles per request. Baseline ${first}. ${label} Best so far ${current.best}.`}
    >
      {(width) => {
        const x = (i: number) => 36 + ((width - 48) * (i + 1)) / trials.length;
        const y = (v: number) => 36 + ((first - v) * 110) / (first - last);
        const path = (i: number) =>
          `M${x(i - 1)} ${y(trials[i]!.before)} L${x(i)} ${y(trials[i]!.best)}`;
        const row = (i: number) => 199 + i * 23;
        return (
          <>
            <text x={x(-1)} y="20" className="experiment-key">
              {rounded(first)} cycles
            </text>
            {current.best !== last && (
              <text
                x={width - 4}
                y="170"
                textAnchor="end"
                className="experiment-key"
              >
                {rounded(last)}
              </text>
            )}
            {[60000, 45000, 30000].map((tick) => (
              <g key={tick}>
                <text y={y(tick) + 4} className="experiment-tick">
                  {tick / 1000}k
                </text>
                <line
                  className="experiment-grid"
                  x1={x(-1)}
                  x2={width}
                  y1={y(tick)}
                  y2={y(tick)}
                />
              </g>
            ))}
            {authors.map((author, i) => (
              <g key={author}>
                <line
                  className="experiment-grid"
                  x1={x(-1)}
                  x2={width}
                  y1={row(i)}
                  y2={row(i)}
                />
                <text y={row(i) + 4}>{author}</text>
              </g>
            ))}
            <text y="248">Trial</text>
            <line
              className="experiment-guide experiment-cursor"
              x1={x(step)}
              x2={x(step)}
              y1="36"
              y2="231"
              strokeDasharray="3 4"
            />
            <path
              className="experiment-guide"
              d={trials.map((_, i) => path(i)).join(" ")}
            />
            <circle
              className="experiment-base"
              cx={x(-1)}
              cy={y(first)}
              r="4"
            />
            {trials.map(({ explorer, best, kept, measured }, i) => {
              const cy = row(authors.indexOf(explorer));
              return (
                <g key={i}>
                  <text
                    y="248"
                    x={x(i)}
                    textAnchor="middle"
                    className={
                      i === step ? "experiment-key" : "experiment-tick"
                    }
                  >
                    {i + 1}
                  </text>
                  <g className="experiment-reveal" opacity={i <= step ? 1 : 0}>
                    <path
                      className="experiment-path experiment-trace"
                      pathLength="1"
                      d={path(i)}
                    />
                    {kept ? (
                      <>
                        <circle
                          className="experiment-dot"
                          cx={x(i)}
                          cy={y(best)}
                          r="4"
                        />
                        <circle
                          className="experiment-dot"
                          cx={x(i)}
                          cy={cy}
                          r="4"
                        />
                      </>
                    ) : (
                      <>
                        <path
                          className="experiment-cross"
                          d={`M${x(i) - 4} ${cy - 4} l8 8 m0 -8 l-8 8`}
                        />
                        {measured != null && (
                          <circle
                            className="experiment-base"
                            cx={x(i)}
                            cy={y(measured)}
                            r="4"
                          />
                        )}
                      </>
                    )}
                  </g>
                </g>
              );
            })}
            <circle
              className="experiment-dot experiment-cursor"
              r="5"
              cx={x(step)}
              cy={y(current.best)}
            />
            <text
              x={x(step)}
              y={y(current.best) - 14}
              textAnchor={step >= trials.length - 2 ? "end" : "middle"}
              className="experiment-key"
            >
              {rounded(current.best)}
            </text>
          </>
        );
      }}
    </Drawing>
  );
}

export function BoundaryPlot({ live }: { live: boolean }) {
  const parts = live
    ? [
        "A · Offline candidate",
        "Cannot read /var, the rubric or answers",
        "Writes prompts.json only",
        "B · Image runner",
        "Calls the model in one sandbox per PR",
        "Broker settles each charge",
        "Controller reads cost per PR",
      ]
    : [
        "Explorer",
        "Edits only the listed source files",
        "Submits a patch",
        "Offline evaluator",
        "Locked tests · INVARIANTS.yaml · TLA+",
        "Runs Gate 2 if Gate 1 passes",
        "Controller compares paired runs",
      ];
  return (
    <Drawing height={272} label={parts.join(". ")}>
      {(width) => {
        const mid = width / 2;
        return (
          <>
            {[2, 118].map((y, i) => (
              <g key={y}>
                <rect
                  className="experiment-wall"
                  data-active={live === (i === 1)}
                  x="2"
                  y={y}
                  width={width - 4}
                  height="65"
                  rx="2"
                />
                <text
                  className="experiment-key"
                  x={mid}
                  textAnchor="middle"
                  y={y + 25}
                >
                  {parts[i * 3]}
                </text>
                <text x={mid} textAnchor="middle" y={y + 47}>
                  {parts[i * 3 + 1]}
                </text>
              </g>
            ))}
            {[67, 183].map((y, i) => (
              <g key={y}>
                <path
                  className="experiment-path"
                  d={`M${mid} ${y} v12 m0 24 v13 m-5 -6 l5 6 5 -6`}
                />
                <text x={mid} textAnchor="middle" y={y + 30}>
                  {parts[2 + i * 3]}
                </text>
              </g>
            ))}
            <text
              x={mid}
              y="256"
              className="experiment-key"
              textAnchor="middle"
            >
              {parts[6]}
            </text>
          </>
        );
      }}
    </Drawing>
  );
}
