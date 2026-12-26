import { render } from "@testing-library/react";
import type { ComponentProps } from "react";
import { expect, it, vi } from "vitest";
import DashboardPlot from "./DashboardPlot";

/** The width in px of a column chart on a phone. */
const phone = 326;

/** The values that a plot shows above its columns, and the centre of each. */
function shownValues(
  values: readonly (number | null)[],
  width = phone,
  options: Partial<ComponentProps<typeof DashboardPlot>> = {},
) {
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
      {...options}
    />,
  );
  return [...container.querySelectorAll(".dashboard-chart-values text")].map(
    (label) => ({
      text: label.textContent,
      x: Number(label.getAttribute("x")),
      index: Number(label.getAttribute("data-index")),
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

it("always shows the value of the claim, with the same rhythm at its sides", () => {
  for (const focal of [0, 3, 6]) {
    const shown = shownValues([92.6, 5, 92.6, 5, 92.6, 5, 92.6], phone, {
      focal,
    });
    expect(shown.map(({ index }) => index)).toContain(focal);
    const gaps = shown.slice(1).map(({ index }, n) => index - shown[n]!.index);
    expect(new Set(gaps).size).toBe(1);
    // The first and the last value stay in the plot.
    expect(shown[0]!.x).toBeGreaterThanOrEqual(19);
    expect(shown.at(-1)!.x).toBeLessThanOrEqual(phone - 19);
  }
});

const marks = (kind: string) =>
  [...document.querySelectorAll(`[data-mark="${kind}"]`)].map((mark) => [
    Number(mark.getAttribute("data-index")),
    mark.getAttribute("data-role"),
  ]);

it("gives each mark its place and its role", () => {
  shownValues([30, null, 40, 12], phone, { focal: 2, open: 3 });
  expect(marks("column")).toEqual([
    [0, "context"],
    [2, "focal"],
    [3, "open"],
  ]);
});

it("breaks a line at a gap, and sets the way to an open week apart", () => {
  shownValues([30, 35, null, 40, 50, 12], phone, {
    form: "line",
    focal: 4,
    open: 5,
  });
  expect(marks("line").map(([, role]) => role)).toEqual([
    "focal",
    "focal",
    "open",
  ]);
  expect(marks("point")).toEqual([
    [0, "line"],
    [1, "line"],
    [3, "line"],
    [4, "focal"],
    [5, "open"],
  ]);
});

it("shows no value in a plot that is narrower than the value", () => {
  expect(texts([12.5], 36)).toEqual([]);
});
