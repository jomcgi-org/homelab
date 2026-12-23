import { render, screen, waitFor } from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import { Pages } from "./factory/Pages";
import { fixtureSnapshot } from "./factory/test-fixtures";
import { StarsPage } from "./stars-page";

// The files of an older build that a deploy removed under an open tab.
vi.mock("./factory/BurnUpPlot", () => {
  throw new Error("404");
});
vi.mock("./DashboardPlot", () => {
  throw new Error("404");
});
vi.mock("./stars-map", () => {
  throw new Error("404");
});
// React reports the error that a boundary caught.
beforeEach(() => {
  vi.spyOn(console, "error").mockImplementation(() => {});
});

it.each([
  ["/factory/goals/reading-list", 1],
  ["/factory/metrics", 6],
])("keeps %s when its charts do not load", async (path, charts) => {
  const { container } = render(
    <Pages snapshot={await fixtureSnapshot()} path={path} />,
  );
  await waitFor(() =>
    expect(
      screen.getAllByText(
        "The chart could not load. Reload the page to retry.",
      ),
    ).toHaveLength(charts),
  );
  expect(screen.getByRole("heading", { level: 1 })).toBeTruthy();
  // A screen reader still has the name and the values of each chart.
  expect(
    screen.getAllByRole("img", { name: /Values are in the table/ }),
  ).toHaveLength(charts);
  expect(container.querySelectorAll(".chart-values table")).toHaveLength(
    charts,
  );
});

it("keeps the stars page when its map does not load", async () => {
  render(<StarsPage />);
  const message = await screen.findByText(/^The map could not load/);
  expect(message.getAttribute("role")).toBe("status");
  expect(screen.getByRole("heading", { level: 1 })).toBeTruthy();
});
