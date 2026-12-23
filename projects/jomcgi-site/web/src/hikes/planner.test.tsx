import { LIMITS } from "./filters";
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { hydrateRoot } from "react-dom/client";
import { renderToString } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import axe from "axe-core";
import { Root } from "../root";
import type { ReactNode } from "react";
import { HikesPage } from "../hikes-page";
import { HikesPlanner } from "./planner";
import { FIXTURE_NOW, FIXTURE_WALK } from "./fixtures";
import { REFRESH_MS } from "./data";
import { STALE_MS, SNAPSHOT_STALE_MS } from "../../../data/hikes-freshness.mjs";

const OTHER_WALK = {
  ...FIXTURE_WALK,
  id: "aaaaaaaa-0000-5000-8000-000000000002",
  name: "Short walk",
  distance_km: 4,
};
const tomorrow = FIXTURE_WALK.hours.map(([at, ...rest]) => [
  at + 86_400,
  ...rest,
]) as typeof FIXTURE_WALK.hours;
const mount = (element: ReactNode = <HikesPlanner />) =>
  render(<Root>{element}</Root>);
const visit = (query: string) =>
  window.history.replaceState(null, "", "/hikes" + query);
const button = (name = FIXTURE_WALK.name) =>
  screen.queryByRole("button", { name });
const activeAlerts = () =>
  screen.queryAllByRole("alert").filter((alert) => alert.textContent?.trim());
const input = (label: string) =>
  screen.getByLabelText(label) as HTMLInputElement;
const advance = async (age: number, elapsed = age) => {
  vi.mocked(Date.now).mockReturnValue(FIXTURE_NOW + age);
  await act(() => vi.advanceTimersByTimeAsync(elapsed));
};
/** The live region that holds a line of the page. */
const region = (text: string | RegExp) =>
  screen.getByText(text).closest('[role="status"]')!;
const near = () => screen.getByRole("button", { name: /^Near ·/ });
const chooseNear = (label: string) => {
  if (near().getAttribute("aria-expanded") !== "true") fireEvent.click(near());
  fireEvent.click(screen.getByRole("button", { name: label }));
};
const getLocation = () => {
  const request = vi.fn();
  vi.stubGlobal("navigator", {
    ...navigator,
    geolocation: { getCurrentPosition: request },
  });
  return {
    succeed: (lat: number, lon: number) =>
      request.mock.lastCall![0]({ coords: { latitude: lat, longitude: lon } }),
    fail: () => request.mock.lastCall![1]({ code: 1 }),
  };
};

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  visit("");
});
const response = (data: unknown) => new Response(JSON.stringify(data));
function mockData(walks = [FIXTURE_WALK]) {
  vi.spyOn(Date, "now").mockReturnValue(FIXTURE_NOW);
  const fetch = vi.fn(async (path: string) =>
    response(
      path.endsWith("latest.json")
        ? {
            asOf: new Date(FIXTURE_NOW).toISOString(),
            generatedAt: new Date(FIXTURE_NOW).toISOString(),
            files: { walks: "/data/hikes/v/walks-012345abcdef.json" },
          }
        : {
            schema_version: 2,
            fetched_at: new Date(FIXTURE_NOW).toISOString(),
            walks,
          },
    ),
  );
  vi.stubGlobal("fetch", fetch);
  return fetch;
}
it("keeps published walks open until a planner retry succeeds", async () => {
  mockData();
  const loadPlanner = vi
    .fn(() => import("./planner"))
    .mockRejectedValueOnce(new Error("offline"));
  mount(<HikesPage loadPlanner={loadPlanner} />);
  const retry = await screen.findByRole("button", { name: "Retry planner" });
  const disclosure = screen.getByRole("button", { name: "Published walks" });
  expect(disclosure.getAttribute("aria-expanded")).toBe("true");
  fireEvent.click(retry);
  await waitFor(() =>
    expect(disclosure.getAttribute("aria-expanded")).toBe("false"),
  );
  expect(loadPlanner).toHaveBeenCalledTimes(2);
  fireEvent.click(disclosure);
  expect(disclosure.getAttribute("aria-expanded")).toBe("true");
});
it("loads the planner on arrival and retains a published summary on failure", async () => {
  visit("?ref=shared&walk=invalid");
  const fetch = vi.fn().mockRejectedValue(new Error("offline"));
  vi.stubGlobal("fetch", fetch);
  const published =
    '<p>Data as of <time datetime="2026-06-15T06:00:00Z">2026-06-15T06:00:00Z</time></p><ul><li>Published Ben Vorlich</li></ul>';
  mount(<HikesPage published={published} />);
  const retry = await screen.findByRole("button", { name: "Retry data" });
  const attempts = fetch.mock.calls.length;
  fireEvent.click(retry);
  await waitFor(() =>
    expect(fetch.mock.calls.length).toBeGreaterThan(attempts),
  );
  expect(screen.getByText("Published Ben Vorlich")).toBeTruthy();
  expect(document.body.textContent).not.toContain("unavailable");
});
it("opens a shared page link without a click, restores its walk and filters, shows its table and passes axe", async () => {
  mockData();
  visit(`?day=2026-06-15&walk=${FIXTURE_WALK.id}&near=loch-lomond&dmax=6`);
  const { container } = mount(<HikesPage />);
  await screen.findByRole("table");
  expect(
    screen
      .getByRole("link", { name: `${FIXTURE_WALK.name} ↗` })
      .getAttribute("href"),
  ).toBe(FIXTURE_WALK.url);
  expect(screen.getByRole("columnheader", { name: "Rain" })).toBeTruthy();
  expect(
    screen
      .getByRole("button", { name: "Mon 15 Jun" })
      .getAttribute("aria-pressed"),
  ).toBe("true");
  expect(near().textContent).toContain("Loch Lomond");
  fireEvent.click(screen.getByRole("button", { name: "Limits" }));
  expect(input("Max duration (h)").value).toBe("6");
  expect(container.querySelector("[style]")).toBeNull();
  expect(
    (
      await axe.run(container, {
        rules: { "color-contrast": { enabled: false } },
      })
    ).violations,
  ).toEqual([]);
  fireEvent.change(input("Max ascent (m)"), { target: { value: "100" } });
  fireEvent.blur(input("Max ascent (m)"));
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.getByText(/No walks match/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Reset" }));
  expect(button()).toBeTruthy();
});
it("writes every limit verbatim on change and removes cleared limits", async () => {
  mockData();
  visit("?keep=yes");
  mount();
  await screen.findByRole("button", { name: FIXTURE_WALK.name });
  fireEvent.click(screen.getByRole("button", { name: "Limits" }));
  for (const [key, label] of LIMITS) {
    expect(input(label).inputMode).toBe("decimal");
    fireEvent.change(input(label), { target: { value: "1.50" } });
    expect(new URLSearchParams(window.location.search).get(key)).toBe("1.50");
    fireEvent.blur(input(label));
    expect(screen.getByRole("spinbutton", { name: label })).toBe(input(label));
    expect(new URLSearchParams(window.location.search).get(key)).toBe("1.50");
    fireEvent.change(input(label), { target: { value: "-1" } });
    fireEvent.blur(input(label));
    expect(new URLSearchParams(window.location.search).get(key)).toBe("-1");
    fireEvent.keyDown(input(label), { key: "ArrowDown" });
    expect(new URLSearchParams(window.location.search).get(key)).toBe("-1");
    fireEvent.keyDown(input(label), { key: "ArrowUp" });
    expect(new URLSearchParams(window.location.search).get(key)).toBe("0");
    fireEvent.change(input(label), { target: { value: "" } });
    expect(window.location.search).toBe("?keep=yes");
  }
});
it("keeps the last forecast through failed refreshes and rolls away elapsed hours", async () => {
  const fetch = mockData();
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  await act(async () => {
    mount();
  });
  expect(button()).toBeTruthy();
  fetch.mockRejectedValue(new Error("offline"));
  await advance(3 * REFRESH_MS);
  expect(screen.getByText(/Showing the last loaded data/)).toBeTruthy();
  expect(screen.queryByText(/Stale forecast/)).toBeNull();
  // The remaining five hours still fit; after another hour they no longer do.
  expect(button()).toBeTruthy();
  vi.mocked(Date.now).mockReturnValue(FIXTURE_NOW + 2 * 3_600_000);
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  expect(button()).toBeNull();
});
it("hydrates the deployment's published HTML without replacing it", async () => {
  const published =
    '<!--hikes-summary:start--><p>Data as of <time datetime="2026-06-15T06:00:00Z">2026-06-15T06:00:00Z</time></p><ul><li>Ben Vorlich</li></ul><!--hikes-summary:end-->';
  const element = (
    <Root>
      <HikesPage published={published} />
    </Root>
  );
  const container = document.createElement("div");
  container.innerHTML = renderToString(element);
  document.body.append(container);
  const errors: unknown[] = [];
  let root: ReturnType<typeof hydrateRoot>;
  await act(async () => {
    root = hydrateRoot(container, element, {
      onRecoverableError: (e) => errors.push(e),
    });
  });
  expect(errors).toEqual([]);
  expect(container.querySelector("#hikes-published")!.innerHTML).toBe(
    published,
  );
  await act(async () => root!.unmount());
  container.remove();
});
it.each(["denied", "missing"])(
  "resets %s geolocation to Anywhere and keeps regions usable",
  async (mode) => {
    mockData();
    const location = mode === "denied" ? getLocation() : null;
    if (!location)
      vi.stubGlobal("navigator", { ...navigator, geolocation: undefined });
    visit("?near=__me__");
    mount();
    if (location) act(() => location.fail());
    await waitFor(() =>
      expect(activeAlerts()[0]?.textContent).toContain(
        mode === "denied"
          ? "Location permission denied"
          : "Geolocation not available",
      ),
    );
    expect(near().textContent).toContain("Anywhere");
    expect(new URLSearchParams(window.location.search).has("near")).toBe(false);
    chooseNear("Loch Lomond");
    expect(activeAlerts()).toEqual([]);
  },
);

it("loads shared filters alone and restores a shared query on browser navigation", async () => {
  mockData();
  visit("?near=loch-lomond&dmax=6");
  mount(<HikesPage />);
  await screen.findByRole("button", { name: FIXTURE_WALK.name });
  fireEvent.click(screen.getByRole("button", { name: "Limits" }));
  expect(input("Max duration (h)").value).toBe("6");
  const duration = input("Max duration (h)");
  fireEvent.focus(duration);
  fireEvent.change(duration, { target: { value: "4" } });
  act(() => {
    visit("?dmax=6");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  fireEvent.blur(input("Max duration (h)"));
  expect(input("Max duration (h)").value).toBe("6");
  expect(window.location.search).toBe("?dmax=6");
  act(() => {
    visit(`?walk=${FIXTURE_WALK.id}`);
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  await screen.findByRole("table");
});
it.each(["2026-06-12T06:00:00Z", "2026-06-15T04:00:00Z", null])(
  "shows a retained walk forecast age (%s) even when publication and another forecast are new",
  async (at) => {
    mockData([
      { ...FIXTURE_WALK, forecast_fetched_at: at },
      {
        ...FIXTURE_WALK,
        id: "aaaaaaaa-0000-5000-8000-000000000002",
        name: "Current walk",
      },
    ]);
    visit(`?walk=${FIXTURE_WALK.id}`);
    mount(<HikesPage />);
    await screen.findByRole("table");
    const card = screen.getByRole("complementary", { name: FIXTURE_WALK.name });
    expect(card.textContent).toContain(
      at === null
        ? "Forecast age unknown"
        : at.includes("12T")
          ? "Stale forecast"
          : "Earlier forecast retained",
    );
    if (at)
      expect(card.querySelector("time")?.dateTime).toBe(
        new Date(at).toISOString(),
      );
    expect(document.body.textContent).not.toContain("unavailable");
    expect(screen.getByRole("button", { name: "Current walk" })).toBeTruthy();
  },
);
it.each([
  [
    FIXTURE_WALK.id,
    `${FIXTURE_WALK.name} has no weather window in this forecast.`,
  ],
  [
    "aaaaaaaa-0000-5000-8000-000000000009",
    "This forecast does not cover the chosen walk.",
  ],
])("says why a shared walk (%s) is not in the list", async (id, text) => {
  mockData([{ ...FIXTURE_WALK, hours: [] }, OTHER_WALK]);
  visit(`?walk=${id}`);
  mount();
  await screen.findByText(text);
  expect(region(text).textContent).toBe(text);
  fireEvent.click(button(OTHER_WALK.name)!);
  expect(screen.queryByText(text)).toBeNull();
});
it("blames the chosen day when a walk has windows on other days only", async () => {
  mockData([{ ...FIXTURE_WALK, hours: tomorrow }, OTHER_WALK]);
  visit(`?day=2026-06-15&walk=${FIXTURE_WALK.id}`);
  mount();
  await screen.findByText(`${FIXTURE_WALK.name} does not match these filters.`);
});
it("holds a shared location selection until coordinates arrive and then applies the radius", async () => {
  const far = {
    ...FIXTURE_WALK,
    id: "aaaaaaaa-0000-5000-8000-000000000002",
    name: "Distant walk",
    lat: 58.5,
    lon: -3,
  };
  mockData([FIXTURE_WALK, far]);
  const location = getLocation();
  visit("?near=__me__&walk=" + FIXTURE_WALK.id);
  mount();
  await screen.findByText("Finding your location…");
  expect(button()).toBeNull();
  expect(button(far.name)).toBeNull();
  expect(screen.queryByText(/No walks match/)).toBeNull();
  expect(new URLSearchParams(window.location.search).get("walk")).toBe(
    FIXTURE_WALK.id,
  );
  act(() => location.succeed(FIXTURE_WALK.lat, FIXTURE_WALK.lon));
  await screen.findByRole("table");
  // The link was to this walk, so the reader goes to its card.
  expect(document.activeElement).toBe(screen.getByRole("complementary"));
  expect(button()).toBeTruthy();
  expect(button(far.name)).toBeNull();
});
it.each(["succeeds", "fails"])(
  "leaves the reader where they are when the location %s",
  async (way) => {
    mockData([FIXTURE_WALK, OTHER_WALK]);
    const location = getLocation();
    visit(`?walk=${FIXTURE_WALK.id}`);
    mount();
    await screen.findByRole("table");
    chooseNear("My location");
    expect(screen.queryByRole("table")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Limits" }));
    const longest = input("Max distance (km)");
    longest.focus();
    act(() =>
      way === "succeeds"
        ? location.succeed(FIXTURE_WALK.lat, FIXTURE_WALK.lon)
        : location.fail(),
    );
    expect(screen.getByRole("table")).toBeTruthy();
    expect(document.activeElement).toBe(longest);
  },
);
it("leaves a reader who sets a limit before the walks arrive in the field", async () => {
  const fetch = mockData();
  const answer = fetch.getMockImplementation()!;
  let arrive = () => {};
  const walks = new Promise<void>((resolve) => (arrive = resolve));
  fetch.mockImplementation((path) => walks.then(() => answer(path)));
  visit(`?walk=${FIXTURE_WALK.id}`);
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Limits" }));
  const longest = input("Max distance (km)");
  longest.focus();
  fireEvent.change(longest, { target: { value: "50" } });
  arrive();
  await screen.findByRole("table");
  expect(document.activeElement).toBe(longest);
});
it("ignores a location callback after the reader changes region", async () => {
  mockData();
  const location = getLocation();
  mount();
  await screen.findByRole("button", { name: FIXTURE_WALK.name });
  chooseNear("My location");
  expect(button()).toBeNull();
  chooseNear("Loch Lomond");
  act(() => {
    location.succeed(0, 0);
    location.fail();
  });
  expect(near().textContent).toContain("Loch Lomond");
  expect(button()).toBeTruthy();
  expect(activeAlerts()).toEqual([]);
});
it("marks a missed site refresh stale after 90 minutes without marking normal weather stale", async () => {
  mockData();
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  await act(async () => {
    mount();
  });
  await advance(SNAPSHOT_STALE_MS);
  // The warning is where the reader sees it, and the details keep the line.
  expect(activeAlerts()[0]?.textContent).toMatch(/Stale site snapshot/);
  fireEvent.click(screen.getByRole("button", { name: "Data freshness" }));
  expect(screen.getAllByText(/Stale site snapshot/)).toHaveLength(2);
  expect(screen.queryByText(/Stale forecast/)).toBeNull();
  expect(button()).toBeTruthy();
  expect(document.body.textContent).not.toContain("unavailable");
});
it("keeps on-schedule data quiet: one summary line, no per-walk timestamps", async () => {
  mockData();
  await act(async () => {
    mount();
  });
  expect(button()).toBeTruthy();
  expect(activeAlerts()).toEqual([]);
  const summary = document.querySelector(".hikes-summary")!;
  expect(summary.textContent).toMatch(/^1 walk · 1 viable today · updated /);
  // The walk row carries its numbers and nothing about forecast age.
  const row = document.querySelector(".hikes-results li")!;
  expect(row.textContent).not.toMatch(/Forecast|T\d\d:\d\d/);
  // The detail is still one click away, in readable UK time.
  fireEvent.click(screen.getByRole("button", { name: "Data freshness" }));
  const details = document.querySelector(".hikes-freshness")!;
  expect(details.textContent).toContain("Forecast refreshes every 2 hours");
  expect(details.textContent).not.toMatch(/\d{4}-\d\d-\d\dT/);
  expect(details.querySelector("time")?.getAttribute("datetime")).toMatch(
    /^\d{4}-\d\d-\d\dT/,
  );
});
it.each([
  [
    STALE_MS,
    "forecast",
    '<span data-forecast-freshness data-fetched-at="2026-06-15T06:00:00Z" data-latest-fetched-at="2026-06-15T06:00:00Z">Forecast refreshes every 2 hours</span>',
  ],
  [
    SNAPSHOT_STALE_MS,
    "site snapshot",
    '<span data-snapshot-freshness data-generated-at="2026-06-15T06:00:00Z">Site refreshes every 30 minutes</span>',
  ],
] as const)(
  "ages published data after %i ms (%s) while the planner cannot load",
  async (age, kind, status) => {
    vi.spyOn(Date, "now").mockReturnValue(FIXTURE_NOW + age - 1);
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    mount(
      <HikesPage
        published={
          status +
          '<p>Data as of <time datetime="2026-06-15T12:00:00Z">recent upload</time></p><ul><li>Published Ben Vorlich</li></ul>'
        }
      />,
    );
    const stale = new RegExp("Stale " + kind);
    expect(screen.queryByText(stale)).toBeNull();
    await advance(age, 60_000);
    expect(screen.getByText(stale)).toBeTruthy();
    expect(screen.getByText("Published Ben Vorlich")).toBeTruthy();
  },
);

it("retries a failed map import", async () => {
  vi.doMock("./map", () => {
    throw new Error("offline");
  });
  try {
    mockData();
    mount();
    const retry = await screen.findByRole("button", { name: "Retry map" });
    vi.doMock("./map", () => ({ HikesMap: () => <div>Recovered map</div> }));
    fireEvent.click(retry);
    expect(await screen.findByText("Recovered map")).toBeTruthy();
  } finally {
    vi.doUnmock("./map");
  }
});

it("toggles the day, results and selected walk from their controls", async () => {
  mockData();
  mount();
  const walk = await screen.findByRole("button", { name: FIXTURE_WALK.name });
  fireEvent.click(walk);
  expect(document.activeElement).toBe(screen.getByRole("complementary"));
  expect(new URLSearchParams(location.search).get("walk")).toBe(
    FIXTURE_WALK.id,
  );
  fireEvent.click(screen.getByRole("button", { name: "Close walk card" }));
  expect(new URLSearchParams(location.search).has("walk")).toBe(false);
  const day = screen.getByRole("button", { name: "Mon 15 Jun" });
  fireEvent.click(day);
  expect(day.getAttribute("aria-pressed")).toBe("true");
  expect(new URLSearchParams(location.search).get("day")).toBe("2026-06-15");
  fireEvent.click(day);
  expect(new URLSearchParams(location.search).has("day")).toBe(false);
  const results = screen.getByRole("button", {
    name: /Walks with a weather window/,
  });
  fireEvent.click(results);
  expect(results.getAttribute("aria-expanded")).toBe("false");
});

it("does not blame the filters when no walk has a weather window", async () => {
  mockData([{ ...FIXTURE_WALK, hours: [] }]);
  visit(`?day=2026-06-15&walk=${FIXTURE_WALK.id}`);
  mount();
  // One message covers each day and each walk, the shared ones too.
  await screen.findByText(/No walk has a weather window left in this forecast/);
  expect(
    screen.queryByText(/match these filters|has no weather window/),
  ).toBeNull();
});
it("names a chosen walk that the limits hide, and shows it again after", async () => {
  mockData([FIXTURE_WALK, OTHER_WALK]);
  visit(`?walk=${FIXTURE_WALK.id}`);
  mount();
  await screen.findByRole("table");
  const card = () => screen.getByRole("complementary");
  expect(document.activeElement).toBe(card());
  fireEvent.click(screen.getByRole("button", { name: "Limits" }));
  const longest = input("Max distance (km)");
  longest.focus();
  fireEvent.change(longest, { target: { value: "5" } });
  const text = `${FIXTURE_WALK.name} does not match these filters.`;
  const reasons = region(text);
  expect(screen.queryByRole("table")).toBeNull();
  expect(new URLSearchParams(location.search).get("walk")).toBe(
    FIXTURE_WALK.id,
  );
  // The reader is still in the field when the card comes back.
  fireEvent.change(longest, { target: { value: "50" } });
  expect(screen.getByRole("table")).toBeTruthy();
  expect(document.activeElement).toBe(longest);
  // A screen reader speaks the change of a region that was there before.
  expect(reasons.isConnected).toBe(true);
  expect(reasons.textContent).toBe("");
  // To choose the walk again goes to its card.
  fireEvent.click(button()!);
  expect(document.activeElement).toBe(card());
  fireEvent.click(screen.getByRole("button", { name: "Reset" }));
  fireEvent.change(longest, { target: { value: "5" } });
  expect(screen.queryByText(text)).toBeNull();
});
it("leaves the reader where they are when a new forecast brings a card back", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  mockData([FIXTURE_WALK, OTHER_WALK]);
  await act(async () => {
    mount();
  });
  fireEvent.click(button()!);
  expect(document.activeElement).toBe(screen.getByRole("complementary"));
  mockData([OTHER_WALK]);
  await advance(REFRESH_MS);
  screen.getByText("This forecast does not cover the chosen walk.");
  const limits = screen.getByRole("button", { name: "Limits" });
  limits.focus();
  mockData([FIXTURE_WALK, OTHER_WALK]);
  await advance(REFRESH_MS);
  expect(screen.getByRole("table")).toBeTruthy();
  expect(document.activeElement).toBe(limits);
});
it("gives one reason when no walk matches the filters", async () => {
  mockData();
  visit(`?walk=${FIXTURE_WALK.id}&kmax=5`);
  mount();
  await screen.findByText(/No walks match these filters/);
  expect(screen.queryByText(/does not match|has no weather window/)).toBeNull();
});
it.each(["opens", "goes back to"])(
  "shows any day when a reader %s a link to a day that has passed",
  async (way) => {
    mockData();
    const link = `?day=2026-06-14&walk=${FIXTURE_WALK.id}`;
    visit(way === "opens" ? link : "");
    mount();
    const anyDay = await screen.findByRole("button", { name: "Any day" });
    if (way !== "opens") {
      visit(link);
      act(() => {
        window.dispatchEvent(new PopStateEvent("popstate"));
      });
    }
    await screen.findByRole("table");
    expect(anyDay.getAttribute("aria-pressed")).toBe("true");
    const text =
      "This forecast has no weather window for Sun 14 Jun 2026. The list shows any day.";
    expect(region(text).textContent).toBe(text);
    expect(new URLSearchParams(location.search).get("day")).toBe("2026-06-14");
    // A limit that empties the list has its own reason.
    fireEvent.click(screen.getByRole("button", { name: "Limits" }));
    fireEvent.change(input("Max distance (km)"), { target: { value: "5" } });
    expect(region(text).textContent).toMatch(/^No walks match.*any day\.$/);
    fireEvent.click(anyDay);
    expect(screen.queryByText(text)).toBeNull();
  },
);
it("says nothing about the list while it waits for the location", async () => {
  mockData();
  getLocation();
  visit("?day=2026-06-14&near=__me__");
  mount();
  await screen.findByRole("button", { name: "Mon 15 Jun" });
  const text = "Finding your location…";
  expect(region(text).textContent).toBe(text);
});
it("keeps the card and the reader's place when the chosen day ends", async () => {
  mockData([{ ...FIXTURE_WALK, hours: [...FIXTURE_WALK.hours, ...tomorrow] }]);
  visit(`?day=2026-06-15&walk=${FIXTURE_WALK.id}`);
  mount();
  const anyDay = screen.getByRole("button", { name: "Any day" });
  expect(anyDay.getAttribute("aria-pressed")).toBe("false");
  await screen.findByRole("table", { name: "Next viable: Mon 15 Jun" });
  fireEvent.click(screen.getByRole("button", { name: "Limits" }));
  const shortest = input("Min distance (km)");
  shortest.focus();
  // Today is still on the calendar, but its last weather window has passed.
  vi.mocked(Date.now).mockReturnValue(FIXTURE_NOW + 12 * 3_600_000);
  fireEvent(document, new Event("visibilitychange"));
  expect(
    screen.getByRole("table", { name: "Next viable: Tue 16 Jun" }),
  ).toBeTruthy();
  expect(document.activeElement).toBe(shortest);
  expect(screen.queryByRole("button", { name: "Mon 15 Jun" })).toBeNull();
  expect(anyDay.getAttribute("aria-pressed")).toBe("true");
  // A later forecast can bring the day back.
  expect(new URLSearchParams(location.search).get("day")).toBe("2026-06-15");
});
it.each([
  [1 / 3, "0.33"],
  [8.25, "8.25"],
])("shows a walk of %f h as %s h", async (duration_h, shown) => {
  mockData([{ ...FIXTURE_WALK, duration_h }]);
  visit(`?walk=${FIXTURE_WALK.id}`);
  mount();
  await screen.findByRole("table");
  expect(screen.getByText(`11 km · 920 m · ${shown} h`)).toBeTruthy();
  expect(screen.getByText(`11 km · 920 m ascent · ${shown} h`)).toBeTruthy();
});
