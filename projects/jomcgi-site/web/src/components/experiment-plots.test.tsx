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

it("only describes the commits that the diagram already shows", () => {
  const { rerender } = render(<BranchPlot step={0} />);
  const plot = screen.getByRole("img");
  expect(plot.getAttribute("aria-label")).not.toContain("rebase");
  rerender(<BranchPlot step={3} />);
  expect(plot.getAttribute("aria-label")).toContain("B rebases");
  expect(plot.getAttribute("aria-label")).not.toContain("one PR");
});
