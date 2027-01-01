import { render, screen, within } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import {
  BoundaryRows,
  Contract,
  ExperimentFigure,
  NoisePlot,
  Scorecard,
  TrialLedger,
} from "./ExperimentPlots";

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
  { explorer: "e1", idea: "First", measured: 50 },
  { explorer: "e2", idea: "Late", stop: { gate: 0, word: "conflict" } },
  {
    explorer: "e2",
    idea: "Slower",
    stop: { gate: 3, word: "wall time" },
    measured: 40,
  },
  { explorer: "e1", idea: "Wrong", stop: { gate: 1, word: "conformance" } },
  { explorer: "e1", idea: "Second", measured: 25 },
];

it("keeps the best value of a ledger until a trial is kept", () => {
  const { container } = render(
    <TrialLedger
      className="own"
      gates={["Applies", "Gate 1", "Gate 2", "Guards"]}
      baseline={100}
      trials={trials}
      tally="5 submitted"
    />,
  );
  const list = screen.getByRole("list");
  expect(list.className).toBe("experiment-ledger-rows own");
  const rows = within(list).getAllByRole("listitem");
  expect(rows).toHaveLength(5);
  // The baseline and the head are not trials.
  expect(container.querySelectorAll(".experiment-ledger-row")).toHaveLength(7);
  expect(widths(container, ".experiment-bar")).toEqual([
    "100.0%",
    "50.0%",
    "50.0%",
    "50.0%",
    "50.0%",
    "25.0%",
  ]);
  expect(
    [...container.querySelectorAll(".experiment-bar")].map((bar) =>
      bar.getAttribute("data-role"),
    ),
  ).toEqual(["context", "focal", "context", "context", "context", "focal"]);
  expect(rows.map((row) => row.hasAttribute("data-kept"))).toEqual([
    true,
    false,
    false,
    false,
    true,
  ]);
  // A better value that a guard dropped is a hollow point, and no bar moves.
  const missed = container.querySelectorAll("circle");
  expect(missed).toHaveLength(1);
  expect(rows[2]!.contains(missed[0]!)).toBe(true);
  expect(missed[0]!.getAttribute("cx")).toBe("40.0%");
  expect(missed[0]!.getAttribute("data-role")).toBe("context");
  expect(within(rows[2]!).getByText("40 not kept")).toBeTruthy();
  // The cells after the gate that stopped a patch are empty.
  const states = (row: Element) =>
    [...row.querySelectorAll(".experiment-gate")].map((gate) => [
      gate.getAttribute("data-state"),
      gate.textContent,
    ]);
  expect(states(rows[0]!)).toEqual([
    ["pass", "Applies: pass"],
    ["pass", "Gate 1: pass"],
    ["pass", "Gate 2: pass"],
    ["kept", "Guards: pass"],
  ]);
  expect(states(rows[1]!)).toEqual([
    ["stop", "Applies:  conflict"],
    [null, ""],
    [null, ""],
    [null, ""],
  ]);
  expect(states(rows[2]!).map(([state]) => state)).toEqual([
    "pass",
    "pass",
    "pass",
    "stop",
  ]);
  expect(states(rows[3]!)[1]).toEqual(["stop", "Gate 1:  conformance"]);
  expect(screen.getByText("5 submitted")).toBeTruthy();
});

it("scales a ledger to its largest value, and writes each value in the given form", () => {
  const { container } = render(
    <TrialLedger
      gates={["Applies", "Gate 1"]}
      baseline={0.5}
      format={(value) => value.toFixed(2)}
      trials={[
        { explorer: "e1", idea: "Larger", measured: 2 },
        {
          explorer: "e2",
          idea: "Dropped",
          stop: { gate: 1, word: "guard" },
          measured: 1,
        },
      ]}
      tally="2 submitted"
    />,
  );
  // A metric that a run makes larger has values over its baseline.
  expect(widths(container, ".experiment-bar")).toEqual([
    "25.0%",
    "100.0%",
    "100.0%",
  ]);
  expect(container.querySelector("circle")!.getAttribute("cx")).toBe("50.0%");
  expect(
    [...container.querySelectorAll(".experiment-ledger-value")].map(
      (value) => value.textContent,
    ),
  ).toEqual(["0.50", "2.00", "1.00 not kept"]);
});

it("keeps explicit trial numbers when a ledger has gaps", () => {
  const { container } = render(
    <TrialLedger
      gates={["Applies"]}
      baseline={100}
      trials={[
        { number: 1, explorer: "e1", idea: "First", measured: 90 },
        { number: 4, explorer: "e2", idea: "Fourth", measured: 80 },
      ]}
      tally="2 submitted"
    />,
  );
  expect(
    [...container.querySelectorAll(".experiment-ledger-id")].map(
      (id) => id.textContent,
    ),
  ).toEqual(["1", "4"]);
});

it("draws a ledger with no baseline, and no bar before its first kept trial", () => {
  const { container } = render(
    <TrialLedger
      gates={["Applies", "Gate 1"]}
      baseline={undefined}
      trials={[
        {
          explorer: "e1",
          idea: "Rejected",
          stop: { gate: 0, word: "rejected" },
        },
        { explorer: "e1", idea: "Unmeasured" },
        { explorer: "e2", idea: "Kept", measured: 0 },
        { explorer: "e2", idea: "Better", measured: 40 },
      ]}
      tally="4 submitted"
    />,
  );
  expect(container.querySelector(".experiment-ledger-base")).toBeNull();
  const rows = within(screen.getByRole("list")).getAllByRole("listitem");
  expect(
    rows.map((row) => row.querySelectorAll(".experiment-bar").length),
  ).toEqual([0, 0, 1, 1]);
  // A trial with no measurement is not a kept trial.
  expect(rows.map((row) => row.hasAttribute("data-kept"))).toEqual([
    false,
    false,
    true,
    true,
  ]);
  // A value of zero has a bar of no length, and no length is not a number.
  expect(widths(container, ".experiment-bar")).toEqual(["0.0%", "100.0%"]);
  expect(container.innerHTML).not.toMatch(/NaN|Infinity|undefined/);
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
      <TrialLedger
        gates={["Applies"]}
        baseline={100}
        trials={trials}
        tally="5"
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
