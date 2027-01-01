import { readFileSync } from "node:fs";
import { act } from "react";
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Root } from "./root";
import { StarsCard } from "./stars-card";
import { StarsPage } from "./stars-page";
import { makeSummary } from "../../data/stars-summary.mjs";
import type { Snapshot } from "./stars-model";

vi.mock("./stars-map", () => ({
  default: () => <p>Interactive map loaded</p>,
}));
const now = Date.parse("2026-11-17T20:00:00Z");
const index = {
  asOf: "2026-11-17T19:30:00Z",
  generatedAt: "2026-11-17T19:30:00Z",
  files: {
    sites: "/data/stars/v/sites-abcdef123456.json",
    historyMap: "/data/stars/v/historyMap-abcdef123456.json",
    summary: "/data/stars/v/summary-abcdef123456.json",
  },
  // History is older than the forecast; the page dates it by its own file.
  sources: { historyMap: { lastModified: "2026-11-17T10:00:00Z" } },
};
const snapshot: Snapshot = {
  fetched_at: "2026-11-17T18:00:00Z",
  count: 1,
  sites: [
    {
      id: "one",
      name: "Galloway",
      lat: 55,
      lon: -4,
      clear_dark_hours: 2,
      best_hours: [
        { time: "2026-11-17T22:00:00Z", cloud_area_fraction: 4 },
        { time: "2026-11-18T23:00:00Z", cloud_area_fraction: 8 },
      ],
    },
  ],
};
const history = {
  sites: snapshot.sites.map((site, i) => ({
    ...site,
    clear: Array.from({ length: 12 }, (_, m) => (m + 1) * (i + 1)),
    dark: Array(12).fill(100),
  })),
};
const fetcher = vi.fn(async (path: string) => {
  const data =
    path === index.files.summary
      ? makeSummary(snapshot, now, index.generatedAt)
      : path === "/data/stars/latest.json"
        ? index
        : path === index.files.sites
          ? snapshot
          : path === index.files.historyMap
            ? history
            : undefined;
  if (!data) throw new Error(`Unexpected request: ${path}`);
  return new Response(JSON.stringify(data));
});
beforeEach(() => {
  vi.spyOn(Date, "now").mockReturnValue(now);
  vi.stubGlobal("fetch", fetcher);
  fetcher.mockClear();
  window.history.replaceState(null, "", "/stars");
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});
const page = () =>
  render(
    <Root>
      <StarsPage />
    </Root>,
  );

const advance = (milliseconds: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(milliseconds);
  });

describe("stars static and interactive page", () => {
  it.each([
    ["Whitekirk", "near Whitekirk (56.052°N 2.617°W)"],
    [undefined, "56.052°N 2.617°W"],
  ] as const)("labels a site card with nearby place %s", (place, label) => {
    render(
      <StarsCard
        site={{ id: "fixture", lat: 56.052, lon: -2.617, nearby_place: place }}
        mode="live"
        darkness="astronomical"
        nights={new Set()}
        now={now}
        onClose={() => {}}
      />,
    );
    expect(screen.getByRole("heading", { level: 2, name: label })).toBeTruthy();
  });
  it("keeps a stale publication timestamp when the full forecast loads", async () => {
    vi.useFakeTimers();
    page();
    await advance(50);
    vi.spyOn(Date, "now").mockReturnValue(now + 60 * 60_000);
    await advance(60 * 60_000);
    expect(screen.getByLabelText("Forecast snapshot").textContent).toContain(
      "Stale site snapshot",
    );
    await advance(50);
    expect(screen.getByRole("button", { name: "Galloway" })).toBeTruthy();
    const summary = screen.getByLabelText("Forecast snapshot").textContent;
    expect(summary).toContain("Stale site snapshot");
    expect(summary).toContain(index.generatedAt);
    expect(summary).not.toContain("Stale —");
  });

  it("refreshes the default summary every 30 minutes, retains it on failure and retries", async () => {
    vi.useFakeTimers();
    const { unmount } = page();
    await advance(50);
    expect(fetcher.mock.calls.map(([path]) => path)).toEqual([
      "/data/stars/latest.json",
      index.files.summary,
      index.files.sites,
    ]);
    const updatedIndex = {
      ...index,
      files: {
        ...index.files,
        summary: "/data/stars/v/summary-123456abcdef.json",
      },
    };
    const updatedSummary = makeSummary(
      {
        ...snapshot,
        fetched_at: "2026-11-17T20:00:00Z",
        sites: [{ ...snapshot.sites[0]!, name: "North Coast" }],
      },
      now + 30 * 60_000,
    );
    const nextSummary = () =>
      fetcher
        .mockResolvedValueOnce(new Response(JSON.stringify(updatedIndex)))
        .mockResolvedValueOnce(new Response(JSON.stringify(updatedSummary)));
    nextSummary();
    vi.spyOn(Date, "now").mockReturnValue(now + 30 * 60_000);
    await advance(30 * 60_000);
    expect(screen.getByLabelText("Forecast snapshot").textContent).toContain(
      "North Coast",
    );
    expect(
      screen.getByLabelText("Forecast snapshot").querySelector("time")
        ?.dateTime,
    ).toBe(updatedSummary.asOf);
    fetcher.mockRejectedValueOnce(new Error("offline"));
    vi.spyOn(Date, "now").mockReturnValue(now + 10 * 60 * 60_000);
    await advance(30 * 60_000);
    expect(screen.getByLabelText("Forecast snapshot").textContent).toContain(
      "North Coast",
    );
    expect(screen.getByLabelText("Forecast snapshot").textContent).toContain(
      "Stale",
    );
    expect(screen.getByRole("button", { name: "Retry forecast" })).toBeTruthy();
    nextSummary();
    fireEvent.click(screen.getByRole("button", { name: "Retry forecast" }));
    await advance(50);
    expect(screen.queryByRole("button", { name: "Retry forecast" })).toBeNull();
    const requests = fetcher.mock.calls.length;
    unmount();
    await advance(30 * 60_000);
    expect(fetcher).toHaveBeenCalledTimes(requests);
  });

  it("lists every clear hour of a night in the site card, in order", () => {
    const start = Date.parse("2026-11-17T20:00:00Z");
    const { container } = render(
      <StarsCard
        site={{
          id: "fixture",
          lat: 57.274,
          lon: -2.045,
          best_hours: Array.from({ length: 11 }, (_, i) => ({
            time: new Date(start + (10 - i) * 3_600_000).toISOString(),
            cloud_area_fraction: 3,
          })),
        }}
        mode="live"
        darkness="astronomical"
        nights={new Set(["2026-11-17"])}
        now={now}
        onClose={() => {}}
      />,
    );
    const times = [...container.querySelectorAll("tbody time")];
    expect(times).toHaveLength(11);
    expect(times[0]!.textContent).toBe("20:00");
    expect(times.at(-1)!.textContent).toBe("06:00");
    expect(container.textContent).not.toContain("this site has more");
  });
  // A chosen night shows one of the two listed hours, and that is no cut.
  it.each([
    ["live", 2, [], false],
    ["live", 2, ["2026-11-17"], false],
    ["live", 3, [], true],
    ["live", 3, ["2026-11-17"], true],
    ["historical", 3, [], false],
  ] as const)(
    "says in the %s card of a site with %i clear hours, for nights %j, when its list of 2 is cut: %s",
    (mode, clear_twilight_hours, nights, cut) => {
      const { container } = render(
        <StarsCard
          site={{ ...snapshot.sites[0]!, clear_twilight_hours }}
          mode={mode}
          darkness="astronomical"
          nights={new Set(nights)}
          now={now}
          onClose={() => {}}
        />,
      );
      expect(
        container.textContent!.includes(
          "The forecast holds only the first 2 clear hours of a site, and this site has more.",
        ),
      ).toBe(cut);
    },
  );
  it.each([
    [["2026-11-17"], "Upcoming clear dark hours"],
    [[], "Upcoming clear windows"],
  ])("titles the card by the hours of nights %j: %s", (nights, title) => {
    const [dark, twilight] = snapshot.sites[0]!.best_hours!;
    render(
      <StarsCard
        site={{
          ...snapshot.sites[0]!,
          best_hours: [
            { ...dark!, dark: true },
            { ...twilight!, dark: false },
          ],
        }}
        mode="live"
        darkness="twilight"
        nights={new Set(nights)}
        now={now}
        onClose={() => {}}
      />,
    );
    expect(screen.getByRole("heading", { level: 3 }).textContent).toBe(title);
  });
  it("keeps focus on the night chip that brings a chosen site back", async () => {
    const { sites } = snapshot;
    const site = sites[0]!;
    snapshot.sites = [
      { ...site, best_hours: site.best_hours!.slice(0, 1) },
      { ...site, id: "two", name: "North Coast" },
    ];
    try {
      page();
      fireEvent.click(await screen.findByRole("button", { name: "Galloway" }));
      for (const night of ["Wed 18", "Tue 17"]) {
        const chip = screen.getByRole("button", { name: night });
        chip.focus();
        fireEvent.click(chip);
        expect(document.activeElement).toBe(chip);
        expect(
          Boolean(screen.queryByRole("button", { name: "Close site card" })),
        ).toBe(night === "Tue 17");
      }
    } finally {
      snapshot.sites = sites;
    }
  });
  it("keeps focus on the month chip that brings a chosen site back", async () => {
    const dark = history.sites[0]!.dark;
    const june = dark[5]!;
    dark[5] = 0;
    try {
      window.history.replaceState(null, "", "/stars?mode=historical");
      page();
      fireEvent.click(await screen.findByRole("button", { name: "Galloway" }));
      // Choosing a site moves focus to its card.
      expect(document.activeElement?.textContent).toBe("Galloway");
      for (const month of ["June", "July"]) {
        const chip = screen.getByRole("button", { name: month });
        chip.focus();
        fireEvent.click(chip);
        expect(document.activeElement).toBe(chip);
        expect(
          Boolean(screen.queryByText(/No clear dark hours for this selection/)),
        ).toBe(month === "June");
      }
    } finally {
      dark[5] = june;
    }
  });
  // The forecast is of 18:00 on the 17th. Its last hour here is 22:00.
  it.each([
    ["2026-11-18T02:59:00Z", "No dark-sky windows in the next few nights"],
    ["2026-11-18T03:01:00Z", "The last forecast is out of date"],
  ])("explains a list without a window at %s: %s", async (time, reason) => {
    const { sites } = snapshot;
    const site = sites[0]!;
    snapshot.sites = [{ ...site, best_hours: site.best_hours!.slice(0, 1) }];
    vi.spyOn(Date, "now").mockReturnValue(Date.parse(time));
    try {
      page();
      const [line, ...more] = await screen.findAllByText(
        /No dark-sky windows|The last forecast is out of date/,
      );
      expect(line!.textContent).toContain(reason);
      expect(more).toEqual([]);
      // There is no site to select.
      expect(screen.queryByText(/Select a site/)).toBeNull();
    } finally {
      snapshot.sites = sites;
    }
  });
  it.each([
    ["loads", () => new Promise<Response>(() => {})],
    ["fails", async () => new Response("", { status: 404 })],
  ])(
    "calls its list out of date while the site file of a new forecast %s",
    async (_case, sites) => {
      vi.useFakeTimers();
      page();
      await advance(50);
      expect(screen.getByRole("button", { name: "Galloway" })).toBeTruthy();
      const later = now + 3 * 24 * 3_600_000;
      vi.spyOn(Date, "now").mockReturnValue(later);
      const files = {
        ...index.files,
        sites: "/data/stars/v/sites-123456abcdef.json",
        summary: "/data/stars/v/summary-123456abcdef.json",
      };
      const asOf = new Date(later).toISOString();
      const fresh = { ...snapshot, fetched_at: asOf };
      fetcher.mockResolvedValueOnce(
        new Response(JSON.stringify({ ...index, asOf, files })),
      );
      fetcher.mockResolvedValueOnce(
        new Response(JSON.stringify(makeSummary(fresh, later))),
      );
      fetcher.mockImplementationOnce(sites);
      await advance(30 * 60_000);
      expect(screen.queryByText(/No dark-sky windows/)).toBeNull();
      expect(screen.getByText(/The last forecast is out of date/)).toBeTruthy();
    },
  );
  it("says when the hours of the sites are those of their best night", async () => {
    page();
    const row = (
      await screen.findByRole("button", { name: "Galloway" })
    ).closest("li")!;
    expect(row.textContent).toBe("Galloway — 1 clear dark hours");
    const about = screen.getByText(/a later night shows three hours at most/);
    expect(about.textContent).toMatch(
      /^\d+ sites, each with the clear hours of its best night\. Select a site /,
    );
    fireEvent.click(screen.getByRole("button", { name: "Tue 17" }));
    expect(about.textContent).toMatch(/^\d+ sites\. Select a site /);
  });
  it.each([
    ["one night is left", "", "2026-11-18T12:00:00Z"],
    ["the page shows history", "?mode=historical", "2026-11-17T20:00:00Z"],
  ])("names no best night when %s", async (_case, query, time) => {
    vi.spyOn(Date, "now").mockReturnValue(Date.parse(time));
    window.history.replaceState(null, "", `/stars${query}`);
    page();
    const about = await screen.findByText(/Select a site/);
    expect(about.textContent).toMatch(/^\d+ sites\. Select a site /);
    expect(about.textContent!.includes("a later night shows")).toBe(!query);
  });
  it("points down to the forecast snapshot while history loads", async () => {
    window.history.replaceState(null, "", "/stars?mode=historical");
    page();
    const loading = screen.getByText(/Loading history…/);
    expect(
      loading.compareDocumentPosition(
        screen.getByLabelText("Forecast snapshot"),
      ) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(loading.textContent).toContain("remains below");
    await screen.findByRole("button", { name: "Galloway" });
  });
  it("restores a historical deep link", async () => {
    window.history.replaceState(null, "", "/stars?mode=historical&month=12");
    page();
    await screen.findByRole("button", { name: "Galloway" });
    expect(
      screen
        .getByRole("button", { name: "December" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
  });
  it("dates history by its own file and re-dates it when republished unchanged", async () => {
    vi.useFakeTimers();
    window.history.replaceState(null, "", "/stars?mode=historical&month=12");
    page();
    await advance(50);
    // 10 hours old, so stale, although index.asOf is 30 minutes old.
    expect(screen.getByText(/History as of/).textContent).toContain("Stale");
    const lastModified = "2026-11-17T19:45:00Z";
    fetcher.mockResolvedValueOnce(
      new Response(
        JSON.stringify({ ...index, sources: { historyMap: { lastModified } } }),
      ),
    );
    await advance(30 * 60_000);
    const asOf = screen.getByText(/History as of/);
    expect(asOf.querySelector("time")?.dateTime).toBe(lastModified);
    expect(asOf.textContent).not.toContain("Stale");
    vi.useRealTimers();
  });
  it("keeps existing data when a refresh fails and marks it stale as the clock advances", async () => {
    vi.useFakeTimers();
    page();
    await advance(50);
    expect(screen.getByRole("button", { name: "Galloway" })).toBeTruthy();
    fetcher.mockRejectedValueOnce(new Error("offline"));
    vi.spyOn(Date, "now").mockReturnValue(now + 9 * 60 * 60_000);
    await advance(30 * 60_000);
    expect(screen.getByLabelText("Forecast snapshot").textContent).toContain(
      "Galloway",
    );
    expect(screen.getByLabelText("Forecast snapshot").textContent).toContain(
      "Stale",
    );
    expect(screen.getByText(/Could not refresh/)).toBeTruthy();
    expect(screen.queryByText(/unavailable/i)).toBeNull();
    vi.useRealTimers();
  });
  it("hides the card's six-site list only once the full list is on screen", async () => {
    vi.useFakeTimers();
    page();
    const card = () => screen.getByLabelText("Forecast snapshot");
    // Before the forecast loads the six sites are the only list.
    expect(card().hasAttribute("data-full-list")).toBe(false);
    await advance(50);
    expect(screen.getByRole("button", { name: "Galloway" })).toBeTruthy();
    expect(card().hasAttribute("data-full-list")).toBe(true);
  });

  it("keeps the card's list when the forecast cannot load", async () => {
    vi.useFakeTimers();
    fetcher.mockRejectedValue(new Error("offline"));
    page();
    await advance(50);
    expect(screen.getByText(/Could not load the forecast/)).toBeTruthy();
    expect(
      screen.getByLabelText("Forecast snapshot").hasAttribute("data-full-list"),
    ).toBe(false);
  });

  it("keeps the copied title/description, new canonical and legacy redirects", () => {
    const html = readFileSync("stars.html", "utf8");
    expect(html).toContain(
      "<title>Dark-sky stargazing map, Scotland viewing windows</title>",
    );
    expect(html).toContain(
      "A map of curated Scottish dark-sky sites scored by upcoming viewing windows from the met.no forecast, with a historical clear-dark-hours layer by month.",
    );
    expect(html).toContain('href="https://jomcgi.dev/stars"');
    // The whole file, in order, so that an extra rule fails.
    expect(readFileSync("public/_redirects", "utf8")).toBe(
      "/factory/models /factory/models/ 200\n/factory/models/ /factory/models/ 200\n/factory /factory/ 200\n/factory/work /factory/work 200\n/factory/work/ /factory/work 200\n/factory/metrics /factory/metrics 200\n/factory/metrics/ /factory/metrics 200\n/factory/experiments /factory/experiments 200\n/factory/experiments/ /factory/experiments 200\n/factory/goals /factory/ 200\n/factory/goals/ /factory/ 200\n/factory/issues /factory/ 200\n/factory/issues/ /factory/ 200\n/factory/sessions /factory/ 200\n/factory/sessions/ /factory/ 200\n/factory/goals/:id /factory/goals/project 200\n/factory/goals/:id/ /factory/goals/project 200\n/factory/issues/:id /factory/issues/issue 200\n/factory/issues/:id/ /factory/issues/issue 200\n/factory/sessions/:id /factory/sessions/session 200\n/factory/sessions/:id/ /factory/sessions/session 200\n/factory/experiments/:id /factory/experiments/run 200\n/factory/experiments/:id/ /factory/experiments/run 200\n/app/llm-leaderboard /llm-leaderboard 301\n/app/llm-leaderboard/* /llm-leaderboard 301\n/app/hikes /hikes 301\n/app/hikes/* /hikes 301\n/app/stars /stars 301\n/app/stars/* /stars 301\n/scotland/mcp https://scotland-mcp.jomcgi.dev/mcp 308\n/scotland/v1/* https://scotland-mcp.jomcgi.dev/v1/:splat 308\n/docs /homelab 301\n/docs/* /homelab 301\n/engineering /blog 301\n/engineering/* /blog 301\n",
    );
  });
});
