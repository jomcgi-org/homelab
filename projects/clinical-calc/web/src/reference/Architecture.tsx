type Node = {
  x: number;
  y: number;
  name: string;
  detail: [string, string?];
};

const WIDTH = 166;
const HEIGHT = 84;
const NODES: Node[] = [
  { x: 2, y: 20, name: "Gherkin specs", detail: ["specs/*.feature"] },
  { x: 2, y: 196, name: "Rust core", detail: ["rust/src", "exact fractions"] },
  {
    x: 262,
    y: 20,
    name: "Bazel native tests",
    detail: ["every scenario", "and safety rule"],
  },
  {
    x: 262,
    y: 196,
    name: "clinical_calc.wasm",
    detail: ["wasm32-", "unknown-unknown"],
  },
  {
    x: 506,
    y: 20,
    name: "Verification bundle",
    detail: ["JSON, only if", "all passed"],
  },
  {
    x: 262,
    y: -100,
    name: "Lean 4 proofs",
    detail: ["of a model", "of the engine"],
  },
  { x: 750, y: 108, name: "Vite static site", detail: ["web/dist"] },
  { x: 994, y: 108, name: "Chromium tests", detail: ["browser_test"] },
];
/** Each edge: its path, its verb and the place of the verb. */
const EDGES: [path: string, verb: string, x: number, y: number][] = [
  ["M168 62H258", "run by", 213, 52],
  ["M168 220 285 108", "tested by", 176, 158],
  ["M168 246H258", "compiled to", 213, 268],
  ["M428 62H502", "write", 465, 52],
  ["M672 62 770 104", "shown on", 742, 66],
  ["M428 -58 540 16", "recorded in", 532, -28],
  ["M428 238 770 196", "calculates in", 610, 240],
  ["M916 150H990", "run in", 953, 140],
];

/** From the clinical rules to the tested page, left to right. */
export function Architecture() {
  return (
    <figure className="figure">
      <figcaption id="architecture-claim">
        One Rust source gives both the checked results and the answers on the
        page
      </figcaption>
      {/* A phone scrolls the drawing sideways, so its words keep their size. */}
      <div
        className="scroll"
        role="region"
        aria-labelledby="architecture-claim"
        tabIndex={0}
      >
        <svg
          viewBox="0 -112 1162 412"
          role="img"
          aria-labelledby="architecture-claim architecture-text"
        >
          <desc id="architecture-text">
            The Gherkin specs and the Rust core go into the Bazel native tests,
            which write the verification bundle. The bundle also records the
            Lean 4 proofs of a model of the engine. The same Rust core is
            compiled to clinical_calc.wasm. The Vite static site shows the
            bundle and calculates with the WebAssembly file. Chromium tests open
            the site.
          </desc>
          <defs>
            <marker
              id="arrow"
              viewBox="0 0 8 8"
              refX="7"
              refY="4"
              markerWidth="8"
              markerHeight="8"
              orient="auto"
            >
              <path d="M0 0 8 4 0 8Z" className="arrow" />
            </marker>
          </defs>
          {EDGES.map(([path, verb, x, y]) => (
            <g key={verb}>
              <path d={path} className="edge" markerEnd="url(#arrow)" />
              <text x={x} y={y} className="verb">
                {verb}
              </text>
            </g>
          ))}
          {NODES.map(({ x, y, name, detail }) => (
            <g key={name}>
              <rect
                x={x}
                y={y}
                width={WIDTH}
                height={HEIGHT}
                rx="2"
                className="node"
              />
              <text x={x + WIDTH / 2} y={y + 28} className="name">
                {name}
              </text>
              {detail.map((line, index) => (
                <text
                  key={line}
                  x={x + WIDTH / 2}
                  y={y + 50 + index * 20}
                  className="detail"
                >
                  {line}
                </text>
              ))}
            </g>
          ))}
        </svg>
      </div>
    </figure>
  );
}
