import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import type {
  ExperimentRun,
  Experiments,
} from "../../../../factory-storyboard/schema/types";
import { FactoryPage as App } from "../factory-page";
import { createLoader, type Snapshot } from "./data";
import { Pages } from "./Pages";
import { ActionsContext, type Actions } from "./parts";
import { fixtureFiles, mockFiles } from "./test-fixtures";

beforeEach(() => window.history.replaceState(null, "", "/factory"));

const LIST = "/factory/experiments";
const LEDGER = "/data/factory/experiments.json";
/** The fixture snapshot as the pages of the experiments load it. */
async function loaded(files = fixtureFiles()): Promise<Snapshot> {
  mockFiles(files);
  return createLoader()(new AbortController().signal, LIST);
}
const ledgerOf = (snapshot: Snapshot): Experiments => snapshot.experiments!;
/** The snapshot with other runs. */
const withRuns = (snapshot: Snapshot, runs: ExperimentRun[]): Snapshot => ({
  ...snapshot,
  experiments: { ...ledgerOf(snapshot), runs },
});
/** The text of each row of the list, cell by cell. */
const rows = (container: Element) =>
  [...container.querySelectorAll(".experiments-runs tbody tr")].map((row) =>
    [...row.querySelectorAll("th, td")].map((cell) => cell.textContent),
  );
const hrefs = (links: Iterable<Element>) =>
  [...links].map((link) => link.getAttribute("href"));

it("lists each run newest first, with what came of it", async () => {
  const snapshot = await loaded();
  const { container } = render(<Pages snapshot={snapshot} path={LIST} />);
  expect(
    screen.getByRole("heading", { level: 1, name: "Experiments" }),
  ).toBeDefined();
  expect(rows(container)).toEqual([
    [
      "discord/render 0.0% · run abc6",
      "Throughput higher is better",
      "Stopped · operator stop",
      "0/0",
      "$0.00",
      "6 Dec 2026",
      "HOME-900006",
    ],
    [
      "envoy-module – · run abc5",
      "Cycles lower is better",
      "Baseline failed",
      "0/0",
      "$0.00",
      "5 Dec 2026",
      "HOME-900005",
    ],
    [
      "reviewer/eval 0.0% · run abc4",
      "Cost per PR lower is better",
      "No PR · plateau",
      "0/2",
      "$0.52",
      "4 Dec 2026",
      "HOME-900004",
    ],
    [
      "v2/worker/review −20.0% · PR #900003",
      "Tokens lower is better",
      "PR #900003 open",
      "1/1",
      "$0.42",
      "3 Dec 2026",
      "HOME-900003",
    ],
    [
      "egress-scan −20.0% · PR #900002",
      "Scan (ns) lower is better",
      "PR #900002 closed, not merged",
      "1/1",
      "$0.42",
      "2 Dec 2026",
      "HOME-900002",
    ],
    [
      "discord/render −20.0% · PR #900001",
      "Render (ns) lower is better",
      "PR #900001 merged",
      "1/1",
      "$0.42",
      "1 Dec 2026",
      "HOME-900001",
    ],
  ]);
  // Each row opens its run, and each number of a pull request opens GitHub.
  const table = container.querySelector(".experiments-runs")!;
  expect(hrefs(table.querySelectorAll("a[data-select]"))).toEqual(
    [6, 5, 4, 3, 2, 1].map(
      (n) => `/factory/experiments/HOME-90000${n}-abc${n}`,
    ),
  );
  expect(
    screen
      .getByRole("link", { name: "#900001, pull request on GitHub" })
      .getAttribute("href"),
  ).toBe("https://github.com/jomcgi-org/homelab/pull/900001");
  // The name and the change of a run are one link, with no control inside.
  // Its name starts with the words on the page.
  const primary = screen.getByRole("link", {
    name: "discord/render −20.0% · PR #900001",
  });
  expect(primary.hasAttribute("aria-label")).toBe(false);
  expect(primary.querySelector(".experiment-sr")!.textContent).toBe(
    " · PR #900001",
  );
  expect(table.querySelector("a a, a button, button a")).toBeNull();
  // The time of the ledger is not the time of the newest run.
  expect(container.querySelector(".run-source")!.textContent).toBe(
    "Ledger published 7 Dec 2026, 00:00 UTC.",
  );
  // No issue of the fixture ledger has a published page, so none is a link.
  expect(table.querySelectorAll("a[href^='/factory/issues/']")).toHaveLength(0);
  expect(screen.getByRole("status").textContent).toBe("6 runs");
  // The sentence of the page leads to the post about the loop.
  expect(
    screen
      .getByRole("link", { name: "optimisation loop" })
      .getAttribute("href"),
  ).toBe("/blog/perf-loop");
});

it("sums the runs of the list, and not the whole ledger", async () => {
  const snapshot = await loaded();
  const page = (search: string) => (
    <Pages snapshot={snapshot} path={LIST} search={search} key={search} />
  );
  const { container, rerender } = render(page(""));
  const numbers = () =>
    [...container.querySelectorAll(".experiments-summary .stat")].map((stat) =>
      [...stat.children].map((part) => part.textContent),
    );
  const brief = () =>
    container.querySelector(".experiments-brief summary")!.textContent;
  expect(numbers()).toEqual([
    ["Runs", "6", "1 no PR · 2 stopped"],
    ["Trials kept", "3/5", "of those submitted"],
    ["PRs merged", "1", "1 open · 1 closed"],
    ["Spend", "$1.78", "on models"],
  ]);
  expect(brief()).toBe("6 runs · 3/5 kept · $1.78");

  rerender(page("?target=discord%2Frender"));
  expect(numbers().map(([, value]) => value)).toEqual([
    "2",
    "1/1",
    "1",
    "$0.42",
  ]);
  expect(brief()).toBe("2 runs · 1/1 kept · $0.42");

  rerender(page("?target=discord%2Frender&outcome=stopped"));
  expect(numbers().map(([, value]) => value)).toEqual([
    "1",
    "0/0",
    "0",
    "$0.00",
  ]);
  // The narrow line opens to the counts of the outcomes.
  expect(
    [...container.querySelectorAll(".experiments-brief dl > div")].map((fact) =>
      [...fact.children].map((part) => part.textContent),
    ),
  ).toEqual([
    ["PR merged", "0"],
    ["PR open", "0"],
    ["PR closed", "0"],
    ["No PR", "0"],
    ["Stopped", "1"],
  ]);
});

it("says that a gain with no pull request is a measurement only", async () => {
  const { snapshot, run } = await oneRun({
    outcome: "no_pr",
    stopReason: "unknown",
    prNumber: undefined,
    prState: undefined,
    prTitle: undefined,
  });
  const { container, rerender } = render(
    <Pages snapshot={snapshot} path={LIST} />,
  );
  expect(rows(container)[0]![2]).toBe("No PR · measured only");
  rerender(<Pages snapshot={snapshot} path={`${LIST}/${run.id}`} />);
  expect(facts(container.querySelector(".run-decision")!)).toMatchObject({
    Trials: "1 submitted · 1 kept",
    "Pull request": "None opened",
    Merge: "Nothing to merge",
    "Stop reason": "Reason unavailable",
  });
  expect(
    container.querySelector(".run-decision .commentary")!.textContent,
  ).toBe("A measured gain only: this run opened no pull request.");
});

it("keeps the choice of a target and of an outcome in the address", async () => {
  const snapshot = await loaded();
  const go = vi.fn();
  const actions: Actions = {
    ...{ open: vi.fn(), record: vi.fn(), reload: vi.fn() },
    go,
  };
  const page = (search: string) => (
    <ActionsContext.Provider value={actions}>
      <Pages snapshot={snapshot} path={LIST} search={search} key={search} />
    </ActionsContext.Provider>
  );
  const { container, rerender } = render(page(""));
  const tabs = () => {
    const bar = screen.getByRole("navigation", { name: "Outcome" });
    return [...bar.querySelectorAll("a")].map((tab) => [
      tab.getAttribute("data-tab-value"),
      tab.getAttribute("href"),
      tab.querySelector(".tab-count")?.textContent,
    ]);
  };
  expect(tabs()).toEqual([
    ["all", LIST, "6"],
    ["pr_merged", `${LIST}?outcome=pr_merged`, "1"],
    ["pr_open", `${LIST}?outcome=pr_open`, "1"],
    ["pr_closed", `${LIST}?outcome=pr_closed`, "1"],
    ["no_pr", `${LIST}?outcome=no_pr`, "1"],
    ["stopped", `${LIST}?outcome=stopped`, "2"],
  ]);
  // A tab keeps the place of the reader on the page.
  const bar = screen.getByRole("navigation", { name: "Outcome" });
  expect(bar.querySelectorAll("a[data-stay]")).toHaveLength(6);

  rerender(page("?outcome=stopped"));
  expect(
    rows(container).map(([target, , outcome]) => [target, outcome]),
  ).toEqual([
    ["discord/render 0.0% · run abc6", "Stopped · operator stop"],
    ["envoy-module – · run abc5", "Baseline failed"],
  ]);
  expect(screen.getByRole("status").textContent).toBe("2 of 6 runs");
  expect(
    screen
      .getByRole("navigation", { name: "Outcome" })
      .querySelector("[aria-current]")
      ?.getAttribute("data-tab-value"),
  ).toBe("stopped");

  // A target narrows the list and the count of each outcome. Its tabs keep it.
  rerender(page("?target=discord%2Frender&outcome=stopped"));
  expect(
    rows(container).map(([target, , outcome]) => [target, outcome]),
  ).toEqual([["discord/render 0.0% · run abc6", "Stopped · operator stop"]]);
  expect(screen.getByRole("status").textContent).toBe("1 of 6 runs");
  expect(tabs()).toEqual([
    ["all", `${LIST}?target=discord%2Frender`, "2"],
    ["pr_merged", `${LIST}?target=discord%2Frender&outcome=pr_merged`, "1"],
    ["pr_open", `${LIST}?target=discord%2Frender&outcome=pr_open`, "0"],
    ["pr_closed", `${LIST}?target=discord%2Frender&outcome=pr_closed`, "0"],
    ["no_pr", `${LIST}?target=discord%2Frender&outcome=no_pr`, "0"],
    ["stopped", `${LIST}?target=discord%2Frender&outcome=stopped`, "1"],
  ]);

  // A choice with no run says so, and leads back to the whole list.
  rerender(page("?target=envoy-module&outcome=pr_merged"));
  expect(rows(container)).toEqual([]);
  expect(
    screen.getByRole("heading", { level: 2, name: "No run matches" }),
  ).toBeDefined();
  // First the runs of the same target, then the whole list.
  expect(
    [...container.querySelectorAll(".astryx-empty-state a")].map((link) => [
      link.textContent,
      link.getAttribute("href"),
    ]),
  ).toEqual([
    ["Show all envoy-module runs", `${LIST}?target=envoy-module`],
    ["Clear all filters", LIST],
  ]);
  // An old address of the stopped runs still opens them.
  rerender(page("?outcome=failed"));
  expect(rows(container)).toHaveLength(2);

  // A target that no run has, and an unknown outcome, are no choice.
  rerender(page("?target=nothing&outcome=nothing"));
  expect(rows(container)).toHaveLength(6);
  expect(tabs()[0]).toEqual(["all", LIST, "6"]);
  expect(go).not.toHaveBeenCalled();
});

it("moves to the address of a target that the reader chooses", async () => {
  const snapshot = await loaded();
  const go = vi.fn();
  const actions: Actions = {
    ...{ open: vi.fn(), record: vi.fn(), reload: vi.fn() },
    go,
  };
  render(
    <ActionsContext.Provider value={actions}>
      <Pages snapshot={snapshot} path={LIST} search="?outcome=stopped" />
    </ActionsContext.Provider>,
  );
  fireEvent.click(screen.getByRole("combobox", { name: "Target" }));
  const target = screen.getByRole("listbox", { name: "Target" });
  expect(
    within(target)
      .getAllByRole("option")
      .map((option) => option.textContent),
  ).toEqual([
    "All targets",
    "discord/render",
    "egress-scan",
    "envoy-module",
    "reviewer/eval",
    "v2/worker/review",
  ]);
  fireEvent.click(screen.getByRole("option", { name: "envoy-module" }));
  // The outcomes have the counts of the chosen target in a narrow list too.
  fireEvent.click(screen.getByRole("combobox", { name: "Outcome" }));
  expect(screen.getByRole("option", { name: "No PR (1)" })).toBeDefined();
  // The outcome stays, and the page does not scroll.
  expect(go).toHaveBeenCalledWith(
    `${LIST}?target=envoy-module&outcome=stopped`,
    { stay: true },
  );
});

it("links an issue only when the snapshot has its page", async () => {
  const snapshot = await loaded();
  const [first, second] = ledgerOf(snapshot).runs;
  const published = snapshot.index.find(({ state }) => state)!;
  const { container } = render(
    <Pages
      snapshot={withRuns(snapshot, [
        { ...first!, issueKey: published.issueKey as `HOME-${number}` },
        second!,
      ])}
      path={LIST}
    />,
  );
  const issues = hrefs(
    container.querySelectorAll(".experiments-runs a[href^='/factory/issues/']"),
  );
  expect(issues).toEqual([`/factory/issues/${published.issueKey}`]);
  expect(container.textContent).toContain(second!.issueKey);
});

it("says calmly that there is no ledger or no run", async () => {
  const snapshot = await loaded();
  const page = (experiments: Experiments | null) => (
    <Pages snapshot={{ ...snapshot, experiments }} path={LIST} />
  );
  const { container, rerender } = render(page(null));
  expect(
    screen.getByRole("heading", { level: 1, name: "Experiments" }),
  ).toBeDefined();
  expect(
    screen.getByRole("heading", { level: 2, name: "No runs yet" }),
  ).toBeDefined();
  expect(
    screen.getByText(
      "The published snapshot has no ledger of the experiments yet.",
    ),
  ).toBeDefined();
  expect(
    screen
      .getByRole("link", { name: "Read how the loop works" })
      .getAttribute("href"),
  ).toBe("/blog/perf-loop");
  // Nothing counts or lists what is not there, and nothing reads as a fault.
  expect(
    container.querySelector(
      ".experiments-summary, .experiments-runs, .load-notice, [role='alert']",
    ),
  ).toBeNull();

  rerender(page({ ...ledgerOf(snapshot), runs: [] }));
  expect(
    screen.getByText("The ledger of the experiments has no run."),
  ).toBeDefined();
  expect(container.querySelector(".experiments-summary")).toBeNull();
});

const RUN = `${LIST}/HOME-900001-abc1`;
/** The first run of the fixture, changed. */
async function oneRun(change: Partial<ExperimentRun> = {}) {
  const snapshot = await loaded();
  const run = { ...ledgerOf(snapshot).runs[0]!, ...change };
  return { run, snapshot: withRuns(snapshot, [run]) };
}
/** The names and the values of a list of facts. */
const facts = (root: Element) =>
  Object.fromEntries(
    [...root.querySelectorAll("dl > div")].map((fact) =>
      [...fact.children].map((part) => part.textContent),
    ),
  ) as Record<string, string>;
const trialOf = (
  number: number,
  decision: ExperimentRun["trials"][number]["decision"],
  more: Partial<ExperimentRun["trials"][number]> = {},
): ExperimentRun["trials"][number] => ({
  trial: number,
  explorer: `e${number}`,
  hypothesis: `Idea ${number}.`,
  gate1Status: "pass",
  decision,
  microdollars: 0,
  ...more,
});
/** The short rows of the trials, cell by cell. */
const trialRows = () =>
  [...document.querySelectorAll(".trial-rows > li")].map((row) =>
    [
      ...row.querySelectorAll(
        ".trial-number, .trial-title, .trial-decision, .trial-value, .trial-missing > :last-child",
      ),
    ].map((cell) => cell.textContent),
  );
const widths = (root: Element, selector: string) =>
  [...root.querySelectorAll(selector)].map((mark) =>
    mark.getAttribute("width"),
  );

it("shows what a run decided, with its pull request once", async () => {
  const snapshot = await loaded();
  const { container } = render(<Pages snapshot={snapshot} path={RUN} />);
  expect(
    screen.getByRole("heading", { level: 1, name: "discord/render" }),
  ).toBeDefined();
  // The way back is the list.
  const trail = screen.getByRole("navigation", { name: "Breadcrumb" });
  expect(hrefs(trail.querySelectorAll("a"))).toEqual(["/factory", LIST]);
  expect(trail.textContent).toContain("PR #900001");

  const result = screen.getByRole("region", { name: "Result" });
  expect(result.querySelector(".run-metric")!.textContent).toBe(
    "Render (ns) lower is better",
  );
  expect(result.querySelector(".run-change em")!.textContent).toBe("−20.0%");
  expect(result.querySelector(".run-values")!.textContent).toBe("100  to  80");
  expect(facts(result)).toEqual({
    Trials: "1 submitted · 1 kept",
    "Pull request": "#900001",
    Merge: "Merged",
    "Stop reason": "target met",
    Spend: "$0.42",
    Issue: "HOME-900001",
  });
  expect(hrefs(container.querySelectorAll("a[href*='/pull/']"))).toEqual([
    "https://github.com/jomcgi-org/homelab/pull/900001",
  ]);

  // The proof of the page is in one part that the reader opens.
  const details = container.querySelector("details.run-details")!;
  expect(details.hasAttribute("open")).toBe(false);
  expect(details.querySelector("summary")!.textContent).toBe("Run details");
  expect(facts(details)).toEqual({
    Run: "HOME-900001-abc1",
    Contract: "projects/factory/discord/render/experiment.yaml",
    Metric: "render_ns, baseline 100, best 80",
    "PR title": "Reduce render_ns in discord/render",
    Started: "2026-12-01 09:00:00 UTC",
    Ended: "2026-12-01 10:00:00 UTC",
    "Ledger published": "2026-12-07 00:00:00 UTC",
  });
  expect(hrefs(details.querySelectorAll("a"))).toEqual([
    "https://github.com/jomcgi-org/homelab/blob/main/projects/factory/discord/render/experiment.yaml",
  ]);
  // A guard with both values has its row.
  const guards = screen.getByRole("region", { name: "Guards" });
  expect(guards.querySelector(".experiment-score-name")!.textContent).toBe(
    "allocs guard passed, ≤5% regression",
  );
  expect(guards.querySelector(".run-guards")).toBeNull();
});

it("shows a short row for each trial, which opens to its record", async () => {
  const { snapshot } = await oneRun({
    trialsSubmitted: 7,
    trialsKept: 1,
    // The ledger can hold the trials in any order.
    trials: [
      trialOf(7, "kept", { gate2Metric: 80, explorer: "exp-HOME-2828-e1" }),
      trialOf(1, "rejected_patch", { gate1Status: "skipped" }),
      trialOf(2, "discarded_gate1", {
        gate1Status: "fail",
        gate1FailedCheck: "unit",
      }),
      trialOf(3, "discarded_gate1", { gate1Status: "fail" }),
      trialOf(4, "discarded_no_improvement", { gate2Metric: 105 }),
      trialOf(5, "discarded_unconfirmed", {
        gate2Metric: 5279,
        baselineMetric: 5003,
        deltaPct: 9.02519619991739,
      }),
      trialOf(6, "discarded_guard_regression", {
        gate2Metric: 70.25,
        baselineMetric: 100,
        deltaPct: -29.75,
        microdollars: 1_360_000,
      }),
    ],
  });
  render(<Pages snapshot={snapshot} path={RUN} />);
  // The best value stays at the baseline until the kept trial.
  expect(trialRows()).toEqual([
    ["Trial 1", "Idea 1", "Patch rejected", "Measured —", "Best 100"],
    ["Trial 2", "Idea 2", "Gate 1 failed", "Measured —", "Best 100"],
    ["Trial 3", "Idea 3", "Gate 1 failed", "Measured —", "Best 100"],
    ["Trial 4", "Idea 4", "No improvement", "Measured 105", "Best 100"],
    ["Trial 5", "Idea 5", "Unconfirmed", "Measured 5,279", "Best 100"],
    ["Trial 6", "Idea 6", "Guard regression", "Measured 70.25", "Best 100"],
    ["Trial 7", "Idea 7", "Kept", "Measured 80", "Best 80"],
  ]);
  expect(document.querySelector(".trial-detail")).toBeNull();
  const row = screen.getByRole("button", { name: /Trial 6/ });
  expect(row.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(row);
  expect(row.getAttribute("aria-expanded")).toBe("true");
  const detail = screen.getByRole("region", { name: "Trial 6" });
  expect(row.getAttribute("aria-controls")).toBe(detail.id);
  expect(facts(detail)).toEqual({
    Explorer: "e6",
    "Trial cost": "$1.36",
    "Patch application": "passed",
    "Gate 1, correctness": "passed",
    "Gate 2, performance": "passed · 70.25 (baseline 100 · change −29.8%)",
    Guards: "failed · allocs (≤5% regression)",
  });
  expect(detail.textContent).toContain("does not record which guard");
  fireEvent.click(row);
  expect(screen.queryByRole("region", { name: "Trial 6" })).toBeNull();
  // The median of the paired changes is not the change between the medians.
  fireEvent.click(screen.getByRole("button", { name: /Trial 5/ }));
  expect(
    facts(screen.getByRole("region", { name: "Trial 5" }))[
      "Gate 2, performance"
    ],
  ).toBe("failed · 5,279 (baseline 5,003 · paired change +9.0%)");
  // The worker id of an explorer has the run in it, which the page has too.
  fireEvent.click(screen.getByRole("button", { name: /Trial 7/ }));
  expect(facts(screen.getByRole("region", { name: "Trial 7" })).Explorer).toBe(
    "e1",
  );
});

it("labels a proposal that the ledger cut", async () => {
  const { snapshot } = await oneRun({
    trials: [trialOf(1, "kept", { hypothesis: `${"word ".repeat(99)}endin` })],
  });
  render(<Pages snapshot={snapshot} path={RUN} hash="trial-1" />);
  const detail = screen.getByRole("region", { name: "Trial 1" });
  expect(detail.textContent).toContain("word…");
  expect(detail.textContent).not.toContain("endin");
  expect(detail.querySelector(".trial-note")!.textContent).toContain(
    "reaches the 500-byte cap of the ledger",
  );
});

/** A run of five trials, where the ledger has no record of the second. */
const partial = () =>
  oneRun({
    trialsSubmitted: 5,
    trialsKept: 3,
    trials: [
      trialOf(1, "kept", { gate2Metric: 95 }),
      trialOf(3, "kept", { gate2Metric: 90 }),
      trialOf(4, "kept", { gate2Metric: 80 }),
      trialOf(5, "discarded_no_improvement", { gate2Metric: 79 }),
    ],
  });

it("says which trial has no record, and infers nothing about it", async () => {
  const { snapshot } = await partial();
  const { container, rerender } = render(
    <Pages snapshot={snapshot} path={RUN} />,
  );
  expect(facts(container.querySelector(".run-decision")!).Trials).toBe(
    "5 submitted · 3 kept · 4 records available",
  );
  expect(container.querySelector(".trial-counts")!.textContent).toBe(
    "Trial 2 record unavailable in this ledger.",
  );
  expect(trialRows().map(([number]) => number)).toEqual([
    "Trial 1",
    "2",
    "Trial 3",
    "Trial 4",
    "Trial 5",
  ]);
  expect(container.querySelector(".trial-missing")!.textContent).toBe(
    "2Record unavailable in this ledger",
  );
  expect(container.querySelector(".trial-absent")).toBeNull();

  // An address of that trial explains itself, and the run stays whole.
  rerender(<Pages snapshot={snapshot} path={RUN} hash="trial-2" />);
  const notice = container.querySelector("#trial-2")!;
  expect(notice.getAttribute("role")).toBe("status");
  expect(notice.textContent).toBe(
    "The run submitted trial 2, and this ledger has no record of it. " +
      "Its proposal, its decision and its value are not known.",
  );
  expect(trialRows()).toHaveLength(5);

  rerender(<Pages snapshot={snapshot} path={RUN} hash="trial-99" />);
  expect(container.querySelector("#trial-99")!.textContent).toBe(
    "This run has no trial 99. It submitted 5 trials.",
  );
});

it("shows no best value after a gap until the next kept trial", async () => {
  const { snapshot } = await oneRun({
    trialsSubmitted: 6,
    trialsKept: 3,
    trials: [
      trialOf(1, "kept", { gate2Metric: 95 }),
      trialOf(3, "discarded_no_improvement", { gate2Metric: 94 }),
      trialOf(4, "rejected_patch", { gate1Status: "skipped" }),
      trialOf(5, "kept", { gate2Metric: 80 }),
      trialOf(6, "discarded_no_improvement", { gate2Metric: 79 }),
    ],
  });
  render(<Pages snapshot={snapshot} path={RUN} />);
  expect(trialRows().map((row) => row.at(-1))).toEqual([
    "Best 95",
    "Record unavailable in this ledger",
    "Best —",
    "Best —",
    "Best 80",
    "Best 80",
  ]);
  expect(
    screen.getByRole("img", {
      name: "The best value goes from 100 to 80 in 6 trials.",
    }),
  ).toBeDefined();
});

it("names no last value when a gap is the end of what is known", async () => {
  const { snapshot } = await oneRun({
    trialsSubmitted: 3,
    trialsKept: 1,
    trials: [
      trialOf(1, "kept", { gate2Metric: 95 }),
      trialOf(3, "discarded_no_improvement", { gate2Metric: 94 }),
    ],
  });
  render(<Pages snapshot={snapshot} path={RUN} />);
  expect(
    screen.getByRole("img", { name: "The values of 3 trials." }),
  ).toBeDefined();
});

it("opens the trial of the address in the list and marks it in the chart", async () => {
  const { snapshot } = await partial();
  const go = vi.fn();
  const actions: Actions = {
    ...{ open: vi.fn(), record: vi.fn(), reload: vi.fn() },
    go,
  };
  const page = (hash?: string) => (
    <ActionsContext.Provider value={actions}>
      <Pages snapshot={snapshot} path={RUN} {...(hash ? { hash } : {})} />
    </ActionsContext.Provider>
  );
  const { container, rerender } = render(page("trial-4"));
  const open = () =>
    [...container.querySelectorAll(".trial-row > [aria-expanded='true']")].map(
      ({ id }) => id,
    );
  const marked = () =>
    hrefs(container.querySelectorAll(".experiment-steps a[aria-current]"));
  // The number of the trial counts, and not its place in the list.
  expect(open()).toEqual(["trial-4"]);
  expect(marked()).toEqual(["#trial-4"]);
  expect(go).not.toHaveBeenCalled();

  // The chart writes the address in the same step of the history.
  fireEvent.click(
    container.querySelector('.experiment-steps a[href="#trial-5"]')!,
  );
  const inPlace = { replace: true, stay: true };
  expect(go.mock.calls).toEqual([[`${RUN}#trial-5`, inPlace]]);
  rerender(page("trial-5"));
  expect(open()).toEqual(["trial-4", "trial-5"]);
  expect(marked()).toEqual(["#trial-5"]);

  // A row that opens takes the address, and one that closes gives it back.
  fireEvent.click(screen.getByRole("button", { name: /Trial 1/ }));
  expect(go).toHaveBeenLastCalledWith(`${RUN}#trial-1`, inPlace);
  rerender(page("trial-1"));
  fireEvent.click(screen.getByRole("button", { name: /Trial 1/ }));
  expect(go).toHaveBeenLastCalledWith(RUN, inPlace);
  // To close another row changes no address.
  const calls = go.mock.calls.length;
  rerender(page());
  fireEvent.click(screen.getByRole("button", { name: /Trial 4/ }));
  expect(go).toHaveBeenCalledTimes(calls);
});

it("follows the trial of the address in the app, with no new history", async () => {
  const files = fixtureFiles();
  const { snapshot } = await partial();
  files.set(LEDGER, JSON.stringify(snapshot.experiments));
  mockFiles(files);
  window.history.replaceState(null, "", `${RUN}#trial-4`);
  const { container } = render(<App />);
  const row = (number: number) =>
    screen.getByRole("button", { name: new RegExp(`Trial ${number}`) });
  await screen.findByRole("region", { name: "Trial 4" });
  await waitFor(() => expect(document.activeElement).toBe(row(4)));
  const { length } = window.history;
  for (const number of [5, 1, 3]) {
    fireEvent.click(
      container.querySelector(`.experiment-steps a[href="#trial-${number}"]`)!,
    );
    await waitFor(() =>
      expect(row(number).getAttribute("aria-expanded")).toBe("true"),
    );
    expect(window.location.hash).toBe(`#trial-${number}`);
  }
  expect(window.history.length).toBe(length);
});

it("explains all guards without values in one sentence", async () => {
  const guards = [
    { metric: "fast_path_ns", maxRegressionPct: 5 },
    { metric: "fast_path_allocs", maxRegressionPct: 0 },
  ];
  const metrics = {
    ...{ baselineMetrics: { render_ns: 100 }, bestMetrics: { render_ns: 80 } },
    guards,
  };
  const { snapshot } = await oneRun(metrics);
  const { rerender } = render(<Pages snapshot={snapshot} path={RUN} />);
  const region = () => screen.getByRole("region", { name: "Guards" });
  expect(region().querySelectorAll(".experiment-score")).toHaveLength(0);
  expect(region().querySelectorAll(".run-guards")).toHaveLength(1);
  expect(region().querySelector(".run-guards")!.textContent).toBe(
    "Values unavailable. The exported ledger has no value for " +
      "fast_path_ns (≤5% regression), fast_path_allocs (0% regression). " +
      "A kept trial passed each guard of its contract.",
  );
  // No trial came to the guards here.
  const { snapshot: early } = await oneRun({
    ...metrics,
    trialsKept: 0,
    trials: [trialOf(1, "rejected_patch", { gate1Status: "skipped" })],
  });
  rerender(<Pages snapshot={early} path={RUN} />);
  expect(region().querySelector(".run-guards")!.textContent).toBe(
    "Guards never ran. No trial of this run got as far as " +
      "fast_path_ns (≤5% regression), fast_path_allocs (0% regression).",
  );
});

it("draws a guard that a run makes larger on the scale of its result", async () => {
  const { snapshot } = await oneRun({
    metric: "throughput",
    direction: "max",
    guards: [
      { metric: "allocs", maxRegressionPct: 5 },
      { metric: "p99_ns", maxRegressionPct: 2.5 },
    ],
    baselineMetrics: { throughput: 100, allocs: 10, p99_ns: 40, extra: 3 },
    bestMetrics: { throughput: 125, allocs: 10, p99_ns: 41, extra: 3 },
    baselineMetric: 100,
    bestMetric: 125,
    deltaPct: 25,
  });
  render(<Pages snapshot={snapshot} path={RUN} />);
  const result = screen.getByRole("region", { name: "Result" });
  expect(result.querySelector(".run-metric")!.textContent).toBe(
    "Throughput higher is better",
  );
  expect(result.querySelector(".run-change")!.textContent).toBe("+25.0%");
  const guards = screen.getByRole("region", { name: "Guards" });
  expect(
    [...guards.querySelectorAll(".experiment-score")].map((score) => [
      score.querySelector(".experiment-score-name")!.textContent,
      score.querySelector(".experiment-delta")!.textContent,
    ]),
  ).toEqual([
    ["allocs guard passed, ≤5% regression", "0.0%"],
    ["p99_ns guard passed, ≤2.5% regression", "+2.5%"],
    // A metric that the contract does not name comes last.
    ["extra measured", "0.0%"],
  ]);
  // The larger value is the whole width, so no bar leaves its track.
  expect(widths(guards, '.experiment-bar[data-role="context"]')[1]).toBe(
    `${(40 / 41) * 100}%`,
  );
  expect(widths(guards, '.experiment-bar[data-role="focal"]')[1]).toBe("100%");
});

it("shows a run that kept no trial, with no marker and no bar for a result", async () => {
  const snapshot = await loaded();
  render(<Pages snapshot={snapshot} path={`${LIST}/HOME-900004-abc4`} />);
  const result = screen.getByRole("region", { name: "Result" });
  expect(result.querySelector(".run-values")!.textContent).toBe(
    "No trial kept. The value stays at its baseline of 100.",
  );
  expect(result.querySelector("em, .commentary")).toBeNull();
  expect(facts(result)).toMatchObject({
    Trials: "2 submitted · 0 kept",
    "Pull request": "None opened",
    "Stop reason": "plateau",
  });
  const guards = screen.getByRole("region", { name: "Guards" });
  expect(
    guards.querySelectorAll(".experiment-bar, .experiment-legend"),
  ).toHaveLength(0);
});

it("gives a run that ended before its first trial one section", async () => {
  const { snapshot, run } = await oneRun({
    outcome: "stopped",
    stopReason: "evaluator_stale",
    ...{ trials: [], trialsSubmitted: 0, trialsKept: 0, totalMicrodollars: 0 },
    ...{ baselineMetrics: {}, bestMetrics: {} },
    ...{ baselineMetric: undefined, bestMetric: undefined },
    ...{ deltaPct: undefined, prNumber: undefined, prState: undefined },
    prTitle: undefined,
  });
  const other = { ...run, ...ledgerOf(await loaded()).runs[0]! };
  const runs = [run, { ...other, id: "HOME-900001-abc2" }];
  const { container, rerender } = render(
    <Pages snapshot={withRuns(snapshot, runs)} path={RUN} />,
  );
  expect(container.querySelectorAll(".experiment-run > section")).toHaveLength(
    1,
  );
  const section = screen.getByRole("region", {
    name: "Stopped before the first trial",
  });
  expect(facts(section)).toEqual({
    "Stop reason": "evaluator stale",
    Started: "2026-12-01 09:00:00 UTC",
    Ended: "2026-12-01 10:00:00 UTC",
    Spend: "$0.00",
    Metric: "Render (ns), not measured",
    "Guards never ran": "allocs (≤5% regression)",
    Issue: "HOME-900001",
  });
  // The other runs of the same target are one press away.
  const related = within(section).getByRole("list", {
    name: "Other runs on discord/render",
  });
  expect(hrefs(related.querySelectorAll("a"))).toEqual([
    `${LIST}/HOME-900001-abc2`,
  ]);
  expect(container.querySelector("figure, .trial-list")).toBeNull();

  rerender(
    <Pages
      snapshot={withRuns(snapshot, [{ ...run, stopReason: "unknown" }])}
      path={RUN}
    />,
  );
  expect(facts(container.querySelector(".run-stopped")!)["Stop reason"]).toBe(
    "Reason unavailable",
  );
});

it("says that a failed baseline came before the first trial", async () => {
  const snapshot = await loaded();
  const { container } = render(
    <Pages snapshot={snapshot} path={`${LIST}/HOME-900005-abc5`} />,
  );
  expect(
    screen.getByRole("heading", { level: 1, name: "envoy-module" }),
  ).toBeDefined();
  expect(
    screen.getByRole("heading", {
      level: 2,
      name: "Baseline failed before the first trial",
    }),
  ).toBeDefined();
  // No chart stands for what was not measured.
  expect(
    container.querySelectorAll("figure, svg.experiment-bars"),
  ).toHaveLength(0);
});

it("tells a run with no trial from a run whose trials are not in the ledger", async () => {
  const { snapshot } = await oneRun({ trials: [], trialsSubmitted: 3 });
  const { container } = render(<Pages snapshot={snapshot} path={RUN} />);
  expect(
    screen.getByText("Trials 1–3 records unavailable in this ledger."),
  ).toBeDefined();
  expect(container.querySelector(".trial-list, .run-stopped")).toBeNull();
});

it("writes a title of a pull request and a stop reason as text", async () => {
  const payload =
    "<img src=x onerror=alert(1)> [link](https://example.invalid)";
  const { snapshot } = await oneRun({ prTitle: payload, stopReason: payload });
  const { container } = render(<Pages snapshot={snapshot} path={RUN} />);
  expect(container.textContent).toContain(payload);
  expect(
    container.querySelectorAll("img, a[href='https://example.invalid']"),
  ).toHaveLength(0);
});

it("says that an address has no published run, with the way back", async () => {
  const snapshot = await loaded();
  const page = (path: string, experiments = snapshot.experiments) => (
    <Pages snapshot={{ ...snapshot, experiments }} path={path} key={path} />
  );
  const { container, rerender } = render(page(`${LIST}/HOME-1-abc9`));
  expect(
    screen.getByRole("heading", { level: 1, name: "No published run" }),
  ).toBeDefined();
  expect(container.textContent).toContain(
    "The ledger of the experiments has no run HOME-1-abc9.",
  );
  expect(
    screen.getByRole("link", { name: "All experiments" }).getAttribute("href"),
  ).toBe(LIST);
  // Any text can stand in an address: the page writes only the form of an id.
  rerender(page(`${LIST}/Send%20money%20now`));
  expect(container.textContent).not.toContain("Send money now");
  expect(container.textContent).toContain("has no run at this address");
  // With no ledger, the page says that and not that the run is private.
  rerender(page(RUN, null));
  expect(container.textContent).toContain(
    "The published snapshot has no ledger of the experiments yet.",
  );
});

it.each([
  [
    "no ledger on the host",
    (files: Map<string, string>) => files.delete(LEDGER),
  ],
  [
    "a ledger that is no JSON",
    (files: Map<string, string>) => files.set(LEDGER, "<html>Not found</html>"),
  ],
  [
    "a ledger that does not fit the schema",
    (files: Map<string, string>) =>
      files.set(
        LEDGER,
        JSON.stringify({
          ...JSON.parse(files.get(LEDGER)!),
          private: "a field that the schema does not have",
        }),
      ),
  ],
])("loads the other pages with %s", async (_, change) => {
  const files = fixtureFiles();
  change(files);
  const fetch = mockFiles(files);
  const load = createLoader();
  const signal = new AbortController().signal;
  const snapshot = await load(signal, LIST);
  expect(snapshot.experiments).toBeNull();
  // The rest of the snapshot is whole.
  expect(snapshot.story?.kind).toBe("story");
  expect(snapshot.index.length).toBeGreaterThan(0);
  // Overview, Work and Metrics do not ask for the ledger at all.
  const reads = () => fetch.mock.calls.filter(([url]) => url === LEDGER).length;
  const before = reads();
  for (const path of ["/factory", "/factory/work", "/factory/metrics"]) {
    const other = await load(signal, path);
    expect(other.story?.kind).toBe("story");
  }
  expect(reads()).toBe(before);
});

it("opens the list and a run in the app, and returns to the list", async () => {
  mockFiles();
  window.history.replaceState(null, "", `${LIST}?outcome=pr_merged`);
  const { container } = render(<App />);
  const link = await screen.findByRole("link", {
    name: "discord/render −20.0% · PR #900001",
  });
  expect(rows(container)).toHaveLength(1);
  const bar = screen.getByRole("navigation", { name: "Factory" });
  expect(
    bar.querySelector("[aria-current]")?.getAttribute("data-tab-value"),
  ).toBe("experiments");
  expect(document.title).toBe("Experiments · Factory · jomcgi.dev");

  fireEvent.click(link);
  expect(
    await screen.findByRole("heading", { level: 1, name: "discord/render" }),
  ).toBeDefined();
  expect(window.location.pathname).toBe(RUN);
  expect(document.title).toBe(
    "discord/render · PR #900001 · Factory · jomcgi.dev",
  );
  // The run belongs to the same view of the factory.
  expect(
    bar.querySelector("[aria-current]")?.getAttribute("data-tab-value"),
  ).toBe("experiments");

  fireEvent.click(
    within(screen.getByRole("navigation", { name: "Breadcrumb" })).getByRole(
      "link",
      { name: "Experiments" },
    ),
  );
  expect(
    await screen.findByRole("heading", { level: 1, name: "Experiments" }),
  ).toBeDefined();
  expect(window.location.pathname).toBe(LIST);
});

it("returns to the filtered list, from a run and from the sheet of its issue", async () => {
  mockFiles();
  const list = `${LIST}?target=discord%2Frender&outcome=pr_merged`;
  window.history.replaceState(null, "", list);
  const { container } = render(<App />);
  const name = "discord/render −20.0% · PR #900001";
  fireEvent.click(await screen.findByRole("link", { name }));
  const back = await screen.findByRole("link", {
    name: "Back to discord/render · PR merged",
  });
  expect(back.getAttribute("href")).toBe(list);
  // The issue of a run opens in a sheet over it. No key of the fixture ledger
  // has a published page, so the test adds the link.
  const issue = document.createElement("a");
  issue.href = "/factory/issues/DEMO-104";
  container.querySelector(".run-decision")!.append(issue);
  fireEvent.click(issue);
  const dialog = await screen.findByRole("dialog");
  expect(
    await within(dialog).findByRole("button", {
      name: "Back to discord/render · PR #900001",
    }),
  ).toBeDefined();
  act(() => window.history.back());
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(window.location.pathname).toBe(RUN);
  // The link lands on the row that the reader left by.
  fireEvent.click(back);
  const row = await screen.findByRole("link", { name });
  expect(window.location.pathname + window.location.search).toBe(list);
  await waitFor(() => expect(document.activeElement).toBe(row));
  // So does the Back button.
  fireEvent.click(row);
  await screen.findByRole("link", {
    name: "Back to discord/render · PR merged",
  });
  act(() => window.history.back());
  const again = await screen.findByRole("link", { name });
  expect(window.location.pathname + window.location.search).toBe(list);
  await waitFor(() => expect(document.activeElement).toBe(again));
});

it("shows the empty list in the app when the host has no ledger", async () => {
  const files = fixtureFiles();
  files.delete(LEDGER);
  mockFiles(files);
  window.history.replaceState(null, "", LIST);
  const { container } = render(<App />);
  expect(
    await screen.findByRole("heading", { level: 2, name: "No runs yet" }),
  ).toBeDefined();
  // It is no fault of the snapshot: the bar has its time, and nothing retries.
  expect(container.querySelector(".factory-bar-time")?.textContent).toBe(
    "Data to 21 May 2030",
  );
  expect(container.querySelector(".unavailable, .load-notice")).toBeNull();
  // The other views still open.
  fireEvent.click(
    within(screen.getByRole("navigation", { name: "Factory" })).getByRole(
      "link",
      { name: "Work" },
    ),
  );
  expect(
    await screen.findByRole("heading", { level: 1, name: /Work in progress/ }),
  ).toBeDefined();
});
