import { render, screen } from "@testing-library/react";
import { expect, it } from "vitest";
import { BranchPlot, PairedPlot } from "./ExperimentPlots";

it("puts the endpoints on the same scale even when the patch is slower", () => {
  const { container } = render(
    <PairedPlot
      rows={[
        { name: "First", base: 50, trial: 40 },
        { name: "Repeat", base: 50, trial: 60 },
      ]}
      domain={[0, 100]}
      reference={50}
      ticks={[0, 50, 100]}
      unit="µs"
    />,
  );
  const positions = [...container.querySelectorAll("circle")].map((dot) =>
    Number(dot.getAttribute("cx")),
  );
  const [base, left, repeated, right] = positions;
  expect(base).toBe(repeated);
  expect(left!).toBeLessThan(base!);
  expect(right! - base!).toBe(base! - left!);
  expect(screen.getByText("−20.0%")).toBeTruthy();
  expect(screen.getByText("+20.0%")).toBeTruthy();
});

it("plots a rejected faster cycle measurement as an open dot without lowering the line", () => {
  const trials = [
    {
      explorer: "e1",
      before: 71000,
      measured: 42000,
      best: 42000,
      kept: true,
      result: "Kept",
    },
    {
      explorer: "e2",
      before: 42000,
      measured: 37000,
      best: 42000,
      kept: false,
      result: "Wall time regressed",
    },
    {
      explorer: "e1",
      before: 42000,
      measured: 31000,
      best: 31000,
      kept: true,
      result: "Kept",
    },
  ];
  const { container } = render(<BranchPlot trials={trials} />);
  const plot = screen.getByRole("img");
  expect(plot.getAttribute("aria-label")).toContain(
    "Trial 2, e2. Wall time regressed at 37000 cycles.",
  );
  expect(plot.getAttribute("aria-label")).toContain("Final best 31000.");
  // Baseline open dot + rejected measured open dot on trial 2
  expect(container.querySelectorAll("circle.experiment-base")).toHaveLength(2);
  // Two kept trials, each with one dot on the curve and one on its explorer lane
  expect(container.querySelectorAll("circle.experiment-dot")).toHaveLength(4);
  expect(container.querySelectorAll("path.experiment-cross")).toHaveLength(1);
});
