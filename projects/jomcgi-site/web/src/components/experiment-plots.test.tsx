import { fireEvent, render, screen, within } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vitest";
import {
  BoundaryRows,
  Contract,
  ExperimentFigure,
  NoisePlot,
  Scorecard,
  TrialSteps,
} from "./ExperimentPlots";
import { stairScale, stairSteps, trialHash, trialIn } from "./staircase";

const widths = (root: Element, selector: string) =>
  [...root.querySelectorAll(selector)].map((mark) =>
    mark.getAttribute("width"),
  );

it("frames a figure with its claim first and its source last", () => {
  render(
    <ExperimentFigure claim="A claim" source="A source" className="own">
      <p>The chart</p>
    </ExperimentFigure>,
  );
  const figure = screen.getByRole("figure");
  expect(figure.className).toBe("experiment-figure own");
  expect(figure.firstElementChild!.tagName).toBe("FIGCAPTION");
  expect(figure.firstElementChild!.textContent).toBe("A claim");
  expect(figure.lastElementChild!.textContent).toBe("A source");
});

it("draws each metric from zero on the scale of its baseline", () => {
  const { container } = render(
    <Scorecard
      before="Before"
      after="After"
      scores={[
        {
          metric: "cycles",
          role: "primary",
          before: "200",
          after: "50",
          delta: "−75.0%",
          share: 25,
          key: true,
        },
        {
          metric: "time",
          role: "guard",
          before: "4",
          after: "3 µs",
          delta: "−25.0%",
          share: 75,
        },
      ]}
      note="A note"
    />,
  );
  const bars = container.querySelectorAll(".experiment-bar");
  expect(bars).toHaveLength(4);
  for (const bar of bars) expect(bar.getAttribute("x")).toBe("0");
  expect(widths(container, '.experiment-bar[data-role="context"]')).toEqual([
    "100%",
    "100%",
  ]);
  expect(widths(container, '.experiment-bar[data-role="focal"]')).toEqual([
    "25%",
    "75%",
  ]);
  // Only the number of the claim has the marker.
  const marked = container.querySelectorAll("em");
  expect(marked).toHaveLength(1);
  expect(marked[0]!.textContent).toBe("−75.0%");
  expect(screen.getByText("−25.0%")).toBeTruthy();
  // The arrow is a drawing, and a screen reader gets a word.
  expect(container.querySelector(".experiment-score-values")!.textContent).toBe(
    "200  to  50",
  );
  expect(screen.getByText("A note").className).toContain("commentary");
});

it("draws a metric that grew on the scale of its result, and no bar for no measurement", () => {
  const { container } = render(
    <Scorecard
      before="Before"
      after="After"
      scores={[
        {
          metric: "throughput",
          role: "primary, higher is better",
          before: "100",
          after: "125",
          delta: "+25.0%",
          share: 100,
          base: 80,
          key: true,
        },
        {
          metric: "allocs",
          role: "guard",
          before: "–",
          after: "–",
          delta: "–",
          share: null,
        },
      ]}
    />,
  );
  // The larger value is the whole width, so the bar of the baseline is short.
  expect(widths(container, '.experiment-bar[data-role="context"]')).toEqual([
    "80%",
  ]);
  expect(widths(container, '.experiment-bar[data-role="focal"]')).toEqual([
    "100%",
  ]);
  // A metric with no measurement keeps its words.
  const scores = container.querySelectorAll(".experiment-score");
  expect(scores[1]!.querySelector("svg.experiment-bars")).toBeNull();
  expect(scores[1]!.querySelector(".experiment-delta")!.textContent).toBe("–");
  expect(container.querySelector(".experiment-legend")!.textContent).toBe(
    "BeforeAfter",
  );
});

it("has no key of the bars on a card with no bar", () => {
  const { container } = render(
    <Scorecard
      before="Before"
      after="After"
      scores={[
        {
          metric: "cycles",
          role: "primary",
          before: "100",
          after: "100",
          delta: "0.0%",
          share: null,
        },
      ]}
    />,
  );
  expect(container.querySelector(".experiment-legend")).toBeNull();
  expect(container.querySelectorAll("svg.experiment-bars")).toHaveLength(0);
  expect(container.querySelector(".experiment-score-name")!.textContent).toBe(
    "cycles primary",
  );
});

it("puts a note beside each part of a contract and lets a long line hang", () => {
  const { container } = render(
    <Contract
      clauses={[
        { code: "paths:\n  - a/b/c.rs\n    deep: 1", note: "May edit" },
        { code: "gate:\n  runs: 3", note: "Gate 2" },
      ]}
    />,
  );
  const blocks = container.querySelectorAll("pre");
  expect(blocks).toHaveLength(2);
  expect(blocks[0]!.textContent).toBe("paths:\n  - a/b/c.rs\n    deep: 1");
  expect(blocks[0]!.previousElementSibling!.textContent).toBe("May edit");
  expect(
    [...blocks[0]!.querySelectorAll(".experiment-line")].map((line) =>
      line.getAttribute("data-depth"),
    ),
  ).toEqual([null, "4", "4"]);
  expect(blocks[0]!.querySelectorAll("wbr")).toHaveLength(2);
});

const trials = [
  { number: 1, value: 50, kept: true },
  { number: 2, kept: false },
  { number: 4, value: 40, kept: false },
  { number: 5, value: 25, kept: true },
];

it("gives one step to each trial number, and invents nothing for a gap", () => {
  expect(stairSteps(trials, 5, 100)).toEqual([
    { number: 1, state: "kept", value: 50, best: 50 },
    { number: 2, state: "unmeasured", best: 50 },
    { number: 3, state: "missing" },
    // Trial 3 can have been kept, so nobody knows the best value here.
    { number: 4, state: "dropped", value: 40 },
    { number: 5, state: "kept", value: 25, best: 25 },
  ]);
  expect(stairSteps([], 2)).toEqual([
    { number: 1, state: "missing" },
    { number: 2, state: "missing" },
  ]);
  expect(stairSteps([], 0, 100)).toEqual([]);
});

it("knows no best value after a gap, when each later trial is rejected", () => {
  const steps = stairSteps(
    [
      { number: 1, value: 50, kept: true },
      { number: 3, value: 45, kept: false },
    ],
    3,
    100,
  );
  expect(steps.at(-1)).toEqual({ number: 3, state: "dropped", value: 45 });
  const { container } = render(
    <TrialSteps
      baseline={100}
      steps={steps}
      format={String}
      label="Steps"
      nameOf={({ number }) => `Trial ${number}`}
    />,
  );
  // No line goes on after trial 2, and no value stands at the end.
  const plot = container.querySelector('svg[role="img"]')!;
  const ends = [...plot.querySelectorAll(".experiment-step")].map((line) =>
    line.getAttribute("x2"),
  );
  expect(ends).toEqual(["37.500%", "37.500%", "62.500%"]);
  expect(
    [...plot.querySelectorAll(".experiment-value")].map(
      ({ textContent }) => textContent,
    ),
  ).toEqual(["100"]);
});

it("scales the steps from zero, except when they would be too flat", () => {
  expect(stairScale([71475, 30443])).toEqual({
    min: 0,
    max: 80000,
    ticks: [0, 20000, 40000, 60000, 80000],
  });
  const flat = stairScale([10837, 10121]);
  expect(flat.min).toBeGreaterThan(0);
  expect(flat.min).toBeLessThanOrEqual(10121);
  expect(flat.max).toBeGreaterThanOrEqual(10837);
  for (const values of [[0], [5], [0, 0]]) {
    const { min, max } = stairScale(values);
    expect(max).toBeGreaterThan(min);
  }
});

it("reads the number of a trial from a fragment", () => {
  expect(trialHash(4)).toBe("trial-4");
  expect(trialIn("trial-4")).toBe(4);
  for (const hash of [
    undefined,
    "",
    "trial-0",
    "trial-x",
    "trials",
    "trial-1234567",
  ])
    expect(trialIn(hash)).toBeUndefined();
});

it("draws the steps, with a link for each trial number", () => {
  const onSelect = vi.fn();
  const { container } = render(
    <TrialSteps
      baseline={100}
      steps={stairSteps(trials, 5, 100)}
      selected={4}
      format={String}
      label="From 100 to 25"
      nameOf={({ number }) => `Trial ${number}`}
      onSelect={onSelect}
    />,
  );
  expect(screen.getByRole("img", { name: "From 100 to 25" })).toBeTruthy();
  const links = screen.getAllByRole("link");
  expect(links.map((link) => link.getAttribute("href"))).toEqual(
    [1, 2, 3, 4, 5].map((number) => `#trial-${number}`),
  );
  expect(links.map((link) => link.hasAttribute("aria-current"))).toEqual([
    false,
    false,
    false,
    true,
    false,
  ]);
  const plot = container.querySelector('svg[role="img"]')!;
  // The baseline and the kept trials are filled, and the dropped one is not.
  expect(
    [...plot.querySelectorAll("circle")].map((mark) =>
      mark.getAttribute("data-role"),
    ),
  ).toEqual(["focal", "focal", "context", "focal"]);
  expect(plot.querySelectorAll(".experiment-cross")).toHaveLength(1);
  // The line is broken up to the trial with no record and ends there. It starts
  // again at the next kept trial, with no step down from an unknown value.
  const lines = [...plot.querySelectorAll(".experiment-step")].map((line) => [
    line.getAttribute("x1"),
    line.getAttribute("x2"),
    line.hasAttribute("data-broken"),
  ]);
  const [base, one, two, three, , five] = [0, 1, 2, 3, 4, 5].map(
    (number) => `${((100 / 6) * (number + 0.5)).toFixed(3)}%`,
  );
  expect(lines).toEqual([
    [base, one, false],
    [one, one, false],
    [one, two, false],
    [two, three, true],
    [five, "100%", false],
  ]);
  fireEvent.click(links[1]!);
  expect(onSelect).toHaveBeenCalledWith(2);
  // A press for a new tab belongs to the browser.
  fireEvent.click(links[1]!, { ctrlKey: true });
  expect(onSelect).toHaveBeenCalledTimes(1);
});

it("gives each row of compartments three boxes and two labelled crossings", () => {
  const { container } = render(
    <BoundaryRows
      rows={[
        {
          name: "Offline",
          parts: [
            { name: "Explorer", detail: "edits" },
            { name: "Evaluator" },
            { name: "Controller" },
          ],
          crossings: ["patch", "score"],
        },
        {
          name: "Live",
          parts: [
            { name: "Candidate" },
            { name: "Runner" },
            { name: "Controller" },
          ],
          crossings: ["prompts.json", "cost"],
        },
      ]}
    />,
  );
  const flows = screen.getAllByRole("list");
  expect(flows).toHaveLength(2);
  expect(
    within(flows[0]!)
      .getAllByRole("listitem")
      .map((part) => [part.className, part.textContent]),
  ).toEqual([
    ["experiment-box", "Exploreredits"],
    ["experiment-crossing", "patch"],
    ["experiment-box", "Evaluator"],
    ["experiment-crossing", "score"],
    ["experiment-box", "Controller"],
  ]);
  expect(container.querySelectorAll(".experiment-arrow")).toHaveLength(4);
});

it("puts each run on one scale of change, with a range only for a baseline", () => {
  const { container } = render(
    <NoisePlot
      domain={[-20, 20]}
      ticks={[-10, 0, 10]}
      axis="Change"
      groups={[
        {
          name: "Noisy",
          rows: [
            {
              name: "Baseline",
              label: "Baseline: −10%, 0% and +10%",
              baseline: true,
              dots: [{ at: -10 }, { at: 0 }, { at: 10, label: "+10%" }],
            },
            {
              name: "Patch",
              label: "Patch: −10% and +10%",
              dots: [
                { at: -10, label: "−10%", side: "left", key: true },
                { at: 10 },
              ],
            },
          ],
        },
      ]}
    />,
  );
  const [baseline, patch] = screen.getAllByRole("img");
  expect(baseline!.getAttribute("aria-label")).toBe(
    "Baseline: −10%, 0% and +10%",
  );
  const at = (plot: Element) =>
    [...plot.querySelectorAll("circle")].map((dot) => dot.getAttribute("cx"));
  expect(at(baseline!)).toEqual(["25.00%", "50.00%", "75.00%"]);
  expect(at(patch!)).toEqual(["25.00%", "75.00%"]);
  expect(
    [...container.querySelectorAll("circle")].map((dot) =>
      dot.getAttribute("data-role"),
    ),
  ).toEqual(["context", "context", "context", "focal", "focal"]);
  // Zero has the same place in each row and on the axis.
  for (const plot of [baseline!, patch!])
    expect(plot.querySelector(".experiment-zero")!.getAttribute("x1")).toBe(
      "50.00%",
    );
  expect(baseline!.querySelectorAll(".experiment-range")).toHaveLength(3);
  expect(patch!.querySelectorAll(".experiment-range")).toHaveLength(0);
  const label = within(patch!).getByText("−10%");
  expect(label.getAttribute("text-anchor")).toBe("end");
  expect(label.hasAttribute("data-key")).toBe(true);
  expect(within(baseline!).getByText("+10%").hasAttribute("data-key")).toBe(
    false,
  );
  expect(
    [...container.querySelectorAll(".experiment-tick")].map((tick) => [
      tick.getAttribute("x"),
      tick.textContent,
    ]),
  ).toEqual([
    ["25.00%", "−10%"],
    ["50.00%", "0"],
    ["75.00%", "+10%"],
  ]);
});

it("writes no inline style, so the page of the server is the page", () => {
  const html = renderToStaticMarkup(
    <ExperimentFigure claim="A claim" source="A source">
      <Scorecard
        before="Before"
        after="After"
        scores={[
          {
            metric: "cycles",
            role: "primary",
            before: "2",
            after: "1",
            delta: "−50%",
            share: 50,
          },
        ]}
      />
      <Contract clauses={[{ code: "a: 1", note: "A note" }]} />
      <TrialSteps
        baseline={100}
        steps={stairSteps(trials, 5, 100)}
        format={String}
        label="Steps"
        nameOf={({ number }) => `Trial ${number}`}
      />
      <NoisePlot
        domain={[-1, 1]}
        ticks={[0]}
        axis="Change"
        groups={[
          { name: "One", rows: [{ name: "A", label: "A", dots: [{ at: 0 }] }] },
        ]}
      />
    </ExperimentFigure>,
  );
  expect(html).not.toContain("style=");
  expect(html).not.toContain('viewBox="0 0 320');
});
