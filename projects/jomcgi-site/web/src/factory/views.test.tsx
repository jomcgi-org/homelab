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
  Issue,
  Story,
  TimelineEvent,
} from "../../../../factory-storyboard/schema/types";
import type { ChartPoint } from "../DashboardChart";
import { createLoader, type Entry, type Snapshot } from "./data";
import { missingRounds, reviewParts, standing } from "./Issue";
import { Pages } from "./Pages";
import { ActionsContext, type Actions } from "./parts";
import {
  fixtureFiles,
  fixtureManifest,
  fixtureSnapshot,
  mockFiles,
} from "./test-fixtures";
import { pageSize } from "./Work";

beforeEach(() => window.history.replaceState(null, "", "/factory"));

const hrefs = (links: Iterable<Element>) =>
  [...links].map((link) => link.getAttribute("href"));
/** A snapshot with one changed issue. */
const withIssue = (snapshot: Snapshot, issue: Issue): Snapshot => ({
  ...snapshot,
  issues: { ...snapshot.issues, [issue.key]: issue },
});
const at = (hour: number) =>
  `2030-05-01T${String(hour).padStart(2, "0")}:00:00Z`;

it("counts the overview's headline, floor key and lists from the one index", async () => {
  const snapshot = await fixtureSnapshot();
  const { container } = render(<Pages snapshot={snapshot} path="/factory" />);
  expect(
    screen.getByRole("heading", { level: 1, name: "1 of 5 issues shipped." }),
  ).toBeDefined();
  expect(
    screen.getByText(/A future measurement reads – until it is available/),
  ).toBeDefined();
  // One square for each issue, and the count of each state under them.
  expect(container.querySelectorAll(".floor-grid a[data-key]")).toHaveLength(5);
  const key = [...container.querySelectorAll(".floor-key li")].map((item) => [
    item.textContent,
    item.querySelector("a")?.getAttribute("href"),
  ]);
  expect(key).toEqual([
    ["1 Running", "/factory/work?state=working"],
    ["1 In review", "/factory/work?state=in-review"],
    ["1 Merging", "/factory/work?state=in-merge-queue"],
    ["1 Shipped", "/factory/work?state=shipped"],
    ["1 Stopped", "/factory/work?state=stopped"],
  ]);
  // The two lists show the same counts as the key.
  const working = screen.getByRole("region", { name: "Running now" });
  expect(working.querySelector(".count")?.textContent).toBe("1");
  expect(hrefs(working.querySelectorAll("a.record"))).toEqual([
    "/factory/issues/DEMO-101",
  ]);
  const shipped = screen.getByRole("region", { name: "Latest shipped" });
  expect(shipped.querySelector(".count")?.textContent).toBe("1");
  expect(
    within(shipped).getByRole("link", {
      name: "DEMO-104: Open a saved reading list",
    }),
  ).toBeDefined();
  expect(shipped.querySelector("time")?.textContent).toBe("20 May");
  // The ways in: the work browser first, then the metrics.
  expect(
    screen.getByRole("link", { name: "Explore work" }).getAttribute("href"),
  ).toBe("/factory/work");
  expect(
    screen.getByRole("link", { name: "See the metrics" }).getAttribute("href"),
  ).toBe("/factory/metrics");
  // Three figures, each with its own measure.
  expect(
    [...container.querySelectorAll(".figures div")].map(
      (figure) =>
        `${figure.querySelector("dd")?.textContent} ${figure.querySelector("dt")?.textContent}`,
    ),
  ).toEqual(
    expect.arrayContaining([
      "3 issues in progress now",
      "1 merged so far this week",
    ]),
  );
  // The charts have their own page.
  expect(container.querySelector("figure, .dashboard-chart, table")).toBeNull();
  // With several projects, each has a row that counts from the same index.
  expect(
    screen.getByRole("progressbar", {
      name: "Return to the reading list: 1 shipped of 5 issues",
    }),
  ).toBeDefined();
});

it("links a long overview list to the work browser's list of that state", async () => {
  const snapshot = await fixtureSnapshot();
  const index: Entry[] = Array.from({ length: 7 }, (_, number) => ({
    issueKey: `DEMO-${300 + number}`,
    goalId: "reading-list",
    title: `Issue ${number}`,
    state: "Working",
    updatedAt: at(number),
  }));
  render(<Pages snapshot={{ ...snapshot, index }} path="/factory" />);
  const working = screen.getByRole("region", { name: "Running now" });
  // The sample is the latest four.
  expect(hrefs(working.querySelectorAll("a.record"))).toEqual([
    "/factory/issues/DEMO-306",
    "/factory/issues/DEMO-305",
    "/factory/issues/DEMO-304",
    "/factory/issues/DEMO-303",
  ]);
  expect(
    within(working)
      .getByRole("link", { name: /All 7 running issues/ })
      .getAttribute("href"),
  ).toBe("/factory/work?state=working");
  expect(screen.getByText("No issue has shipped yet.")).toBeDefined();
});

it("says once that records did not load, and reads them again on request", async () => {
  const snapshot = await fixtureSnapshot();
  const index: Entry[] = [
    ...snapshot.index.slice(0, 3),
    { issueKey: "DEMO-104", goalId: "reading-list" },
    { issueKey: "DEMO-105", goalId: "reading-list" },
  ];
  const reload = vi.fn();
  const actions: Actions = { go: vi.fn(), open: vi.fn(), reload };
  const page = (path: string, search = "") => (
    <ActionsContext.Provider value={actions}>
      <Pages
        snapshot={{ ...snapshot, index }}
        path={path}
        search={search}
        key={path + search}
      />
    </ActionsContext.Provider>
  );
  const { container, rerender } = render(page("/factory"));
  // The counts leave the unread issues out, and say so.
  expect(
    screen.getByRole("heading", { level: 1, name: "0 of 5 issues shipped." }),
  ).toBeDefined();
  expect(container.querySelectorAll(".load-notice")).toHaveLength(1);
  expect(container.querySelector(".load-notice")?.textContent).toContain(
    "The details of 2 issues did not load, so the counts leave them out.",
  );
  expect(
    container.querySelector(".floor-key [data-state='unread'] a")?.textContent,
  ).toBe("2 Did not load");
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(reload).toHaveBeenCalledTimes(1);
  // The work browser keeps their rows, by key, and lists them on their own.
  rerender(page("/factory/work"));
  expect(container.querySelectorAll(".load-notice")).toHaveLength(1);
  expect(
    screen
      .getByRole("link", { name: "DEMO-105: details did not load" })
      .getAttribute("href"),
  ).toBe("/factory/issues/DEMO-105");
  rerender(page("/factory/work", "?state=unread"));
  expect(container.querySelectorAll(".load-notice")).toHaveLength(1);
  expect(container.querySelector(".work-count")?.textContent).toBe(
    "2 issues did not load, latest activity first.",
  );
  expect(container.querySelectorAll(".work-row")).toHaveLength(2);
});

it("keeps the mosaic on the overview and the scope chart on the project page", async () => {
  const snapshot = await fixtureSnapshot();
  const go = vi.fn();
  const page = (path: string, hash?: string) => (
    <ActionsContext.Provider value={{ go, open: vi.fn(), reload: vi.fn() }}>
      <Pages snapshot={snapshot} path={path} hash={hash} key={path} />
    </ActionsContext.Provider>
  );
  const { container, rerender } = render(page("/factory/goals/reading-list"));
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "Return to the reading list",
    }),
  ).toBeDefined();
  expect(container.querySelector(".floor-grid")).toBeNull();
  expect(
    screen.getByRole("figure", { name: "Scope and delivery" }),
  ).toBeDefined();
  expect(
    screen.getByRole("progressbar", {
      name: "Return to the reading list: 1 shipped of 5 issues",
    }),
  ).toBeDefined();
  // Each state's count opens that state's list of this project.
  expect(hrefs(container.querySelectorAll(".floor-key a"))).toEqual([
    "/factory/work?project=reading-list&state=working",
    "/factory/work?project=reading-list&state=in-review",
    "/factory/work?project=reading-list&state=in-merge-queue",
    "/factory/work?project=reading-list&state=shipped",
    "/factory/work?project=reading-list&state=stopped",
  ]);
  expect(
    screen.getByRole("link", { name: "Browse 5 issues" }).getAttribute("href"),
  ).toBe("/factory/work?project=reading-list");
  expect(go).not.toHaveBeenCalled();
  // An empty project has no misleading chart.
  rerender(page("/factory/goals/quiet-shelf"));
  expect(screen.getByText("No issues yet.")).toBeDefined();
  expect(screen.getByText("No measurements yet.")).toBeDefined();
  expect(screen.queryByRole("img")).toBeNull();
  // An older link named a state's list on this page: it is now a filter.
  rerender(page("/factory/goals/reading-list", "state-in-review"));
  expect(go).toHaveBeenCalledWith(
    "/factory/work?project=reading-list&state=in-review",
    { replace: true },
  );
});

it("keeps project content available when the story object is missing", async () => {
  const snapshot = await fixtureSnapshot();
  const { container } = render(
    <Pages
      snapshot={{ ...snapshot, story: null }}
      path="/factory/goals/reading-list"
    />,
  );
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "Return to the reading list",
    }),
  ).toBeDefined();
  expect(screen.getByText("Story statistics not available.")).toBeDefined();
  expect(container.querySelectorAll(".floor-key a")).toHaveLength(5);
});

it("shows each measure on the metrics page, with what it counts", async () => {
  const snapshot = await fixtureSnapshot();
  const { container } = render(
    <Pages snapshot={snapshot} path="/factory/metrics" />,
  );
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "1 issue merged since 6 May",
    }),
  ).toBeDefined();
  // The models are a table with bars. The other measures are plots.
  expect(screen.getAllByRole("img")).toHaveLength(6);
  // Each chart has its table with no control to open.
  expect(container.querySelectorAll("table caption")).toHaveLength(7);
  expect(screen.queryByText(/View values/)).toBeNull();
  // Shipped is a state and merged is an event: the page says how they differ.
  expect(
    screen.getByText(
      "An issue is shipped when its work is done: 1 issue of 5. An issue is merged when a pull request for it has merged: 1 issue.",
    ),
  ).toBeDefined();
  // The snapshot is from the middle of its last week.
  expect(
    screen.getByText(
      "The data has one week before it. The week of 20 May has 1 so far.",
    ),
  ).toBeDefined();
  expect(
    screen.getAllByText(/ · hollow: a week that has not ended$/),
  ).toHaveLength(3);
  // The scope chart is the project's own.
  expect(
    screen.queryByRole("figure", { name: "Scope and delivery" }),
  ).toBeNull();
  expect(
    screen
      .getByRole("link", {
        name: /Scope and delivery of Return to the reading list/,
      })
      .getAttribute("href"),
  ).toBe("/factory/goals/reading-list");
});

it("words the difference between shipped and merged from the index", async () => {
  const snapshot = await fixtureSnapshot();
  const entry = (
    number: number,
    state: Entry["state"],
    merged: boolean,
  ): Entry => ({
    issueKey: `DEMO-${number}`,
    goalId: "reading-list",
    title: "x",
    state,
    ...(merged ? { mergedAt: at(1) } : {}),
  });
  const { container } = render(
    <Pages
      snapshot={{
        ...snapshot,
        manifest: { ...snapshot.manifest, generatedAt: "2030-06-30T00:00:00Z" },
        index: [
          entry(1, "Shipped", true),
          entry(2, "Shipped", false),
          entry(3, "Shipped", false),
          entry(4, "In review", true),
          { issueKey: "DEMO-5", goalId: "reading-list" },
        ],
      }}
      path="/factory/metrics"
    />,
  );
  expect(
    screen.getByText(
      "An issue is shipped when its work is done: 3 issues of 4. An issue is merged when a pull request for it has merged: 2 issues. 2 shipped issues have no merged pull request on record. One merged issue is not shipped.",
    ),
  ).toBeDefined();
  // A week that has ended is final: no "so far", no note.
  expect(container.querySelector("figcaption")?.textContent).toMatch(
    /^1 issue merged in the last week with data \(to 26 May\), 1 more than the week before /,
  );
  expect(container.textContent).not.toContain("so far");
  expect(screen.queryByText(/has not ended/)).toBeNull();
  expect(container.querySelectorAll(".load-notice")).toHaveLength(1);
});

it("keeps usable project links when the story is not available", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages path="/factory" snapshot={{ ...snapshot, story: null }} />);
  expect(
    screen.getByRole("heading", { level: 1, name: "Factory" }),
  ).toBeDefined();
  expect(screen.getByText("Story not available.")).toBeDefined();
  expect(
    screen
      .getByRole("link", { name: "Return to the reading list" })
      .getAttribute("href"),
  ).toBe("/factory/goals/reading-list");
});

it("lists one state at a time in the work browser, with links that keep the words and the order", async () => {
  const snapshot = await fixtureSnapshot();
  const { container, rerender } = render(
    <Pages
      snapshot={snapshot}
      path="/factory/work"
      search="?q=reading&sort=oldest"
    />,
  );
  // The title counts the work of all states, and not the results.
  expect(
    screen.getByRole("heading", { level: 1, name: "Work in progress 3" }),
  ).toBeDefined();
  const states = screen.getByRole("navigation", { name: "Issue state" });
  // Each count answers the same words: four titles have "reading" in them.
  expect(
    [...states.querySelectorAll("a")].map((tab) => [
      tab.getAttribute("data-tab-value"),
      tab.querySelector(".tab-count")?.textContent,
      tab.getAttribute("href"),
    ]),
  ).toEqual([
    ["all", "3", "/factory/work?q=reading&sort=oldest"],
    ["Working", "0", "/factory/work?state=working&q=reading&sort=oldest"],
    ["In review", "1", "/factory/work?state=in-review&q=reading&sort=oldest"],
    [
      "In merge queue",
      "1",
      "/factory/work?state=in-merge-queue&q=reading&sort=oldest",
    ],
    ["Shipped", "1", "/factory/work?state=shipped&q=reading&sort=oldest"],
    ["Stopped", "0", "/factory/work?state=stopped&q=reading&sort=oldest"],
  ]);
  // A change of state keeps the reader's place and focus.
  expect(states.querySelectorAll("a[data-stay]")).toHaveLength(6);
  expect(container.querySelector(".work-count")?.textContent).toBe(
    "3 issues match “reading”, oldest issue first.",
  );
  expect(hrefs(container.querySelectorAll(".work-row > a"))).toEqual([
    "/factory/issues/DEMO-102",
    "/factory/issues/DEMO-103",
    "/factory/issues/DEMO-104",
  ]);
  // With several projects, a row names its project.
  expect(container.querySelectorAll(".work-beside")).toHaveLength(3);
  expect(
    (
      screen.getByRole("searchbox", {
        name: "Search issues",
      }) as HTMLInputElement
    ).value,
  ).toBe("reading");
  // A row says its state in each list, and when it merged.
  rerender(
    <Pages snapshot={snapshot} path="/factory/work" search="?state=shipped" />,
  );
  expect(container.querySelector(".work-count")?.textContent).toBe(
    "1 shipped issue.",
  );
  expect(container.querySelector(".work-row .state")?.textContent).toBe(
    "Shipped",
  );
  expect(container.querySelector(".work-row time")?.textContent).toBe(
    "Merged 20 May",
  );
  // A project's list names the project once, not in each row.
  rerender(
    <Pages
      snapshot={snapshot}
      path="/factory/work"
      search="?project=reading-list"
    />,
  );
  expect(container.querySelector(".work-count")?.textContent).toBe(
    "5 issues in Return to the reading list, latest activity first.",
  );
  expect(container.querySelector(".work-beside")).toBeNull();
  // Nothing matches: the page says so and offers every issue.
  rerender(
    <Pages
      snapshot={snapshot}
      path="/factory/work"
      search="?state=stopped&q=nothing-here"
    />,
  );
  expect(
    screen.getByRole("heading", { name: "No issue matches" }),
  ).toBeDefined();
  expect(
    screen.getByText(
      "No stopped issue has “nothing-here” in its key or title.",
    ),
  ).toBeDefined();
  expect(
    screen.getByRole("link", { name: "Show all issues" }).getAttribute("href"),
  ).toBe("/factory/work");
  expect(container.querySelector(".work-row")).toBeNull();
});

it("adds rows on request, moves focus to the first new row and keeps the count for the history entry", async () => {
  const snapshot = await fixtureSnapshot();
  const index: Entry[] = Array.from({ length: 120 }, (_, number) => ({
    issueKey: `DEMO-${1000 + number}`,
    goalId: "reading-list",
    title: `Issue ${number}`,
    state: "Shipped",
  }));
  const page = (
    <Pages
      snapshot={{ ...snapshot, index }}
      path="/factory/work"
      search="?sort=oldest"
    />
  );
  const rows = () => document.querySelectorAll(".work-row");
  const first = render(page);
  expect(rows()).toHaveLength(pageSize);
  expect(screen.getByText("50 of 120 shown")).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Show 50 more" }));
  expect(rows()).toHaveLength(100);
  // The first new row has focus, and a screen reader hears what changed.
  expect(document.activeElement?.getAttribute("href")).toBe(
    "/factory/issues/DEMO-1050",
  );
  expect(
    screen
      .getAllByRole("status")
      .some((status) => status.textContent === "50 more issues shown."),
  ).toBe(true);
  expect(window.history.state).toEqual({
    factory: { more: { "work:/factory/work?sort=oldest": 100 } },
  });
  // The button names what is left.
  fireEvent.click(screen.getByRole("button", { name: "Show 20 more" }));
  expect(rows()).toHaveLength(120);
  expect(screen.queryByRole("button", { name: /Show \d+ more/ })).toBeNull();
  // Back returns to the same entry: the list is as long as it was.
  first.unmount();
  render(page);
  expect(rows()).toHaveLength(120);
});

it("shows the rows down to the issue a reader returns from, and marks its row", async () => {
  const snapshot = await fixtureSnapshot();
  const index: Entry[] = Array.from({ length: 120 }, (_, number) => ({
    issueKey: `DEMO-${1000 + number}`,
    goalId: "reading-list",
    title: `Issue ${number}`,
    state: "Shipped",
  }));
  window.history.replaceState(
    { factory: { select: "DEMO-1070" } },
    "",
    "/factory/work?sort=oldest",
  );
  const { container } = render(
    <Pages
      snapshot={{ ...snapshot, index }}
      path="/factory/work"
      search="?sort=oldest"
    />,
  );
  expect(container.querySelectorAll(".work-row")).toHaveLength(100);
  expect(
    hrefs(container.querySelectorAll(".work-row[aria-current] > a")),
  ).toEqual(["/factory/issues/DEMO-1070"]);
});

it("keeps issue history in one timeline, with typed PR and session links", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages snapshot={snapshot} path="/factory/issues/DEMO-104" />);
  const timeline = document.querySelector<HTMLElement>(".timeline")!;
  expect(within(timeline).getByText("Issue opened")).toBeDefined();
  expect(
    within(timeline).getByText("Review round 1: Changes requested"),
  ).toBeDefined();
  expect(within(timeline).getByText("Review round 2: Approved")).toBeDefined();
  expect(
    within(timeline).getByText("Reading list checks: Failed"),
  ).toBeDefined();
  expect(
    within(timeline).getByText("Reading list checks: Passed"),
  ).toBeDefined();
  expect(within(timeline).getByText("Merge queue: Entered")).toBeDefined();
  expect(
    screen
      .getByRole("link", { name: "PR #900004 merged" })
      .getAttribute("href"),
  ).toBe("https://github.com/jomcgi-org/homelab/pull/900004");
  // A session has its place in the issue as its name, not its generated
  // id. The way to its own page is beside the name, before its turns.
  expect(screen.getByRole("button", { name: /^Session 1\b/ })).toBeDefined();
  expect(
    screen
      .getByRole("link", { name: "Open the transcript of Session 1" })
      .getAttribute("href"),
  ).toBe("/factory/sessions/demo-build");
  expect(
    screen
      .getByRole("link", { name: "Open the transcript of Session 2" })
      .getAttribute("href"),
  ).toBe("/factory/sessions/demo-correction");
  expect(document.querySelector(".fold-body")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: /^Session 2\b/ }));
  expect(document.querySelectorAll(".fold-body .turn")).toHaveLength(2);
  // A shipped issue with a merge needs no more words under its dates.
  expect(document.querySelector(".standing")).toBeNull();
});

it("shows a turn's first line in the timeline and the facts of an issue", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const session = snapshot.sessions["demo-build"]!;
  const turn = session.turns.find((entry) => !entry.withheld)!;
  render(
    <Pages
      snapshot={withIssue(snapshot, {
        ...issue,
        description: "Blocks DEMO-101 and DEMO-104 and DEMO-999.\n- [x] done",
        timeline: [
          { kind: "opened", at: at(0), text: "Issue opened" },
          {
            kind: "session",
            at: at(6),
            text: "Session turn",
            sessionId: "demo-build",
            turn: turn.number,
          },
          {
            kind: "merged",
            at: "2030-05-02T12:00:00Z",
            text: "Pull request merged",
            prNumber: 900004,
          },
        ],
      })}
      path="/factory/issues/DEMO-104"
    />,
  );
  expect(document.querySelector(".facts")?.textContent).toBe(
    "Shipped Opened 1 May 2030, merged 36 hours later, in one session of one turn.",
  );
  // The pull request is one row under the title, which opens it on GitHub.
  const prs = screen.getByRole("list", { name: "Pull requests" });
  expect(prs.textContent).toContain("#900004 Open a saved list");
  expect(prs.textContent).toContain("Merged 2 May 2030");
  expect(within(prs).getByRole("link").getAttribute("href")).toBe(
    "https://github.com/jomcgi-org/homelab/pull/900004",
  );
  // A session is one folded line: its name, its turns and how it starts.
  expect(document.querySelector(".fold-excerpt")?.textContent).toBeTruthy();
  // The exporter's default text does not repeat under its own heading.
  expect(screen.queryByText("Pull request merged")).toBeNull();
  // Another published issue's key is a link. The page's own key and a key
  // the snapshot does not publish are not.
  expect(hrefs(document.querySelectorAll(".record-text a"))).toEqual([
    "/factory/issues/DEMO-101",
  ]);
});

it("names the list an issue is read in, its place in it and its neighbours", async () => {
  const snapshot = await fixtureSnapshot();
  // Opened directly: the project, in key order.
  const direct = render(
    <Pages snapshot={snapshot} path="/factory/issues/DEMO-103" />,
  );
  let context = screen.getByRole("navigation", {
    name: "Issues in Return to the reading list",
  });
  expect(context.className).toContain("pager");
  const back = context.querySelector(".context-back a")!;
  expect(back.textContent).toBe("Return to the reading list");
  expect(back.getAttribute("href")).toBe(
    "/factory/work?project=reading-list&sort=oldest",
  );
  // The list opens at this issue's row.
  expect(back.getAttribute("data-return")).toBe("DEMO-103");
  expect(context.querySelector(".context-place")?.textContent).toBe("3 of 5");
  const previous = within(context).getByRole("link", {
    name: "Previous issue, DEMO-102: Review the empty reading list",
  });
  expect(previous.getAttribute("href")).toBe("/factory/issues/DEMO-102");
  expect(previous.getAttribute("rel")).toBe("prev");
  expect(previous.getAttribute("aria-keyshortcuts")).toBe("ArrowLeft");
  const next = within(context).getByRole("link", {
    name: "Next issue, DEMO-104: Open a saved reading list",
  });
  expect(next.getAttribute("rel")).toBe("next");
  direct.unmount();
  // Opened from a list of results: that list, in its order.
  window.history.replaceState(
    { factory: { from: "/factory/work?q=reading&sort=newest" } },
    "",
    "/factory/issues/DEMO-103",
  );
  const listed = render(
    <Pages snapshot={snapshot} path="/factory/issues/DEMO-103" />,
  );
  context = screen.getByRole("navigation", {
    name: "Issues in Search results",
  });
  expect(context.querySelector(".context-back a")?.getAttribute("href")).toBe(
    "/factory/work?q=reading&sort=newest",
  );
  expect(context.querySelector(".context-place")?.textContent).toBe("2 of 3");
  expect(hrefs(context.querySelectorAll(".context-moves a"))).toEqual([
    "/factory/issues/DEMO-104",
    "/factory/issues/DEMO-102",
  ]);
  listed.unmount();
  // The first of a list has no previous issue. A list the issue is not in
  // does not name its place: the project does.
  window.history.replaceState(
    { factory: { from: "/factory/work?state=shipped" } },
    "",
    "/factory/issues/DEMO-104",
  );
  const only = render(
    <Pages snapshot={snapshot} path="/factory/issues/DEMO-104" />,
  );
  context = screen.getByRole("navigation", { name: "Issues in Shipped" });
  expect(context.querySelector(".context-back a")?.textContent).toBe("Shipped");
  expect(context.querySelector(".context-place")?.textContent).toBe("1 of 1");
  expect(context.querySelectorAll(".context-moves a")).toHaveLength(0);
  only.unmount();
  render(<Pages snapshot={snapshot} path="/factory/issues/DEMO-101" />);
  expect(
    screen.getByRole("navigation", {
      name: "Issues in Return to the reading list",
    }),
  ).toBeDefined();
});

it("says where an issue stands when its dates do not", async () => {
  const snapshot = await fixtureSnapshot();
  const shipped = snapshot.issues["DEMO-104"]!;
  expect(standing(shipped)).toBeUndefined();
  expect(
    standing({
      ...shipped,
      timeline: shipped.timeline.filter(({ kind }) => kind !== "merged"),
    }),
  ).toEqual({
    text: "The snapshot records no merged factory pull request for it.",
  });
  // The reason work stopped, when the snapshot gives one.
  expect(standing(snapshot.issues["DEMO-105"]!)?.text).toMatch(
    /^Stopped: Topic labels were paused/,
  );
  const opened: TimelineEvent = {
    kind: "opened",
    at: at(0),
    text: "Issue opened",
  };
  expect(
    standing({
      ...shipped,
      state: "Stopped",
      timeline: [opened, { kind: "stopped", at: at(1), text: "Stopped" }],
    }),
  ).toEqual({ text: "The snapshot does not give the reason work stopped." });
  expect(
    standing({ ...shipped, state: "Stopped", timeline: [opened] })?.text,
  ).toBe("The snapshot does not give the reason work stopped.");
  // Work in progress: the last review, with its count of findings.
  const review = (
    round: number,
    outcome: "Changes requested" | "Approved",
    findings?: string,
  ): TimelineEvent => ({
    kind: "review",
    at: at(round + 1),
    text: outcome,
    prNumber: 7,
    round,
    outcome,
    ...(findings ? { findings } : {}),
  });
  expect(
    standing({
      ...shipped,
      state: "Working",
      timeline: [
        opened,
        review(
          2,
          "Changes requested",
          "2 blocking findings (2 high)\n\n### Blocking\n\n- **high** A.",
        ),
        review(1, "Changes requested", "9 blocking findings"),
      ],
    }),
  ).toMatchObject({
    text: "Review round 2 asked for changes to PR #7 on 1 May 2030.",
    count: "2 blocking findings (2 high)",
    review: { round: 2 },
  });
  expect(
    standing({
      ...shipped,
      state: "In merge queue",
      timeline: [opened, review(1, "Approved")],
    }),
  ).toMatchObject({
    text: "Review round 1 approved PR #7 on 1 May 2030.",
    count: undefined,
  });
  expect(
    standing({ ...shipped, state: "Working", timeline: [opened] })?.text,
  ).toBe("The snapshot has no finished session turn for it yet.");
  expect(
    standing({
      ...shipped,
      state: "Working",
      timeline: [
        opened,
        {
          kind: "session",
          at: at(1),
          text: "Session turn",
          sessionId: "demo-build",
          turn: 1,
        },
      ],
    }),
  ).toBeUndefined();
});

it("leads an issue in review with its last review, and opens that round from the link", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const changed: Issue = {
    ...issue,
    state: "In review",
    timeline: [
      { kind: "opened", at: at(0), text: "Issue opened" },
      { kind: "pullRequest", at: at(1), text: "PR", prNumber: 7 },
      {
        kind: "review",
        at: at(2),
        text: "Changes requested",
        prNumber: 7,
        round: 1,
        outcome: "Changes requested",
        findings: "3 blocking findings\n\n### Blocking\n\n- **high** Old.",
      },
      {
        kind: "review",
        at: at(4),
        text: "Changes requested",
        prNumber: 7,
        round: 3,
        outcome: "Changes requested",
        findings:
          "1 blocking finding (1 medium)\n\n### Blocking\n\n- **medium** Guard it.",
      },
    ],
  };
  const page = (hash?: string) => (
    <Pages
      snapshot={withIssue(snapshot, changed)}
      path="/factory/issues/DEMO-104"
      hash={hash}
    />
  );
  const { rerender } = render(page());
  const now = document.querySelector<HTMLElement>(".standing")!;
  expect(now.textContent).toBe(
    "Review round 3 asked for changes to PR #7 on 1 May 2030. 1 blocking finding (1 medium). Read the findings",
  );
  const link = within(now).getByRole("link", { name: "Read the findings" });
  expect(link.getAttribute("href")).toBe("#review-7-3");
  // The round is a part of the page an address can name.
  const row = document.getElementById("review-7-3")!;
  expect(row.tagName).toBe("LI");
  expect(row.getAttribute("tabindex")).toBe("-1");
  expect(document.querySelector(".findings")).toBeNull();
  // The address names the round: it opens, and only it.
  rerender(page("review-7-3"));
  await waitFor(() =>
    expect(document.querySelectorAll(".findings")).toHaveLength(1),
  );
  expect(row.querySelector(".findings")).not.toBeNull();
  // The history says which rounds it does not have.
  expect(
    screen.getByText(
      "The snapshot has no verdict for review round 2 of PR #7.",
    ),
  ).toBeDefined();
});

it("does not deny a pull request it lists", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  // The pull request opened and was approved. The snapshot has no merge of it.
  const changed: Issue = {
    ...issue,
    timeline: [
      { kind: "opened", at: at(0), text: "Issue opened" },
      { kind: "pullRequest", at: at(1), text: "PR", prNumber: 7 },
      {
        kind: "review",
        at: at(2),
        text: "Review approved",
        prNumber: 7,
        round: 1,
        outcome: "Approved",
      },
    ],
  };
  render(
    <Pages
      snapshot={withIssue(snapshot, changed)}
      path="/factory/issues/DEMO-104"
    />,
  );
  expect(
    screen.getByRole("list", { name: "Pull requests" }).textContent,
  ).toContain("Round 1: approved");
  expect(document.querySelector(".standing")?.textContent).toBe(
    "The snapshot records no merged factory pull request for it.",
  );
});

it("does not deny the session behind an issue that has a pull request", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const timeline: TimelineEvent[] = [
    { kind: "opened", at: at(0), text: "Issue opened" },
    { kind: "pullRequest", at: at(1), text: "PR", prNumber: 7 },
  ];
  for (const state of ["Working", "In review", "In merge queue"] as const) {
    expect(standing({ ...issue, state, timeline })).toBeUndefined();
    expect(
      standing({ ...issue, state, timeline: timeline.slice(0, 1) })?.text,
    ).toBe("The snapshot has no finished session turn for it yet.");
  }
});

it.each([
  // The story lists both: it has the state of DEMO-104, and not its merge.
  ["DEMO-101", "2 issues", "1 issue of 4", "1 issue", "5 0 1 1 1 1 1"],
  ["DEMO-104", "3 issues", "0 issues of 4", "0 issues", "5 1 1 1 0 1 1"],
])(
  "leaves %s out of the counts of each page when its record did not load",
  async (key, active, shipped, merged, tabs) => {
    const files = fixtureFiles();
    files.delete(`/data/factory/${fixtureManifest().issues[key]!}`);
    mockFiles(files);
    const load = createLoader();
    const snapshot = await load(new AbortController().signal, "/factory");
    const page = (path: string) => <Pages snapshot={snapshot} path={path} />;
    const { container, rerender } = render(page("/factory"));
    const notice =
      "The details of one issue did not load, so the counts leave it out.";
    expect(container.textContent).toContain(notice);
    // In progress now: neither shipped nor stopped.
    expect(container.querySelector(".figures dd")?.textContent).toBe(active);
    rerender(page("/factory/metrics"));
    expect(container.textContent).toContain(notice);
    expect(container.textContent).toContain(
      `An issue is shipped when its work is done: ${shipped}. An issue is merged when a pull request for it has merged: ${merged}.`,
    );
    // All, the five states, and the issues that did not load.
    rerender(page("/factory/work"));
    const counts = [...container.querySelectorAll(".tab-count")];
    expect(counts.map((count) => count.textContent).join(" ")).toBe(tabs);
  },
);

it("names the review rounds a pull request's history skips", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const review = (prNumber: number, round: number): TimelineEvent => ({
    kind: "review",
    at: at(round),
    text: "Review",
    prNumber,
    round,
    outcome: "Changes requested",
  });
  expect(missingRounds(issue)).toEqual([]);
  expect(
    missingRounds({
      ...issue,
      timeline: [
        review(7, 1),
        review(7, 3),
        review(7, 5),
        review(8, 4),
        review(9, 1),
      ],
    }),
  ).toEqual([
    "The snapshot has no verdict for review rounds 2 and 4 of PR #7.",
    "The snapshot has no verdict for review rounds 1, 2 and 3 of PR #8.",
  ]);
});

it("reads a reviewer's report into its count, its findings and what was read", () => {
  const commit = "fc42ff505c372f2c94b0ab1901cc495bf7c81ff4";
  const parts = reviewParts(
    [
      "4 blocking findings (2 high, 2 medium)",
      "",
      `Reviewed all 15 changed files at ${commit}.`,
      "",
      "### Activation",
      "",
      "Record the window.",
      "",
      "### Blocking",
      "",
      "- **high** Stated problem not addressed (`HOME-800:goal`): The goal check found it.",
      "  Raised in the previous review.",
      "- **medium** `a/b.go` Replay is missing (`a/b.go:validation`): Replay the cases.",
      "- **low** No name here.",
      "",
      "### Optional",
      "",
      "Nothing listed as findings.",
    ].join("\r\n"),
  );
  expect(parts.summary).toBe("4 blocking findings (2 high, 2 medium)");
  expect(parts.basis).toEqual([`Reviewed all 15 changed files at ${commit}.`]);
  // What blocks the change comes first; the rest keep their order.
  expect(parts.sections.map(({ title }) => title)).toEqual([
    "Blocking",
    "Activation",
    "Optional",
  ]);
  expect(parts.sections[0]!.findings).toEqual([
    {
      severity: "high",
      title: "Stated problem not addressed",
      id: "HOME-800:goal",
      body: "The goal check found it.\n\nRaised in the previous review.",
    },
    {
      severity: "medium",
      title: "Replay is missing",
      id: "a/b.go:validation",
      body: "Replay the cases.",
    },
    { severity: "low", title: "", body: "No name here." },
  ]);
  // A section in another shape stays as written, for the Markdown renderer.
  expect(parts.sections[1]).toMatchObject({
    body: "Record the window.",
    findings: undefined,
  });
  expect(parts.sections[2]!.findings).toBeUndefined();
  // A report with no count: its opening is part of what was read.
  const long = "x".repeat(200);
  expect(reviewParts(`${long}\n\nMore.`)).toMatchObject({
    summary: undefined,
    basis: [long, "More."],
    sections: [],
  });
  expect(reviewParts("### Blocking\n\n- **high** A.")).toMatchObject({
    summary: undefined,
    basis: [],
  });
});

it("folds a review's findings and renders them without making HTML", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const commit = "fc42ff505c372f2c94b0ab1901cc495bf7c81ff4";
  render(
    <Pages
      snapshot={withIssue(snapshot, {
        ...issue,
        timeline: [
          {
            kind: "review",
            at: at(3),
            text: "Changes requested",
            prNumber: 7,
            round: 3,
            outcome: "Changes requested",
            findings: [
              "1 blocking finding",
              "",
              `Reviewed at ${commit}. <script>alert(1)</script>`,
              "",
              "### Activation",
              "",
              "Watch **three** days. [out](https://example.invalid/x)",
              "",
              "### Blocking",
              "",
              "- **medium** Guard <b>it</b> (`guard:one`): Use `check()` here.",
              "  Raised before.",
            ].join("\n"),
          },
          {
            kind: "review",
            at: at(4),
            text: "Review approved",
            prNumber: 7,
            round: 3,
            outcome: "Approved",
          },
        ],
      })}
      path="/factory/issues/DEMO-104"
    />,
  );
  const timeline = document.querySelector<HTMLElement>(".timeline")!;
  // Folded, the row names the round and gives the count of findings. The
  // publisher's event text repeats the outcome, so it does not show.
  const fold = within(timeline).getByRole("button", {
    name: /Review round 3: Changes requested/,
  });
  expect(timeline.querySelector(".fold-excerpt")!.textContent).toBe(
    "1 blocking finding",
  );
  expect(within(timeline).queryByText("Review approved")).toBeNull();
  expect(within(timeline).getByText("Review round 3: Approved")).toBeDefined();
  fireEvent.click(fold);
  const body = timeline.querySelector<HTMLElement>(".findings")!;
  expect(body.querySelector(".findings-summary")?.textContent).toBe(
    "1 blocking finding",
  );
  // Blocking first, each finding under its severity and its title.
  expect(
    [...body.querySelectorAll(".findings-section > h4")].map(
      (heading) => heading.textContent,
    ),
  ).toEqual(["Blocking", "Activation"]);
  const finding = body.querySelector<HTMLElement>(".finding-list li")!;
  expect(finding.getAttribute("data-severity")).toBe("medium");
  expect(finding.querySelector(".severity")?.textContent).toBe("Medium");
  expect(finding.querySelector(".finding-head strong")?.textContent).toBe(
    "Guard <b>it</b>",
  );
  expect(finding.querySelector(".finding-ref")?.textContent).toBe("guard:one");
  expect(finding.textContent).toContain("Raised before.");
  // Markdown renders as in the brief: emphasis and code, never HTML, and
  // no link out of the repository.
  expect(finding.querySelector(".prose-text code")?.textContent).toBe(
    "check()",
  );
  const activation =
    body.querySelectorAll<HTMLElement>(".findings-section")[1]!;
  expect(activation.querySelector("strong")?.textContent).toBe("three");
  expect(activation.textContent).not.toContain("**");
  expect(
    body.querySelector("b, script, a[href^='https://example']"),
  ).toBeNull();
  // What the reviewer read comes last, folded, with a short commit name.
  const basis = body.querySelector<HTMLDetailsElement>("details.tool")!;
  expect(basis.open).toBe(false);
  expect(basis.querySelector("summary")?.textContent).toBe(
    "What the reviewer read",
  );
  expect(basis.textContent).toContain("Reviewed at fc42ff505c.");
  expect(basis.textContent).not.toContain(commit);
  expect(basis.textContent).toContain("<script>alert(1)</script>");
  expect(
    within(body)
      .getByRole("link", { name: /Open PR #7 on GitHub/ })
      .getAttribute("href"),
  ).toBe("https://github.com/jomcgi-org/homelab/pull/7");
});

it("folds a long brief and opens it on request, for the history entry", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const long = withIssue(snapshot, {
    ...issue,
    description: Array.from({ length: 40 }, (_, line) => `Line ${line}.`).join(
      "\n\n",
    ),
  });
  const page = <Pages snapshot={long} path="/factory/issues/DEMO-104" />;
  const first = render(page);
  const brief = () => document.getElementById("brief-text")!;
  expect(brief().hasAttribute("data-folded")).toBe(true);
  // The whole brief is in the page: the fold only hides its end from view.
  expect(brief().textContent).toContain("Line 39.");
  const open = screen.getByRole("button", { name: "Show the whole brief" });
  expect(open.getAttribute("aria-expanded")).toBe("false");
  expect(open.getAttribute("aria-controls")).toBe("brief-text");
  fireEvent.click(open);
  expect(brief().hasAttribute("data-folded")).toBe(false);
  expect(window.history.state.factory.open).toEqual(["brief-DEMO-104"]);
  first.unmount();
  render(page);
  expect(brief().hasAttribute("data-folded")).toBe(false);
  fireEvent.click(
    screen.getByRole("button", { name: "Show less of the brief" }),
  );
  expect(brief().hasAttribute("data-folded")).toBe(true);
  // A short brief has no fold and no button.
  first.unmount();
});

it("shows a short brief whole", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages snapshot={snapshot} path="/factory/issues/DEMO-104" />);
  expect(
    document.getElementById("brief-text")!.hasAttribute("data-folded"),
  ).toBe(false);
  expect(screen.queryByRole("button", { name: /brief/ })).toBeNull();
});

it("splits a session around a review and states only recorded PR facts", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const session = snapshot.sessions["demo-build"]!;
  const [first, second] = session.turns.filter((entry) => !entry.withheld);
  render(
    <Pages
      snapshot={{
        ...withIssue(snapshot, {
          ...issue,
          state: "Working",
          timeline: [
            { kind: "opened", at: at(0), text: "Issue opened" },
            { kind: "pullRequest", at: at(1), text: "PR", prNumber: 7 },
            {
              kind: "session",
              at: at(2),
              text: "Session turn",
              sessionId: "demo-build",
              turn: first!.number,
            },
            {
              kind: "review",
              at: at(3),
              text: "Review",
              prNumber: 7,
              round: 2,
              outcome: "Changes requested",
            },
            {
              kind: "session",
              at: at(4),
              text: "Session turn",
              sessionId: "demo-build",
              turn: second!.number,
            },
          ],
        }),
        sessions: {
          ...snapshot.sessions,
          "demo-build": { ...session, turns: [first!, second!] },
        },
      }}
      path="/factory/issues/DEMO-104"
    />,
  );
  // The PR has no merge and no recorded state: the row says what happened.
  expect(
    screen.getByRole("list", { name: "Pull requests" }).textContent,
  ).toContain("Round 2: changes requested");
  // Two rows for one session, each with only its own turn when opened.
  const folds = screen.getAllByRole("button", { name: /^Session 1\b/ });
  expect(folds).toHaveLength(2);
  fireEvent.click(folds[1]!);
  const opened = document.querySelectorAll(".fold-body");
  expect(opened).toHaveLength(1);
  expect(opened[0]!.querySelectorAll(".turn")).toHaveLength(1);
  expect(opened[0]!.textContent).toContain(`Turn ${second!.number}`);
});

it("lists a PR from the snapshot before it has events, with its title as text", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  render(
    <Pages
      snapshot={withIssue(snapshot, {
        ...issue,
        timeline: [],
        pullRequests: [{ number: 12, title: "Fix <b>it</b>" }],
      })}
      path="/factory/issues/DEMO-104"
    />,
  );
  const prs = screen.getByRole("list", { name: "Pull requests" });
  expect(prs.textContent).toContain("#12 Fix <b>it</b>");
  expect(prs.querySelector("b")).toBeNull();
  expect(within(prs).getByRole("link").getAttribute("href")).toBe(
    "https://github.com/jomcgi-org/homelab/pull/12",
  );
});

it("keeps an open session fold open when a refresh adds an earlier event", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const session = snapshot.sessions["demo-build"]!;
  const turn = session.turns.find((entry) => !entry.withheld)!;
  const sessionEvent = {
    kind: "session" as const,
    at: "2030-05-01T06:00:00Z",
    text: "Session turn",
    sessionId: "demo-build",
    turn: turn.number,
  };
  const page = (timeline: typeof issue.timeline) => (
    <Pages
      snapshot={withIssue(snapshot, { ...issue, timeline })}
      path="/factory/issues/DEMO-104"
    />
  );
  const { rerender } = render(page([sessionEvent]));
  fireEvent.click(screen.getByRole("button", { name: /^Session 1\b/ }));
  expect(document.querySelectorAll(".fold-body")).toHaveLength(1);
  // A newer snapshot records a review before the session.
  rerender(
    page([
      {
        kind: "review",
        at: "2030-05-01T05:00:00Z",
        text: "Review",
        prNumber: 7,
        round: 1,
        outcome: "Changes requested",
      },
      sessionEvent,
    ]),
  );
  expect(document.querySelectorAll(".fold-body")).toHaveLength(1);
});

it("opens and marks the session a reader returns from", async () => {
  const snapshot = await fixtureSnapshot();
  window.history.replaceState(
    { factory: { select: "session-demo-correction" } },
    "",
    "/factory/issues/DEMO-104",
  );
  render(<Pages snapshot={snapshot} path="/factory/issues/DEMO-104" />);
  const marked = document.querySelectorAll(".timeline > li[data-current]");
  expect(marked).toHaveLength(1);
  expect(marked[0]!.getAttribute("data-select")).toBe(
    "session-demo-correction",
  );
  // Its turns are open; the other session stays folded.
  expect(document.querySelectorAll(".fold-body")).toHaveLength(1);
  expect(marked[0]!.querySelectorAll(".fold-body .turn")).toHaveLength(2);
});

it("keeps what the index knows of an issue whose record did not load", async () => {
  const snapshot = await fixtureSnapshot();
  const reload = vi.fn();
  const { container } = render(
    <ActionsContext.Provider value={{ go: vi.fn(), open: vi.fn(), reload }}>
      <Pages
        snapshot={{
          ...snapshot,
          issues: { ...snapshot.issues, "DEMO-104": null },
        }}
        path="/factory/issues/DEMO-104"
      />
    </ActionsContext.Provider>,
  );
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "Open a saved reading list",
    }),
  ).toBeDefined();
  expect(container.querySelector(".facts .state")?.textContent).toBe("Shipped");
  // One accurate message, a way to read the record again, and the way back.
  expect(container.querySelectorAll(".load-notice")).toHaveLength(1);
  expect(container.querySelector(".load-notice p")?.textContent).toBe(
    "The details of DEMO-104 did not load. The snapshot publishes this issue; the host did not answer for its record.",
  );
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(reload).toHaveBeenCalledTimes(1);
  expect(
    screen.getByRole("navigation", {
      name: "Issues in Return to the reading list",
    }),
  ).toBeDefined();
  expect(screen.queryByText(/No published/)).toBeNull();
});

it("says a record is not published for an unknown or malformed address", async () => {
  const snapshot = await fixtureSnapshot();
  const { rerender } = render(
    <Pages snapshot={snapshot} path="/factory/issues/DEMO-999" />,
  );
  expect(
    screen.getByRole("heading", { level: 1, name: "No published issue" }),
  ).toBeDefined();
  expect(
    screen.getByRole("link", { name: "Browse the work" }).getAttribute("href"),
  ).toBe("/factory/work");
  expect(document.querySelector(".load-notice")).toBeNull();
  rerender(<Pages snapshot={snapshot} path="/factory/sessions/%ZZ" />);
  expect(
    screen.getByRole("heading", { name: "No published session" }),
  ).toBeDefined();
  rerender(<Pages snapshot={snapshot} path="/factory/goals/nope" />);
  expect(
    screen.getByRole("heading", { name: "No published project" }),
  ).toBeDefined();
  // From a list of results, the way back is to that list.
  act(() =>
    window.history.replaceState(
      { factory: { from: "/factory/work?state=stopped" } },
      "",
      "/factory/issues/DEMO-999",
    ),
  );
  rerender(<Pages snapshot={snapshot} path="/factory/issues/DEMO-998" />);
  expect(
    screen.getByRole("link", { name: "Back to Stopped" }).getAttribute("href"),
  ).toBe("/factory/work?state=stopped");
  // A transcript the snapshot publishes, whose record did not load.
  rerender(
    <Pages
      snapshot={{
        ...snapshot,
        sessions: { ...snapshot.sessions, "demo-build": null },
      }}
      path="/factory/sessions/demo-build"
    />,
  );
  expect(document.querySelector(".load-notice p")?.textContent).toMatch(
    /^This transcript did not load\./,
  );
});

it("renders withheld turns, folded tool calls and inline diffs as text", async () => {
  const snapshot = await fixtureSnapshot();
  const { withheldMessage } = await import("./Pages");
  const { container } = render(
    <Pages snapshot={snapshot} path="/factory/sessions/demo-build" />,
  );
  expect(screen.getByText(withheldMessage)).toBeDefined();
  expect(container.querySelectorAll(".turn")).toHaveLength(28);
  expect(container.querySelectorAll("details.tool").length).toBeGreaterThan(3);
  expect(container.querySelector("details[open]")).toBeNull();
  expect(container.querySelector(".diff pre")?.textContent).toContain(
    "+const selected = savedItem;",
  );
  expect(container.textContent).toContain('<script>alert("fixture")</script>');
  expect(container.querySelector("script")).toBeNull();
  expect(container.querySelector("#turn-9")?.textContent).not.toContain(
    "Tool call",
  );
});

it("names a session by its place in its issue, with the way back and the turns beside it", async () => {
  const snapshot = await fixtureSnapshot();
  const { rerender } = render(
    <Pages
      snapshot={snapshot}
      path="/factory/sessions/demo-build"
      hash="turn-7"
    />,
  );
  const title = screen.getByRole("heading", {
    level: 1,
    name: "Session 1: Remember the saved reading list",
  });
  // The tab's name tells the session from its issue.
  expect(title.closest("[data-title]")?.getAttribute("data-title")).toBe(
    "Session 1 · DEMO-104",
  );
  const context = screen.getByRole("navigation", {
    name: "Sessions of DEMO-104",
  });
  expect(context.className).toContain("pager");
  const back = context.querySelector(".context-back a")!;
  expect(back.textContent).toBe("DEMO-104");
  expect(back.getAttribute("href")).toBe("/factory/issues/DEMO-104");
  // The issue opens at this session's row.
  expect(back.getAttribute("data-return")).toBe("session-demo-build");
  expect(context.querySelector(".context-place")?.textContent).toBe(
    "1 of 2 sessions",
  );
  // The first session has no session before it.
  expect(context.querySelector(".context-moves [rel='prev']")).toBeNull();
  const next = within(context).getByRole("link", {
    name: "Next session, Session 2 of DEMO-104",
  });
  expect(next.getAttribute("href")).toBe("/factory/sessions/demo-correction");
  expect(next.getAttribute("rel")).toBe("next");
  // A jump to each turn, and to the last one.
  const turns = within(context).getByRole("list", { name: "Turns" });
  expect(turns.querySelectorAll("a")).toHaveLength(28);
  expect(
    within(turns)
      .getByRole("link", { name: "Turn 7" })
      .getAttribute("aria-current"),
  ).toBe("location");
  expect(turns.querySelectorAll("[aria-current]")).toHaveLength(1);
  expect(
    within(context)
      .getByRole("link", { name: /Last turn/ })
      .getAttribute("href"),
  ).toBe("#turn-28");
  // The turn the address names keeps its mark.
  expect(
    [...document.querySelectorAll("#transcript [data-current]")].map(
      ({ id }) => id,
    ),
  ).toEqual(["turn-7"]);
  // A short session has its turns, and no jump to the last.
  rerender(
    <Pages
      snapshot={snapshot}
      path="/factory/sessions/demo-correction"
      key="correction"
    />,
  );
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "Session 2: Handle an empty saved list",
    }),
  ).toBeDefined();
  const second = screen.getByRole("navigation", {
    name: "Sessions of DEMO-104",
  });
  expect(
    within(second)
      .getByRole("link", { name: "Previous session, Session 1 of DEMO-104" })
      .getAttribute("rel"),
  ).toBe("prev");
  expect(second.querySelector(".context-moves [rel='next']")).toBeNull();
  expect(second.querySelectorAll(".turns a")).toHaveLength(2);
  expect(second.querySelector(".turn-latest")).toBeNull();
});

it("names a session by its id when its issue's record is not there", async () => {
  const snapshot = await fixtureSnapshot();
  render(
    <Pages
      snapshot={{ ...snapshot, issues: {} }}
      path="/factory/sessions/demo-build"
    />,
  );
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "Session demo-build: Remember the saved reading list",
    }),
  ).toBeDefined();
  const context = screen.getByRole("navigation", {
    name: "Sessions of DEMO-104",
  });
  expect(context.querySelector(".context-moves")).toBeNull();
  expect(context.querySelector(".context-place")).toBeNull();
});

it("lists the pages above in the breadcrumb, then this page as current", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages snapshot={snapshot} path="/factory/sessions/demo-build" />);
  const trail = screen.getByRole("navigation", { name: "Breadcrumb" });
  expect(hrefs(within(trail).getAllByRole("link"))).toEqual([
    "/factory",
    "/factory/goals/reading-list",
    "/factory/issues/DEMO-104",
  ]);
  // Only this page's own name, which is not a link, is the current page.
  await waitFor(() => expect(trail.querySelector("li")).not.toBeNull());
  expect(
    [...trail.querySelectorAll("[aria-current]")].map(
      (item) => item.textContent,
    ),
  ).toEqual(["Session 1"]);
});

it("names a square in a card beside it, outside the tab order", async () => {
  const snapshot = await fixtureSnapshot();
  const { container } = render(<Pages snapshot={snapshot} path="/factory" />);
  expect(container.querySelector(".floor-readout")?.textContent).toBe(
    "One square for each issue, oldest first. A count opens its list.",
  );
  // The floor is a picture: hidden from assistive technology, and no
  // square is a tab stop.
  const grid = container.querySelector(".floor-grid")!;
  expect(grid.getAttribute("aria-hidden")).toBe("true");
  expect(grid.querySelectorAll("a:not([tabindex='-1'])")).toHaveLength(0);
  // No card is in the page until the pointer is on a square.
  expect(container.querySelector(".floor-card")).toBeNull();
  const square = container.querySelector(".floor-grid [data-key='DEMO-104']")!;
  fireEvent.pointerEnter(square, { pointerType: "mouse" });
  fireEvent.mouseEnter(square);
  await waitFor(() =>
    expect(document.querySelector(".floor-card")?.textContent).toBe(
      "DEMO-104Open a saved reading listShipped",
    ),
  );
  // The card holds no control: the square is the link.
  expect(document.querySelector(".floor-card a")).toBeNull();
});

/** The metrics page with changed token fields. A null field is absent, as it
 * is while the publisher's usage flag is off. */
async function tokenMetrics(
  charts: Partial<Record<keyof Story["charts"], ChartPoint[] | null>>,
  runs?: { measured: number; unmeasured: number; issues: number },
) {
  const snapshot = await fixtureSnapshot();
  const story = structuredClone(snapshot.story!);
  for (const [key, points] of Object.entries(charts))
    if (points) Object.assign(story.charts, { [key]: points });
    else delete story.charts[key as "tokensByModel"];
  if (runs) {
    story.stats.usageMeasuredRuns!.value = runs.measured;
    story.stats.usageUnmeasuredRuns!.value = runs.unmeasured;
    story.stats.usageUnmeasuredIssues!.value = runs.issues;
  } else {
    delete story.stats.usageMeasuredRuns;
    delete story.stats.usageUnmeasuredRuns;
    delete story.stats.usageUnmeasuredIssues;
  }
  return render(
    <Pages snapshot={{ ...snapshot, story }} path="/factory/metrics" />,
  );
}
/** The figure that has the table of a measure. */
const measure = (name: string) =>
  screen
    .getAllByRole("table")
    .find((table) =>
      table.querySelector("caption")?.textContent?.startsWith(`${name}, `),
    )
    ?.closest("figure");
const rows = (name: string) =>
  [...measure(name)!.querySelectorAll("tbody tr")].map((row) =>
    [...row.children].map((cell) => cell.textContent),
  );
const tokenTitles = [
  "Tokens per merged issue",
  "Weekly cache hit rate",
  "Token usage by model",
];

it("states the tokens of the coding agents, and how many runs have a count", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages snapshot={snapshot} path="/factory/metrics" />);
  for (const [title, claim, source] of [
    [
      "Tokens per merged issue",
      "Half of the merged issues use up to 1.3 million tokens",
      "1 of 1 merged issue measured",
    ],
    [
      "Weekly cache hit rate",
      "68.5% of the input came from the cache in the week of 13 May",
      "9 of 11 coding runs measured",
    ],
    [
      "Token usage by model",
      "demo-model-large used 79.2% of 3.7 million tokens",
      "9 of 11 coding runs measured",
    ],
  ] as const) {
    const figure = measure(title);
    expect(figure?.querySelector("figcaption")?.textContent).toContain(claim);
    expect(figure?.querySelector(".source")?.textContent).toContain(source);
  }
  expect(screen.getByText(/leave out the review agents/)).toBeDefined();
});

it("counts merged issues by their tokens and gives each model a bar on one scale", async () => {
  const { container } = await tokenMetrics(
    {
      tokensPerShippedIssue: [400_000, 500_000, 900_000, 9_000_000].map(
        (value, index) => ({ label: `HOME-${index}`, value }),
      ),
      tokensByModel: [
        { label: "model-a", value: 2_000_000_000 },
        { label: "model-b", value: 500_000_000 },
        { label: "Not recorded", value: 0 },
      ],
    },
    { measured: 1500, unmeasured: 41, issues: 3 },
  );
  expect(rows("Tokens per merged issue")).toEqual([
    ["0–0.5m", "1"],
    ["0.5–1m", "2"],
    ["1–2m", "0"],
    ["2–4m", "0"],
    ["4m+", "1"],
  ]);
  expect(measure("Tokens per merged issue")?.textContent).toContain(
    "4 of 7 merged issues measured",
  );
  expect(rows("Token usage by model")).toEqual([
    ["model-a", "2bn"],
    ["model-b", "500m"],
    ["Not recorded", "0"],
  ]);
  // The bar of the claim is the one of the largest model.
  expect(
    [...container.querySelectorAll('[data-mark="row"]')].map((bar) => [
      bar.getAttribute("width"),
      bar.getAttribute("data-role"),
    ]),
  ).toEqual([
    ["100%", "focal"],
    ["25%", "context"],
    ["0%", "context"],
  ]);
  expect(measure("Token usage by model")?.textContent).toContain(
    "1,500 of 1,541 coding runs measured",
  );
});

it("keeps the place of a week without a measured run", async () => {
  await tokenMetrics({
    weeklyCacheHitRate: [
      { label: "Week of 2030-04-29", value: 0 },
      { label: "Week of 2030-05-20", value: 75 },
    ],
  });
  expect(rows("Weekly cache hit rate")).toEqual([
    ["Week of 2030-04-29", "0%"],
    ["Week of 2030-05-06", "no data"],
    ["Week of 2030-05-13", "no data"],
    ["Week of 2030-05-20", "75%"],
  ]);
});

it("draws no zero when no run has a token count", async () => {
  await tokenMetrics(
    { tokensPerShippedIssue: [], weeklyCacheHitRate: [], tokensByModel: [] },
    { measured: 0, unmeasured: 12, issues: 5 },
  );
  expect(
    screen.getByText("The data has no count of tokens yet."),
  ).toBeDefined();
  for (const title of tokenTitles) expect(measure(title)).toBeUndefined();
});

it("makes no token claim while the publisher sends no token fields", async () => {
  const { container } = await tokenMetrics({
    tokensPerShippedIssue: null,
    weeklyCacheHitRate: null,
    tokensByModel: null,
  });
  for (const title of tokenTitles) expect(measure(title)).toBeUndefined();
  expect(container.textContent).not.toMatch(
    /what it costs|coding (agents|run)/,
  );
  // One series of the three is enough for the chapter.
  await tokenMetrics({ tokensPerShippedIssue: null, tokensByModel: null });
  expect(
    screen.getByText("Tokens per merged issue: no measurements yet."),
  ).toBeDefined();
});
