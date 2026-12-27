import { readFileSync } from "node:fs";
import { act } from "react";
import { hydrateRoot } from "react-dom/client";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, onTestFinished, vi } from "vitest";
import { LlmLeaderboardPage } from "./llm-leaderboard-page";
import { LeaderboardContent } from "./leaderboard-content";
import { leaderboard } from "./leaderboard-data";
import { fmtDate, rank, shortName } from "./leaderboard-model";
import { summaryLine } from "./leaderboard-summary";
import { render as prerender } from "./prerender";
import { Root } from "./root";
import { SECTIONS } from "./sections";

const section = SECTIONS.find((s) => s.path === "/llm-leaderboard")!;
const first = () => document.querySelector<HTMLAnchorElement>(".lb-model > a")!;
afterEach(() => window.history.replaceState(null, "", "/"));

it("prerenders every model, the date, grading coverage and shared result", () => {
  const host = document.createElement("div");
  host.innerHTML = prerender("llm-leaderboard.html");
  const report = host.querySelector("#leaderboard-report")!;
  expect(report.textContent).toContain(fmtDate(leaderboard.generated_at));
  expect(report.textContent).toContain("Repository tests graded 12 of them");
  expect(report.textContent).toContain(summaryLine(leaderboard)!);
  expect(report.textContent!.replace("LLM leaderboard", "")).not.toMatch(
    /leader|winner|updated|ceiling/i,
  );
  const links = [...report.querySelectorAll(".lb-model > a")];
  expect(links).toHaveLength(27);
  for (const m of leaderboard.models) {
    const link = links.find(
      (a) => a.getAttribute("href") === "?m=" + encodeURIComponent(m.id),
    );
    expect(link?.textContent).toContain(shortName(m));
    expect(link?.textContent).toContain(`${m.hard_pass}/${m.hard_n}`);
  }
});

it("keeps the route live and unlisted with the same summary in each preview", () => {
  expect(section).toMatchObject({ listed: false, live: true });
  const head = new DOMParser().parseFromString(
    readFileSync("llm-leaderboard.html", "utf8"),
    "text/html",
  );
  expect(head.title).toBe("LLM Leaderboard · jomcgi.dev");
  const meta = (key: string) =>
    head
      .querySelector(
        `meta[${key.startsWith("og:") ? "property" : "name"}="${key}"]`,
      )
      ?.getAttribute("content");
  for (const key of ["description", "og:description", "twitter:description"])
    expect(meta(key)).toBe(section.summary);
  for (const key of ["og:title", "twitter:title"])
    expect(meta(key)).toBe("LLM Leaderboard · jomcgi.dev");
  expect(
    head.querySelector('link[rel="canonical"]')?.getAttribute("href"),
  ).toBe("https://jomcgi.dev/llm-leaderboard");
  expect(meta("og:url")).toBe("https://jomcgi.dev/llm-leaderboard");
  expect(meta("og:type")).toBe("website");
  expect(meta("og:site_name")).toBe("Joe McGinley");
  expect(meta("twitter:card")).toBe("summary");
  const redirects = readFileSync("public/_redirects", "utf8")
    .trim()
    .split("\n");
  for (const suffix of ["", "/*"])
    expect(redirects).toContain(
      `/app/llm-leaderboard${suffix} /llm-leaderboard 301`,
    );
});

it("highlights comma-separated links and restores the selection on Back", async () => {
  const ids = leaderboard.models.slice(0, 2).map((m) => m.id);
  window.history.replaceState(
    { kept: true },
    "",
    "/llm-leaderboard?keep=yes&m=" +
      encodeURIComponent(ids.join(",")) +
      "#results",
  );
  const { container } = render(<LeaderboardContent data={leaderboard} />);
  const selected = () => container.querySelectorAll(".lb-model[aria-current]");
  expect(selected()).toHaveLength(2);
  const row = first();
  fireEvent.click(row);
  const dialog = await screen.findByRole("dialog");
  const m = leaderboard.models.find(
    (m) => shortName(m) === dialog.querySelector("h2")?.textContent,
  )!;
  expect(dialog.textContent).toContain(
    "Original rank" + (rank(leaderboard.models).indexOf(m) + 1),
  );
  expect(dialog.textContent).toContain("Hard tasks graded" + m.hard_n);
  for (const task of leaderboard.tasks)
    expect(dialog.textContent).toContain(task.id);
  expect(location.search).toContain("keep=yes");
  expect(location.hash).toBe("#results");
  act(() => history.back());
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(selected()).toHaveLength(2);
  expect(history.state).toEqual({ kept: true });
  expect(document.activeElement).toBe(row);
});
async function openPage(
  load: () => Promise<typeof import("./leaderboard-interactive")>,
  query = "",
) {
  window.history.replaceState(null, "", `/llm-leaderboard${query}`);
  const host = document.createElement("div");
  host.innerHTML = prerender("llm-leaderboard.html");
  document.body.append(host);
  let root: ReturnType<typeof hydrateRoot>;
  onTestFinished(async () => {
    await act(async () => root!.unmount());
    host.remove();
  });
  await act(async () => {
    root = hydrateRoot(
      host,
      <Root>
        <LlmLeaderboardPage load={load} />
      </Root>,
    );
  });
}
const notice = () => screen.queryByText(/^The controls could not load/);
const offlineFirst = () =>
  vi
    .fn(() => import("./leaderboard-interactive"))
    .mockRejectedValueOnce(new Error("offline"));

it("says when a press found no controls, until a press loads them", async () => {
  const load = offlineFirst();
  await openPage(load);
  expect(notice()).toBeNull();
  fireEvent.click(first());
  await waitFor(() =>
    expect(notice()?.closest('[role="status"]')).toBeTruthy(),
  );
  expect(first()).toBeTruthy();
  await act(async () => {
    fireEvent.click(first());
    await load.mock.results[1]!.value;
  });
  expect(notice()).toBeNull();
  // The report is there and the press counted.
  expect(screen.getByRole("dialog")).toBeTruthy();
});

it("drops the message when a hover loads the controls, and shows none for a hover that fails", async () => {
  const load = offlineFirst().mockRejectedValueOnce(new Error("offline"));
  await openPage(load);
  const button = () => first();
  await act(async () => {
    fireEvent.pointerOver(button());
    await load.mock.results[0]!.value.catch(() => {});
  });
  expect(load).toHaveBeenCalledTimes(1);
  expect(notice()).toBeNull();
  fireEvent.click(first());
  await waitFor(() => expect(notice()).toBeTruthy());
  await act(async () => {
    fireEvent.pointerOver(button());
    await load.mock.results[2]!.value;
  });
  expect(notice()).toBeNull();
  expect(first()).toBeTruthy();
});

it("says when the controls of a shared selection did not load", async () => {
  const { id } = leaderboard.models[0]!;
  await openPage(offlineFirst(), `?m=${encodeURIComponent(id)}`);
  await waitFor(() => expect(notice()).toBeTruthy());
});
