import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { NOW, snapshotOf } from "../../factory-ages.mjs";
import { FactoryPage as App } from "../factory-page";
import { mockFiles } from "./test-fixtures";

// Work as a console: its words on the data of each age, and its keys. The
// browser tests (factory-sheet-browser.mjs) have the look and the scroll place.
const ages = ["old", "mixed", "fresh"] as const;
type Age = (typeof ages)[number];
async function open(path: string, age: Age) {
  mockFiles(
    new Map(
      [...snapshotOf(age).files].map(([name, body]) => [
        `/data/factory/${name}`,
        body,
      ]),
    ),
  );
  window.history.replaceState(null, "", path);
  const view = render(<App />);
  await waitFor(() =>
    expect(document.querySelector(".factory-bar-time")).not.toBeNull(),
  );
  return view;
}
const text = (selector: string) =>
  document.querySelector(selector)?.textContent;
const press = (key: string, target: Element = document.activeElement!) =>
  fireEvent.keyDown(target, { key });
const rows = () => [...document.querySelectorAll(".work-row > a")];

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(NOW) });
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it.each<[Age, number, string, string]>([
  ["old", 41, "Data to 6 Jun", "127 issues, latest activity first."],
  ["mixed", 41, "Data to 20 Jun", "157 issues, latest activity first."],
  ["fresh", 40, "Data to 20 Jun", "127 issues, latest activity first."],
])("says which day %s data goes to", async (age, count, day, readout) => {
  await open("/factory/work", age);
  expect(text("h1")).toBe(`Work in progress ${count}`);
  expect(text(".factory-bar-time")).toBe(day);
  // The notice of the shell and the bar have the day. The title has no line.
  expect(text(".work-lead")).toBe(`Work in progress ${count}`);
  expect(text(".work-count")).toBe(readout);
});

it("does not say now on data that is late", async () => {
  const said: string[] = [];
  for (const path of [
    "/factory/work",
    "/factory/work?state=working",
    "/factory/issues/DEMO-90",
    "/factory/issues/DEMO-115",
    "/factory/issues/DEMO-3",
  ]) {
    await open(path, "old");
    if (path.includes("issues")) await screen.findAllByText("Issue opened");
    said.push(document.body.textContent!);
    cleanup();
  }
  expect(said).toHaveLength(5);
  for (const words of said)
    expect(words).not.toMatch(/\b(now|today|currently|at the moment)\b/i);
});

it("shows each control in the list and in its line of words", async () => {
  await open("/factory/work", "mixed");
  const tab = (name: string) =>
    document.querySelector(`.work-tools [data-tab-value="${name}"]`)!;
  fireEvent.click(tab("In review"));
  await waitFor(() =>
    expect(text(".work-count")).toBe(
      "15 issues in review, latest activity first.",
    ),
  );
  expect(rows()).toHaveLength(15);
  fireEvent.click(screen.getByRole("combobox", { name: "Project" }));
  fireEvent.click(
    await screen.findByRole("option", { name: "A shelf for later" }),
  );
  await waitFor(() =>
    expect(text(".work-count")).toMatch(
      /^\d+ issues? in review in A shelf for later/,
    ),
  );
  expect(window.location.search).toBe("?project=quiet-shelf&state=in-review");
  // One project: no row repeats its name.
  expect(document.querySelector(".work-beside")).toBeNull();
  act(() => window.history.back());
  await waitFor(() => expect(rows()).toHaveLength(15));
});

it("goes from row to row with the arrows, and to the search with a slash", async () => {
  await open("/factory/work", "old");
  press("ArrowDown", document.body);
  expect(rows()).toContain(document.activeElement);
  const first = rows().indexOf(document.activeElement!);
  press("ArrowDown");
  press("ArrowDown");
  press("ArrowUp");
  expect(rows().indexOf(document.activeElement!)).toBe(first + 1);
  const search = screen.getByRole("searchbox", { name: "Search issues" });
  expect(press("/")).toBe(false);
  expect(document.activeElement).toBe(search);
  // The field keeps its own keys.
  for (const key of ["/", "ArrowDown", "ArrowUp"]) {
    expect(press(key)).toBe(true);
    expect(document.activeElement).toBe(search);
  }
  // So do a control of the list, and a key with a modifier.
  const order = screen.getByRole("combobox", { name: "Order" });
  order.focus();
  press("ArrowDown", order);
  expect(rows()).not.toContain(document.activeElement);
  (rows()[0] as HTMLElement).focus();
  expect(
    fireEvent.keyDown(rows()[0]!, { key: "ArrowDown", altKey: true }),
  ).toBe(true);
  expect(document.activeElement).toBe(rows()[0]);
});

it("goes down past the rows that show, and stops at the ends", async () => {
  await open("/factory/work", "old");
  (rows()[0] as HTMLElement).focus();
  // The list has the key at its ends too, so the browser does not scroll.
  expect(press("ArrowUp")).toBe(false);
  expect(document.activeElement).toBe(rows()[0]);
  expect(rows()).toHaveLength(50);
  (rows()[49] as HTMLElement).focus();
  expect(press("ArrowDown")).toBe(false);
  expect(rows()).toHaveLength(100);
  expect(document.activeElement).toBe(rows()[50]);
  // The list has 127 rows. After the last one the focus stays.
  for (const last of [99, 126]) {
    (rows()[last] as HTMLElement).focus();
    expect(press("ArrowDown")).toBe(false);
    expect(rows()).toHaveLength(127);
    expect(document.activeElement).toBe(rows()[Math.min(last + 1, 126)]);
  }
  // Each other key that scrolls or leaves the row stays with the browser.
  for (const key of ["Home", "End", "PageDown", "PageUp", "Tab", "Enter"])
    expect(press(key), key).toBe(true);
});

it("leaves the keys to the sheet while it is open", async () => {
  await open("/factory/work", "old");
  const [row] = rows() as HTMLElement[];
  row!.focus();
  fireEvent.click(row!);
  await waitFor(() =>
    expect(document.querySelector("dialog[open]")).not.toBeNull(),
  );
  const focus = document.activeElement!;
  expect(focus.closest("dialog")).not.toBeNull();
  press("/");
  press("ArrowDown");
  expect(document.activeElement).toBe(focus);
});
