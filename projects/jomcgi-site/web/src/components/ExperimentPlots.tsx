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

/** A solid line follows commits. Dashed lines show a note and a rebase. */
export function BranchPlot({ step }: { step: number }) {
  const notes = [
    "A and B branch from best_sha.",
    "A shares a dead end with B on ate-mesh.",
    "A wins the paired runs.",
    "B rebases onto A and repeats both gates.",
    "The combined branch opens one PR.",
  ];
  return (
    <Drawing height={230} label={notes.slice(0, step + 1).join(" ")}>
      {(width) => {
        const start = 14,
          split = width * (step === 0 ? 0.82 : step === 1 ? 0.48 : 0.3),
          win = width * (step === 2 ? 0.82 : 0.56),
          join = width * 0.76,
          end = width - 13;
        return (
          <>
            <path
              d={`M${start} 113 C${split - 30} 113 ${split - 45} 48 ${split} 48 M${start} 113 C${split - 30} 113 ${split - 45} 178 ${split} 178`}
              className="experiment-guide"
            />
            <text x="0" y="80">
              best_sha
            </text>
            <text x="0" y="148">
              Branch
            </text>
            <circle className="experiment-base" cx={start} cy="113" r="5" />
            {[48, 178].map((y, i) => (
              <g key={y}>
                <circle className="experiment-base" cx={split} cy={y} r="5" />
                <text textAnchor="middle" x={split} y={i ? 201 : 30}>
                  Explorer {i ? "B" : "A"}
                </text>
              </g>
            ))}
            <g className="experiment-reveal" opacity={step >= 1 ? 1 : 0}>
              <path
                className="experiment-guide"
                d={`M${split} 57 V169 m-5 -7 l5 7 5 -7`}
                strokeDasharray="4 3"
              />
              <text x={split + 10} y="105">
                Share dead end
              </text>
              <text x={split + 10} y="124">
                on ate-mesh
              </text>
            </g>
            <g className="experiment-reveal" opacity={step >= 2 ? 1 : 0}>
              <path
                className="experiment-path experiment-trace"
                pathLength="1"
                d={`M${split + 6} 48 H${win}`}
              />
              <circle className="experiment-dot" cx={win} cy="48" r="6" />
              <text x={win} y="30" textAnchor="middle">
                Confirm A
              </text>
              <text x={win} y="72" textAnchor="middle">
                new best_sha
              </text>
            </g>
            <g className="experiment-reveal" opacity={step >= 3 ? 1 : 0}>
              <path
                className="experiment-guide"
                d={`M${split + 6} 178 H${win} C${join} 178 ${join - 32} 48 ${join} 48`}
                strokeDasharray="4 4"
              />
              <path
                className="experiment-path experiment-trace"
                pathLength="1"
                d={`M${win} 48 H${join}`}
              />
              <circle className="experiment-dot" cx={join} cy="48" r="6" />
              <text x={join} y="30" textAnchor="middle">
                B
              </text>
              <text x={win} y="201">
                Rebase B
              </text>
            </g>
            <g className="experiment-reveal" opacity={step >= 4 ? 1 : 0}>
              <path
                className="experiment-path experiment-trace"
                pathLength="1"
                d={`M${join} 48 H${end}`}
              />
              <circle className="experiment-dot" cx={end} cy="48" r="6" />
              <text x={width} y="30" textAnchor="end">
                Open PR
              </text>
            </g>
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
