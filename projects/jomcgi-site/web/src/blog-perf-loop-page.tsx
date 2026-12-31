import { Fragment, useEffect, useState } from "react";
import { Button } from "@astryxdesign/core/Button";
import { HStack, VStack } from "@astryxdesign/core/Layout";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@astryxdesign/core/SegmentedControl";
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
const source =
  "https://github.com/jomcgi-org/homelab/blob/main/docs/rfc-004-verification-guided-optimization.md";

// Insert the figures after the corresponding Markdown sections. The same
// rendered passages and heading IDs reach prerender and the hydrated page.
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
            {id === boundary && <Evaluator />}
          </Fragment>
        ))}
      </div>
    </BlogPost>
  );
}

const baseline = [5198, 4854, 4505].map((base, i) => ({
  name: `Run ${i + 1}`,
  base,
}));
const first = { name: "Trial 4", base: 4854, trial: 3951 };
const pairs = [
  { name: "Pair 1", base: 5458, trial: 5043 },
  { name: "Pair 2", base: 4842, trial: 5279 },
  { name: "Pair 3", base: 5003, trial: 5641 },
];

const pilot = [
  [
    "How much does p99 move on its own?",
    <>
      I ran the same code three times before changing anything and got a spread
      of 693 µs. The dashed line marks the median, 4854 µs.
    </>,
  ],
  [
    "All four patches passed Gate 1",
    <>
      Before benchmarking anything, each patch had to pass{" "}
      <code>conformance</code>, <code>loom</code>, and <code>envoy</code>, plus
      the <code>stream_cut</code> TLA+ spec checked with <code>everystate</code>
      .
    </>,
  ],
  [
    "An 18.6% drop on the first pass",
    <>
      Trial 4 measured 3951 µs against the 4854 µs baseline. That crossed the
      confirmation threshold, triggering paired runs of both versions.
    </>,
  ],
  [
    "The patch only won the first pair",
    <>
      Alternating which version ran first removes warm-cache bias. Across all
      three pairs, the patch came out 9.0% slower at the median.
    </>,
  ],
  [
    "Plateau after four trials",
    <>
      The initial −18.6% turned into +9.0%, hitting the four-trial plateau
      limit. The loop stopped without opening a PR.
    </>,
  ],
] as const;

const pr = 11294;
const original = 71474.9;
const trials = [
  {
    explorer: "e1",
    result: "Kept",
    cycles: 42913.1,
    title: "Caching verified bearer tokens",
    detail: (
      <>
        Caching HMAC-SHA-256 verification saved nearly 40% on its own. Each
        thread keys the cache by a SipHash tag on the bearer token and still
        checks the caller against current policy on every request.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Rebase conflict",
    title: "Rebase conflict after trial 1 landed",
    detail: (
      <>
        While e1 worked on bearer tokens, e2 started from the same base commit
        to trim heap allocations. Its patch no longer applied on top of trial 1,
        so the loop dropped it before benchmarking.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 40188.5,
    title: "Same cache strategy for session cookies",
    detail: (
      <>
        Caching verified claims behind a SipHash tag skipped repeated cookie
        decoding and parsing on every request, while still checking the signing
        key, issuer, and expiry.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Wall time regressed",
    cycles: 37344.2,
    title: "Fewer cycles, slower wall time",
    detail: (
      <>
        Reworking the stream registry cut estimated cycles to 37,344.2 (the open
        dot), but the wall-clock guard (<code>fast_path_ns</code>) regressed.
        The loop discarded it and kept 40,188.5 as the baseline to beat.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 35292.8,
    title: "Borrowing the cached principal",
    detail: (
      <>
        Borrowing the cached principal instead of cloning it, and writing{" "}
        <code>traceparent</code> in place without <code>format!</code>, removed
        about 11 heap allocations per request.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Rebase conflict",
    title: "Second patch outpaced by e1",
    detail: (
      <>
        Both the auth decision and the stream registry needed the same identity
        struct. By the time e2 shared it with <code>Arc&lt;Identity&gt;</code>,
        trial 5 had changed the surrounding code underneath it.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Kept",
    cycles: 32501.9,
    title: "Sharing the identity struct",
    detail: (
      <>
        Once e2 built on top of trial 5, the decision and stream registry shared
        one <code>Arc&lt;Identity&gt;</code>, cutting roughly nine string
        allocations per request.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 30443.3,
    title: "Extracting only the issuer from JSON",
    detail: (
      <>
        A custom Serde visitor pulled out <code>iss</code> without allocating a
        JSON tree, and the same patch replaced two passes over the token with
        one keyed polynomial hash.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Failed Gate 1",
    title: "Custom hash stopped at Gate 1",
    detail: (
      <>
        A custom map hash broke <code>conformance</code>, so Gate 1 rejected the
        patch before Cachegrind ran. That spent the nine-trial budget, and the
        loop opened one PR with the five kept changes.
      </>
    ),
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
  const [mode, setMode] = useState("cycles");
  const [step, setStep] = useState(0);
  const [playing, setPlaying] = useState(false);
  const cycles = mode === "cycles";
  const trial = runLog[step]!;
  const [title, detail] = cycles ? [trial.title, trial.detail] : pilot[step]!;
  const last = (cycles ? runLog : pilot).length - 1;
  const paired = step >= 3;

  function go(index: number) {
    setPlaying(false);
    setStep(Math.min(last, Math.max(0, index)));
  }

  useEffect(() => {
    if (!playing) return;
    const timer = window.setTimeout(() => {
      setStep(step + 1);
      if (step + 1 === last) setPlaying(false);
    }, 8500);
    return () => window.clearTimeout(timer);
  }, [step, playing, last]);

  return (
    <figure className="perf-figure" aria-labelledby={run}>
      <VStack gap={4}>
        <HStack className="perf-toolbar" vAlign="center" gap={3}>
          <SegmentedControl
            label="Envoy measurement"
            layout="fill"
            value={mode}
            onChange={(value) => {
              go(0);
              setMode(value);
            }}
          >
            <SegmentedControlItem value="cycles" label={`Cachegrind #${pr}`} />
            <SegmentedControlItem value="loopback" label="Loopback p99 pilot" />
          </SegmentedControl>
          <HStack
            className="perf-controls"
            role="group"
            aria-label="Run steps. Use left and right arrows."
            vAlign="center"
            gap={2}
            onKeyDown={(e: React.KeyboardEvent) => {
              if (e.altKey || e.metaKey || e.ctrlKey || e.shiftKey) return;
              if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
              e.preventDefault();
              go(step + (e.key === "ArrowRight" ? 1 : -1));
            }}
          >
            <span>
              {cycles ? "Trial" : "Step"} {step + 1} of {last + 1}
            </span>
            <Button
              label="Previous"
              isDisabled={step === 0}
              onClick={() => go(step - 1)}
            />
            <Button
              label={playing ? "Pause" : step === last ? "Replay" : "Play"}
              onClick={() => {
                if (step === last) setStep(0);
                setPlaying(!playing);
              }}
            />
            <Button
              label="Next"
              variant="primary"
              isDisabled={step === last}
              onClick={() => go(step + 1)}
            />
          </HStack>
        </HStack>
        <HStack className="perf-spread" gap={6} vAlign="center">
          <VStack
            gap={2}
            className="perf-copy"
            aria-live="polite"
            aria-atomic="true"
          >
            <span className="perf-source">
              {cycles ? (
                <>
                  {trial.explorer} · {trial.result}
                  {trial.measured && (
                    <>
                      {" "}
                      · −
                      {((1 - trial.measured / trial.before) * 100).toFixed(2)}%
                    </>
                  )}
                </>
              ) : (
                "First pilot · Loopback p99"
              )}
            </span>
            <h3>{title}</h3>
            <p>{detail}</p>
          </VStack>
          <VStack gap={2} className="perf-plot">
            {cycles ? (
              <>
                <BranchPlot trials={runLog} step={step} />
                <span className="perf-source">
                  The line tracks the best commit so far. In each explorer’s
                  row, a dot is a kept patch and a cross is a dropped one.
                </span>
              </>
            ) : (
              <PairedPlot
                rows={
                  paired
                    ? [first, ...pairs]
                    : step === 2
                      ? [...baseline, first]
                      : baseline
                }
                domain={[3750, 5850]}
                ticks={[4000, 4500, 5000, 5500]}
                reference={4854}
                unit="µs"
                summary={
                  step === 0
                    ? "Median · 4854 µs"
                    : step === 1
                      ? "Gate 1 · 4 of 4 patches passed"
                      : undefined
                }
              />
            )}
            {!cycles && (
              <span className="perf-source">
                {step < 2
                  ? "Each dot is the p99 request latency for one run."
                  : "Open dots are the baseline; solid dots are trial 4."}
              </span>
            )}
          </VStack>
        </HStack>
        {cycles ? (
          <span className="perf-source">
            <a href={`https://github.com/jomcgi-org/homelab/pull/${pr}`}>
              PR #{pr}
            </a>{" "}
            · {runLog.slice(0, step + 1).filter((t) => t.kept).length} of{" "}
            {step + 1} kept · {trial.best.toLocaleString("en-US")} estimated
            cycles per request ({((1 - trial.best / original) * 100).toFixed(1)}
            % below baseline)
          </span>
        ) : (
          <>
            <span className="perf-source">
              <a href={source}>Envoy pilot measurements</a> · Fast path p99 in
              µs · 29 December 2026
            </span>
            <CycleComparison />
          </>
        )}
      </VStack>
    </figure>
  );
}

const changes = [
  {
    name: "Baseline",
    cycles: 152189.1,
    delta: "6 runs",
    time: "9126 to 9454",
    allocs: "85.89",
    note: (
      <>
        All six baseline runs returned the exact same cycle estimate and
        allocation count.
      </>
    ),
  },
  {
    name: "Unused function",
    cycles: 152330.4,
    delta: "+0.09%",
    time: "9146",
    allocs: "85.89",
    note: <>Adding an uncalled function shifted the cycle estimate by 0.09%.</>,
  },
  {
    name: "hex()",
    cycles: 139753.0,
    delta: "−8.2%",
    time: "8534",
    allocs: "60.89",
    note: (
      <>
        Replacing per-byte <code>format!</code> calls saved 25 allocations per
        request.
      </>
    ),
  },
  {
    name: "Batched getrandom",
    cycles: 142552.1,
    delta: "−6.3%",
    time: "9252",
    allocs: "85.89",
    note: (
      <>
        Batching 85 requests into a single call cut estimated cycles, though the
        wall-clock timing here excludes <code>getrandom</code>.
      </>
    ),
  },
];

function CycleComparison() {
  const [selected, setSelected] = useState(2);
  const change = changes[selected]!;
  const max = Math.max(...changes.map((item) => item.cycles));
  return (
    <VStack gap={2} className="perf-measured">
      <h3>How repeatable is Cachegrind?</h3>
      <p>
        On 30 December I benchmarked three isolated changes against a separate
        baseline. Select a bar to compare wall time and allocations.
      </p>
      <VStack
        role="group"
        aria-label="Measured changes in estimated cycles"
        gap={1}
      >
        {changes.map(({ name, cycles, delta }, index) => (
          <Button
            key={name}
            label={`${name} ${cycles.toFixed(1)} ${delta}`}
            className="perf-bar"
            variant="ghost"
            aria-pressed={selected === index}
            onClick={() => setSelected(index)}
          >
            <span className="perf-reading">
              <span>{name}</span> <span>{cycles.toFixed(1)}</span>{" "}
              <span>{delta}</span>
              <svg width="100%" height="6" aria-hidden="true">
                <rect width={`${(cycles / max) * 100}%`} height="6" />
              </svg>
            </span>
          </Button>
        ))}
      </VStack>
      <VStack gap={1} role="status" aria-atomic="true">
        <strong>
          {change.name} · {change.time} ns · {change.allocs} allocations
        </strong>
        <p>{change.note}</p>
      </VStack>
    </VStack>
  );
}

function Evaluator() {
  const [mode, setMode] = useState("offline");
  const live = mode === "live";
  return (
    <figure className="perf-figure" aria-labelledby={boundary}>
      <VStack gap={4}>
        <SegmentedControl
          label="Evaluator"
          layout="fill"
          value={mode}
          onChange={setMode}
        >
          <SegmentedControlItem value="offline" label="Offline benchmarks" />
          <SegmentedControlItem value="live" label="Live model replay" />
        </SegmentedControl>
        <HStack className="perf-spread" vAlign="center" gap={6}>
          <div className="perf-plot">
            <BoundaryPlot live={live} />
          </div>
          <VStack
            className="perf-copy"
            gap={3}
            aria-live="polite"
            aria-atomic="true"
          >
            {live ? (
              <>
                <h3>Does the cheaper review still catch every bug?</h3>
                <p>
                  In <code>reviewer/eval</code>, the rubric and answers stay
                  outside the offline sandbox. The candidate code can only pass
                  a prompt file, <code>prompts.json</code>, to the image runner.
                </p>
                <p>
                  The runner invokes the live model in a fresh sandbox for each
                  of the 14 PRs. If it misses a known bug at Gate 1 the patch is
                  dropped, and a miss at Gate 2 yields no decision.
                </p>
                <p>
                  Each version runs in a separate turn so the controller can
                  compare actual broker charges per PR. A cheaper review only
                  wins if it blocks no extra good PRs.
                </p>
              </>
            ) : (
              <>
                <h3>Both gates run without a network</h3>
                <p>
                  <code>discord/render</code> checks rendered layouts against
                  golden examples, and <code>egress-scan</code> runs the
                  Betterleaks secret corpus. Cachegrind cycle counts only run
                  after those pass.
                </p>
                <p>
                  <code>v2/worker/review</code> builds prompts from 20 PRs and
                  verifies that diffs and rules stay intact before counting
                  tokens.
                </p>
                <p>
                  Explorers cannot edit tests, TLA+ specs, or the evaluator, and
                  all A/B confirmation pairs run in one turn on the same host.
                </p>
              </>
            )}
          </VStack>
        </HStack>
      </VStack>
    </figure>
  );
}
