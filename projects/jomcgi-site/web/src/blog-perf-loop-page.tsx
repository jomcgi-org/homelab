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
      of 693 µs. The dashed line is the middle reading, 4854 µs.
    </>,
  ],
  [
    "All four patches passed Gate 1",
    <>
      Before I let the loop time anything, each patch had to pass{" "}
      <code>conformance</code>, <code>loom</code> and <code>envoy</code> as well
      as the <code>stream_cut</code> TLA+ spec I check with{" "}
      <code>everystate</code>.
    </>,
  ],
  [
    "I'd have taken 18.6% quite happily",
    <>
      Trial 4 came in at 3951 µs against the original 4854 µs. That was enough
      of a difference for the evaluator to go back and run the two versions side
      by side.
    </>,
  ],
  [
    "The patch only won the first pair",
    <>
      I alternated which version went first so the patch didn't always get a
      warm machine. By the end of the three pairs it was 9.0% slower at the
      median.
    </>,
  ],
  [
    "Four patches and nothing to show for it",
    <>
      That apparent −18.6% had turned into +9.0% and we'd hit the limit of four
      trials without a win. The loop stopped without opening a PR.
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
    title: "How often do I see the same token?",
    detail: (
      <>
        Often enough that caching the result of HMAC-SHA-256 saved nearly 40% on
        its own. Each thread used a SipHash tag to recognise a bearer token it
        had seen before and still checked the caller against the current policy.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Rebase conflict",
    title: "Both agents had started from the same commit",
    detail: (
      <>
        While e1 was working on bearer tokens, e2 was trying to get rid of a few
        heap allocations. By the time that patch came back it no longer applied
        on top of trial 1, so we never timed it.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 40188.5,
    title: "The same trick worked for session cookies",
    detail: (
      <>
        With the verified claims cached against a SipHash tag, we could skip
        decoding and parsing the same cookie on every request. We still checked
        the signing key, issuer and expiry each time.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Wall time regressed",
    cycles: 37344.2,
    title: "Fewer cycles and a slower request",
    detail: (
      <>
        Reworking the stream registry got us down to 37,344.2 cycles (the open
        dot), but the wall clock measurement (<code>fast_path_ns</code>) got
        worse. The next patch still had to beat 40,188.5.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 35292.8,
    title: "We were copying a principal we'd already cached",
    detail: (
      <>
        I could just borrow it. Between that and writing{" "}
        <code>traceparent</code> in place without <code>format!</code>, e1 found
        about 11 heap allocations we could do without on each request.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Rebase conflict",
    title: "Another patch arrived a commit too late",
    detail: (
      <>
        The decision and the stream registry both needed the same identity. By
        the time e2 tried sharing it with <code>Arc&lt;Identity&gt;</code>, e1
        had changed the code underneath it again.
      </>
    ),
  },
  {
    explorer: "e2",
    result: "Kept",
    cycles: 32501.9,
    title: "This time e2 built on top of trial 5",
    detail: (
      <>
        Rebuilding the change against the new best commit let the decision and
        the registry share one <code>Arc&lt;Identity&gt;</code>. That saved
        copying a whole set of strings, roughly nine allocations per request.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Kept",
    cycles: 30443.3,
    title: "All I wanted from the JSON was the issuer",
    detail: (
      <>
        A Serde visitor picked out <code>iss</code> without allocating a JSON
        tree. The same patch swapped two passes over the token for one keyed
        polynomial hash.
      </>
    ),
  },
  {
    explorer: "e1",
    result: "Failed Gate 1",
    title: "We never benchmarked the last patch",
    detail: (
      <>
        A custom hash for the maps broke <code>conformance</code>, so Gate 1
        caught it before we got to Cachegrind. We'd used up the trial budget by
        then and the loop opened one PR with the five changes it kept.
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
                  The line tracks the best result so far. In each agent’s row a
                  dot means I kept the patch and a cross means I dropped it.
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
                  ? "Each dot shows how long it took 99% of requests to finish."
                  : "The open dots are the original and the solid ones are trial 4."}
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
      <>I got exactly the same estimate and allocation count on all six runs.</>
    ),
  },
  {
    name: "Unused function",
    cycles: 152330.4,
    delta: "+0.09%",
    time: "9146",
    allocs: "85.89",
    note: (
      <>
        Adding a function that nothing called shifted the estimate by less than
        a tenth of a percent.
      </>
    ),
  },
  {
    name: "hex()",
    cycles: 139753.0,
    delta: "−8.2%",
    time: "8534",
    allocs: "60.89",
    note: (
      <>
        Removing <code>format!</code> for each byte saved 25 allocations per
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
        I batched 85 requests into a single call, though the wall clock
        measurement here leaves out the time spent in <code>getrandom</code>.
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
      <h3>Would Cachegrind give me the same answer twice?</h3>
      <p>
        On 30 December I tried three changes in isolation against a separate
        baseline. Pick a bar to see how the wall time and allocations compared.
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
                <h3>Did the cheaper review still find every bug?</h3>
                <p>
                  In <code>reviewer/eval</code> I keep the rubric and answers
                  out of the offline sandbox. All the candidate can pass to the
                  image runner is a file of prompts, <code>prompts.json</code>.
                </p>
                <p>
                  The runner calls the live model in a fresh sandbox for each of
                  14 PRs. If it misses a known bug in Gate 1 I drop the patch,
                  and a miss during Gate 2 means I get no decision.
                </p>
                <p>
                  I run each version in a separate turn so I can compare what
                  the broker actually charged per PR. A cheaper review only wins
                  if it blocks no extra good PRs.
                </p>
              </>
            ) : (
              <>
                <h3>I can run both gates without a network</h3>
                <p>
                  For <code>discord/render</code> I check the layouts against
                  saved examples, and for <code>egress-scan</code> I run the
                  Betterleaks corpus. Only then do I compare estimated cycles.
                </p>
                <p>
                  For <code>v2/worker/review</code> I build prompts from 20 PRs
                  and check the diffs are still intact before I count tokens.
                </p>
                <p>
                  The agent can’t edit the tests, TLA+ specs or evaluator, and I
                  run all the A/B pairs in one turn on the same host.
                </p>
              </>
            )}
          </VStack>
        </HStack>
      </VStack>
    </figure>
  );
}
