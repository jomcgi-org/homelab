import { Fragment } from "react";
import { VStack } from "@astryxdesign/core/Layout";
import post from "virtual:blog/perf-loop";
import { BlogPost } from "./blog-post";
import {
  BoundaryPlot,
  BranchPlot,
  PairedPlot,
} from "./components/ExperimentPlots";
import "./perf-loop.css";

const run = "how-it-works";
const boundary = "what-i-can-run-it-on";
const envoy = "a-microsecond-off-envoys-fast-path";
const source =
  "https://github.com/jomcgi-org/homelab/blob/main/docs/rfc-004-verification-guided-optimization.md";

// Insert each static figure under the heading that introduces it.
const passages = post.html.split(/(?=<h2 )/).map((html, index) => ({
  html,
  id: post.toc[index - 1]?.id ?? "intro",
}));

export function PostPerfLoopPage() {
  return (
    <BlogPost post={post}>
      <div id="post-body" className="blog-prose">
        {passages.map(({ id, html }) => (
          <Fragment key={id}>
            <div
              className="blog-passage"
              dangerouslySetInnerHTML={{ __html: html }}
            />
            {id === run && <EnvoyRun />}
            {id === boundary && <Evaluators />}
            {id === envoy && <LoopbackPilot />}
          </Fragment>
        ))}
      </div>
    </BlogPost>
  );
}

const pr = 11294;
const original = 71474.9;
const trials = [
  {
    explorer: "e1",
    result: "Kept",
    cycles: 42913.1,
    note: "Cache verified bearer tokens behind a SipHash tag",
  },
  {
    explorer: "e2",
    result: "Rebase conflict",
    note: "Started on baseline; outpaced by trial 1",
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 40188.5,
    note: "Cache verified session cookies the same way",
  },
  {
    explorer: "e2",
    result: "Wall time regressed",
    cycles: 37344.2,
    note: "Cut cycles 7.1% (open dot) but failed fast_path_ns guard",
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 35292.8,
    note: "Borrow cached principal and write traceparent without format!",
  },
  {
    explorer: "e2",
    result: "Rebase conflict",
    note: "Outpaced by trial 5 before grading",
  },
  {
    explorer: "e2",
    result: "Kept",
    cycles: 32501.9,
    note: "Rebuilt on trial 5: share one Arc<Identity> (~9 fewer allocs)",
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 30443.3,
    note: "Zero-alloc JSON iss visitor and keyed polynomial hash",
  },
  {
    explorer: "e1",
    result: "Failed Gate 1",
    note: "Custom map hash broke conformance before benchmarking",
  },
] as const;

let best = original;
const runLog = trials.map((trial) => {
  const before = best;
  const kept = trial.result === "Kept";
  const measured = "cycles" in trial ? trial.cycles : undefined;
  if (kept) best = trial.cycles;
  return { ...trial, before, best, kept, measured };
});

function EnvoyRun() {
  return (
    <figure className="perf-figure" aria-labelledby={run}>
      <VStack gap={4}>
        <BranchPlot trials={runLog} />
        <ol className="perf-trials">
          {runLog.map((trial, i) => (
            <li key={i} data-kept={trial.kept}>
              <span className="perf-trial-id">
                {i + 1} · {trial.explorer}
              </span>
              <span className="perf-trial-result">
                {trial.kept
                  ? `−${((1 - trial.measured! / trial.before) * 100).toFixed(1)}%`
                  : trial.result}
              </span>
              <span>{trial.note}</span>
            </li>
          ))}
        </ol>
        <figcaption className="perf-source">
          <a href={`https://github.com/jomcgi-org/homelab/pull/${pr}`}>
            PR #{pr}
          </a>{" "}
          · 5 of 9 kept · 71,475 to 30,443 estimated cycles (−57.4%) · 3.58 µs
          to 2.62 µs wall time (−26.9%) · 49.8 to 27.2 allocations (−45.5%).
          Solid dots are kept commits, crosses are dropped, and the open dot on
          trial 4 is a cycle win rejected by the wall-time guard.
        </figcaption>
      </VStack>
    </figure>
  );
}

function Evaluators() {
  return (
    <figure className="perf-figure" aria-labelledby={boundary}>
      <div className="perf-columns">
        <VStack gap={3} className="perf-panel">
          <h3>Offline benchmarks</h3>
          <BoundaryPlot live={false} />
          <p className="perf-source">
            <code>discord/render</code>, <code>egress-scan</code>, and{" "}
            <code>v2/worker/review</code> run without a network. Explorers
            cannot touch tests, TLA+ specs, or the evaluator, and all A/B pairs
            run in one turn on one host.
          </p>
        </VStack>
        <VStack gap={3} className="perf-panel">
          <h3>Live model replay</h3>
          <BoundaryPlot live={true} />
          <p className="perf-source">
            <code>reviewer/eval</code> splits into two compartments. Candidate
            code runs offline and only writes <code>prompts.json</code>; the
            image runner tests 14 PRs against a live model and bills each A/B
            arm in its own turn.
          </p>
        </VStack>
      </div>
    </figure>
  );
}

const loopbackRows = [
  { name: "Trial 4", base: 4854, trial: 3951 },
  { name: "Pair 1", base: 5458, trial: 5043 },
  { name: "Pair 2", base: 4842, trial: 5279 },
  { name: "Pair 3", base: 5003, trial: 5641 },
];

function LoopbackPilot() {
  return (
    <figure className="perf-figure" aria-labelledby={envoy}>
      <VStack gap={3}>
        <PairedPlot
          rows={loopbackRows}
          domain={[3750, 5850]}
          ticks={[4000, 4500, 5000, 5500]}
          reference={4854}
          unit="µs"
        />
        <figcaption className="perf-source">
          <a href={source}>First Envoy pilot</a> · Loopback p99 in µs · 29 Dec
          2026. Open dots are baseline (4,854 µs dashed median across 5,198,
          4,854, and 4,505 µs); solid dots are trial 4. Single pass looked
          −18.6% faster, then came back +9.0% slower at the paired median (0 PRs
          opened).
        </figcaption>
      </VStack>
    </figure>
  );
}
