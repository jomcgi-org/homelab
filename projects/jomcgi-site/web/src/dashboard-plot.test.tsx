import { render } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import DashboardPlot from "./DashboardPlot";

/** The width in px of a column chart on a phone. */
const phone = 326;

/** The values that a plot shows above its columns, and the centre of each. */
function shownValues(values: readonly (number | null)[], width = phone) {
  // Happy DOM has no layout. Supply a width so the plot renders.
  vi.stubGlobal(
    "ResizeObserver",
    class {
      constructor(private readonly callback: ResizeObserverCallback) {}

      observe(target: Element) {
        this.callback(
          [
            {
              target,
              contentRect: new DOMRect(0, 0, width, 176),
            } as ResizeObserverEntry,
          ],
          this as unknown as ResizeObserver,
        );
      }

      unobserve() {}

      disconnect() {}
    },
  );
  const { container } = render(
    <DashboardPlot
      points={values.map((value, index) => ({ label: `${index}`, value }))}
      unit="%"
      maximum={100}
      formatValue={(value) => `${value}%`}
    />,
  );
  return [...container.querySelectorAll(".dashboard-chart-values text")].map(
    (label) => ({
      text: label.textContent,
      x: Number(label.getAttribute("x")),
    }),
  );
}

const texts = (values: readonly (number | null)[], width?: number) =>
  shownValues(values, width).map(({ text }) => text);

it("shows the value of each column that has room, and none for a gap", () => {
  expect(texts([12.5, null, 100, 0])).toEqual(["12.5%", "100%", "0%"]);
});

// The width in px that a browser gives to each pair of values in the page's font.
it.each([
  { value: 92.6, last: 90.8, width: 38 },
  { value: 92, last: 90, width: 27 },
])(
  "keeps $value% clear of its neighbours, and shows the last value",
  ({ value, last, width }) => {
    for (const weeks of [5, 7, 8, 11, 20, 53]) {
      const shown = shownValues([...Array(weeks - 1).fill(value), last]);
      expect(shown.length).toBeGreaterThan(3);
      expect(shown.at(-1)?.text).toBe(`${last}%`);
      // The edges of the plot cut no value.
      const places = shown.map(({ x }) => x);
      expect(places[0]).toBeGreaterThanOrEqual(width / 2);
      expect(places.at(-1)).toBeLessThanOrEqual(phone - width / 2);
      for (const [index, x] of places.slice(1).entries())
        expect(x - places[index]!).toBeGreaterThan(width);
    }
  },
);

it("leaves out values in a regular rhythm, whatever their widths", () => {
  expect(texts([92.6, 5, 92.6, 5, 92.6, 5, 92.6, 5])).toEqual(
    Array(4).fill("5%"),
  );
});

it("shows no value in a plot that is narrower than the value", () => {
  expect(texts([12.5], 36)).toEqual([]);
});
