import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { beforeAll, beforeEach, expect, it, onTestFinished, vi } from "vitest";
import { variantFiles } from "../../factory-variants.mjs";
import { FactoryPage as App } from "../factory-page";
import { PAGES } from "../pages";
import { render as prerender } from "../prerender";
import { Root } from "../root";
import {
  fixtureFiles,
  fixtureManifest,
  indexedFiles,
  mockFiles,
  replaceObject,
} from "./test-fixtures";

// A goal page imports its chart on demand. The import can hold the thread for
// longer than a query waits, so it ends before the first test.
beforeAll(async () => {
  await import("./BurnUpPlot");
});

beforeEach(() => window.history.replaceState(null, "", "/factory"));

const sessionTitle = {
  level: 1,
  name: "Session 1: Remember the saved reading list",
};
/** The row of a project on the overview. */
const project = { name: /Return to the reading list/ };
const move = (path: string, state: unknown = null) =>
  act(() => {
    window.history.replaceState(state, "", path);
    window.dispatchEvent(new PopStateEvent("popstate"));
  });

it.each([
  // The story's title is its count, and its tab reads "Factory".
  ["/factory", "1 of 5 issues shipped", null, "index.html"],
  // So is the title of a project, and its tab has the name.
  [
    "/factory/goals/reading-list",
    "1 of 5 issues shipped",
    "Return to the reading list",
    "goals/project.html",
  ],
  [
    "/factory/issues/DEMO-104",
    "Open a saved reading list",
    "",
    "issues/issue.html",
  ],
  // A transcript names its place in its issue. Its tab names both.
  [
    "/factory/sessions/demo-build",
    "Session 1: Remember the saved reading list",
    "Session 1 · DEMO-104",
    "sessions/session.html",
  ],
  ["/factory/work", "Work in progress 3", "Work", "work.html"],
  ["/factory/metrics", "1 issue merged since 6 May", "Metrics", "metrics.html"],
  ["/factory/experiments", "Experiments", "Experiments", "experiments.html"],
  [
    "/factory/experiments/HOME-900001-abc1",
    "discord/render",
    "discord/render · PR #900001",
    "experiments/run.html",
  ],
  // A section root uses the overview shell.
  ["/factory/goals", "No published page", "", "index.html"],
])(
  "hydrates the site's pre-rendered Factory shell from fixtures at %s",
  async (path, title, prefix, entry) => {
    window.history.replaceState(null, "", path);
    mockFiles();
    const Page = PAGES[`factory/${entry}`]!;
    const container = document.createElement("div");
    container.innerHTML = prerender(`factory/${entry}`);
    document.body.appendChild(container);
    const onRecoverableError = vi.fn();
    render(
      <Root>
        <Page />
      </Root>,
      { container, hydrate: true, onRecoverableError },
    );
    expect(
      await screen.findByRole("heading", { level: 1, name: title }),
    ).toBeDefined();
    // The list of the experiments has its title before its data, so wait for
    // the note of the snapshot.
    expect(
      await screen.findByText(
        /Every goal, issue, session and measurement here is made up/,
      ),
    ).toBeDefined();
    // The snapshot resolves outside act(), so the title effect can run just
    // after the heading commits.
    await waitFor(() =>
      expect(document.title).toBe(
        prefix === null
          ? "Factory · jomcgi.dev"
          : `${prefix || title} · Factory · jomcgi.dev`,
      ),
    );
    expect(onRecoverableError).not.toHaveBeenCalled();
    // The factory's bar is on every page, with the page's view marked and
    // the time of the data beside it.
    const bar = screen.getByRole("navigation", { name: "Factory" });
    expect(
      [...bar.querySelectorAll("a")].map((tab) => tab.getAttribute("href")),
    ).toEqual([
      "/factory",
      "/factory/work",
      "/factory/experiments",
      "/factory/metrics",
    ]);
    expect(
      bar.querySelector("[aria-current]")?.getAttribute("data-tab-value"),
    ).toBe(
      path === "/factory/metrics"
        ? "metrics"
        : path.includes("experiments")
          ? "experiments"
          : /goals|^\/factory$/.test(path)
            ? "overview"
            : "work",
    );
    // The experiments have a ledger with a time of its own.
    expect(container.querySelector(".factory-bar-time")?.textContent).toBe(
      path.includes("experiments")
        ? "Runs to 6 Dec 2026, 10:00 UTC"
        : "Data to 21 May 2030",
    );
  },
);

it("shows the shell while the first snapshot loads, with the factory's views as links", async () => {
  const fetch = mockFiles();
  fetch.mockImplementation(() => new Promise<Response>(() => {}));
  window.history.replaceState(null, "", "/factory/issues/DEMO-104");
  const { container } = render(<App />);
  expect(
    screen.getByRole("heading", { level: 1, name: "DEMO-104" }),
  ).toBeDefined();
  expect(container.querySelectorAll(".pending div")).toHaveLength(3);
  // The bar marks the view the address belongs to before the data comes.
  const bar = await screen.findByRole("navigation", { name: "Factory" });
  await waitFor(() =>
    expect(
      bar.querySelector("[aria-current]")?.getAttribute("data-tab-value"),
    ).toBe("work"),
  );
  expect(container.querySelector(".factory-bar-time")).toBeNull();
  expect(container.querySelector(".unavailable")).toBeNull();
});

// The title, the words of the frame, and the tab after a load that failed.
const waiting: [path: string, title: string, words: string, tab?: string][] = [
  ["/factory/work", "Work in progress", "", "Work"],
  [
    "/factory/metrics",
    "Metrics",
    "FactoryMetrics|Data toLoading|PeriodLoading",
  ],
  ["/factory/goals/home", "Homelab", "HomelabProject|DataLoading"],
  // Any text can stand in an address, so a page writes only what it knows.
  ...["quiet-shelf", "constructor", "__proto__", "Send%20money%20now"].map(
    (id): [string, string, string] => [
      `/factory/goals/${id}`,
      "Project",
      "FactoryProject|DataLoading",
    ],
  ),
  ["/factory/issues/DEMO-104", "DEMO-104", ""],
  [`/factory/issues/DEMO-${"1".repeat(19)}`, `DEMO-${"1".repeat(19)}`, ""],
  ...[
    `DEMO-${"1".repeat(20)}`,
    "%3Cb%3E",
    "Send%20money%20now",
    "DEMO-104%0ASend",
    "constructor",
    "%E0%A4%A",
  ].map((key): [string, string, string] => [
    `/factory/issues/${key}`,
    "Issue",
    "",
  ]),
  ["/factory/sessions/demo-build", "Session", ""],
  ["/factory/experiments", "Experiments", ""],
  ["/factory/experiments/HOME-900001-abc1", "HOME-900001-abc1", ""],
  // A run writes only the form of a run id.
  ...["Send%20money%20now", "constructor", "%E0%A4%A"].map(
    (id): [string, string, string] => [
      `/factory/experiments/${id}`,
      "Experiment run",
      "",
    ],
  ),
];
/** The titles, the words of the frame and the way back of the page. */
const frame = () => {
  const content = document.querySelector("#factory-content")!;
  const texts = (selector: string) =>
    [...content.querySelectorAll(selector)].map((part) => part.textContent);
  return {
    titles: texts("h1"),
    words: texts("header > p:first-child, header dl > div").join("|"),
    trail: texts(".trail li"),
  };
};
const frameOf = (path: string, title: string, words: string) => ({
  titles: [title],
  words,
  // The way back names the pages that the address knows.
  trail: /goals|issues/.test(path)
    ? ["/Factory", `/${title}`]
    : path.includes("sessions")
      ? ["/Factory"]
      : path.includes("experiments/")
        ? [
            "/Factory",
            "/Experiments",
            ...(title === "Experiment run" ? [] : [`/${title}`]),
          ]
        : [],
});
it.each(waiting)(
  "waits at %s in the frame of its own page",
  (path, title, words) => {
    mockFiles().mockImplementation(() => new Promise<Response>(() => {}));
    window.history.replaceState(null, "", path);
    const { container } = render(<App />);
    expect(frame()).toEqual(frameOf(path, title, words));
    expect(document.title).toBe("Factory · jomcgi.dev");
    expect(
      [...container.querySelectorAll(".pending")].map(
        (part) => part.textContent,
      ),
    ).toEqual([""]);
    // The words of the overview are on no other page.
    expect(container.textContent).not.toContain("software factory");
  },
);

it.each(waiting)(
  "keeps that frame at %s after a load that failed",
  async (path, title, words, tab = title) => {
    mockFiles(new Map());
    window.history.replaceState(null, "", path);
    render(<App />);
    await screen.findByText(/Trying again/);
    expect(frame()).toEqual(frameOf(path, title, words));
    expect(document.title).toBe(`${tab} · Factory · jomcgi.dev`);
  },
);

it("says after five seconds that the first snapshot still loads", () => {
  mockFiles().mockImplementation(() => new Promise<Response>(() => {}));
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  onTestFinished(() => void vi.useRealTimers());
  render(<App />);
  // A screen reader speaks the change of a region that was there before.
  const region = document.querySelector(".pending [role='status']")!;
  act(() => void vi.advanceTimersByTime(4_999));
  expect(region.textContent).toBe("");
  act(() => void vi.advanceTimersByTime(1));
  expect(region.textContent).toBe("Still loading the latest snapshot.");
});

it("shows a malformed issue as one notice, keeps its siblings and reads it again on request", async () => {
  const files = fixtureFiles();
  const manifest = fixtureManifest();
  const path = `/data/factory/${manifest.issues["DEMO-105"]!}`;
  const saved = files.get(path)!;
  files.set(path, "broken JSON");
  const fetch = mockFiles(files);
  window.history.replaceState(null, "", "/factory/work");
  const { container } = render(<App />);
  expect(
    await screen.findByRole("link", { name: "DEMO-105: details did not load" }),
  ).toBeDefined();
  expect(
    screen.getByRole("link", { name: /DEMO-104 ?Open a saved reading list/ }),
  ).toBeDefined();
  expect(container.querySelectorAll(".load-notice")).toHaveLength(1);
  expect(container.querySelector(".load-notice p")?.textContent).toBe(
    "The details of one issue did not load. Its row shows its key only.",
  );
  // Its own page says the same, and not that the issue does not exist.
  fireEvent.click(
    screen.getByRole("link", { name: "DEMO-105: details did not load" }),
  );
  expect(
    await screen.findByRole("heading", { level: 1, name: "DEMO-105" }),
  ).toBeDefined();
  expect(container.querySelector(".load-notice p")?.textContent).toMatch(
    /^The details of DEMO-105 did not load\./,
  );
  // The host answers again: one press reads the record.
  files.set(path, saved);
  const reads = fetch.mock.calls.filter(([url]) => url === path).length;
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(
    await screen.findByRole("heading", {
      level: 1,
      name: "Pause automatic topic labels",
    }),
  ).toBeDefined();
  expect(fetch.mock.calls.filter(([url]) => url === path).length).toBe(
    reads + 1,
  );
  expect(container.querySelector(".load-notice")).toBeNull();
});

it("shows an initial manifest failure and keeps the factory's views reachable", async () => {
  mockFiles(new Map());
  window.history.replaceState(null, "", "/factory/goals/reading-list");
  const { container } = render(<App />);
  expect((await screen.findByText(/Trying again/)).textContent).toBe(
    "Latest snapshot not available. Trying again.",
  );
  expect(
    screen.getByRole("heading", { level: 1, name: "Project" }),
  ).toBeDefined();
  expect(
    screen.getByRole("link", { name: "Overview" }).getAttribute("href"),
  ).toBe("/factory");
  // Nothing holds a place for data that is not coming.
  expect(container.querySelector(".pending")).toBeNull();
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
  await screen.findByRole("heading", sessionTitle);
  const reads = (path: string) =>
    fetch.mock.calls.filter(([url]) => url === "/data/factory/" + path).length;
  expect(reads(manifest.sessions["demo-correction"]!)).toBe(0);
  expect(reads(pendingPath)).toBe(0);
  move("/factory/sessions/demo-correction");
  await waitFor(() =>
    expect(reads(manifest.sessions["demo-correction"]!)).toBe(1),
  );
  move(build);
  await screen.findByRole("heading", sessionTitle);
  expect(reads(manifest.sessions["demo-build"]!)).toBe(1);
  expect(reads(pendingPath)).toBe(0);
});

it("reads one shipped issue for the overview and none for the work browser when the story has an index", async () => {
  const fetch = mockFiles(await indexedFiles());
  const manifest = fixtureManifest();
  const issuePaths = new Set(
    Object.values(manifest.issues).map((path) => `/data/factory/${path}`),
  );
  const issueReads = () =>
    fetch.mock.calls.map(([url]) => url).filter((url) => issuePaths.has(url));
  render(<App />);
  await screen.findByRole("heading", {
    level: 1,
    name: "1 of 5 issues shipped",
  });
  // The way of one issue needs its history.
  const shipped = `/data/factory/${manifest.issues["DEMO-104"]!}`;
  expect(issueReads()).toEqual([shipped]);
  fireEvent.click(screen.getByRole("link", { name: "Explore the work" }));
  await screen.findByRole("heading", { level: 1, name: /^Work in progress/ });
  expect(document.querySelectorAll(".work-row")).toHaveLength(5);
  expect(issueReads()).toEqual([shipped]);
  // An issue's page reads that issue only.
  move("/factory/issues/DEMO-104");
  await screen.findByRole("heading", {
    level: 1,
    name: "Open a saved reading list",
  });
  expect(issueReads()).toEqual([shipped]);
  // Its neighbours come from the index.
  expect(
    [...document.querySelectorAll(".context-moves a")].map((link) =>
      link.getAttribute("aria-label"),
    ),
  ).toEqual([
    expect.stringMatching(/^Previous issue, DEMO-103: /),
    expect.stringMatching(/^Next issue, DEMO-105: /),
  ]);
});

it.each([
  ["/factory", "1 of 5 issues shipped"],
  ["/factory/work", "Work in progress 3"],
])(
  "shows the same page at %s when the index names the origin of each issue",
  async (path, name) => {
    const text = async (files: Map<string, string>) => {
      window.history.replaceState(null, "", path);
      const fetch = mockFiles(files);
      const { container, unmount } = render(<App />);
      await screen.findByRole("heading", { level: 1, name });
      const shown = container.textContent;
      const reads = fetch.mock.calls.length;
      unmount();
      return { shown, reads };
    };
    const plain = await text(await indexedFiles());
    expect(plain.shown).toContain("Open a saved reading list");
    const named = await text(
      await indexedFiles((entries) =>
        entries.map((entry, i) => ({
          ...(entry as object),
          origin: i % 2 ? "session" : "factory",
        })),
      ),
    );
    // A story that the reader rejects has no index, and costs more reads.
    expect(named).toEqual(plain);
  },
);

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
  await screen.findByRole("heading", { name: "1 of 5 issues shipped" });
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
  await screen.findByRole("heading", sessionTitle);
});

it("replaces the page at once, with the last validated manifest", async () => {
  const files = fixtureFiles();
  const fetch = mockFiles(files);
  const interval = vi.spyOn(window, "setInterval");
  render(<App />);
  const goal = await screen.findByRole("link", project);
  files.delete("/data/factory/manifest.json");
  // A view transition would stretch a short page into a tall one.
  const transition = vi.fn();
  Object.defineProperty(document, "startViewTransition", {
    configurable: true,
    value: transition,
  });
  try {
    fireEvent.click(goal);
    await waitFor(() =>
      expect(document.querySelector(".trail")?.textContent).toContain(
        "Return to the reading list",
      ),
    );
    expect(transition).not.toHaveBeenCalled();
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

it("navigates from the overview to a turn and back, with focus on the new content", async () => {
  mockFiles();
  render(<App />);
  fireEvent.click(await screen.findByRole("link", project));
  expect(window.location.pathname).toBe("/factory/goals/reading-list");
  await screen.findByRole("link", { name: "Browse 5 issues" });
  fireEvent.click(screen.getByRole("link", { name: "Browse 5 issues" }));
  expect(window.location.pathname + window.location.search).toBe(
    "/factory/work?project=reading-list",
  );
  await screen.findByRole("heading", { level: 1, name: /^Work in progress/ });
  move("/factory/issues/DEMO-104", {
    factory: { from: "/factory/work?project=reading-list" },
  });
  fireEvent.click(
    await screen.findByRole("link", {
      name: "Open the transcript of Session 1",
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
  // The way back to the issue lands on the session's row, with its turns
  // open, and keeps the list the reader came from.
  fireEvent.click(
    within(
      screen.getByRole("navigation", { name: "Sessions of DEMO-104" }),
    ).getByRole("link", { name: "DEMO-104" }),
  );
  await screen.findByRole("heading", {
    level: 1,
    name: "Open a saved reading list",
  });
  expect(window.history.state).toEqual({
    factory: {
      from: "/factory/work?project=reading-list",
      select: "session-demo-build",
    },
  });
  const row = document.querySelector<HTMLElement>(
    ".issue-timeline > li[data-current]",
  )!;
  expect(row.getAttribute("data-select")).toBe("session-demo-build");
  expect(row.querySelectorAll(".fold-body .turn").length).toBe(28);
  await waitFor(() => expect(document.activeElement).toBe(row));
  move("/factory/goals/reading-list");
  expect(
    await screen.findByRole("link", { name: "Browse 5 issues" }),
  ).toBeDefined();
  await waitFor(() =>
    expect(document.activeElement?.id).toBe("factory-content"),
  );
});

it("keeps the list of an issue's page, through its neighbours and back to its row", async () => {
  mockFiles();
  const scrollTo = vi.spyOn(window, "scrollTo").mockImplementation(() => {});
  const list = "/factory/work?q=reading&sort=oldest";
  // A reload of an issue in the sheet gives this entry (sheet.test.tsx).
  window.history.replaceState(
    { factory: { from: list } },
    "",
    "/factory/issues/DEMO-102",
  );
  render(<App />);
  let context = await screen.findByRole("navigation", {
    name: "Issues in Search results",
  });
  expect(context.querySelector(".context-place")?.textContent).toBe("1 of 3");
  // Next follows the results, not the project: DEMO-103, then DEMO-104.
  fireEvent.click(
    within(context).getByRole("link", { name: /^Next issue, DEMO-103/ }),
  );
  await screen.findByRole("heading", {
    level: 1,
    name: "Check the reading list export",
  });
  expect(window.history.state).toEqual({ factory: { from: list } });
  context = screen.getByRole("navigation", {
    name: "Issues in Search results",
  });
  expect(context.querySelector(".context-place")?.textContent).toBe("2 of 3");
  // The next issue starts at its top, just after its heading shows.
  await waitFor(() => expect(scrollTo).toHaveBeenCalledTimes(1));
  // The way back opens the same list at the issue the reader is on now.
  scrollTo.mockClear();
  const back = context.querySelector<HTMLElement>(".context-back a")!;
  expect(back.textContent).toBe("Search results");
  fireEvent.click(back);
  await screen.findByRole("heading", { level: 1, name: /^Work in progress/ });
  expect(window.location.pathname + window.location.search).toBe(list);
  expect(window.history.state).toEqual({ factory: { select: "DEMO-103" } });
  const marked = document.querySelectorAll(".work-row[aria-current] > a");
  expect(marked).toHaveLength(1);
  expect(marked[0]!.getAttribute("href")).toBe("/factory/issues/DEMO-103");
  await waitFor(() =>
    expect(document.activeElement?.getAttribute("href")).toBe(
      "/factory/issues/DEMO-103",
    ),
  );
  // The page rests on that row, not at its top.
  expect(scrollTo).not.toHaveBeenCalledWith(0, 0);
  expect(
    (
      screen.getByRole("searchbox", {
        name: "Search issues",
      }) as HTMLInputElement
    ).value,
  ).toBe("reading");
  vi.restoreAllMocks();
});

it("holds the work browser's choice in the address, and keeps the reader's place when it changes", async () => {
  mockFiles();
  const scrollTo = vi.spyOn(window, "scrollTo").mockImplementation(() => {});
  window.history.replaceState(null, "", "/factory/work");
  render(<App />);
  const search = (await screen.findByRole("searchbox", {
    name: "Search issues",
  })) as HTMLInputElement;
  const rows = () =>
    [...document.querySelectorAll(".work-row > a")].map((row) =>
      row.getAttribute("href")!.split("/").at(-1),
    );
  expect(rows()).toHaveLength(5);
  const entries = window.history.length;
  // The words show at once; the address and the list follow in the same
  // history entry.
  search.focus();
  fireEvent.change(search, { target: { value: "export" } });
  expect(search.value).toBe("export");
  await waitFor(() => expect(window.location.search).toBe("?q=export"));
  expect(rows()).toEqual(["DEMO-103"]);
  expect(window.history.length).toBe(entries);
  expect(document.activeElement).toBe(search);
  fireEvent.change(search, { target: { value: "" } });
  await waitFor(() => expect(window.location.search).toBe(""));
  expect(window.history.length).toBe(entries);
  // A state is a link: a new entry, with the page left where it is.
  const states = screen.getByRole("navigation", { name: "Issue state" });
  fireEvent.click(states.querySelector("[data-tab-value='Shipped']")!);
  expect(window.location.search).toBe("?state=shipped");
  await waitFor(() => expect(rows()).toEqual(["DEMO-104"]));
  expect(window.history.length).toBe(entries + 1);
  expect(
    states.querySelector("[aria-current]")?.getAttribute("data-tab-value"),
  ).toBe("Shipped");
  // The order is a choice in a list.
  fireEvent.click(states.querySelector("[data-tab-value='all']")!);
  await waitFor(() => expect(rows()).toHaveLength(5));
  fireEvent.click(screen.getByRole("combobox", { name: "Order" }));
  fireEvent.click(await screen.findByRole("option", { name: "Oldest issue" }));
  await waitFor(() => expect(window.location.search).toBe("?sort=oldest"));
  expect(rows()).toEqual([
    "DEMO-101",
    "DEMO-102",
    "DEMO-103",
    "DEMO-104",
    "DEMO-105",
  ]);
  expect(document.querySelector(".work-count")?.textContent).toBe(
    "5 issues, oldest issue first.",
  );
  // None of these moved the page or took the focus to its top.
  expect(scrollTo).not.toHaveBeenCalled();
  expect(document.activeElement?.id).not.toBe("factory-content");
  // Back returns to the list before, and the field follows the address.
  move("/factory/work?q=place");
  await waitFor(() => expect(rows()).toEqual(["DEMO-101"]));
  expect(search.value).toBe("place");
  vi.restoreAllMocks();
});

it("retries an interrupted manifest poll on the destination page", async () => {
  const interval = vi.spyOn(window, "setInterval");
  const fetch = mockFiles();
  render(<App />);
  const goal = await screen.findByRole("link", project);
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
    await screen.findByRole("link", { name: "Browse 5 issues" });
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
    name: "1 of 5 issues shipped",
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
      name: "1 of 5 issues shipped",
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

it("leaves a first visit alone, starts a new page at its top and returns Back to the place the reader left", async () => {
  mockFiles();
  const scrollTo = vi.spyOn(window, "scrollTo").mockImplementation(() => {});
  render(<App />);
  const goal = await screen.findByRole("link", project);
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
  move("/factory", { factory: { y: 640 } });
  await waitFor(() => expect(scrollTo).toHaveBeenLastCalledWith(0, 640));
  vi.restoreAllMocks();
});

it("sends an older link to a project's state list on to the work browser", async () => {
  mockFiles();
  window.history.replaceState(
    null,
    "",
    "/factory/goals/reading-list#state-stopped",
  );
  const entries = window.history.length;
  render(<App />);
  await screen.findByRole("heading", { level: 1, name: /^Work in progress/ });
  expect(window.location.pathname + window.location.search).toBe(
    "/factory/work?project=reading-list&state=stopped",
  );
  // The old address does not stay in the history.
  expect(window.history.length).toBe(entries);
  expect(
    [...document.querySelectorAll(".work-row > a")].map((row) =>
      row.getAttribute("href"),
    ),
  ).toEqual(["/factory/issues/DEMO-105"]);
});

it("keeps the publisher's late notice during the transition", async () => {
  const notice = "The newest work in this data is from 29 December 2026.";
  mockFiles(variantFiles("mixed", (story) => ({ ...story, notice })));
  window.history.replaceState(null, "", "/factory/metrics");
  render(<App />);
  expect(await screen.findByText(notice)).toBeDefined();
});

const chartNotices = [
  "The review, speed and token charts count only the factory's own coders. Their newest data is from 12 December 2026.",
  "The review and speed charts and the tokens of each merged issue count only the factory's own coders. Their newest data is from 15 December 2026. The cache hit rate and the tokens by model also count T3 Code sessions on a workstation, to 24 December 2026.",
];
const otherNotice = "The data of this page ends on 12 December 2026.";
it.each([
  ["/factory/work", false],
  ["/factory/goals/reading-list", false],
  ["/factory/experiments", false],
  ["/factory/experiments/HOME-900001-abc1", false],
  ["/factory/issues/DEMO-100", true],
])("shows a notice about the charts at %s: %s", async (path, shows) => {
  for (const notice of [...chartNotices, otherNotice]) {
    mockFiles(variantFiles("mixed", (story) => ({ ...story, notice })));
    window.history.replaceState(null, "", path);
    const { container, unmount } = render(<App />);
    await waitFor(() =>
      expect(container.querySelector(".factory-bar-time")).not.toBeNull(),
    );
    const found = screen.queryByText(notice);
    expect(found !== null, notice).toBe(shows || notice === otherNotice);
    // It comes with the data, so it stands under all that the page has.
    if (found) {
      const content = container.querySelector("#factory-content")!;
      expect(content.lastElementChild).toBe(found);
      expect(found.previousElementSibling).not.toBeNull();
    }
    unmount();
  }
});

it("hides the publisher's T3 chart notice on Metrics during the transition", async () => {
  const notice =
    "The review and speed charts and the tokens of each merged issue count only the factory's own coders. Their newest data is from 15 December 2026. The cache hit rate and the tokens by model also count T3 Code sessions on a workstation, to 24 December 2026.";
  mockFiles(variantFiles("mixed", (story) => ({ ...story, notice })));
  window.history.replaceState(null, "", "/factory/metrics");
  render(<App />);
  expect(await screen.findByText(/Merged per week/)).toBeDefined();
  expect(screen.queryByText(notice)).toBeNull();
});
