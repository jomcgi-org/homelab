import { Fragment } from "react";
import { Button } from "@astryxdesign/core/Button";
import post from "virtual:blog/perf-loop";
import { BlogPost } from "./blog-post";
import {
  Code,
  LoopDiagram,
  MetricStrip,
  NoiseChart,
  OptFigure,
} from "./components/PerfLoopFigures";
import { RatchetChart, type RatchetTrial } from "./components/RatchetChart";
import "./perf-loop.css";

const REPO = "https://github.com/jomcgi-org/homelab";
const PR_NUMBER = 11294;
const PR = `${REPO}/pull/${PR_NUMBER}`;
const RFC = `${REPO}/blob/main/docs/rfc-004-verification-guided-optimization.md`;

const EXPLORER = "/factory/experiments";
/** The run of the first figure, in the experiment explorer. */
const RUN = `${EXPLORER}/HOME-2806-c0b94954e6d2`;

// The blog renderer supplies the trusted HTML. A passage is a heading with its
// text, and it stays whole beside or above its figure.
const passages = new Map(
  post.html.split(/(?=<h[23] )/).map((html, i) => [post.toc[i]?.id, html]),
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
    <BlogPost post={post} tagsAtEnd>
      <div id="post-body" className="blog-prose perf-loop">
        <Ratchet />
        <Prose id="how-it-works" className="perf-method" />
        <Loop />
        <section className="post-spread">
          <Prose id="what-i-can-run-it-on" />
          <Targets />
        </section>
        <section className="post-spread">
          <Prose id="a-microsecond-off-envoys-fast-path" />
          <Noise />
        </section>
        <Prose id="what-shipped" className="perf-columns" />
        <Prose id="whats-next" className="perf-columns" />
        <div className="perf-ways">
          <Button label="View the featured run" variant="primary" href={RUN} />
          <Button label="Browse all experiments" href={EXPLORER} />
        </div>
      </div>
    </BlogPost>
  );
}

const pr = <a href={PR}>PR #{PR_NUMBER}</a>;
const rfc = <a href={RFC}>RFC 4</a>;

// The trials of the run, as its ledger has them. They are here, so the article
// needs no request.
const BASELINE = 71474.9;
const trials: RatchetTrial[] = [
  {
    value: 42913.1,
    kept: true,
    label: "bearer cache",
    detail: "bearer token cache",
  },
  { label: "conflict", detail: "rebase conflict" },
  {
    value: 40188.5,
    kept: true,
    label: "cookie cache",
    detail: "session cookie cache",
  },
  { value: 37344.2, label: "wall-time guard", detail: "wall-time guard" },
  {
    value: 35292.8,
    kept: true,
    label: "borrow",
    detail: "borrow the principal",
  },
  { label: "conflict", detail: "rebase conflict" },
  {
    value: 32501.9,
    kept: true,
    label: <Code>{"Arc<Identity>"}</Code>,
    detail: "share one `Arc<Identity>`",
  },
  {
    value: 30443.3,
    kept: true,
    label: "JSON + hash",
    detail: "zero-alloc JSON + hash",
  },
  { label: "Gate 1", detail: "failed Gate 1 conformance" },
];

function Ratchet() {
  return (
    <OptFigure
      className="perf-wide"
      claim={
        <>
          Five of nine patches ratcheted the fast path from 71,475 to 30,443
          cycles: <em>−57.4%</em>
        </>
      }
      action={{ name: "View this experiment", href: RUN }}
      source={
        <>
          {pr} · Rust fast path of the Envoy module · estimated cycles for each
          request, on a scale from zero · 30 Dec 2026 · 9 trials, stopped on
          budget
        </>
      }
    >
      <MetricStrip
        metrics={[
          {
            name: "est. cycles",
            before: "71,475",
            after: "30,443",
            delta: "−57.4%",
          },
          {
            name: "wall time",
            before: "3.58",
            after: "2.62 µs",
            delta: "−26.9%",
          },
          { name: "allocs", before: "49.8", after: "27.2", delta: "−45.5%" },
        ]}
        note="Cachegrind has no SHA extensions, so hashing weighs more than on hardware."
      />
      <RatchetChart
        metric="est. cycles per request"
        unit="cycles"
        baseline={BASELINE}
        trials={trials}
        total="−57.4%"
        run={RUN}
        label={
          "Estimated cycles of the fast path after each of nine trials, on a " +
          "scale from zero. The baseline is 71,475. Five patches were kept: " +
          "trial 1 at 42,913 (bearer SipHash cache), trial 3 at 40,189 " +
          "(cookie cache), trial 5 at 35,293 (borrow principal), trial 7 at " +
          "32,502 (shared Arc of Identity) and trial 8 at 30,443 (zero-alloc " +
          "JSON and polynomial hash), 57.4% under the baseline. Trial 4 " +
          "measured 37,344, 7.1% under trial 3, and the wall-time guard " +
          "rejected it, so the best value stayed at 40,189. Trials 2 and 6 " +
          "had a rebase conflict. Trial 9 failed the conformance check of " +
          "Gate 1."
        }
      />
    </OptFigure>
  );
}

function Loop() {
  return (
    <OptFigure
      className="perf-wide"
      claim="Explorers never grade their own patches: two locked gates decide what ratchets"
      source={
        <>
          {rfc} · <code>ExperimentWorkflow</code> on <code>main</code>
        </>
      }
    >
      <LoopDiagram />
    </OptFigure>
  );
}

/** The targets. Only one with a public run has a link to the explorer. */
const targets = [
  {
    title: "Envoy auth module",
    name: "envoy-module",
    gate: "unit conformance, loom, Envoy, TLA+",
    metric: "fast_path_est_cycles",
    guards: ["fast_path_ns", "fast_path_allocs"],
    hasRuns: true,
  },
  {
    title: "Egress secret scan",
    name: "egress-scan",
    gate: "unit: no missed secret, no false find",
    metric: "scan_est_cycles",
    guards: ["scan_ns", "scan_allocs", "scan_alloc_bytes"],
    hasRuns: true,
  },
  {
    title: "Review prompt",
    name: "v2/worker/review",
    gate: "unit, replay of 20 PRs",
    metric: "review_prompt_tokens_per_pr",
    guards: ["review_prompt_bytes_per_pr", "review_stage_allocs"],
    hasRuns: true,
  },
  {
    title: "Discord renderer",
    name: "discord/render",
    gate: "unit, verify",
    metric: "render_est_cycles",
    guards: ["render_ns", "render_allocs"],
    hasRuns: false,
  },
  {
    title: "Reviewer model",
    name: "reviewer/eval",
    gate: "unit, live replay of 14 PRs via the broker (holdout staged)",
    metric: "microdollars_per_pr",
    guards: ["control_false_blocks"],
    hasRuns: false,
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
        {targets.map(({ title, name, gate, metric, guards, hasRuns }) => (
          <tr role="row" key={name}>
            <th role="rowheader">
              {title} <code>{name}</code>
              {hasRuns ? (
                <a href={`${EXPLORER}?target=${encodeURIComponent(name)}`}>
                  See runs<span className="opt-sr"> of {name}</span>
                </a>
              ) : (
                <span className="perf-no-runs">No public runs yet</span>
              )}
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

function Noise() {
  return (
    <OptFigure
      claim={
        <>
          Loopback flipped <em>−18.6% to +9.0%</em>; Cachegrind repeated
          152,189.1 six times
        </>
      }
      source={
        <>
          {rfc} · change from the baseline of each row in % · loopback 29 Dec
          2026, Cachegrind 30 Dec 2026 · Cachegrind rows use probe patches, not
          explorer trials
        </>
      }
    >
      <NoiseChart
        domain={[-22, 18]}
        ticks={[-20, -10, 0, 10]}
        noisy={{
          name: "Loopback p99",
          baseline: { name: "baseline ×3", runs: [-7.2, 0, 7.1] },
          flip: { name: "pilot trial 4", from: -18.6, to: 9 },
        }}
        exact={{
          name: "Cachegrind",
          rows: [
            { name: "baseline", at: 0, says: "×6 identical" },
            { name: "unused fn", at: 0.09 },
            {
              name: (
                <>
                  batch <Code>getrandom</Code>
                </>
              ),
              at: -6.3,
            },
            {
              name: (
                <>
                  <Code>hex()</Code> without <Code>format!</Code>
                </>
              ),
              at: -8.2,
            },
          ],
        }}
        label={
          "Change from the own baseline of each benchmark, on one scale from " +
          "−22% to +18%. Loopback p99 of a whole proxy request: the 3 runs " +
          "of the baseline are at −7.2%, 0% and +7.1%, a spread of 14.3 " +
          "points. Pilot trial 4 was at −18.6% in its first run and at " +
          "−7.6%, +9.0% and +12.8% in 3 paired runs, median +9.0%: a " +
          "reversal of 27.6 points. Cachegrind estimated cycles of the Rust " +
          "fast path: the 6 runs of the baseline are identical at 152,189.1. " +
          "An unused function added +0.09%, batch getrandom gave −6.3% and " +
          "hex() without format! gave −8.2%."
        }
      />
    </OptFigure>
  );
}
