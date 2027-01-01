import { readFileSync } from "node:fs";
import { render, screen, waitFor } from "@testing-library/react";
import { Theme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral/built";
import axe from "axe-core";
import { describe, expect, it, vi } from "vitest";
import { FactoryPage } from "../factory-page";
import { SECTIONS } from "../sections";
import { Pages } from "./Pages";
import { fixtureSnapshot, mockFiles } from "./test-fixtures";

const pages = [
  ["/factory", "1 of 5 issues shipped"],
  ["/factory/goals/reading-list", "1 of 5 issues shipped"],
  ["/factory/issues/DEMO-104", "Open a saved reading list"],
  [
    "/factory/sessions/demo-build",
    "Session 1: Remember the saved reading list",
  ],
  ["/factory/work", "Work in progress 3"],
  ["/factory/metrics", "1 issue merged since 6 May"],
  ["/factory/experiments", "Experiments"],
  // One run with a merged PR, one with no kept trial, and one with no
  // measurement at all.
  ["/factory/experiments/HOME-900001-abc1", "discord/render"],
  ["/factory/experiments/HOME-900004-abc4", "reviewer/eval"],
  ["/factory/experiments/HOME-900005-abc5", "envoy-module"],
];

describe.each(["light", "dark"] as const)("%s theme", (mode) => {
  it.each(pages)(
    "%s has no axe violations or inline styles",
    async (path, title) => {
      window.history.replaceState(null, "", path);
      mockFiles();
      if (path === "/factory/metrics") {
        await import("../DashboardPlot");
        // Happy DOM has no layout. Supply a width so axe sees the rendered plots.
        vi.stubGlobal(
          "ResizeObserver",
          class {
            constructor(private readonly callback: ResizeObserverCallback) {}

            observe(target: Element) {
              this.callback(
                [
                  {
                    target,
                    contentRect: new DOMRect(0, 0, 360, 200),
                  } as ResizeObserverEntry,
                ],
                this as unknown as ResizeObserver,
              );
            }

            unobserve() {}

            disconnect() {}
          },
        );
      }
      const styles = [...document.querySelectorAll("style")];
      const { container } = render(
        <Theme theme={neutralTheme} mode={mode}>
          <FactoryPage />
        </Theme>,
      );
      await screen.findByRole("heading", { level: 1, name: title });
      if (path === "/factory/metrics") {
        await waitFor(() =>
          expect(
            container.querySelectorAll(".dashboard-chart-plot svg"),
          ).toHaveLength(6),
        );
        // The fixture has no merge in its last 7 days.
        for (const quiet of [
          "Deploy frequency: no data for the last 7 days.",
          "Change failure rate and time to restore: no data for the last 7 days.",
        ])
          expect(screen.getByText(quiet)).toBeTruthy();
        // A column is never wider than the cap.
        const columns = screen
          .getByRole("img", { name: /^Merged per week\./ })
          .querySelectorAll('[data-mark="column"]');
        expect(columns).toHaveLength(3);
        for (const column of columns) {
          const width = Number(column.getAttribute("width"));
          expect(width).toBeGreaterThan(0);
          expect(width).toBeLessThanOrEqual(64);
        }
      }
      // Include every tool call and the burn-up table in the accessibility
      // check. The chart tables are always in the tree.
      for (const details of container.querySelectorAll("details"))
        details.open = true;
      const results = await axe.run(container, {
        rules: { "color-contrast": { enabled: false } },
      });
      expect(
        results.violations.map(({ id, nodes }) => ({
          id,
          targets: nodes.map((node) => node.target),
        })),
      ).toEqual([]);
      expect(container.querySelectorAll("script, style")).toHaveLength(0);
      // The site's sources hold no inline style, and the pre-rendered shell
      // has no style attribute (factory-built.test.mjs), because the CSP
      // blocks one in HTML. A component may set custom properties at
      // runtime through the CSS object model, which the CSP allows
      // (HOME-965). Any other declaration is a style written by hand.
      // An Astryx layer, a popover, also places itself at runtime.
      for (const element of container.querySelectorAll(
        "[style]:not([popover])",
      ))
        for (const declaration of (element.getAttribute("style") ?? "")
          .split(";")
          .map((part) => part.trim())
          .filter(Boolean))
          expect(declaration, element.outerHTML.slice(0, 200)).toMatch(/^--/);
      expect([...document.querySelectorAll("style")]).toEqual(styles);
    },
    // The first scan of a page takes 1 to 2 seconds, and more on a loaded
    // executor. The default limit of 5 seconds failed a run with no fault.
    20_000,
  );
});

it("keeps CSP, the client-route rewrite and the live Factory link", () => {
  const headers = readFileSync("public/_headers", "utf8");
  expect(headers).toContain("style-src 'self'");
  expect(headers).not.toMatch(/unsafe-inline|unsafe-eval/);
  expect(
    readFileSync("public/_redirects", "utf8").match(/^\/factory.*$/gm),
  ).toEqual([
    "/factory/models /factory/models/ 200",
    "/factory/models/ /factory/models/ 200",
    "/factory /factory/ 200",
    "/factory/work /factory/work 200",
    "/factory/work/ /factory/work 200",
    "/factory/metrics /factory/metrics 200",
    "/factory/metrics/ /factory/metrics 200",
    "/factory/experiments /factory/experiments 200",
    "/factory/experiments/ /factory/experiments 200",
    "/factory/goals /factory/ 200",
    "/factory/goals/ /factory/ 200",
    "/factory/issues /factory/ 200",
    "/factory/issues/ /factory/ 200",
    "/factory/sessions /factory/ 200",
    "/factory/sessions/ /factory/ 200",
    "/factory/goals/:id /factory/goals/project 200",
    "/factory/goals/:id/ /factory/goals/project 200",
    "/factory/issues/:id /factory/issues/issue 200",
    "/factory/issues/:id/ /factory/issues/issue 200",
    "/factory/sessions/:id /factory/sessions/session 200",
    "/factory/sessions/:id/ /factory/sessions/session 200",
    "/factory/experiments/:id /factory/experiments/run 200",
    "/factory/experiments/:id/ /factory/experiments/run 200",
  ]);
  expect(SECTIONS.find(({ path }) => path === "/factory")).toMatchObject({
    live: true,
  });
});

it("keeps usable goal links when the story is not available", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages path="/factory" snapshot={{ ...snapshot, story: null }} />);
  expect(screen.getByText("Story not available.")).toBeDefined();
  expect(
    screen
      .getByRole("link", { name: "Return to the reading list" })
      .getAttribute("href"),
  ).toBe("/factory/goals/reading-list");
});

it("never interprets tool input, output or diffs as HTML or Markdown", async () => {
  const snapshot = await fixtureSnapshot();
  const session = snapshot.sessions["demo-correction"]!;
  const payload =
    '<script>alert("fixture")</script> [link](https://example.invalid)';
  session.turns = [
    {
      number: 1,
      at: "2030-05-20T13:00:00Z",
      role: "assistant",
      withheld: false,
      text: payload,
      toolCalls: [{ name: payload, input: payload, output: payload }],
      diff: payload,
    },
  ];
  const { container } = render(
    <Pages path="/factory/sessions/demo-correction" snapshot={snapshot} />,
  );
  for (const pre of container.querySelectorAll("pre"))
    expect(pre.textContent?.trim()).toBe(payload);
  expect(
    container.querySelectorAll("script, a[href='https://example.invalid']"),
  ).toHaveLength(0);
});

it("converts the seven-day merge count to merges a day", async () => {
  const snapshot = await fixtureSnapshot();
  snapshot.story!.stats.sevenDayMerges = {
    label: "Merged in seven days",
    value: 14,
    unit: "issues",
  };
  render(<Pages path="/factory/metrics" snapshot={snapshot} />);
  const frequency = screen.getByText(/^Deploy frequency:/);
  expect(frequency.textContent).toBe(
    "Deploy frequency: 2 issues merged a day, over the last 7 days.",
  );
});
