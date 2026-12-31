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

const run = "what-happened-on-the-first-run";
const boundary = "who-gets-to-grade-the-patch";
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
    "The baseline moves by 693 µs",
    <>
      I ran the same code three times. The dashed line marks the middle reading,
      4854 µs.
    </>,
  ],
  [
    "All four patches pass Gate 1",
    <>
      I ran <code>conformance</code>, <code>loom</code> and <code>envoy</code>.
      I used <code>everystate</code> to check the <code>stream_cut</code> TLA+
      spec.
    </>,
  ],
  [
    "Trial 4 looks 18.6% faster",
    <>
      Gate 2 measured 3951 µs against the median of 4854 µs. That was enough to
      ask for a second measurement.
    </>,
  ],
  [
    "Two of the three pairs favour the original",
    <>
      I alternated which version ran first. The patch won the first pair, then
      lost the next two. The median change was +9.0%.
    </>,
  ],
  [
    "The loop stops with 0 PRs",
    <>
      The change in p99 went from −18.6% to +9.0%. The evaluator rejected trial
      4. Four trials without a win hit the plateau limit.
    </>,
  ],
] as const;
const parallel = [
  [
    "Start from the same commit",
    <>
      Both explorers branch from <code>best_sha</code>. A tries to avoid a copy.
      B looks for allocations in a loop.
    </>,
  ],
  [
    "Share a dead end",
    <>
      A rules out an idea and tells B over <code>ate-mesh</code>. Both can try
      something else without waiting for a review.
    </>,
  ],
  [
    "Confirm the faster patch",
    <>
      A passes Gate 1, then cuts estimated cycles by at least 2%. If the paired
      runs confirm it and the guards hold, A’s commit becomes{" "}
      <code>best_sha</code>.
    </>,
  ],
  [
    "Measure B on top of A",
    <>
      The loop rebases B onto the new <code>best_sha</code> and runs both gates
      again. If the patches conflict, B starts over.
    </>,
  ],
  [
    "Open one PR",
    <>
      If B still wins, it joins A. The loop opens one PR if the final branch
      beats the original baseline. Review, CI and the merge queue still apply.
    </>,
  ],
] as const;

function EnvoyRun() {
  const [mode, setMode] = useState("loopback");
  const [step, setStep] = useState(0);
  const [playing, setPlaying] = useState(false);
  const cycles = mode === "cycles";
  const steps = cycles ? parallel : pilot;
  const [title, detail] = steps[step]!;
  const last = steps.length - 1;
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
    }, 5500);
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
            <SegmentedControlItem value="loopback" label="Loopback p99" />
            <SegmentedControlItem value="cycles" label="Cachegrind cycles" />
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
              Step {step + 1} of {steps.length}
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
              {cycles ? "Parallel explorers · Example only" : "First live run"}
            </span>
            <h3>{title}</h3>
            <p>{detail}</p>
          </VStack>
          <VStack gap={2} className="perf-plot">
            {cycles ? (
              <BranchPlot step={step} />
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
                  ? "Each dot is the p99 of one run. Lower is faster."
                  : "Open dots show the original. Solid dots show trial 4."}
              </span>
            )}
          </VStack>
        </HStack>
        {cycles && <CycleComparison />}
        <span className="perf-source">
          <a href={source}>Envoy pilot measurements</a> ·{" "}
          {cycles
            ? "Cachegrind estimates per request · 30 December 2026"
            : "Fast path p99 in µs · 29 December 2026"}
        </span>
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
    note: <>All six runs gave the same estimate and allocation count.</>,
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
        One call served 85 requests. The wall clock measurement excludes the
        time in <code>getrandom</code>.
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
      <h3>Removing per-byte formatting cut estimated cycles by 8.2%</h3>
      <p>
        I measured each change separately. Pick a bar to see wall time and
        allocations.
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
                <h3>
                  <code>reviewer/eval</code> scores 14 PRs
                </h3>
                <p>
                  Compartment A writes only <code>prompts.json</code> and exits.
                  The image runner in B sends each PR to the live model in its
                  own sandbox.
                </p>
                <p>
                  Gate 1 allows 0 missed known bugs. A miss in Gate 2 gives no
                  decision.
                </p>
                <p>
                  Each A/B arm gets a separate turn. Gate 2 compares the
                  broker’s actual cost per PR and allows 0 added false blocks.
                </p>
              </>
            ) : (
              <>
                <h3>Both gates run without a network</h3>
                <p>
                  Agents cannot edit the tests, TLA+ specs or evaluator. Gate 1
                  checks <code>discord/render</code> against golden layouts and{" "}
                  <code>egress-scan</code> against the Betterleaks corpus. Gate
                  2 compares estimated cycles.
                </p>
                <p>
                  For <code>v2/worker/review</code>, Gate 1 checks prompts from
                  20 PRs. Gate 2 counts tokens per PR.
                </p>
                <p>
                  Only passing patches reach Gate 2. All A/B pairs run in one
                  turn on the same host.
                </p>
              </>
            )}
          </VStack>
        </HStack>
      </VStack>
    </figure>
  );
}
