import { render } from "@testing-library/react";
import { expect, it } from "vitest";
import { Prose, ProseLinksProvider } from "../components/Prose";
import { factoryLinks } from "./links";

const repository = "https://github.com/jomcgi-org/homelab";
const show = (
  text: string,
  issue = (_key: string) => "/factory/issues/any" as string | undefined,
) =>
  render(
    <ProseLinksProvider value={factoryLinks(issue)}>
      <Prose text={text} />
    </ProseLinksProvider>,
  ).container;
const anchors = (container: HTMLElement) =>
  [...container.querySelectorAll("a")].map((a) => [
    a.textContent,
    a.getAttribute("href"),
  ]);

it("keeps a link inside this repository", () => {
  const container = show(
    [
      `[${repository}/pull/8890 for HOME-1](${repository}/pull/8890)`,
      `[out](${repository}/../../other/repo) ${repository}/../../other/repo`,
      `[escaped](${repository}/%2e%2e/%2e%2e/other/repo)`,
      `The repository is ${repository}/.`,
    ].join("\n\n"),
  );
  expect(container.querySelectorAll("a a")).toHaveLength(0);
  expect(anchors(container)).toEqual([
    [`${repository}/pull/8890 for HOME-1`, `${repository}/pull/8890`],
  ]);
  // An address that leaves the repository, or names nothing in it, is text.
  expect(container.textContent).toContain(`out ${repository}/../../other/repo`);
  expect(container.textContent).toContain(`The repository is ${repository}/.`);
});

it("links an issue key only when the snapshot holds that issue", () => {
  const container = show(
    "See HOME-12 and HOME-13. `HOME-12` stays code. [HOME-12 note](https://example.invalid/x)",
    (key) => (key === "HOME-12" ? "/factory/issues/HOME-12" : undefined),
  );
  // The text of a link to elsewhere stays, and its key still links.
  expect(anchors(container)).toEqual([
    ["HOME-12", "/factory/issues/HOME-12"],
    ["HOME-12", "/factory/issues/HOME-12"],
  ]);
  expect(container.querySelector("code a")).toBeNull();
  expect(container.textContent).toContain("HOME-12 note");
});

it("shortens a bare repository address", () => {
  const container = show(
    `Tracked in ${repository}/issues/8001. Pushed [\`abc1234\` on HOME-9](${repository}/commit/abc1234def). See ${repository}/commit/0123456789abcdef and https://example.invalid/x`,
  );
  expect(anchors(container)).toEqual([
    ["#8001", `${repository}/issues/8001`],
    // No anchor inside an anchor: the key in the link text stays text.
    ["abc1234 on HOME-9", `${repository}/commit/abc1234def`],
    ["0123456789", `${repository}/commit/0123456789abcdef`],
  ]);
  expect(container.querySelector("a code")?.textContent).toBe("abc1234");
  expect(container.textContent).toContain("https://example.invalid/x");
});
