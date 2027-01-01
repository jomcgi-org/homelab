import { render, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import {
  LoopDiagram,
  MetricStrip,
  NoiseChart,
  OptFigure,
  RatchetChart,
  count,
  signed,
  type RatchetTrial,
} from "./PerfLoopFigures";

const trials: RatchetTrial[] = [
  { explorer: "e1", value: 600, label: "a cache", detail: "a cache" },
  { explorer: "e2", detail: "conflict", stop: ["conflict"] },
  {
    explorer: "e2",
    value: 500,
    detail: "slow",
    stop: ["wall-time", "guard"],
    callout: ["−16.7% cycles", "rejected by guard"],
  },
  { explorer: "e1", value: 400, label: "a borrow", detail: "a borrow" },
];

const ratchet = (
  <RatchetChart
    metric="est_cycles"
    max={1000}
    ticks={[0, 500, 1000]}
    baseline={1000}
    trials={trials}
    total="−60.0%"
    label="The path of the ratchet"
  />
);

/** The wide and the narrow drawing of a figure. */
const drawings = (container: HTMLElement) =>
  [...container.querySelectorAll<SVGSVGElement>("svg.opt-art")].map((svg) => ({
    svg,
    width: Number(svg.getAttribute("viewBox")!.split(" ")[2]),
  }));

describe("the numbers of a drawing", () => {
  it("writes a count with commas and a change with its sign", () => {
    expect(count(71474.9)).toBe("71,475");
    expect(count(40188.5)).toBe("40,189");
    expect(signed(-18.6)).toBe("−18.6%");
    expect(signed(9)).toBe("+9.0%");
    expect(signed(0.09, 2)).toBe("+0.09%");
    expect(signed(0)).toBe("0.0%");
  });
});

describe("the figure", () => {
  it("has its claim above and its source below, with no control", () => {
    const { container } = render(
      <OptFigure claim="A claim" source="A source">
        <LoopDiagram />
      </OptFigure>,
    );
    const figure = container.querySelector("figure")!;
    expect(figure.firstElementChild!.tagName).toBe("FIGCAPTION");
    expect(figure.lastElementChild!.textContent).toBe("A source");
    expect(within(figure).queryAllByRole("button")).toEqual([]);
    expect(figure.querySelectorAll("[style]")).toHaveLength(0);
  });
});

describe("the path of the ratchet", () => {
  it("draws the same path in a wide and a narrow drawing", () => {
    const { container } = render(ratchet);
    const both = drawings(container);
    expect(both.map(({ width }) => width)).toEqual([1104, 340]);
    // A container query shows one of the two.
    expect(both[0]!.svg.getAttribute("data-from")).toBe("69");
    expect(
      both[1]!.svg.closest("[data-until]")!.getAttribute("data-until"),
    ).toBe("69");
    for (const { svg } of both) {
      expect(svg.getAttribute("role")).toBe("img");
      expect(svg.getAttribute("aria-label")).toBe("The path of the ratchet");
      expect(svg.querySelectorAll('.opt-dot[data-role="focal"]')).toHaveLength(
        2,
      );
    }
  });

  it("starts the scale at zero and steps down only at a kept patch", () => {
    const { container } = render(ratchet);
    const svg = drawings(container)[0]!.svg;
    // Zero is the axis at 400 and the top of the scale is at 40: 0.36 for 1.
    expect(svg.querySelector(".opt-axis")!.getAttribute("d")).toBe(
      "M64 400H1040",
    );
    // Five slots of 195.2 from 64. The path holds 1,000 to trial 1, 600 past
    // the two dropped patches to trial 4, and 400 to the right edge.
    expect(svg.querySelector(".opt-step")!.getAttribute("d")).toBe(
      "M161.6 40H356.8V184H942.4V256H1040",
    );
  });

  it("puts a measured and dropped patch at its own value, under the step", () => {
    const { container } = render(ratchet);
    const svg = drawings(container)[0]!.svg;
    const hollow = svg.querySelector('.opt-dot[data-role="hollow"]')!;
    // Trial 3 measured 500: lower than the step of 600 at 184.
    expect(hollow.getAttribute("cx")).toBe("747.2");
    expect(hollow.getAttribute("cy")).toBe("220");
    expect(svg.textContent).toContain("500 −16.7% cycles");
    expect(svg.textContent).toContain("T3 rejected by guard");
    // Each dropped patch has its reason under its name on the axis.
    expect(svg.textContent).toContain("T2 · e2× conflict");
    expect(svg.textContent).toContain("T3 · e2× wall-timeguard");
    expect(svg.textContent).toContain("T1 · e1kept");
  });

  it("labels each kept step with its value and its cause", () => {
    const { container } = render(ratchet);
    const svg = drawings(container)[0]!.svg;
    expect(svg.textContent).toContain("1,000 baseline");
    expect(svg.textContent).toContain("600T1 a cache");
    expect(svg.textContent).toContain("400T4 a borrow");
    expect(svg.textContent).toContain("−60.0%");
  });

  it("gives the narrow drawing a key with one line for each trial", () => {
    const { container } = render(ratchet);
    const items = within(container).getAllByRole("listitem");
    expect(items.map((item) => item.textContent)).toEqual([
      "T1600 a cache",
      "T2conflict",
      "T3500 slow",
      "T4400 a borrow",
    ]);
    expect(items.map((item) => item.getAttribute("data-state"))).toEqual([
      "kept",
      "dropped",
      "dropped",
      "kept",
    ]);
    // The narrow drawing names only the first and the last value.
    const narrow = drawings(container)[1]!.svg;
    expect(narrow.textContent).toContain("1,000 baseline");
    expect(narrow.textContent).not.toContain("a cache");
  });
});

describe("the metrics of the result", () => {
  it("draws each metric on the scale of its own baseline", () => {
    const { container } = render(
      <MetricStrip
        metrics={[
          {
            name: "cycles",
            role: "primary",
            before: "10",
            after: "4",
            delta: "−60.0%",
            share: 40,
            key: true,
          },
          {
            name: "ns",
            role: "guard",
            before: "2",
            after: "1 µs",
            delta: "−50.0%",
            share: 50,
          },
        ]}
        note="A note"
      />,
    );
    const bars = [...container.querySelectorAll(".opt-bar-now")];
    expect(bars.map((bar) => bar.getAttribute("width"))).toEqual([
      "40%",
      "50%",
    ]);
    // One metric has the hue.
    expect(bars.map((bar) => bar.getAttribute("data-role"))).toEqual([
      "focal",
      "context",
    ]);
    expect(container.querySelector(".opt-metric-values")!.textContent).toBe(
      "10 to 4",
    );
    expect(container.querySelector(".opt-note")!.textContent).toBe("A note");
  });
});

describe("the loop", () => {
  it("draws the same parts in a wide and a narrow drawing", () => {
    const { container } = render(<LoopDiagram />);
    const both = drawings(container);
    expect(both.map(({ width }) => width)).toEqual([1104, 340]);
    expect(both[0]!.svg.getAttribute("aria-label")).toBe(
      both[1]!.svg.getAttribute("aria-label"),
    );
    for (const { svg } of both) {
      // Two explorers, two gates, the ratchet and the pull request.
      expect(svg.querySelectorAll(".opt-box")).toHaveLength(6);
      expect(svg.querySelectorAll(".opt-wall")).toHaveLength(1);
      for (const words of [
        "Untrusted explorers",
        "zero credentials · editable_paths only",
        "ate-mesh",
        "share dead ends",
        "trust boundary",
        "patch bundle in · score & profile out",
        "tests, TLA+ specs & evaluator locked",
        "Gate 1",
        "Gate 2",
        "wall-time + alloc guards",
        "Pareto archive",
        "best_sha",
        "next base + hotspot profile",
        "1 stacked PR",
        "merge queue",
      ])
        expect(svg.textContent, words).toContain(words);
      // Each edge has its verb, and each gate stops to a cross.
      const labels = [...svg.querySelectorAll("text")].map(
        (text) => text.textContent,
      );
      for (const verb of ["patch bundle", "pass", "gain", "stack", "fail"])
        expect(labels, verb).toContain(verb);
      expect(labels.filter((label) => label === "discard")).toHaveLength(1);
      expect(labels.filter((label) => label === "no advance")).toHaveLength(1);
      expect(svg.querySelectorAll(".opt-cross")).toHaveLength(2);
      // One path has the hue: from the explorers to the pull request.
      expect(svg.querySelectorAll('.opt-flow[data-role="focal"]')).toHaveLength(
        1,
      );
    }
  });
});

describe("signal against noise", () => {
  const noise = (
    <NoiseChart
      domain={[-22, 18]}
      ticks={[-20, -10, 0, 10]}
      noisy={{
        name: "Noisy",
        baseline: { name: "Baseline, 3 runs", runs: [-7.2, 0, 7.1] },
        first: { name: "First run", at: -18.6 },
        paired: { name: "Paired runs", runs: [-7.6, 9, 12.8], median: 9 },
      }}
      exact={{
        name: "Exact",
        rows: [
          { name: "Baseline, 6 runs", at: 0, says: "×6 identical" },
          { name: "A probe", at: -8.2 },
          { name: "An unused function", at: 0.09 },
        ],
      }}
      label="Two benchmarks"
    />
  );

  it("puts both benchmarks on one scale, with zero at 55%", () => {
    const { container } = render(noise);
    const both = drawings(container);
    expect(both.map(({ width }) => width)).toEqual([704, 340]);
    // −22 to +18 on a track from 214 to 690, and from 6 to 334.
    expect(
      both.map(
        ({ svg }) =>
          svg.querySelector(".opt-zero")!.getAttribute("d")!.split(" ")[0],
      ),
    ).toEqual(["M475.8", "M186.4"]);
    const svg = both[0]!.svg;
    // The zero line runs from the first row to the axis, through both.
    const rows = [...svg.querySelectorAll('.opt-dot[data-role="ink"]')].map(
      (dot) => Number(dot.getAttribute("cy")),
    );
    const [, , top, bottom] = svg
      .querySelector(".opt-zero")!
      .getAttribute("d")!
      .match(/M([\d.]+) ([\d.]+)V([\d.]+)/)!
      .map(Number);
    expect(top).toBeLessThan(rows[0]!);
    expect(bottom).toBeGreaterThan(rows.at(-1)!);
  });

  it("shades the spread of the baseline and draws the swing across it", () => {
    const { container } = render(noise);
    const svg = drawings(container)[0]!.svg;
    const band = svg.querySelector(".opt-band")!;
    // −7.2 is at 390.1 and +7.1 at 560.3.
    expect(band.getAttribute("x")).toBe("390.1");
    expect(band.getAttribute("width")).toBe("170.2");
    expect(svg.textContent).toContain("baseline jitter, 14.3 pp");
    // The swing starts at −18.6 (254.5) and ends over +9.0 (582.9).
    const swing = svg
      .querySelector('.opt-flow[data-role="focal"]')!
      .getAttribute("d")!;
    expect(swing).toMatch(/^M254\.5 [\d.]+H582\.9V[\d.]+$/);
    expect(svg.textContent).toContain("27.6 pp reversal");
    expect(svg.textContent).toContain("median +9.0%");
    expect(svg.textContent).toContain("−7.6%");
    expect(svg.textContent).toContain("+12.8%");
  });

  it("draws a change of the exact benchmark as a stem from zero", () => {
    const { container } = render(noise);
    const svg = drawings(container)[0]!.svg;
    // Only the probe is far from zero.
    const stems = [...svg.querySelectorAll(".opt-stem")];
    expect(stems).toHaveLength(1);
    expect(stems[0]!.getAttribute("d")).toMatch(/^M475\.8 [\d.]+H378\.2$/);
    expect(svg.textContent).toContain("×6 identical");
    expect(svg.textContent).toContain("−8.2%");
    expect(svg.textContent).toContain("+0.09%");
  });
});
