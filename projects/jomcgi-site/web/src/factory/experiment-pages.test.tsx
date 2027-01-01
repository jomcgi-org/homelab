import { fireEvent, render, screen, within } from "@testing-library/react";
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
      "discord/render",
      "throughput 0.0%",
      "Stopped · operator stop",
      "0 of 0",
      "$0.00",
      "6 Dec 2026",
      "HOME-900006",
    ],
    [
      "envoy-module",
      "cycles –",
      "Baseline failed",
      "0 of 0",
      "$0.00",
      "5 Dec 2026",
      "HOME-900005",
    ],
    [
      "reviewer/eval",
      "cost_per_pr 0.0%",
      "No PR · plateau",
      "0 of 2",
      "$0.52",
      "4 Dec 2026",
      "HOME-900004",
    ],
    [
      "v2/worker/review",
      "tokens −20.0%",
      "PR #900003 open",
      "1 of 1",
      "$0.42",
      "3 Dec 2026",
      "HOME-900003",
    ],
    [
      "egress-scan",
      "scan_ns −20.0%",
      "PR #900002 closed",
      "1 of 1",
      "$0.42",
      "2 Dec 2026",
      "HOME-900002",
    ],
    [
      "discord/render",
      "render_ns −20.0%",
      "PR #900001 merged",
      "1 of 1",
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
  // No issue of the fixture ledger has a published page, so none is a link.
  expect(table.querySelectorAll("a[href^='/factory/issues/']")).toHaveLength(0);
  expect(screen.getByRole("status").textContent).toBe("6 runs, newest first.");
  // The sentence of the page leads to the post about the loop.
  expect(
    screen
      .getByRole("link", { name: "optimisation loop" })
      .getAttribute("href"),
  ).toBe("/blog/perf-loop");
});

it("sums the whole ledger above the list", async () => {
  const snapshot = await loaded();
  const { container } = render(
    <Pages snapshot={snapshot} path={LIST} search="?outcome=failed" />,
  );
  // The choice of a list does not change the numbers of the ledger.
  expect(
    [...container.querySelectorAll(".experiments-summary .stat")].map((stat) =>
      [...stat.children].map((part) => part.textContent),
    ),
  ).toEqual([
    ["Runs", "6", "3 of 5 trials kept"],
    ["PRs merged", "1", "1 open · 1 closed"],
    ["Runs with no PR", "3", "2 failed or stopped"],
    ["Total spend", "$1.78"],
  ]);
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
    ["failed", `${LIST}?outcome=failed`, "2"],
  ]);
  // A tab keeps the place of the reader on the page.
  const bar = screen.getByRole("navigation", { name: "Outcome" });
  expect(bar.querySelectorAll("a[data-stay]")).toHaveLength(6);

  rerender(page("?outcome=failed"));
  expect(
    rows(container).map(([target, , outcome]) => [target, outcome]),
  ).toEqual([
    ["discord/render", "Stopped · operator stop"],
    ["envoy-module", "Baseline failed"],
  ]);
  expect(screen.getByRole("status").textContent).toBe(
    "2 runs that failed or stopped, newest first.",
  );
  expect(
    screen
      .getByRole("navigation", { name: "Outcome" })
      .querySelector("[aria-current]")
      ?.getAttribute("data-tab-value"),
  ).toBe("failed");

  // A target narrows the list and the count of each outcome. Its tabs keep it.
  rerender(page("?target=discord%2Frender&outcome=failed"));
  expect(
    rows(container).map(([target, , outcome]) => [target, outcome]),
  ).toEqual([["discord/render", "Stopped · operator stop"]]);
  expect(screen.getByRole("status").textContent).toBe(
    "1 run on discord/render that failed or stopped.",
  );
  expect(tabs()).toEqual([
    ["all", `${LIST}?target=discord%2Frender`, "2"],
    ["pr_merged", `${LIST}?target=discord%2Frender&outcome=pr_merged`, "1"],
    ["pr_open", `${LIST}?target=discord%2Frender&outcome=pr_open`, "0"],
    ["pr_closed", `${LIST}?target=discord%2Frender&outcome=pr_closed`, "0"],
    ["no_pr", `${LIST}?target=discord%2Frender&outcome=no_pr`, "0"],
    ["failed", `${LIST}?target=discord%2Frender&outcome=failed`, "1"],
  ]);

  // A choice with no run says so, and leads back to the whole list.
  rerender(page("?target=envoy-module&outcome=pr_merged"));
  expect(rows(container)).toEqual([]);
  expect(
    screen.getByRole("heading", { level: 2, name: "No run matches" }),
  ).toBeDefined();
  expect(
    screen.getByRole("link", { name: "Show all runs" }).getAttribute("href"),
  ).toBe(LIST);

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
      <Pages snapshot={snapshot} path={LIST} search="?outcome=failed" />
    </ActionsContext.Provider>,
  );
  fireEvent.click(screen.getByRole("combobox", { name: "Target" }));
  expect(
    screen.getAllByRole("option").map((option) => option.textContent),
  ).toEqual([
    "All targets",
    "discord/render",
    "egress-scan",
    "envoy-module",
    "reviewer/eval",
    "v2/worker/review",
  ]);
  fireEvent.click(screen.getByRole("option", { name: "envoy-module" }));
  // The outcome stays, and the page does not scroll.
  expect(go).toHaveBeenCalledWith(
    `${LIST}?target=envoy-module&outcome=failed`,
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
const widths = (root: Element, selector: string) =>
  [...root.querySelectorAll(selector)].map((mark) =>
    mark.getAttribute("width"),
  );

it("shows a run with its pull request, its result and its trials", async () => {
  const snapshot = await loaded();
  const { container } = render(<Pages snapshot={snapshot} path={RUN} />);
  expect(
    screen.getByRole("heading", { level: 1, name: "discord/render" }),
  ).toBeDefined();
  // The way back is the list.
  const trail = screen.getByRole("navigation", { name: "Breadcrumb" });
  expect(hrefs(trail.querySelectorAll("a"))).toEqual(["/factory", LIST]);
  expect(trail.textContent).toContain("HOME-900001-abc1");
  expect(container.querySelector(".facts")!.textContent).toBe(
    "PR #900001 merged · stop reason: target met",
  );
  expect(container.querySelector(".standing")!.textContent).toBe(
    "Run HOME-900001-abc1 for HOME-900001 followed the contract " +
      "projects/factory/discord/render/experiment.yaml. It ran from " +
      "1 Dec 2026, 09:00 UTC to 1 Dec 2026, 10:00 UTC and spent $0.42.",
  );
  expect(
    screen
      .getByRole("link", {
        name: "projects/factory/discord/render/experiment.yaml",
      })
      .getAttribute("href"),
  ).toBe(
    "https://github.com/jomcgi-org/homelab/blob/main/projects/factory/discord/render/experiment.yaml",
  );
  const pull = within(
    screen.getByRole("list", { name: "Pull request" }),
  ).getByRole("link");
  expect(pull.getAttribute("href")).toBe(
    "https://github.com/jomcgi-org/homelab/pull/900001",
  );
  expect(pull.textContent).toContain(
    "#900001 Reduce render_ns in discord/render",
  );
  expect(pull.textContent).toContain("Merged");

  // The result: each metric of the contract from zero on its own scale.
  const result = screen.getByRole("region", { name: "Result" });
  expect(result.querySelector("figcaption")!.textContent).toBe(
    "render_ns fell 20.0%, from 100 to 80",
  );
  expect(
    [...result.querySelectorAll(".experiment-score")].map((score) => [
      score.querySelector(".experiment-score-name")!.textContent,
      score.querySelector(".experiment-delta")!.textContent,
    ]),
  ).toEqual([
    ["render_ns primary, lower is better", "−20.0%"],
    ["allocs guard, 5% limit", "0.0%"],
  ]);
  expect(widths(result, '.experiment-bar[data-role="context"]')).toEqual([
    "100%",
    "100%",
  ]);
  expect(widths(result, '.experiment-bar[data-role="focal"]')).toEqual([
    "80%",
    "100%",
  ]);
  expect(result.querySelector(".experiment-legend")!.textContent).toBe(
    "BaselineAfter 1 kept trial",
  );
  // Only the change of the primary metric has the marker.
  expect(
    [...result.querySelectorAll("em")].map((mark) => mark.textContent),
  ).toEqual(["−20.0%"]);

  const trials = screen.getByRole("region", { name: "Trials" });
  expect(trials.querySelector("figcaption")!.textContent).toBe(
    "1 trial, 1 kept",
  );
  expect(trials.querySelectorAll("ol > li")).toHaveLength(1);
  expect(trials.querySelector("ol > li")!.getAttribute("data-kept")).toBe(
    "true",
  );
  expect(trials.querySelector(".experiment-ledger-tally")!.textContent).toBe(
    "1 submitted · 1 kept  to  PR #900001 · stop reason: target met",
  );
});

it("maps each decision of a trial to the gate that dropped it", async () => {
  const trial = (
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
  const { snapshot } = await oneRun({
    trialsSubmitted: 7,
    trialsKept: 1,
    // The ledger can hold the trials in any order.
    trials: [
      trial(7, "kept", { gate2Metric: 80 }),
      trial(1, "rejected_patch"),
      trial(2, "discarded_gate1", { gate1FailedCheck: "unit" }),
      trial(3, "discarded_gate1"),
      trial(4, "discarded_no_improvement", { gate2Metric: 105 }),
      trial(5, "discarded_unconfirmed", { gate2Metric: 90 }),
      trial(6, "discarded_guard_regression", { gate2Metric: 70 }),
    ],
  });
  render(<Pages snapshot={snapshot} path={RUN} />);
  const trials = screen.getByRole("region", { name: "Trials" });
  expect(trials.querySelector("figcaption")!.textContent).toBe(
    "7 trials, 1 kept: 1 rejected, 2 failed gate 1, 1 with no gain, " +
      "1 unconfirmed, 1 over a guard",
  );
  const gatesOf = (row: Element) =>
    [...row.querySelectorAll(".experiment-gate")].map((gate) =>
      [
        gate.getAttribute("data-state") ?? "",
        gate.textContent?.replace(/\s+/g, " ").trim(),
      ].join(" "),
    );
  expect(
    [...trials.querySelectorAll("ol > li")].map((row) => [
      row.querySelector(".experiment-ledger-who")!.textContent,
      ...gatesOf(row),
    ]),
  ).toEqual([
    ["e1", "stop Applies: rejected", " ", " ", " "],
    ["e2", "pass Applies: pass", "stop Gate 1: unit", " ", " "],
    ["e3", "pass Applies: pass", "stop Gate 1: failed", " ", " "],
    [
      "e4",
      "pass Applies: pass",
      "pass Gate 1: pass",
      "stop Gate 2: no gain",
      " ",
    ],
    [
      "e5",
      "pass Applies: pass",
      "pass Gate 1: pass",
      "stop Gate 2: unconfirmed",
      " ",
    ],
    [
      "e6",
      "pass Applies: pass",
      "pass Gate 1: pass",
      "pass Gate 2: pass",
      "stop Guards: guard",
    ],
    [
      "e7",
      "pass Applies: pass",
      "pass Gate 1: pass",
      "pass Gate 2: pass",
      "kept Guards: pass",
    ],
  ]);
  // The best so far is the baseline until the kept trial.
  expect(
    [...trials.querySelectorAll(".experiment-ledger-value")].map(
      (value) => value.textContent,
    ),
  ).toEqual([
    "100",
    "",
    "",
    "",
    "105 not kept",
    "90 not kept",
    "70 not kept",
    "80",
  ]);
});

it("draws a metric that a run makes larger on the scale of its result", async () => {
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
    trials: [
      {
        trial: 1,
        explorer: "e1",
        hypothesis: "Batch the writes.",
        gate1Status: "pass",
        decision: "kept",
        gate2Metric: 125,
        microdollars: 0,
      },
    ],
  });
  render(<Pages snapshot={snapshot} path={RUN} />);
  const result = screen.getByRole("region", { name: "Result" });
  expect(result.querySelector("figcaption")!.textContent).toBe(
    "throughput rose 25.0%, from 100 to 125",
  );
  expect(
    [...result.querySelectorAll(".experiment-score")].map((score) => [
      score.querySelector(".experiment-score-name")!.textContent,
      score.querySelector(".experiment-delta")!.textContent,
    ]),
  ).toEqual([
    ["throughput primary, higher is better", "+25.0%"],
    ["allocs guard, 5% limit", "0.0%"],
    ["p99_ns guard, 2.5% limit", "+2.5%"],
    // A metric that the contract does not name comes last.
    ["extra measured", "0.0%"],
  ]);
  // The larger value is the whole width, so no bar leaves its track.
  expect(widths(result, '.experiment-bar[data-role="context"]')[0]).toBe("80%");
  expect(widths(result, '.experiment-bar[data-role="focal"]')[0]).toBe("100%");
  // A guard that rose has its result as the scale too.
  expect(widths(result, '.experiment-bar[data-role="context"]')[2]).toBe(
    `${(40 / 41) * 100}%`,
  );
  // The ledger of the trials has the same scale.
  const trials = screen.getByRole("region", { name: "Trials" });
  expect(widths(trials, ".experiment-bar")).toEqual(["80.0%", "100.0%"]);
});

it("shows a run with no pull request, and no bar for a result it did not keep", async () => {
  const snapshot = await loaded();
  const { container } = render(
    <Pages snapshot={snapshot} path={`${LIST}/HOME-900004-abc4`} />,
  );
  expect(container.querySelector(".facts")!.textContent).toBe(
    "No PR opened · stop reason: plateau",
  );
  expect(screen.queryByRole("list", { name: "Pull request" })).toBeNull();
  const result = screen.getByRole("region", { name: "Result" });
  expect(result.querySelector("figcaption")!.textContent).toBe(
    "cost_per_pr stayed at its baseline of 100",
  );
  expect(
    result.querySelectorAll(".experiment-bar, .experiment-legend, em"),
  ).toHaveLength(0);
  const trials = screen.getByRole("region", { name: "Trials" });
  expect(trials.querySelector("figcaption")!.textContent).toBe(
    "2 trials, none kept: 1 failed gate 1, 1 with no gain",
  );
  expect(trials.querySelector(".experiment-ledger-tally")!.textContent).toBe(
    "2 submitted · 0 kept · stop reason: plateau",
  );
});

it("says in plain words that a failed baseline measured nothing", async () => {
  const snapshot = await loaded();
  const { container } = render(
    <Pages snapshot={snapshot} path={`${LIST}/HOME-900005-abc5`} />,
  );
  expect(
    screen.getByRole("heading", { level: 1, name: "envoy-module" }),
  ).toBeDefined();
  expect(container.querySelector(".facts")!.textContent).toBe(
    "No PR opened · stop reason: baseline failed",
  );
  expect(
    [...container.querySelectorAll(".experiment-none")].map(
      (note) => note.textContent,
    ),
  ).toEqual([
    "The baseline did not pass its gates, so this run measured nothing.",
    "No explorer submitted a trial in this run.",
  ]);
  // No chart stands for what was not measured.
  expect(
    container.querySelectorAll("figure, svg.experiment-bars"),
  ).toHaveLength(0);
});

it("tells a run with no trial from a run whose trials are not in the ledger", async () => {
  const { snapshot } = await oneRun({ trials: [], trialsSubmitted: 3 });
  render(<Pages snapshot={snapshot} path={RUN} />);
  expect(
    screen.getByText("The ledger has no record of the 3 trials of this run."),
  ).toBeDefined();
});

it("strips the experiment prefix from explorer ids and keeps logged trial numbers", async () => {
  const { snapshot } = await oneRun({
    trialsSubmitted: 4,
    trialsKept: 2,
    trials: [
      {
        trial: 1,
        explorer: "exp-HOME-2828-e1",
        hypothesis: "First.",
        gate1Status: "pass",
        decision: "kept",
        gate2Metric: 90,
        microdollars: 0,
      },
      {
        trial: 4,
        explorer: "exp-HOME-2828-e2",
        hypothesis: "Fourth after gap.",
        gate1Status: "pass",
        decision: "kept",
        gate2Metric: 80,
        microdollars: 0,
      },
    ],
  });
  render(<Pages snapshot={snapshot} path={RUN} />);
  const trials = screen.getByRole("region", { name: "Trials" });
  expect(
    [...trials.querySelectorAll("ol > li")].map((row) => [
      row.querySelector(".experiment-ledger-id")!.textContent,
      row.querySelector(".experiment-ledger-who")!.textContent,
    ]),
  ).toEqual([
    ["1", "e1"],
    ["4", "e2"],
  ]);
});

it("writes a title of a pull request and a stop reason as text", async () => {
  const payload =
    "<img src=x onerror=alert(1)> [link](https://example.invalid)";
  const { snapshot } = await oneRun({ prTitle: payload, stopReason: payload });
  const { container } = render(<Pages snapshot={snapshot} path={RUN} />);
  expect(container.querySelector(".pull-facts")).not.toBeNull();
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
    name: "discord/render, run HOME-900001-abc1",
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
  expect(document.title).toBe("HOME-900001-abc1 · Factory · jomcgi.dev");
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
