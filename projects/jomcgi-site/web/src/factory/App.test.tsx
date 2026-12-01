import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import { FactoryPage as App } from "../factory-page";
import { render as prerender } from "../prerender";
import { Root } from "../root";
import { Pages, withheldMessage } from "./Pages";
import {
  fixtureFiles,
  fixtureManifest,
  fixtureSnapshot,
  mockFiles,
  replaceObject,
} from "./test-fixtures";

beforeEach(() => window.history.replaceState(null, "", "/factory"));

it.each([
  // The story's title is its count, and its tab reads "Factory".
  ["/factory", "1 of 5 issues shipped.", null],
  ["/factory/goals/reading-list", "Return to the reading list", ""],
  ["/factory/issues/DEMO-104", "Open a saved reading list", ""],
  // A transcript has its issue's title. Its tab name tells the two apart.
  [
    "/factory/sessions/demo-build",
    "Remember the saved reading list",
    "Transcript: ",
  ],
])(
  "hydrates the site's pre-rendered Factory shell from fixtures at %s",
  async (path, title, prefix) => {
    window.history.replaceState(null, "", path);
    mockFiles();
    const container = document.createElement("div");
    container.innerHTML = prerender("factory/index.html");
    document.body.appendChild(container);
    const onRecoverableError = vi.fn();
    render(
      <Root>
        <App />
      </Root>,
      { container, hydrate: true, onRecoverableError },
    );
    expect(
      await screen.findByRole("heading", { level: 1, name: title }),
    ).toBeDefined();
    expect(
      screen.getByText(
        /Every goal, issue, session and measurement here is made up/,
      ),
    ).toBeDefined();
    // The snapshot resolves outside act(), so the title effect can run just
    // after the heading commits.
    await waitFor(() =>
      expect(document.title).toBe(
        prefix === null
          ? "Factory · jomcgi.dev"
          : `${prefix}${title} · Factory · jomcgi.dev`,
      ),
    );
    expect(onRecoverableError).not.toHaveBeenCalled();
  },
);

it("shows all the story charts with tables and fills the unknown stat", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages snapshot={snapshot} path="/factory" />);
  expect(
    screen.getByText(/A future measurement reads – until it is available/),
  ).toBeDefined();
  expect(screen.getAllByRole("img")).toHaveLength(4);
  // Each chart has its table with no control to open: the columns carry
  // the values for sighted readers.
  expect(document.querySelectorAll("table caption")).toHaveLength(4);
  expect(screen.queryByText(/View values/)).toBeNull();
  expect(
    screen.getByRole("heading", { name: "Work in progress" }),
  ).toBeDefined();
  expect(
    screen.getByRole("heading", { name: "Recently merged" }),
  ).toBeDefined();
});

it("shows a goal's issues by state and an empty goal without a misleading chart", async () => {
  const snapshot = await fixtureSnapshot();
  const { rerender } = render(
    <Pages snapshot={snapshot} path="/factory/goals/reading-list" />,
  );
  for (const state of [
    "Working",
    "In review",
    "In merge queue",
    "Shipped",
    "Stopped",
  ])
    expect(screen.getByRole("heading", { name: state })).toBeDefined();
  expect(
    screen.getByRole("figure", { name: "Scope and delivery" }),
  ).toBeDefined();
  rerender(<Pages snapshot={snapshot} path="/factory/goals/quiet-shelf" />);
  expect(screen.getByText("No issues yet.")).toBeDefined();
  expect(screen.getByText("No measurements yet.")).toBeDefined();
  expect(screen.queryByRole("img")).toBeNull();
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
  // A session is folded in the history. Opened, it shows its turns and a
  // link to its own page.
  fireEvent.click(screen.getByRole("button", { name: /Session demo-build/ }));
  expect(
    screen
      .getByRole("link", { name: "Open Session demo-build on its own page" })
      .getAttribute("href"),
  ).toBe("/factory/sessions/demo-build");
});

it("renders withheld turns, folded tool calls and inline diffs as text", async () => {
  const snapshot = await fixtureSnapshot();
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

it("shows a malformed issue inline and keeps sibling issues visible", async () => {
  const files = fixtureFiles();
  await replaceObject(files, fixtureManifest().issues["DEMO-101"]!, {
    kind: "issue",
  });
  mockFiles(files);
  window.history.replaceState(null, "", "/factory/goals/reading-list");
  render(<App />);
  expect(
    await screen.findByText("Issue DEMO-101 not available."),
  ).toBeDefined();
  expect(
    screen.getByRole("link", { name: "DEMO-104: Open a saved reading list" }),
  ).toBeDefined();
});

it("keeps goal content available when the story object is missing", async () => {
  const snapshot = await fixtureSnapshot();
  render(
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
  expect(
    screen.getByRole("link", { name: "DEMO-104: Open a saved reading list" }),
  ).toBeDefined();
});

it("shows an initial manifest failure with a route back to the overview", async () => {
  mockFiles(new Map());
  window.history.replaceState(null, "", "/factory/goals/reading-list");
  render(<App />);
  expect(
    await screen.findByRole("heading", { name: "Factory story" }),
  ).toBeDefined();
  expect(
    await screen.findByRole("link", { name: "Factory overview" }),
  ).toBeDefined();
  expect(screen.getByText(/Trying again every minute/).textContent).toContain(
    "Trying again every minute",
  );
});

it("renders a deep link without reading unrelated transcripts and reuses it on Back", async () => {
  const files = fixtureFiles();
  const manifest = fixtureManifest();
  const pendingPath = "objects/" + "a".repeat(64) + ".json";
  files.set(
    "/data/factory/manifest.json",
    JSON.stringify({
      ...manifest,
      sessions: { ...manifest.sessions, pending: pendingPath },
    }),
  );
  const fetch = mockFiles(files);
  const respond = fetch.getMockImplementation()!;
  fetch.mockImplementation((url) =>
    url.endsWith(pendingPath) ? new Promise<Response>(() => {}) : respond(url),
  );
  const build = "/factory/sessions/demo-build";
  window.history.replaceState(null, "", build);
  render(<App />);
  const title = { level: 1, name: "Remember the saved reading list" };
  await screen.findByRole("heading", title);
  const reads = (path: string) =>
    fetch.mock.calls.filter(([url]) => url === "/data/factory/" + path).length;
  expect(reads(manifest.sessions["demo-correction"]!)).toBe(0);
  expect(reads(pendingPath)).toBe(0);
  const move = (path: string) =>
    act(() => {
      window.history.replaceState(null, "", path);
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
  move("/factory/sessions/demo-correction");
  await waitFor(() =>
    expect(reads(manifest.sessions["demo-correction"]!)).toBe(1),
  );
  move(build);
  await screen.findByRole("heading", title);
  expect(reads(manifest.sessions["demo-build"]!)).toBe(1);
  expect(reads(pendingPath)).toBe(0);
});

it("preserves the destination scroll position while its transcript loads", async () => {
  const files = fixtureFiles();
  const fetch = mockFiles(files);
  const respond = fetch.getMockImplementation()!;
  const path = fixtureManifest().sessions["demo-build"]!;
  let release!: () => void;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  fetch.mockImplementation(async (url) => {
    if (url.endsWith(path)) await pending;
    return respond(url);
  });
  render(<App />);
  await screen.findByRole("heading", { name: "1 of 5 issues shipped." });
  act(() => {
    window.history.replaceState(
      { factory: { y: 712 } },
      "",
      "/factory/sessions/demo-build",
    );
    window.dispatchEvent(new PopStateEvent("popstate"));
    window.dispatchEvent(new Event("scroll"));
  });
  await new Promise((resolve) => window.setTimeout(resolve, 180));
  expect(window.history.state.factory.y).toBe(712);
  release();
  await screen.findByRole("heading", {
    name: "Remember the saved reading list",
  });
});

it("captures the destination goal with the last validated manifest", async () => {
  const files = fixtureFiles();
  const fetch = mockFiles(files);
  const interval = vi.spyOn(window, "setInterval");
  render(<App />);
  const goal = await screen.findByRole("link", {
    name: "Return to the reading list",
  });
  files.delete("/data/factory/manifest.json");
  let captured: string | undefined;
  const transition = vi.fn((update: () => void) => {
    update();
    captured = document.querySelector("h1")?.textContent ?? undefined;
    return { finished: Promise.resolve() };
  });
  Object.defineProperty(document, "startViewTransition", {
    configurable: true,
    value: transition,
  });
  try {
    fireEvent.click(goal);
    await waitFor(() => expect(captured).toBe("Return to the reading list"));
    expect(
      fetch.mock.calls.filter(([url]) => url.endsWith("/manifest.json")),
    ).toHaveLength(1);
    expect(interval.mock.calls.filter(([, ms]) => ms === 60_000)).toHaveLength(
      1,
    );
  } finally {
    interval.mockRestore();
    Reflect.deleteProperty(document, "startViewTransition");
  }
});

it("navigates across pages, focuses the new content, and handles browser history", async () => {
  mockFiles();
  render(<App />);
  fireEvent.click(
    await screen.findByRole("link", { name: "Return to the reading list" }),
  );
  expect(window.location.pathname).toBe("/factory/goals/reading-list");
  await screen.findByRole("heading", {
    level: 1,
    name: "Return to the reading list",
  });
  fireEvent.click(
    await screen.findByRole("link", {
      name: "DEMO-104: Open a saved reading list",
    }),
  );
  fireEvent.click(
    await screen.findByRole("button", { name: /Session demo-build/ }),
  );
  fireEvent.click(
    await screen.findByRole("link", {
      name: "Open Session demo-build on its own page",
    }),
  );
  fireEvent.click(await screen.findByRole("link", { name: "Turn 7" }));
  expect(window.location.pathname + window.location.hash).toBe(
    "/factory/sessions/demo-build#turn-7",
  );
  expect(document.activeElement?.id).toBe("turn-7");
  // The turn the address names keeps its mark for pointer and keyboard.
  expect(
    [...document.querySelectorAll("#transcript [data-current]")].map(
      ({ id }) => id,
    ),
  ).toEqual(["turn-7"]);
  fireEvent.click(
    await screen.findByRole("link", { name: "Back to DEMO-104" }),
  );
  await waitFor(() =>
    expect(document.activeElement?.id).toBe("factory-content"),
  );
  act(() => {
    window.history.replaceState(null, "", "/factory/goals/reading-list");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  expect(
    await screen.findByRole("heading", {
      level: 1,
      name: "Return to the reading list",
    }),
  ).toBeDefined();
});

it("retries an interrupted manifest poll on the destination page", async () => {
  const interval = vi.spyOn(window, "setInterval");
  const fetch = mockFiles();
  render(<App />);
  const goal = await screen.findByRole("link", {
    name: "Return to the reading list",
  });
  const respond = fetch.getMockImplementation()!;
  let release!: () => void;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  fetch.mockImplementationOnce(async (url) => {
    await pending;
    return respond(url);
  });
  try {
    const tick = interval.mock.calls.find(
      ([, delay]) => delay === 60_000,
    )![0] as () => void;
    act(tick);
    fireEvent.click(goal);
    await screen.findByRole("heading", { name: "Return to the reading list" });
    await waitFor(() =>
      expect(
        fetch.mock.calls.filter(([url]) => url.endsWith("/manifest.json")),
      ).toHaveLength(3),
    );
  } finally {
    release();
    interval.mockRestore();
  }
});

it("polls every minute, keeps the last snapshot on failure, recovers and cleans up", async () => {
  const interval = vi.spyOn(window, "setInterval");
  const clear = vi.spyOn(window, "clearInterval");
  const files = fixtureFiles();
  mockFiles(files);
  const { unmount } = render(<App />);
  await screen.findByRole("heading", {
    level: 1,
    name: "1 of 5 issues shipped.",
  });
  const call = interval.mock.calls.find((args) => args[1] === 60_000)!;
  expect(call).toBeDefined();
  const tick = call[0] as () => void;
  files.delete("/data/factory/manifest.json");
  act(tick);
  expect(await screen.findByText(/Showing the snapshot from/)).toBeDefined();
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "1 of 5 issues shipped.",
    }),
  ).toBeDefined();
  files.set(
    "/data/factory/manifest.json",
    fixtureFiles().get("/data/factory/manifest.json")!,
  );
  const original = JSON.parse(
    files.get(`/data/factory/${fixtureManifest().story}`)!,
  );
  await replaceObject(files, fixtureManifest().story, {
    ...original,
    narrative: ["The next reading list chapter"],
  });
  act(tick);
  expect(
    await screen.findByText("The next reading list chapter"),
  ).toBeDefined();
  await waitFor(() =>
    expect(screen.queryByText(/Showing the snapshot from/)).toBeNull(),
  );
  unmount();
  expect(clear).toHaveBeenCalled();
});

it("shows unavailable records for missing and malformed routes", async () => {
  const snapshot = await fixtureSnapshot();
  const { rerender } = render(
    <Pages snapshot={snapshot} path="/factory/issues/DEMO-999" />,
  );
  expect(
    screen.getByRole("heading", { name: "Record not available" }),
  ).toBeDefined();
  rerender(<Pages snapshot={snapshot} path="/factory/sessions/%ZZ" />);
  expect(
    screen.getByRole("heading", { name: "Record not available" }),
  ).toBeDefined();
});

it("names a square in a card beside it and links each state count", async () => {
  const snapshot = await fixtureSnapshot();
  const { container, rerender } = render(
    <Pages snapshot={snapshot} path="/factory/goals/reading-list" />,
  );
  expect(container.querySelector(".floor-readout")?.textContent).toBe(
    "One square for each issue, oldest first, newest on the right.",
  );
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
  const count = () =>
    container
      .querySelector(".floor-key [data-state='Shipped'] a")
      ?.getAttribute("href");
  expect(count()).toBe("#state-shipped");
  // The story's counts lead to its one goal, so the keyboard reaches every
  // state from the first page. With several goals they are plain counts.
  const story = snapshot.story!;
  rerender(<Pages snapshot={snapshot} path="/factory" />);
  expect(count()).toBeUndefined();
  rerender(
    <Pages
      snapshot={{ ...snapshot, story: { ...story, goals: [story.goals[0]!] } }}
      path="/factory"
    />,
  );
  expect(count()).toBe(
    `/factory/goals/${story.goals[0]!.goalId}#state-shipped`,
  );
});

it("counts a goal's progress from its issues' states, as the floor does", async () => {
  const snapshot = await fixtureSnapshot();
  const story = snapshot.story!;
  const goal = story.goals.find(({ goalId }) => goalId === "reading-list")!;
  const keys = snapshot.goals["reading-list"]!.issueKeys;
  const shipped = keys.filter(
    (key) => snapshot.issues[key]?.state === "Shipped",
  ).length;
  // The summary counts merges. An issue can stop after a merge.
  render(
    <Pages
      snapshot={{
        ...snapshot,
        story: { ...story, goals: [{ ...goal, shipped: shipped + 3 }] },
      }}
      path="/factory"
    />,
  );
  expect(
    screen.getByRole("progressbar", {
      name: `${goal.title}: ${shipped} shipped of ${keys.length} issues`,
    }),
  ).toBeDefined();
});

it("opens a long list in place and keeps it open for the history entry", async () => {
  const snapshot = await fixtureSnapshot();
  const story = snapshot.story!;
  const page = (
    <Pages
      snapshot={{
        ...snapshot,
        story: {
          ...story,
          recentlyShipped: Array.from({ length: 15 }, (_, index) => ({
            ...story.recentlyShipped[0]!,
            issueKey: `DEMO-${200 + index}`,
          })),
        },
      }}
      path="/factory"
    />
  );
  const rows = () => document.querySelectorAll("#recently-merged > li");
  const first = render(page);
  expect(rows()).toHaveLength(12);
  expect(screen.getByText("12 of 15 shown")).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Show all 15" }));
  expect(rows()).toHaveLength(15);
  expect(window.history.state).toEqual({
    factory: { open: ["recently-merged"] },
  });
  // Back returns to the same entry: the page draws the list open again.
  first.unmount();
  render(page);
  expect(rows()).toHaveLength(15);
  const close = screen.getByRole("button", { name: "Show fewer" });
  expect(close.getAttribute("aria-expanded")).toBe("true");
  fireEvent.click(close);
  expect(rows()).toHaveLength(12);
  expect(window.history.state).toEqual({ factory: { open: [] } });
});

it("leaves a first visit alone, starts a new page at its top and returns Back to the place the reader left", async () => {
  mockFiles();
  const scrollTo = vi.spyOn(window, "scrollTo").mockImplementation(() => {});
  render(<App />);
  const goal = await screen.findByRole("link", {
    name: "Return to the reading list",
  });
  expect(document.activeElement?.id).not.toBe("factory-content");
  expect(scrollTo).not.toHaveBeenCalled();
  vi.spyOn(window, "scrollY", "get").mockReturnValue(640);
  const replace = vi.spyOn(window.history, "replaceState");
  fireEvent.click(goal);
  // The entry the reader leaves keeps the place.
  expect(replace).toHaveBeenCalledWith({ factory: { y: 640 } }, "");
  expect(window.history.state).toBeNull();
  await waitFor(() => expect(scrollTo).toHaveBeenLastCalledWith(0, 0));
  expect(document.activeElement?.id).toBe("factory-content");
  act(() => {
    window.history.replaceState({ factory: { y: 640 } }, "", "/factory");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  await waitFor(() => expect(scrollTo).toHaveBeenLastCalledWith(0, 640));
  vi.restoreAllMocks();
});

it("shows a turn's first line in the timeline and the facts of an issue", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const session = snapshot.sessions["demo-build"]!;
  const turn = session.turns.find((entry) => !entry.withheld)!;
  render(
    <Pages
      snapshot={{
        ...snapshot,
        issues: {
          ...snapshot.issues,
          "DEMO-104": {
            ...issue,
            description: "Blocks DEMO-101 and DEMO-104.\n- [x] done",
            timeline: [
              {
                kind: "opened",
                at: "2030-05-01T00:00:00Z",
                text: "Issue opened",
              },
              {
                kind: "session",
                at: "2030-05-01T06:00:00Z",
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
          },
        },
      }}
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
  // Another issue's key is a link. The page's own key is not.
  expect(
    [...document.querySelectorAll(".record-text a")].map((a) =>
      a.getAttribute("href"),
    ),
  ).toEqual(["/factory/issues/DEMO-101"]);
  expect(
    screen.getByRole("navigation", { name: "Issues in this project" }),
  ).toBeDefined();
});

it("lists the pages above in the breadcrumb, then this page as current", async () => {
  const snapshot = await fixtureSnapshot();
  render(<Pages snapshot={snapshot} path="/factory/sessions/demo-build" />);
  const trail = screen.getByRole("navigation", { name: "Breadcrumb" });
  expect(
    within(trail)
      .getAllByRole("link")
      .map((link) => link.getAttribute("href")),
  ).toEqual([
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
  ).toEqual(["Session demo-build"]);
});

it("splits a session around a review and states only recorded PR facts", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const session = snapshot.sessions["demo-build"]!;
  const [first, second] = session.turns.filter((entry) => !entry.withheld);
  const at = (hour: number) => `2030-05-01T0${hour}:00:00Z`;
  render(
    <Pages
      snapshot={{
        ...snapshot,
        sessions: {
          ...snapshot.sessions,
          "demo-build": { ...session, turns: [first!, second!] },
        },
        issues: {
          ...snapshot.issues,
          "DEMO-104": {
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
          },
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
  const folds = screen.getAllByRole("button", { name: /Session demo-build/ });
  expect(folds).toHaveLength(2);
  fireEvent.click(folds[1]!);
  const opened = document.querySelectorAll(".fold-body");
  expect(opened).toHaveLength(1);
  expect(opened[0]!.querySelectorAll(".turn")).toHaveLength(1);
  expect(opened[0]!.textContent).toContain(`Turn ${second!.number}`);
});

it("folds a review's findings and shows them as plain text", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  const at = "2030-05-01T03:00:00Z";
  render(
    <Pages
      snapshot={{
        ...snapshot,
        issues: {
          ...snapshot.issues,
          "DEMO-104": {
            ...issue,
            timeline: [
              {
                kind: "review",
                at,
                text: "Changes requested",
                prNumber: 7,
                round: 3,
                outcome: "Changes requested",
                findings:
                  "1 blocking finding\n\n### Blocking\n\n- **medium** Guard <b>it</b>.\n  Raised before.",
              },
              {
                kind: "review",
                at: "2030-05-01T04:00:00Z",
                text: "Review approved",
                prNumber: 7,
                round: 3,
                outcome: "Approved",
              },
            ],
          },
        },
      }}
      path="/factory/issues/DEMO-104"
    />,
  );
  const timeline = document.querySelector<HTMLElement>(".timeline")!;
  // Folded, the row names the round and says how the findings start. The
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
  // One paragraph for each block between blank lines; nothing parses as
  // Markdown or HTML.
  expect(
    [...body.querySelectorAll("p:not(.fold-link)")].map((p) => p.textContent),
  ).toEqual([
    "1 blocking finding",
    "### Blocking",
    "- **medium** Guard <b>it</b>.\n  Raised before.",
  ]);
  expect(body.querySelector("b, strong, h3, h4, ul, li")).toBeNull();
  expect(
    within(body)
      .getByRole("link", { name: /Open PR #7 on GitHub/ })
      .getAttribute("href"),
  ).toBe("https://github.com/jomcgi-org/homelab/pull/7");
});

it("lists a PR from the snapshot before it has events, with its title as text", async () => {
  const snapshot = await fixtureSnapshot();
  const issue = snapshot.issues["DEMO-104"]!;
  render(
    <Pages
      snapshot={{
        ...snapshot,
        issues: {
          ...snapshot.issues,
          "DEMO-104": {
            ...issue,
            timeline: [],
            pullRequests: [{ number: 12, title: "Fix <b>it</b>" }],
          },
        },
      }}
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
      snapshot={{
        ...snapshot,
        issues: { ...snapshot.issues, "DEMO-104": { ...issue, timeline } },
      }}
      path="/factory/issues/DEMO-104"
    />
  );
  const { rerender } = render(page([sessionEvent]));
  fireEvent.click(screen.getByRole("button", { name: /Session demo-build/ }));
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
