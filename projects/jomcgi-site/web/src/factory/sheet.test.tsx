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
import { mockFiles } from "./test-fixtures";

// The browser test (factory-browser.mjs) has the scroll place, the keys and
// the look. Here are the address, the history and the words.
const list = "/factory/work?q=reading&sort=oldest";
const address = () =>
  window.location.pathname + window.location.search + window.location.hash;
const sheet = () => document.querySelector("dialog[open]");
const titleOf = (level: number, name: string) =>
  screen.findByRole("heading", { level, name });
/** Opens the page at an address, and one of its issues in the sheet. */
async function openIssue(from: string, link: string | RegExp, title: string) {
  mockFiles();
  window.history.pushState(null, "", from);
  const view = render(<App />);
  const anchor = await screen.findByRole("link", { name: link });
  fireEvent.click(anchor);
  await titleOf(2, title);
  await screen.findByText("History");
  return { ...view, anchor };
}
const back = async () => {
  act(() => window.history.back());
  await waitFor(() => expect(sheet()).toBeNull());
};

beforeEach(() => window.history.replaceState(null, "", "/factory"));

it("opens an issue over the list, and Back gives the list and the focus back", async () => {
  const { anchor, container } = await openIssue(
    list,
    /DEMO-102 ?Review the empty reading list/,
    "Review the empty reading list",
  );
  expect(address()).toBe("/factory/issues/DEMO-102");
  expect(document.title).toBe(
    "Review the empty reading list · Factory · jomcgi.dev",
  );
  // The list is the same elements, under the sheet and after it.
  expect(container.contains(anchor)).toBe(true);
  expect(sheet()!.textContent).toContain("Back to Work");
  await back();
  expect(address()).toBe(list);
  expect(container.contains(anchor)).toBe(true);
  expect(document.activeElement).toBe(anchor);
  expect(document.title).toBe("Work · Factory · jomcgi.dev");
});

it("goes through the list that the reader came from, in one step of the history", async () => {
  await openIssue(
    list,
    /DEMO-102 ?Review the empty reading list/,
    "Review the empty reading list",
  );
  const entries = window.history.length;
  const button = (name: string) => screen.getByRole("button", { name });
  expect(button("Previous").getAttribute("aria-disabled")).toBe("true");
  // The search has DEMO-102, DEMO-103 and DEMO-104.
  fireEvent.click(button("Next"));
  await titleOf(2, "Check the reading list export");
  expect(address()).toBe("/factory/issues/DEMO-103");
  fireEvent.keyDown(button("Next"), { key: "ArrowRight" });
  await titleOf(2, "Open a saved reading list");
  expect(address()).toBe("/factory/issues/DEMO-104");
  expect(button("Next").getAttribute("aria-disabled")).toBe("true");
  expect(window.history.length).toBe(entries);
  // The page marks the issue that the sheet has, and takes the focus there.
  const row = document.querySelector(".work-row[aria-current]")!;
  expect(row.textContent).toContain("DEMO-104");
  await back();
  expect(address()).toBe(list);
  expect(document.activeElement).toBe(row.querySelector("a"));
});

it("opens over the Overview, and goes through the list around the link", async () => {
  await openIssue(
    "/factory",
    /DEMO-104 ?Open a saved reading list/,
    "Open a saved reading list",
  );
  expect(
    screen.getByRole("heading", {
      level: 1,
      name: "1 of 5 issues shipped",
      hidden: true,
    }),
  ).toBeDefined();
  expect(sheet()!.textContent).toContain("Back to Overview");
  await back();
  expect(address()).toBe("/factory");
});

it("gives the page of the issue after a reload", async () => {
  const { unmount } = await openIssue(
    list,
    /DEMO-102 ?Review the empty reading list/,
    "Review the empty reading list",
  );
  unmount();
  render(<App />);
  await titleOf(1, "Review the empty reading list");
  expect(sheet()).toBeNull();
  // The page has the list that the sheet had, and no more of the sheet.
  expect(window.history.state).toEqual({ factory: { from: list } });
  expect(
    screen.getByRole("navigation", { name: "Issues in Search results" }),
  ).toBeDefined();
});

it("has the words of the page in the sheet, with names of its own", async () => {
  await openIssue(list, /DEMO-104/, "Open a saved reading list");
  await screen.findByText("28 turns");
  const inSheet = document.querySelector(".issue-sheet")!.textContent;
  for (const { id } of document.querySelectorAll(".issue-sheet [id]"))
    if (!id.startsWith("sheet-")) expect(id).toMatch(/^(_|«|:)/);
  await back();
  act(() => {
    window.history.replaceState(null, "", "/factory/issues/DEMO-104");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  await titleOf(1, "Open a saved reading list");
  const page = document.querySelector(".record-page")!;
  expect(
    [".record-facts", ".record-body"]
      .map((part) => page.querySelector(part)!.textContent)
      .join(""),
  ).toBe(inSheet);
});

it("leaves the sheet for a session, and each way back gives the sheet", async () => {
  await openIssue(list, /DEMO-104/, "Open a saved reading list");
  const transcript = "Open the transcript of Session 1";
  fireEvent.click(screen.getByRole("link", { name: transcript }));
  const session = {
    level: 1,
    name: "Session 1: Remember the saved reading list",
  };
  await screen.findByRole("heading", session);
  expect(sheet()).toBeNull();
  act(() => window.history.back());
  await titleOf(2, "Open a saved reading list");
  await waitFor(() =>
    expect(document.activeElement?.getAttribute("aria-label")).toBe(transcript),
  );
  // The way back on the page of the session goes the same way, also after a
  // jump to a turn.
  fireEvent.click(screen.getByRole("link", { name: transcript }));
  await screen.findByRole("heading", session);
  fireEvent.click(screen.getByRole("link", { name: "Turn 7" }));
  fireEvent.click(
    within(
      screen.getByRole("navigation", { name: "Sessions of DEMO-104" }),
    ).getByRole("link", { name: "DEMO-104" }),
  );
  await titleOf(2, "Open a saved reading list");
  await back();
  expect(address()).toBe(list);
});

it("leaves a click with a modifier key to the browser", async () => {
  mockFiles();
  window.history.replaceState(null, "", list);
  render(<App />);
  const link = await screen.findByRole("link", { name: /DEMO-102/ });
  const push = vi.spyOn(window.history, "pushState");
  link.addEventListener("click", (event) => event.preventDefault());
  fireEvent.click(link, { ctrlKey: true });
  expect(push).not.toHaveBeenCalled();
  expect(sheet()).toBeNull();
  push.mockRestore();
});
