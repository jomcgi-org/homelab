import { act, fireEvent, waitFor, within } from "@testing-library/react";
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

it("keeps the static charts readable with no import, then replays the first click after a slow download", async () => {
  const { host, view, load, finish } = deferredReport();
  expect(load).not.toHaveBeenCalled();
  expect(view.getByRole("table", { name: "Ranked models" })).toBeTruthy();
  expect(host.querySelectorAll(".bars svg rect").length).toBeGreaterThan(0);
  fireEvent.click(view.getByRole("button", { name: "Clear all" }));
  expect(load).toHaveBeenCalledTimes(1);
  expect(view.getByRole("table", { name: "Ranked models" })).toBeTruthy();
  await finish();
  expect(view.queryByRole("table", { name: "Ranked models" })).toBeNull();
  expect(new URL(window.location.href).searchParams.get("m")).toBeNull();
  fireEvent.click(view.getByRole("button", { name: "All" }));
  expect(load).toHaveBeenCalledTimes(1);
  expect(host.querySelectorAll(".ranked tbody tr")).toHaveLength(
    leaderboard.models.length,
  );
});

it("preserves typed search and Enter during the download without trapping Tab", async () => {
  const { view, load, finish, host } = deferredReport();
  const search = view.getByRole("searchbox", { name: "Search models" });
  fireEvent.focusIn(search);
  expect(load).toHaveBeenCalledTimes(1);
  expect(fireEvent.keyDown(search, { key: "Tab" })).toBe(true);
  fireEvent.input(search, { target: { value: "qwen" } });
  fireEvent.keyDown(search, { key: "Enter" });
  await finish();
  expect((search as HTMLInputElement).value).toBe("qwen");
  expect(
    view.getByRole("button", { name: "Choose models", expanded: true }),
  ).toBeTruthy();
  const ids = [...host.querySelectorAll(".ranked tbody tr")].map((row) =>
    row.getAttribute("data-model"),
  );
  for (const model of leaderboard.models.filter((model) =>
    model.id.toLowerCase().includes("qwen"),
  )) {
    expect(ids).toContain(model.id);
  }
});

it("warms on pointer intent and cancels hydration if the report is removed", async () => {
  const { host, load, finish, dispose, view } = deferredReport();
  fireEvent.pointerOver(view.getByRole("button", { name: "All" }));
  expect(load).toHaveBeenCalledTimes(1);
  dispose();
  const before = host.innerHTML;
  await finish();
  fireEvent.click(view.getByRole("button", { name: "Clear all" }));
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
  expect(
    [...host.querySelectorAll(".ranked tbody tr")].map((row) =>
      row.getAttribute("data-model"),
    ),
  ).toEqual([model.id]);
});

it("does not delay native links behind the interactive chunk", () => {
  const { view, load } = deferredReport();
  expect(
    fireEvent.click(view.getByRole("link", { name: "projects/model-bench" })),
  ).toBe(true);
  expect(load).not.toHaveBeenCalled();
});

it("counts each press of the same control during the download", async () => {
  const { view, finish } = deferredReport();
  const header = view.getByRole("button", { name: "hard" });
  fireEvent.click(header);
  fireEvent.click(header);
  await finish();
  expect(header.closest("th")!.getAttribute("aria-sort")).toBe("ascending");
});

it("reports a press whose controls did not load, until a retry works", async () => {
  const host = document.createElement("div");
  host.innerHTML = html;
  document.body.append(host);
  const load = vi
    .fn(() => import("./leaderboard-interactive"))
    .mockRejectedValueOnce(new Error("offline"));
  const onFailed = vi.fn();
  hosts.push({ host, dispose: onLeaderboardIntent(host, load, onFailed) });
  const press = () =>
    fireEvent.click(within(host).getByRole("button", { name: "Clear all" }));
  press();
  await waitFor(() => expect(onFailed).toHaveBeenLastCalledWith(true));
  await act(async () => {
    press();
    await load.mock.results[1]!.value;
  });
  expect(onFailed).toHaveBeenLastCalledWith(false);
  expect(
    within(host).queryByRole("table", { name: "Ranked models" }),
  ).toBeNull();
});
