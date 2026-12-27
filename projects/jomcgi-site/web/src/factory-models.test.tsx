import { readFileSync } from "node:fs";
import { render, screen, within } from "@testing-library/react";
import axe from "axe-core";
import { afterEach, describe, expect, it } from "vitest";
import { Theme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral/built";
import type { ReactNode } from "react";
import { FactoryModelsPage } from "./factory-models-page";
import { LAYOUT } from "./factory-models/mock";
import specs from "./factory-models/specs.json";
import { HomePage } from "./home-page";
import { NotFoundPage } from "./not-found-page";
import { PAGES } from "./pages";
import { GROUPS, SECTIONS, UNLISTED_PATHS, sectionsIn } from "./sections";
import { sitemap } from "./sitemap";

const page = (node: ReactNode) =>
  render(<Theme theme={neutralTheme}>{node}</Theme>);

afterEach(() => {
  window.history.replaceState(null, "", "/factory/models");
});

describe("the models page", () => {
  it("opens on the whole lifecycle and lists every station and model", () => {
    page(<FactoryModelsPage />);
    expect(
      screen.getByRole("heading", { level: 1, name: "Models" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("heading", { level: 2, name: "Whole lifecycle" }),
    ).toBeTruthy();
    const names = [...LAYOUT.stations, ...LAYOUT.infra, ...LAYOUT.packs].map(
      (name) => name.replace(/\?$/, ""),
    );
    for (const name of names) expect(screen.getAllByText(name).length).toBe(1);
    expect(
      screen.getByText(/10 of 14 stations have a TLA\+ model/),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "Source: TLC 2.19 runs of the repo's specs, snapshot 2026-12-05; station order and chords are a mock.",
      ),
    ).toBeTruthy();
  });

  it("holds the snapshot's counts: 18 models, 20 witnesses, 67 counterexamples", () => {
    expect(specs).toHaveLength(18);
    expect(specs.reduce((sum, model) => sum + model.W.length, 0)).toBe(20);
    expect(specs.reduce((sum, model) => sum + model.T.length, 0)).toBe(67);
    expect(specs.reduce((sum, model) => sum + model.nb, 0)).toBe(72);
  });

  it("selects the station a deep link names", () => {
    window.history.replaceState(null, "", "/factory/models#merge_queue");
    page(<FactoryModelsPage />);
    expect(
      screen.getByRole("heading", { level: 2, name: "merge_queue" }),
    ).toBeTruthy();
    expect(screen.getByText(/Goal: TLC must reach/)).toBeTruthy();
    expect(window.location.hash).toBe("#merge_queue");
  });

  it("selects the counterexample a deep link names", () => {
    window.history.replaceState(
      null,
      "",
      "/factory/models#GitHubPR--stale_queue_entry",
    );
    page(<FactoryModelsPage />);
    expect(
      screen.getByRole("heading", { level: 2, name: "GitHubPR" }),
    ).toBeTruthy();
    const run = screen
      .getByRole("slider")
      .closest("section")!
      .querySelector<HTMLElement>(".models-run")!;
    expect(within(run).getByText("stale_queue_entry")).toBeTruthy();
    expect(within(run).getByText("MergedHeadGated")).toBeTruthy();
    expect(
      screen.getByRole("slider", { name: "Counterexample of GitHubPR" }),
    ).toBeTruthy();
    expect(window.location.hash).toBe("#GitHubPR--stale_queue_entry");
  });

  it("opens a station with no model on its questions", () => {
    window.history.replaceState(null, "", "/factory/models#coder-push");
    page(<FactoryModelsPage />);
    expect(
      screen.getByRole("heading", {
        level: 3,
        name: "What would a spec for coder push check?",
      }),
    ).toBeTruthy();
  });

  it("ignores an address that names nothing", () => {
    window.history.replaceState(null, "", "/factory/models#nope");
    page(<FactoryModelsPage />);
    expect(
      screen.getByRole("heading", { level: 2, name: "Whole lifecycle" }),
    ).toBeTruthy();
  });

  it("has no axe violations with a counterexample open", async () => {
    window.history.replaceState(
      null,
      "",
      "/factory/models#session_slots--send_after_fence",
    );
    const { container } = page(<FactoryModelsPage />);
    const results = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(
      results.violations.map((violation) => ({
        id: violation.id,
        nodes: violation.nodes.map((node) => node.target.join(" ")),
      })),
    ).toEqual([]);
  }, 60_000);
});

describe("the models page is unlisted", () => {
  it("is no section, and no page links to it", () => {
    expect(UNLISTED_PATHS).toContain("/factory/models");
    expect(SECTIONS.map(({ path }) => path)).not.toContain("/factory/models");
    expect(
      GROUPS.flatMap(sectionsIn).some(({ path }) =>
        path.startsWith("/factory/models"),
      ),
    ).toBe(false);
    for (const Page of [HomePage, NotFoundPage, FactoryModelsPage]) {
      const { container, unmount } = page(<Page />);
      expect(
        [...container.querySelectorAll("a")].filter((link) =>
          (link.getAttribute("href") ?? "").includes("/factory/models"),
        ),
      ).toEqual([]);
      unmount();
    }
  });

  it("stays out of the sitemap, which still lists Factory", () => {
    const xml = sitemap(Object.keys(PAGES));
    expect(xml).toContain("<loc>https://jomcgi.dev/factory</loc>");
    expect(xml).not.toContain("/factory/models");
  });

  it("asks crawlers not to index it, in the page and in its headers", () => {
    const html = readFileSync("factory/models/index.html", "utf8");
    expect(html).toContain("<title>Models · Factory · jomcgi.dev</title>");
    expect(html).toContain(
      '<meta name="robots" content="noindex, nofollow" />',
    );
    expect(readFileSync("public/_headers", "utf8")).toMatch(
      /\n\/factory\/models\n {2}X-Robots-Tag: noindex, nofollow/,
    );
  });

  it("serves both models paths from their own entry before dynamic rules", () => {
    const rules = readFileSync("public/_redirects", "utf8").split("\n");
    const own = rules.indexOf("/factory/models /factory/models/ 200");
    expect(own).toBeGreaterThanOrEqual(0);
    expect(rules.indexOf("/factory/models/ /factory/models/ 200")).toBe(
      own + 1,
    );
    const firstDynamic = rules.findIndex((line) =>
      /\*|:[A-Za-z]/.test(line.split(" ")[0]!),
    );
    expect(own + 1).toBeLessThan(firstDynamic);
  });
});
