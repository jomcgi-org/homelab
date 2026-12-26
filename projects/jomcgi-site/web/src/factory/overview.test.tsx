import { render, screen, within } from "@testing-library/react";
import { afterEach, beforeAll, expect, it, vi } from "vitest";
import type { Variant } from "../../factory-variants.mjs";
import { FactoryPage } from "../factory-page";
import { formatDate } from "./data";
import { OverviewPending } from "./Overview";
import { meaning } from "./overview-text";
import { Pages } from "./Pages";
import { fixtureSnapshot, mockFiles, overviewSnapshot } from "./test-fixtures";
import { wayCandidates } from "./way";

// The charts come on demand.
beforeAll(async () => {
  await Promise.all([import("./BurnUpPlot"), import("../DashboardPlot")]);
});
afterEach(() => void vi.useRealTimers());

const hrefs = (links: Iterable<Element>) =>
  [...links].map((link) => link.getAttribute("href"));
const texts = (all: Iterable<Element>) =>
  [...all].map((each) => each.textContent);
const heads = () => texts(screen.getAllByRole("heading"));
const show = async (
  name: Variant,
  path = "/factory",
  options?: Parameters<typeof overviewSnapshot>[1],
) => {
  const snapshot = await overviewSnapshot(name, options);
  const { container } = render(<Pages snapshot={snapshot} path={path} />);
  return { snapshot, container, all: container.textContent! };
};
/** The number of a text such as "1,018 shipped". */
const number = (text: string) =>
  Number(/[\d,]+/.exec(text)![0].replaceAll(",", ""));
/** The issues of a project that shipped, by each state. */
const states = (index: { state?: string }[]) => (state: string) =>
  index.filter((entry) => entry.state === state).length;

it("tells the story in the order of the brief", async () => {
  const { container } = await show("fresh");
  expect(heads()).toEqual([
    expect.stringMatching(/^343 of 449 issues shipped$/),
    "In work now",
    "The way of one issue",
    "The pace",
    "Latest shipped",
  ]);
  const figures = texts(container.querySelectorAll("figure figcaption"));
  expect(figures).toEqual([
    expect.stringMatching(/^\d+% shipped, \d+% stopped and \d+% are in work$/),
    expect.stringMatching(/^[\d.]+ hours from issue to merge$/),
    "45 issues merged in the week of 21 Dec",
  ]);
  // Both counts of the claim stand on the marker.
  expect(container.querySelector("h1 em")?.textContent).toBe("343 of 449");
  expect(
    hrefs(screen.getAllByRole("link", { name: /Explore|See the/ })),
  ).toEqual(["/factory/work", "/factory/metrics"]);
  expect(texts(container.querySelectorAll("figure .comment"))).toEqual([
    expect.stringMatching(/^It took \d+ sessions? and \d+ review rounds?\.$/),
    "The week before counts 38 and misses work. I retired Factory v1 on 15 Dec.",
  ]);
  // The three numbers of equal weight are gone.
  expect(container.textContent).not.toMatch(/median/i);
});

it.each(["old", "mixed", "fresh"] as const)(
  "counts each number of the overview from the one index: %s",
  async (name) => {
    const { snapshot, container } = await show(name);
    const count = states(snapshot.index);
    const claim = container.querySelector("h1 em")!.textContent!;
    expect(claim).toBe(`${count("Shipped")} of ${snapshot.index.length}`);
    // The key of the plot, and the way from each count to its list.
    for (const key of container.querySelectorAll(".unit-key button"))
      expect(number(key.textContent!)).toBe(
        count(
          {
            shipped: "Shipped",
            stopped: "Stopped",
            review: "In review",
            merging: "In merge queue",
            running: "Working",
          }[key.getAttribute("data-state")!]!,
        ),
      );
    const lists = screen.getByRole("navigation", { name: "Lists in Work" });
    const links = within(lists).getAllByRole("link");
    expect(links).toHaveLength(
      container.querySelectorAll(".unit-key button").length,
    );
    expect(
      links.reduce((sum, link) => sum + number(link.textContent!), 0),
    ).toBe(snapshot.index.length);
    expect(links[0]!.getAttribute("href")).toBe("/factory/work?state=shipped");
    // Shipped and merged are two counts, and the page says so.
    const merged = snapshot.index.filter((entry) => entry.mergedAt).length;
    expect(count("Shipped")).not.toBe(merged);
    expect(container.textContent).toContain(
      `The counts differ: ${count("Shipped")} shipped, ${merged} merged.`,
    );
  },
);

it("names the three eras beside the dates of the overview", async () => {
  const { container } = await show("mixed");
  const facts = container.querySelector("header dl")!;
  expect(texts(facts.querySelectorAll("dt")).slice(-3)).toEqual([
    "Factory v1",
    "Transition",
    "Factory v2",
  ]);
  expect(texts(facts.querySelectorAll("dd")).slice(-3)).toEqual([
    "14 Nov to 15 Dec 2026",
    "Interactive T3 sessions",
    "Launch date TBD",
  ]);
  expect(container.querySelector("header")?.textContent).toContain(
    "I retired Factory v1 on 15 Dec.",
  );
  expect(container.textContent).toContain(
    "Week of 14 Dec 2026, T3 from 15 Dec",
  );
});

it.each(["/factory", "/factory/metrics"])(
  "keeps the 2030 fixture free of homelab history on %s",
  async (path) => {
    const snapshot = await fixtureSnapshot();
    const { container } = render(<Pages snapshot={snapshot} path={path} />);
    expect(container.textContent).toContain("2030");
    expect(container.textContent).not.toMatch(
      /Factory v[12]|T3|Transition|14 Dec|15 Dec/,
    );
  },
);

it("says nothing is now when the data has ended", async () => {
  const { all } = await show("old");
  expect(all).toContain("24 Oct to 12 Dec 2026");
  expect(all).not.toMatch(/Factory v[12]|T3|Transition/);
  expect(heads()).toContain("In work on 12 Dec 2026");
  expect(all).toMatch(/\d+% were in work on 12 Dec 2026/);
  expect(all).toContain("hollow: the week of 7 Dec, with data to 12 Dec");
  expect(all).not.toMatch(/\bnow\b|\bso far\b|this week|\bare in work\b/);
});

it("keeps the current series of mixed data apart from the ones that ended", async () => {
  const { all, container } = await show("mixed");
  expect(heads()).toContain("In work now");
  expect(all).toContain("24 Oct to 29 Dec 2026");
  expect(all).toMatch(/so far this week/);
  // The way has the date of its own merge, which is 12 December.
  expect(container.querySelector(".way-steps")).not.toBeNull();
  expect(all).toMatch(/DEMO-\d+, merged 12 Dec 2026/);
  // Hours, reviews and tokens end on 12 December, so no number of them is here.
  expect(all).not.toMatch(/median|token|first.pass/i);
});

it("follows the newest issue with a whole history", async () => {
  const { snapshot, container } = await show("fresh");
  const { issueKey, mergedAt } = wayCandidates(snapshot.index)[0]!;
  const way = container.querySelector(".way-steps")!.closest("section")!;
  expect(way.textContent).toContain(issueKey);
  expect(way.querySelector("time")?.getAttribute("datetime")).toBe(mergedAt);
  const link = way.querySelector<HTMLAnchorElement>(".overview-issue a")!;
  expect(link.getAttribute("href")).toBe(`/factory/issues/${issueKey}`);
  expect(link.textContent).toBe(snapshot.issues[issueKey]!.title);
});

it("has no way when each history is too thin", async () => {
  // Without its opening an issue has no whole way.
  const snapshot = await fixtureSnapshot();
  const issues = Object.fromEntries(
    Object.entries(snapshot.issues).map(([key, issue]) => [
      key,
      issue && { ...issue, timeline: issue.timeline.slice(-2) },
    ]),
  );
  render(<Pages snapshot={{ ...snapshot, issues }} path="/factory" />);
  expect(heads()).not.toContain("The way of one issue");
});

it("links each row to its issue, the newest first", async () => {
  const { snapshot } = await show("fresh");
  const rows = within(screen.getByRole("list", { name: "Latest shipped" }));
  const newest = snapshot.index
    .filter(({ state }) => state === "Shipped")
    .sort((a, b) => Date.parse(b.updatedAt!) - Date.parse(a.updatedAt!))
    .slice(0, 5);
  expect(hrefs(rows.getAllByRole("link"))).toEqual(
    newest.map(({ issueKey }) => `/factory/issues/${issueKey}`),
  );
  expect(texts(document.querySelectorAll(".row-facts")).at(-5)).toBe(
    `merged ${formatDate(newest[0]!.mergedAt!)}`,
  );
  expect(
    screen
      .getByRole("link", { name: /^All \d+ shipped issues$/ })
      .getAttribute("href"),
  ).toBe("/factory/work?state=shipped");
});

it("shows the narrative of the publisher in place of its own words", async () => {
  const own = await show("fresh");
  expect(own.all).toContain("I retired Factory v1 on 15 Dec.");
  own.container.remove();
  const told = await show("fresh", "/factory", {
    narrative: ["This month was for readers.", "It has one more week."],
  });
  expect(told.container.querySelector("header p + h1 + p")?.textContent).toBe(
    "This month was for readers. It has one more week.",
  );
  expect(told.all).not.toContain("I work with agents in T3");
});

it("lists the projects only when there are two or more", async () => {
  const { snapshot } = await show("fresh", "/factory", { second: true });
  const rows = within(screen.getByRole("list", { name: "Projects" }));
  expect(hrefs(rows.getAllByRole("link"))).toEqual([
    "/factory/goals/reading-list",
    "/factory/goals/quiet-shelf",
  ]);
  const own = snapshot.index.filter(({ goalId }) => goalId === "quiet-shelf");
  expect(rows.getAllByRole("listitem")[1]!.textContent).toContain(
    `${states(own)("Shipped")} of ${own.length} shipped`,
  );
});

it("tells a project in the form of the overview", async () => {
  const { snapshot, container, all } = await show(
    "old",
    "/factory/goals/reading-list",
  );
  const shipped = states(snapshot.index)("Shipped");
  expect(heads()).toEqual([
    `${shipped} of 313 issues shipped`,
    "Scope and delivery",
    "Issues by state",
  ]);
  expect(
    container.querySelector("[data-title]")?.getAttribute("data-title"),
  ).toBe("Return to the reading list");
  const meter = container.querySelector<HTMLElement>(".meter")!;
  expect([meter.dataset.value, meter.dataset.max]).toEqual([
    `${shipped}`,
    "313",
  ]);
  expect(meter.textContent).toBe("76% of 313 issues shipped");
  expect(texts(container.querySelectorAll("header dt"))).toEqual([
    "Last state",
    "Data",
  ]);
  // The merges of the chart and the shipped issues are two counts.
  expect(container.querySelector("figcaption")?.textContent).toMatch(
    /^219 of 313 issues merged from 24 Oct to 12 Dec 2026$/,
  );
  expect(all).not.toMatch(/\bnow\b|\bso far\b|\bhave merged\b/);
  // What the two counts mean stands one time, under the chart.
  expect(texts(container.querySelectorAll("figure .source"))).toEqual([
    `Issues at the end of each day · ${meaning(snapshot.index)}`,
  ]);
  expect(all.split("An issue is shipped when")).toHaveLength(2);
  // The number of each outcome, and the way to each list of this project.
  const outcomes = container.querySelector<HTMLElement>("#states")!;
  const numbers = outcomes.closest("section")!.querySelector("dl")!;
  expect(texts(numbers.querySelectorAll("dt"))).toEqual([
    "Shipped",
    "In work",
    "Stopped",
  ]);
  expect(hrefs(numbers.querySelectorAll("a"))).toEqual(
    ["shipped", "in-review", "in-merge-queue", "working", "stopped"].map(
      (state) => `/factory/work?project=reading-list&state=${state}`,
    ),
  );
  expect(
    screen
      .getByRole("link", { name: "Browse 313 issues" })
      .getAttribute("href"),
  ).toBe("/factory/work?project=reading-list");
});

it.each(["old", "mixed", "fresh"] as const)(
  "gives a project one share of its shipped issues: %s",
  async (name) => {
    const { container } = await show(name, "/factory/goals/reading-list");
    const share = container.querySelector(".meter b")!.textContent!;
    expect(share).toMatch(/^\d+%$/);
    expect(container.querySelector("dl.stats")!.textContent).toContain(
      `${share}, all shipped`,
    );
  },
);

it("says that a project has no issues, with no empty chart", async () => {
  const snapshot = await fixtureSnapshot();
  const { container } = render(
    <Pages snapshot={snapshot} path="/factory/goals/quiet-shelf" />,
  );
  expect(heads()).toHaveLength(1);
  expect(container.querySelector("figure, .stats, .meter")).toBeNull();
});

it("keeps a project when the story object is missing", async () => {
  const snapshot = await fixtureSnapshot();
  render(
    <Pages
      snapshot={{ ...snapshot, story: null }}
      path="/factory/goals/reading-list"
    />,
  );
  expect(heads()[0]).toBe("1 of 5 issues shipped");
  expect(screen.getByText("Story statistics not available.")).toBeDefined();
});

it("holds the room of the claim and of the ways on before the data", async () => {
  mockFiles().mockImplementation(() => new Promise<Response>(() => {}));
  window.history.replaceState(null, "", "/factory");
  const { container } = render(<FactoryPage />);
  expect(heads()).toEqual(["Factory"]);
  expect(container.querySelector(".overview-pending .pending")).not.toBeNull();
  expect(
    hrefs(screen.getAllByRole("link", { name: /Explore|See the/ })),
  ).toEqual(["/factory/work", "/factory/metrics"]);
  // Nothing promises a number before the data has one.
  container.remove();
  const { container: bare } = render(<OverviewPending />);
  expect(bare.textContent).not.toMatch(/\d/);
});
