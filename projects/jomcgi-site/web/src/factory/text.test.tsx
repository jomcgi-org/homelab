import { render } from "@testing-library/react";
import { expect, it } from "vitest";
import {
  axisLabel,
  elapsed,
  firstPassSentence,
  formatClock,
  formatDay,
  formatInstant,
  median,
  mergeSentence,
  roundsSentence,
  shippedSentence,
  weekSentence,
  sessionLabel,
  tallyCounts,
  tallyHours,
  weeksAfter,
} from "./data";
import { excerpt, IssueLinksProvider, Text } from "./Text";

it("renders the Markdown subset as elements and keeps HTML as text", () => {
  const { container } = render(
    <Text
      text={[
        "**Problem.** Run `ci lint` on *each* change.",
        "1. First",
        "   - nested <script>alert(1)</script>",
        "2. Second",
        "",
        "```",
        "**not bold**",
        "```",
      ].join("\n")}
    />,
  );
  expect(container.querySelector("strong")?.textContent).toBe("Problem.");
  expect(container.querySelector("code")?.textContent).toBe("ci lint");
  expect(container.querySelector("em")?.textContent).toBe("each");
  expect(container.querySelectorAll("ol > li")).toHaveLength(2);
  expect(container.querySelector("ol ul li")?.textContent).toBe(
    "nested <script>alert(1)</script>",
  );
  expect(container.querySelector("pre")?.textContent).toBe("**not bold**");
  expect(container.querySelector("script")).toBeNull();
});

it("links only this repository and keeps other link text", () => {
  const { container } = render(
    <Text text="[a](https://github.com/jomcgi-org/homelab/pull/1) [b](https://example.invalid/x) [c](javascript:alert(1))" />,
  );
  expect(
    [...container.querySelectorAll("a")].map((a) => a.getAttribute("href")),
  ).toEqual(["https://github.com/jomcgi-org/homelab/pull/1"]);
  expect(container.textContent).toBe("a b [c](javascript:alert(1))");
});

it("ends a list at a code fence or a heading", () => {
  const { container } = render(
    <Text
      text={["- one", "```", "code", "```", "- two", "## Next"].join("\n")}
    />,
  );
  expect(container.querySelectorAll("ul")).toHaveLength(2);
  expect(container.querySelector("pre")?.textContent).toBe("code");
  expect(container.querySelector(".text-heading")?.textContent).toBe("Next");
});

it("reads a long run of brackets in linear time", () => {
  // An unbounded link pattern took seconds on input like this.
  const started = performance.now();
  const { container } = render(<Text text={"[".repeat(100_000)} />);
  expect(performance.now() - started).toBeLessThan(1_000);
  expect(container.textContent).toHaveLength(100_000);
});

it("reads a long line under a table row in linear time", () => {
  // A divider pattern with adjacent space runs took seconds on this input.
  const started = performance.now();
  const { container } = render(
    <Text text={`Before\n| a |\n${" ".repeat(100_000)}x\n| b |`} />,
  );
  expect(performance.now() - started).toBeLessThan(1_000);
  expect(container.querySelector("table")).toBeNull();
});

it("keeps an anchor free of anchors and inside this repository", () => {
  const repository = "https://github.com/jomcgi-org/homelab";
  const { container } = render(
    <IssueLinksProvider value={() => "/factory/issues/any"}>
      <Text
        text={[
          `[${repository}/pull/8890 for HOME-1](${repository}/pull/8890)`,
          `[out](${repository}/../../other/repo) ${repository}/../../other/repo`,
          `[escaped](${repository}/%2e%2e/%2e%2e/other/repo)`,
          `The repository is ${repository}/.`,
        ].join("\n\n")}
      />
    </IssueLinksProvider>,
  );
  expect(container.querySelectorAll("a a")).toHaveLength(0);
  expect(
    [...container.querySelectorAll("a")].map((a) => [
      a.textContent,
      a.getAttribute("href"),
    ]),
  ).toEqual([
    [`${repository}/pull/8890 for HOME-1`, `${repository}/pull/8890`],
  ]);
  // An address that leaves the repository, or names nothing in it, is text.
  expect(container.textContent).toContain(`out ${repository}/../../other/repo`);
  expect(container.textContent).toContain(`The repository is ${repository}/.`);
});

it("tallies durations and counts into fixed columns", () => {
  expect(tallyHours([0.5, 6, 23.9, 24, 500]).map(({ value }) => value)).toEqual(
    [1, 1, 1, 1, 0, 1],
  );
  expect(tallyCounts([1, 3, 3])).toEqual([
    { label: "1", value: 1 },
    { label: "2", value: 0 },
    { label: "3", value: 2 },
  ]);
  expect(tallyCounts([2, 12]).at(-1)).toEqual({ label: "8+", value: 1 });
  expect(tallyCounts([])).toEqual([]);
  expect(median([3, 1, 2])).toBe(2);
  expect(median([1, 2, 3, 4])).toBe(2.5);
  expect(median([])).toBeUndefined();
});

it("shortens dates, instants and generated session ids", () => {
  expect(axisLabel("Week of 2026-11-09")).toBe("9 Nov");
  expect(axisLabel("PR #8430")).toBe("PR #8430");
  expect(formatInstant("2026-11-20T04:31:59.348Z")).toBe(
    "20 Nov 2026, 04:31 UTC",
  );
  expect(formatInstant("soon")).toBe("soon");
  expect(sessionLabel(`session-${"ab12".repeat(16)}`)).toBe("ab12ab12");
  expect(sessionLabel("demo-build")).toBe("demo-build");
});

it("writes one sentence for each measure, or none without data", () => {
  expect(shippedSentence(150, 266)).toBe("150 of 266 issues shipped.");
  expect(shippedSentence(0, 0)).toBeUndefined();
  const weeks = [
    { label: "Week of 2026-11-09", value: 18 },
    { label: "Week of 2026-11-16", value: 135 },
  ];
  expect(weekSentence(weeks)).toBe(
    "135 issues merged in the week of 16 Nov, after 18 the week before.",
  );
  expect(weekSentence(weeks.slice(1))).toBe(
    "135 issues merged in the week of 16 Nov.",
  );
  expect(weekSentence([{ label: "Week of 2026-11-16", value: 1 }])).toBe(
    "1 issue merged in the week of 16 Nov.",
  );
  expect(weekSentence([])).toBeUndefined();
  expect(mergeSentence([6])).toBe("Half of the issues merge within 6 hours.");
  expect(mergeSentence([1])).toBe("Half of the issues merge within 1 hour.");
  expect(mergeSentence([72])).toBe("Half of the issues merge within 3 days.");
  expect(mergeSentence([])).toBeUndefined();
  expect(roundsSentence([1])).toBe("A typical PR takes 1 review round.");
  expect(roundsSentence([2, 7, 5])).toBe("A typical PR takes 5 review rounds.");
  expect(firstPassSentence(weeks)).toBe(
    "135% of PRs passed review the first time in the week of 16 Nov.",
  );
  expect(firstPassSentence([])).toBeUndefined();
});

it("renders a table, tasks, a rule and a record line", () => {
  const { container } = render(
    <Text
      text={[
        "Evidence:",
        "| Done when | Evidence |",
        "|---|---|",
        "| A `job` runs | Passed \\| twice |",
        "| Short row |",
        "",
        "- [ ] open task",
        "- [x] done task",
        "",
        "---",
        "",
        '{"lesson":"kept **as** text"}',
      ].join("\n")}
    />,
  );
  const text = (selector: string) =>
    [...container.querySelectorAll(selector)].map((node) => node.textContent);
  expect(text("p")).toEqual(["Evidence:"]);
  expect(text("thead th")).toEqual(["Done when", "Evidence"]);
  expect(text("tbody td")).toEqual([
    "A job runs",
    "Passed | twice",
    "Short row",
    "",
  ]);
  expect(container.querySelector("td code")?.textContent).toBe("job");
  expect(
    [...container.querySelectorAll("li.task")].map((item) => [
      item.getAttribute("data-done"),
      item.querySelector("[role='img']")?.getAttribute("aria-label"),
      item.textContent,
    ]),
  ).toEqual([
    ["false", "Not done", "open task"],
    ["true", "Done", "done task"],
  ]);
  expect(container.querySelectorAll("hr")).toHaveLength(1);
  // A record an agent wrote for a tool stays exactly as written.
  expect(text("pre")).toEqual(['{"lesson":"kept **as** text"}']);
});

it("links an issue key only when the snapshot holds that issue", () => {
  const { container } = render(
    <IssueLinksProvider
      value={(key) =>
        key === "HOME-12" ? "/factory/issues/HOME-12" : undefined
      }
    >
      <Text text="See HOME-12 and HOME-13. `HOME-12` stays code. [HOME-12 note](https://example.invalid/x)" />
    </IssueLinksProvider>,
  );
  expect(
    [...container.querySelectorAll("a")].map((a) => [
      a.textContent,
      a.getAttribute("href"),
    ]),
  ).toEqual([
    ["HOME-12", "/factory/issues/HOME-12"],
    ["HOME-12", "/factory/issues/HOME-12"],
  ]);
  expect(container.querySelector("code a")).toBeNull();
  expect(container.textContent).toBe(
    "See HOME-12 and HOME-13. HOME-12 stays code. HOME-12 note",
  );
});

it("shortens a bare repository address and formats the text of a link", () => {
  const repository = "https://github.com/jomcgi-org/homelab";
  const { container } = render(
    <IssueLinksProvider value={() => "/factory/issues/any"}>
      <Text
        text={`Tracked in ${repository}/issues/8001. Pushed [\`abc1234\` on HOME-9](${repository}/commit/abc1234def). See ${repository}/commit/0123456789abcdef and https://example.invalid/x`}
      />
    </IssueLinksProvider>,
  );
  expect(
    [...container.querySelectorAll("a")].map((a) => [
      a.textContent,
      a.getAttribute("href"),
    ]),
  ).toEqual([
    ["#8001", `${repository}/issues/8001`],
    // No anchor inside an anchor: the key in the link text stays text.
    ["abc1234 on HOME-9", `${repository}/commit/abc1234def`],
    ["0123456789", `${repository}/commit/0123456789abcdef`],
  ]);
  expect(container.querySelector("a code")?.textContent).toBe("abc1234");
  expect(container.textContent).toContain("https://example.invalid/x");
});

it("takes the first line of a turn as plain words", () => {
  expect(
    excerpt(
      '\n{"record":1}\n## Pushed [`abc` on `main`](https://example.invalid) **now**\nMore.',
    ),
  ).toBe("Pushed abc on main now");
  expect(excerpt("word ".repeat(100), 20)).toBe("word word word word…");
  expect(excerpt("")).toBe("");
});

it("states days, clock times, elapsed time and the weeks after a series", () => {
  expect(formatDay("2026-11-29T23:07:04Z")).toBe("29 Nov 2026");
  expect(formatDay("soon")).toBe("soon");
  expect(formatClock("2026-11-28T14:28:51Z")).toBe("28 Nov, 14:28 UTC");
  expect(elapsed("2026-11-28T09:09:26Z", "2026-11-29T23:07:04Z")).toBe(
    "38 hours",
  );
  expect(elapsed("2026-11-01T00:00:00Z", "2026-11-04T12:00:00Z")).toBe(
    "3.5 days",
  );
  expect(elapsed("2026-11-01T00:00:00Z", "2026-11-01T00:20:00Z")).toBe(
    "20 minutes",
  );
  expect(elapsed("2026-11-02T00:00:00Z", "2026-11-01T00:00:00Z")).toBe(
    undefined,
  );
  expect(weeksAfter([{ label: "Week of 2026-11-23", value: 44 }], 2)).toEqual([
    "30 Nov",
    "7 Dec",
  ]);
  expect(weeksAfter([{ label: "PR 1", value: 1 }], 2)).toEqual([]);
  expect(weeksAfter([], 2)).toEqual([]);
});
