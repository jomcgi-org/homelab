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
  { value: 600, label: "a cache", detail: "a cache" },
  { detail: "conflict", stop: "conflict" },
  { value: 500, detail: "slow", stop: "wall-time guard" },
  { value: 400, label: "a borrow", detail: "a borrow" },
];

const ratchet = (
  <RatchetChart
    metric="cycles per request"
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
    expect(svg.textContent).toContain("0.5k · wall-time guard");
    // The axis has a number for each trial, and a mark for what it did: a
    // dot for the two kept patches and a cross for the two dropped ones.
    const ticks = [...svg.querySelectorAll('.opt-t[data-kind="tick"]')].map(
      (tick) => tick.textContent,
    );
    expect(ticks).toEqual(["0", "0.5k", "1k", "base", "1", "2", "3", "4"]);
    const marks = (selector: string) =>
      [...svg.querySelectorAll(selector)].filter(
        (mark) => mark.getAttribute("cy") === "400",
      );
    expect(marks('.opt-dot[data-role="key"]')).toHaveLength(2);
    expect(
      [...svg.querySelectorAll(".opt-cross")].filter((cross) =>
        cross.getAttribute("d")!.includes(" 396.5l"),
      ),
    ).toHaveLength(2);
    // A dropped patch has no words under the axis.
    expect(svg.textContent).not.toContain("conflict");
  });

  it("labels the ends of the path, and each kept step with its cause", () => {
    const { container } = render(ratchet);
    const svg = drawings(container)[0]!.svg;
    const labels = [...svg.querySelectorAll("text")].map(
      (text) => text.textContent,
    );
    for (const words of ["1,000", "400", "a cache", "a borrow", "−60.0%"])
      expect(labels, words).toContain(words);
    // A step between the ends has no number.
    expect(labels).not.toContain("600");
  });

  it("gives the narrow drawing a key with one line for each trial", () => {
    const { container } = render(ratchet);
    const items = within(container).getAllByRole("listitem");
    expect(items.map((item) => item.textContent)).toEqual([
      "1600 a cache",
      "2conflict",
      "3500 slow",
      "4400 a borrow",
    ]);
    expect(items.map((item) => item.getAttribute("data-state"))).toEqual([
      "kept",
      "dropped",
      "dropped",
      "kept",
    ]);
    // The narrow drawing names only the first and the last value.
    const narrow = drawings(container)[1]!.svg;
    expect(narrow.textContent).toContain("1,000");
    expect(narrow.textContent).not.toContain("a cache");
    expect(narrow.textContent).not.toContain("wall-time guard");
  });
});

describe("the metrics of the result", () => {
  it("writes each metric as one line of words, with no bar", () => {
    const { container } = render(
      <MetricStrip
        metrics={[
          { name: "cycles", before: "10", after: "4", delta: "−60.0%" },
          { name: "wall time", before: "2", after: "1 µs", delta: "−50.0%" },
        ]}
        note="A note"
      />,
    );
    expect(
      [...container.querySelectorAll(".opt-metric")].map(
        (metric) => metric.textContent,
      ),
    ).toEqual(["cycles 10 to 4 (−60.0%)", "wall time 2 to 1 µs (−50.0%)"]);
    // The arrow is a drawing, and a reader of the screen hears "to".
    expect(container.querySelectorAll("svg.opt-to[aria-hidden]")).toHaveLength(
      2,
    );
    expect(container.querySelectorAll("rect")).toHaveLength(0);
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
      // No box has more than two lines, and no line is long.
      const labels = [...svg.querySelectorAll("text")].map(
        (text) => text.textContent!,
      );
      for (const words of [
        "Explorers",
        "e1",
        "e2",
        "ate-mesh",
        "editable files only",
        "trust boundary",
        "patch",
        "Gate 1",
        "tests & TLA+",
        "Gate 2",
        "Cachegrind + guards",
        "Ratchet",
        "best_sha",
        "1 PR",
        "discard",
        "no advance",
      ])
        expect(
          labels.filter((label) => label === words),
          words,
        ).toHaveLength(1);
      expect(labels.join(" ")).toMatch(/next base \+ profile/);
      expect(labels.length).toBeLessThanOrEqual(18);
      for (const label of labels) expect(label.length).toBeLessThan(20);
      // The flow says what an edge does: only the patch has a word.
      for (const verb of ["pass", "gain", "stack", "fail"])
        expect(labels, verb).not.toContain(verb);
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
        flip: { name: "A patch", from: -18.6, to: 9 },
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
    // The zero line runs from the band to the axis, through both.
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
    expect(top).toBe(Number(svg.querySelector(".opt-band")!.getAttribute("y")));
  });

  it("shades the spread of the baseline and draws the swing across it", () => {
    const { container } = render(noise);
    const svg = drawings(container)[0]!.svg;
    const band = svg.querySelector(".opt-band")!;
    // −7.2 is at 390.1 and +7.1 at 560.3.
    expect(band.getAttribute("x")).toBe("390.1");
    expect(band.getAttribute("width")).toBe("170.2");
    expect(svg.textContent).toContain("baseline jitter · 14.3 pp");
    // The one arrow starts at −18.6 (254.5) and its head ends at +9.0 (582.9).
    const arrows = svg.querySelectorAll('.opt-flow[data-role="bold"]');
    expect(arrows).toHaveLength(1);
    expect(arrows[0]!.getAttribute("d")).toMatch(/^M254\.5 [\d.]+H572\.9$/);
    expect(
      svg.querySelector('.opt-head[data-role="focal"]')!.getAttribute("points"),
    ).toMatch(/ 582\.9 /);
    expect(svg.textContent).toContain("27.6 pp flip");
    const labels = [...svg.querySelectorAll("text")].map(
      (text) => text.textContent,
    );
    expect(labels).toContain("−18.6%");
    expect(labels).toContain("+9.0%");
    // A run of the baseline has a mark and no number.
    expect(svg.querySelectorAll('.opt-dot[data-role="hollow"]')).toHaveLength(
      3,
    );
    expect(labels).not.toContain("−7.2%");
    expect(labels).not.toContain("+7.1%");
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
