import { act, fireEvent, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { html } from "./leaderboard-static";
import { leaderboard } from "./leaderboard-data";
import { onLeaderboardIntent } from "./leaderboard-intent";

const hosts: { host: HTMLElement; dispose: () => void }[] = [];
function deferredReport() {
  const host = document.createElement("div");
  host.innerHTML = html;
  document.body.append(host);
  let release!: () => void;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const load = vi.fn(async () => {
    await gate;
    return import("./leaderboard-interactive");
  });
  const dispose = onLeaderboardIntent(host, load);
  hosts.push({ host, dispose });
  const finish = () =>
    act(async () => {
      release();
      await load.mock.results[0]!.value;
    });
  return { host, load, finish, dispose, view: within(host) };
}

afterEach(async () => {
  await act(async () => {
    for (const { host, dispose } of hosts.splice(0)) {
      dispose();
      host.remove();
    }
  });
  window.history.replaceState(null, "", "/");
});

it("replays a row press after a slow download", async () => {
  const { host, load, finish, view } = deferredReport();
  expect(load).not.toHaveBeenCalled();
  const row = host.querySelector(".lb-model > a")!;
  fireEvent.click(row.querySelector("span")!);
  expect(load).toHaveBeenCalledTimes(1);
  expect(host.querySelectorAll(".lb-model")).toHaveLength(27);
  await finish();
  expect(view.getByRole("dialog").textContent).toContain(
    row.querySelector("span")!.textContent,
  );
});

it("filters on typing during download without trapping Tab", async () => {
  const { host, view, finish } = deferredReport();
  const search = view.getByRole("searchbox");
  fireEvent.focusIn(search);
  expect(fireEvent.keyDown(search, { key: "Tab" })).toBe(true);
  fireEvent.input(search, { target: { value: "qwen" } });
  await finish();
  const rows = [...host.querySelectorAll(".lb-model")];
  expect(rows.length).toBeGreaterThan(0);
  for (const row of rows) expect(row.textContent).toMatch(/qwen/i);
});

it("warms on pointer intent and cancels hydration if the report is removed", async () => {
  const { host, load, finish, dispose, view } = deferredReport();
  fireEvent.pointerOver(view.getByRole("searchbox"));
  expect(load).toHaveBeenCalledTimes(1);
  dispose();
  const before = host.innerHTML;
  await finish();
  fireEvent.click(view.getByRole("searchbox"));
  expect(host.innerHTML).toBe(before);
});

it("treats a linked selection as intent without waiting for a pointer", async () => {
  const model = leaderboard.models[0]!;
  window.history.replaceState(
    null,
    "",
    "/llm-leaderboard?m=" + encodeURIComponent(model.id),
  );
  const { host, load, finish } = deferredReport();
  expect(load).toHaveBeenCalledTimes(1);
  await finish();
  expect(host.querySelector("dialog")?.textContent).toContain(model.id);
  expect(host.querySelectorAll(".lb-model[aria-current]")).toHaveLength(1);
});

it("does not delay native links behind the interactive chunk", () => {
  const { view, load } = deferredReport();
  expect(
    fireEvent.click(view.getByRole("link", { name: "projects/model-bench" })),
  ).toBe(true);
  expect(load).not.toHaveBeenCalled();
});
