import { Fragment } from "react";
import post from "virtual:blog/perf-loop";
import { BlogPost } from "./blog-post";
import {
  BoundaryRows,
  Contract,
  ExperimentFigure,
  NoisePlot,
  Scorecard,
  To,
  TrialLedger,
  type LedgerTrial,
} from "./components/ExperimentPlots";
import "./perf-loop.css";

const REPO = "https://github.com/jomcgi-org/homelab";
const PR_NUMBER = 11294;
const PR = `${REPO}/pull/${PR_NUMBER}`;
const RFC = `${REPO}/blob/main/docs/rfc-004-verification-guided-optimization.md`;
const CONTRACT = "projects/factory/discord/render/experiment.yaml";

// The blog renderer supplies the trusted HTML. A passage is a heading with its
// text, and it stays whole beside or above its figure.
const passages = new Map(
  post.html
    .split(/(?=<h2 )/)
    .map((html, i) => [post.toc[i - 1]?.id ?? "intro", html]),
);

function Prose({ id, className }: { id: string; className?: string }) {
  return (
    <div
      className={className ? `blog-passage ${className}` : "blog-passage"}
      dangerouslySetInnerHTML={{ __html: passages.get(id)! }}
    />
  );
}

export function PostPerfLoopPage() {
  return (
    <BlogPost post={post}>
      <div id="post-body" className="blog-prose perf-loop">
        <section className="post-spread">
          <Prose id="intro" />
          <Result />
        </section>
        <section className="post-spread">
          <Prose id="how-it-works" />
          <ContractFile />
        </section>
        <Trials />
        <section className="post-spread">
          <Prose id="what-i-can-run-it-on" />
          <Targets />
        </section>
        <Sandboxes />
        <section className="post-spread">
          <Prose id="a-microsecond-off-envoys-fast-path" />
          <Noise />
        </section>
        <Prose id="whats-next" className="perf-next" />
      </div>
    </BlogPost>
  );
}

const pr = <a href={PR}>PR #{PR_NUMBER}</a>;

function Result() {
  return (
    <ExperimentFigure
      claim="Cycles fell 57.4%; wall time fell only 26.9%"
      source={<>{pr} · Rust fast path of the Envoy module, for each request</>}
    >
      <Scorecard
        before="Baseline, 100%"
        after="After five kept trials"
        scores={[
          {
            metric: "fast_path_est_cycles",
            role: "primary",
            before: "71,475",
            after: "30,443",
            delta: "−57.4%",
            share: 42.6,
            key: true,
          },
          {
            metric: "fast_path_ns",
            role: "guard, 5% limit",
            before: "3.58",
            after: "2.62 µs",
            delta: "−26.9%",
            share: 73.1,
          },
          {
            metric: "fast_path_allocs",
            role: "guard, 0% limit",
            before: "49.8",
            after: "27.2",
            delta: "−45.5%",
            share: 54.5,
          },
        ]}
        note="Cachegrind has no SHA extensions, so hashing weighs more than on hardware."
      />
    </ExperimentFigure>
  );
}

const clauses = [
  {
    code: `editable_paths:
  - projects/factory/discord/render/src/chart.rs
  - projects/factory/discord/render/src/table.rs
  - projects/factory/discord/render/src/theme.rs`,
    note: "An explorer may edit these files and no others.",
  },
  {
    code: `immutable_paths:
  - projects/factory/discord/render/experiment.yaml
  - projects/factory/discord/render/evaluator
  - projects/factory/discord/render/goldens
  # 17 more`,
    note: "Locked: the contract, the evaluator and the expected output.",
  },
  {
    code: `correctness_gate:
  timeout_s: 900
  checks:
    - { name: unit, cmd: /opt/…/gate unit }
    - { name: verify, cmd: /opt/…/gate verify }`,
    note: "Gate 1. Each check must pass before a benchmark runs.",
  },
  {
    code: `benchmark_gate:
  cmd: /opt/…/gate microbench
  metric: render_est_cycles
  direction: min
  min_delta_pct: 2
  confirm_runs: 3`,
    note: "Gate 2. One metric, a 2% threshold and 3 confirm runs.",
  },
  {
    code: `  guard_metrics:
    - { metric: render_ns, max_regression_pct: 5 }
    - { metric: render_allocs, max_regression_pct: 0 }`,
    note: "Guards, inside benchmark_gate. Wall time may slip 5%, allocations not at all.",
  },
  {
    code: `execution:
  max_parallel_explorers: 2
  max_trials: 12
  plateau_limit: 4
  max_wall_clock_h: 4
  budget_microdollars: 15000000`,
    note: "Stop limits: trials, a plateau, hours and a budget of $15.",
  },
];

function ContractFile() {
  return (
    <ExperimentFigure
      claim="One file points the loop at a target"
      source={
        <>
          <a href={`${REPO}/blob/main/${CONTRACT}`}>{CONTRACT}</a> · abridged
        </>
      }
    >
      <Contract clauses={clauses} />
    </ExperimentFigure>
  );
}

const GATES = ["Applies", "Gate 1", "Gate 2 cycles", "Guards"];
const trials: LedgerTrial[] = [
  {
    explorer: "e1",
    idea: "Cache verified bearer tokens behind a SipHash tag",
    measured: 42913.1,
  },
  {
    explorer: "e2",
    idea: "Started on the baseline; trial 1 landed first",
    stop: { gate: 0, word: "conflict" },
  },
  {
    explorer: "e1",
    idea: "Cache verified session cookies the same way",
    measured: 40188.5,
  },
  {
    explorer: "e2",
    idea: "Cut cycles 7.1% but slowed fast_path_ns",
    stop: { gate: 3, word: "wall time" },
    measured: 37344.2,
  },
  {
    explorer: "e1",
    idea: "Borrow the cached principal; write traceparent without format!",
    measured: 35292.8,
  },
  {
    explorer: "e2",
    idea: "Trial 5 landed before it was graded",
    stop: { gate: 0, word: "conflict" },
  },
  {
    explorer: "e2",
    idea: "Rebuilt on trial 5: share one Arc<Identity>",
    measured: 32501.9,
  },
  {
    explorer: "e1",
    idea: "Zero-alloc JSON iss visitor and a keyed polynomial hash",
    measured: 30443.3,
  },
  {
    explorer: "e1",
    idea: "A custom map hash",
    stop: { gate: 1, word: "conformance" },
  },
];

function Trials() {
  return (
    <ExperimentFigure
      className="perf-wide"
      claim="Nine patches, five kept: two conflicts, one slow patch, one failed check"
      source={
        <>{pr} · fast_path_est_cycles for each request, on a scale from zero</>
      }
    >
      <TrialLedger
        className="perf-trials"
        gates={GATES}
        baseline={71474.9}
        trials={trials}
        tally={
          <>
            9 submitted · 7 applied · 6 correct · 5 kept <To /> 1 PR · stopped
            on budget
          </>
        }
      />
    </ExperimentFigure>
  );
}

const targets = [
  {
    name: "discord/render",
    gate: "unit, verify",
    metric: "render_est_cycles",
    guards: ["render_ns", "render_allocs"],
  },
  {
    name: "egress-scan",
    gate: "unit: no missed secret, no false find",
    metric: "scan_est_cycles",
    guards: ["scan_ns", "scan_allocs", "scan_alloc_bytes"],
  },
  {
    name: "v2/worker/review",
    gate: "unit, replay of 20 PRs",
    metric: "review_prompt_tokens_per_pr",
    guards: ["review_prompt_bytes_per_pr", "review_stage_allocs"],
  },
  {
    name: "reviewer/eval",
    gate: "unit, live replay of 14 PRs (holdout staged)",
    metric: "microdollars_per_pr",
    guards: ["control_false_blocks"],
  },
];

/** A name of code that can break after an underscore or a slash. */
const Name = ({ children }: { children: string }) => (
  <code>
    {children.split(/(?<=[_/])/).map((part, i) => (
      <Fragment key={i}>
        {i > 0 && <wbr />}
        {part}
      </Fragment>
    ))}
  </code>
);

function Targets() {
  return (
    // The rows stack on a phone. A role keeps each part a part of a table there.
    <table className="perf-targets" role="table">
      <thead role="rowgroup">
        <tr role="row">
          <th role="columnheader">Target</th>
          <th role="columnheader">Gate 1</th>
          <th role="columnheader">Gate 2 metric</th>
          <th role="columnheader">Guards</th>
        </tr>
      </thead>
      <tbody role="rowgroup">
        {targets.map(({ name, gate, metric, guards }) => (
          <tr role="row" key={name}>
            <th role="rowheader">
              <code>{name}</code>
            </th>
            <td role="cell" data-label="Gate 1">
              {gate}
            </td>
            <td role="cell" data-label="Gate 2 metric">
              <Name>{metric}</Name>
            </td>
            <td role="cell" data-label="Guards">
              {guards.map((guard) => (
                <Name key={guard}>{guard}</Name>
              ))}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function Sandboxes() {
  return (
    <ExperimentFigure
      className="perf-wide"
      claim="A patch goes in; only a score comes out"
      source={
        <>
          <a href={RFC}>RFC 4</a> · the sandboxes of the two kinds of evaluator
        </>
      }
    >
      <BoundaryRows
        rows={[
          {
            name: (
              <>
                Offline: <code>discord/render</code>, <code>egress-scan</code>,{" "}
                <code>v2/worker/review</code>
              </>
            ),
            parts: [
              { name: "Explorer sandbox", detail: "edits the listed files" },
              {
                name: "Evaluator, no network",
                detail: "locked tests, INVARIANTS.yaml, TLA+",
              },
              { name: "Controller", detail: "compares paired runs" },
            ],
            crossings: ["patch", "score"],
          },
          {
            name: (
              <>
                Live model replay: <code>reviewer/eval</code>
              </>
            ),
            parts: [
              {
                name: "Candidate, offline",
                detail: "cannot read the rubric or the answers",
              },
              { name: "Image runner", detail: "14 PRs, one sandbox each" },
              {
                name: "Controller",
                detail: "rubric (0 misses) and cost per PR",
              },
            ],
            crossings: ["prompts.json", "live model via broker"],
          },
        ]}
      />
    </ExperimentFigure>
  );
}

function Noise() {
  return (
    <ExperimentFigure
      claim="Loopback flipped −18.6% to +9.0%; Cachegrind repeated 152,189.1 six times"
      source={
        <>
          <a href={RFC}>RFC 4</a> · change from the baseline of each row in % ·
          loopback 29 Dec 2026, Cachegrind 30 Dec 2026 · Cachegrind rows use
          probe patches, not explorer trials
        </>
      }
    >
      <NoisePlot
        domain={[-22, 18]}
        ticks={[-20, -10, 0, 10]}
        axis="Change from own baseline"
        groups={[
          {
            name: "Loopback p99, whole proxy request",
            rows: [
              {
                name: "Baseline, 3 runs",
                label: "Loopback baseline, 3 runs: −7.2%, 0% and +7.1%",
                baseline: true,
                dots: [
                  { at: -7.2, label: "−7.2%", side: "left" },
                  { at: 0 },
                  { at: 7.1, label: "+7.1%" },
                ],
              },
              {
                name: "Pilot trial 4, first run",
                label: "Pilot trial 4, first run: −18.6%",
                dots: [{ at: -18.6, label: "−18.6%", key: true }],
              },
              {
                name: "Pilot trial 4, 3 paired runs",
                label:
                  "Pilot trial 4, 3 paired runs: −7.6%, +9.0% and +12.8%, median +9.0%",
                dots: [
                  { at: -7.6, label: "−7.6%", side: "left" },
                  { at: 9, label: "median +9.0%", side: "left", key: true },
                  { at: 12.8, label: "+12.8%" },
                ],
              },
            ],
          },
          {
            name: "Cachegrind estimated cycles, Rust fast path",
            rows: [
              {
                name: "Baseline, 6 runs",
                label: "Cachegrind baseline, 6 runs: 0% in each run",
                baseline: true,
                dots: [{ at: 0, label: "×6 identical", key: true }],
              },
              {
                name: "Unused function added",
                label: "Unused function added: +0.09%",
                dots: [{ at: 0.09, label: "+0.09%" }],
              },
              {
                name: (
                  <>
                    Batch <code>getrandom</code>
                  </>
                ),
                label: "Batch getrandom: −6.3%",
                dots: [{ at: -6.3, label: "−6.3%", side: "left" }],
              },
              {
                name: (
                  <>
                    <code>hex()</code> without <code>format!</code>
                  </>
                ),
                label: "hex() without format!: −8.2%",
                dots: [{ at: -8.2, label: "−8.2%", side: "left" }],
              },
            ],
          },
        ]}
      />
    </ExperimentFigure>
  );
}
