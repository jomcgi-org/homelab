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

it("does not lower the best line when a faster candidate fails a guard", () => {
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
  const { rerender, container } = render(
    <BranchPlot trials={trials} step={0} />,
  );
  const plot = screen.getByRole("img");
  const marker = () =>
    container.querySelector("circle.experiment-cursor")!.getAttribute("cy");
  const start = marker();
  expect(plot.getAttribute("aria-label")).not.toContain("37000");
  rerender(<BranchPlot trials={trials} step={1} />);
  expect(plot.getAttribute("aria-label")).toContain(
    "37000 cycles. Best so far 42000.",
  );
  expect(marker()).toBe(start);
  rerender(<BranchPlot trials={trials} step={2} />);
  expect(Number(marker())).toBeGreaterThan(Number(start));
});
