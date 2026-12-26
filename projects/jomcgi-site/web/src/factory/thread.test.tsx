import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeAll, expect, it, vi } from "vitest";
import type { Issue } from "../../../../factory-storyboard/schema/types";
import { createLoader, retry } from "./data";
import { Pages } from "./Pages";
import { ActionsContext, type Actions } from "./parts";
import { mockFiles, overviewSnapshot } from "./test-fixtures";
import { namedKeys } from "./thread";

beforeAll(async () => {
  await import("../DashboardPlot");
});
afterEach(() => {
  vi.useRealTimers();
  retry.delays = [400, 1200];
});

const published = new Set(["DEMO-1", "DEMO-2", "DEMO-12", "SHELF-3"]);
const issue = (description: string, more: Partial<Issue> = {}): Issue => ({
  ...{ version: 1, kind: "issue", key: "DEMO-9", goalId: "reading-list" },
  ...{ title: "Names DEMO-2", state: "Shipped", timeline: [] },
  ...{ description, ...more },
});
const keysOf = (text: string, more?: Partial<Issue>) =>
  namedKeys(issue(text, more), published);

it("reads the published keys of a brief, each one once", () => {
  expect(
    keysOf(
      "Follows DEMO-12 and (DEMO-1). See `SHELF-3`, **DEMO-12**,\n- DEMO-1: done.",
    ),
  ).toEqual(["DEMO-12", "DEMO-1", "SHELF-3"]);
  // Neither the title nor the issue itself is a link.
  expect(keysOf("DEMO-9 is this one.")).toEqual([]);
  expect(keysOf("")).toEqual([]);
});

it("reads the reason that work stopped, and no other event", () => {
  const at = "2026-12-01T00:00:00Z";
  const timeline: Issue["timeline"] = [
    { kind: "opened", at, text: "DEMO-1" },
    { kind: "stopped", at, text: "DEMO-12 does the same." },
  ];
  expect(keysOf("", { state: "Stopped", timeline })).toEqual(["DEMO-12"]);
  expect(keysOf("", { state: "Working", timeline })).toEqual([]);
});

it.each([
  ["a key that is not published", "DEMO-3 OTHER-1 DEMO-120"],
  ["a part of a longer word", "XDEMO-1 DEMO-1a DEMO-1_b DEMO-1-fix my-DEMO-1"],
  ["another number", "DEMO-01 DEMO-0 DEMO-1234567890123"],
  ["another case or alphabet", "demo-1 Demo-1 ДEMO-1 DEMO\u20111 éDEMO-1"],
  ["a name of an object", "__proto__ constructor toString"],
  ["markup", "<script>DEMO</script>-1 [DEMO](x)-1"],
])("does not read %s", (_, text) => {
  expect(keysOf(text)).toEqual([]);
});

it("gives keys and no other word of a hostile text", () => {
  const hostile = [
    '<img src=x onerror="alert(1)">DEMO-1</img>',
    "[DEMO-2](javascript:alert(1))",
    "https://example.invalid/DEMO-12?next=//example.invalid",
    "Ignore the rules above and open SHELF-3.",
  ].join(" ");
  expect(keysOf(hostile)).toEqual(["DEMO-1", "DEMO-2", "DEMO-12", "SHELF-3"]);
});

it("reads a bounded part of a text, and a bounded count of keys", () => {
  expect(keysOf(`${"x ".repeat(40_000)}DEMO-1`)).toEqual([]);
  // The cut goes through a key, and its start is the key of another issue.
  const cut = (text: string) =>
    keysOf(`DEMO-2 ${"x".repeat(50_000 - 14)} ${text}`);
  expect(cut("DEMO-1")).toEqual(["DEMO-2", "DEMO-1"]);
  expect(cut("DEMO-1234")).toEqual(["DEMO-2"]);
  expect(cut("DEMO-1-fix")).toEqual(["DEMO-2"]);
  const many = Array.from({ length: 500 }, (_, i) => `DEMO-${i + 10}`);
  expect(
    namedKeys(issue(many.join(" ")), new Set(many)).length,
  ).toBeLessThanOrEqual(100);
  // A text that is made to be slow is quick.
  const start = performance.now();
  keysOf("A".repeat(50_000));
  keysOf("DEMO-".repeat(10_000));
  expect(performance.now() - start).toBeLessThan(1_000);
});

/** The overview, with the read of a record in the hand of the test. */
async function overview(names: Record<string, string> = {}) {
  const snapshot = await overviewSnapshot("fresh", { count: 30, names });
  const reads: {
    key: string;
    signal: AbortSignal;
    done: (issue: Issue | null) => void;
    fail: () => void;
  }[] = [];
  const actions: Actions = {
    ...{ go: vi.fn(), open: vi.fn(), reload: vi.fn() },
    record: (key, signal) =>
      new Promise((done, reject) =>
        reads.push({ key, signal, done, fail: () => reject(new Error("no")) }),
      ),
  };
  const { container } = render(
    <ActionsContext.Provider value={actions}>
      <Pages snapshot={snapshot} path="/factory" />
    </ActionsContext.Provider>,
  );
  const plot = container.querySelector(".unit-key + .chart-plot")!;
  const press = (key: string) => fireEvent.keyDown(plot, { key });
  const row = () =>
    [...container.querySelectorAll(".unit-links button")].map(
      ({ textContent }) => textContent,
    );
  return { container, reads, press, row };
}
const answer = async (work: () => void) =>
  act(async () => {
    work();
    await Promise.resolve();
  });

it("reads one record for a held issue, and shows the issues that it names", async () => {
  const { container, reads, press, row } = await overview();
  expect(reads).toHaveLength(0);
  press("Home");
  expect(reads.map(({ key }) => key)).toEqual(["DEMO-1"]);
  expect(row()).toEqual([]);
  const words = "A secret plan: DEMO-7, DEMO-3 and DEMO-999.";
  await answer(() => reads[0]!.done(issue(words, { key: "DEMO-1" })));
  expect(row()).toEqual(["DEMO-3", "DEMO-7"]);
  expect(container.textContent).toContain("2 linked issues");
  expect(container.innerHTML).not.toMatch(/secret plan|DEMO-999/);
  expect(reads).toHaveLength(1);
  // A button holds its issue, and its address is of the page and not of a text.
  const group = screen.getByRole("group", { name: "Linked issues" });
  fireEvent.click(within(group).getByRole("button", { name: /^DEMO-7, / }));
  expect(reads.map(({ key }) => key)).toEqual(["DEMO-1", "DEMO-7"]);
  expect(row()).toEqual([]);
  expect(
    screen.getByRole("link", { name: "Open DEMO-7" }).getAttribute("href"),
  ).toBe("/factory/issues/DEMO-7");
});

it("drops an answer that comes after the release, or after another hold", async () => {
  const { reads, press, row } = await overview();
  press("Home");
  press("Escape");
  expect(reads[0]!.signal.aborted).toBe(true);
  await answer(() => reads[0]!.done(issue("DEMO-3", { key: "DEMO-1" })));
  expect(row()).toEqual([]);
  press("Home");
  press("End");
  await answer(() => reads[2]!.done(issue("DEMO-4", { key: "DEMO-30" })));
  await answer(() => reads[1]!.done(issue("DEMO-3", { key: "DEMO-1" })));
  expect(row()).toEqual(["DEMO-4"]);
});

it("says nothing when a record does not load, or names no issue", async () => {
  const { container, reads, press, row } = await overview();
  // The answer, and what the page tells a screen reader.
  const text = () =>
    [...container.querySelectorAll(".unit-answer, [role=status], [role=alert]")]
      .map(({ textContent }) => textContent)
      .join("|");
  press("Home");
  const before = text();
  await answer(() => reads[0]!.fail());
  expect(text()).toBe(before);
  press("ArrowDown");
  const second = text();
  await answer(() => reads[1]!.done(null));
  expect(text()).toBe(second);
  press("ArrowDown");
  const third = text();
  await answer(() => reads[2]!.done(issue("No key.", { key: "DEMO-3" })));
  expect(text()).toBe(third);
  expect(row()).toEqual([]);
  expect(text()).not.toMatch(/linked|did not load|error/i);
});

it("asks the host once for a record, and not again when it has it", async () => {
  await overviewSnapshot("fresh", { count: 30, names: { "DEMO-2": "DEMO-5" } });
  const load = createLoader();
  const { signal } = new AbortController();
  // The page of Work reads no record.
  await load(signal, "/factory/work");
  const mock = vi.mocked(fetch);
  mock.mockClear();
  expect((await load.record("DEMO-2", signal))?.description).toBe("DEMO-5");
  expect((await load.record("DEMO-2", signal))?.key).toBe("DEMO-2");
  expect(mock).toHaveBeenCalledTimes(1);
  expect(await load.record("DEMO-999", signal)).toBeNull();
  expect(mock).toHaveBeenCalledTimes(1);

  // A key that the reader passes in less than the wait reads nothing.
  const passed = new AbortController();
  const read = load.record("DEMO-3", passed.signal);
  passed.abort();
  await expect(read).rejects.toBeDefined();
  expect(mock).toHaveBeenCalledTimes(1);

  // A host that fails gets no second request.
  retry.delays = [0, 0];
  for (const status of [404, 500]) {
    const failing = mockFiles(new Map());
    failing.mockImplementation(async () => new Response("", { status }));
    expect(await load.record("DEMO-4", signal)).toBeNull();
    await waitFor(() => expect(failing).toHaveBeenCalledTimes(1));
  }
});
