import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Theme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral/built";
import { GrimoireChatPage } from "./grimoire-chat-page";
import { GrimoirePage } from "./grimoire-page";
import { REPLAY_TRANSCRIPT } from "./grimoire-data";
import { SECTIONS, built } from "./sections";

const page = (node: React.ReactNode) =>
  render(<Theme theme={neutralTheme}>{node}</Theme>);

describe("Grimoire landing", () => {
  it("links the replay on this site and the gated library on the live host", () => {
    page(<GrimoirePage />);
    const nav = screen.getByRole("navigation", { name: "Grimoire" });
    expect(
      within(nav)
        .getAllByRole("link")
        .map((link) => [link.textContent, link.getAttribute("href")]),
    ).toEqual([
      ["Watch a recorded chat", "/grimoire/chat"],
      ["Browse the library", "https://grimoire.jomcgi.dev/library"],
      ["Explore the world", "https://grimoire.jomcgi.dev/library/world"],
    ]);
  });

  it("shows the pitch and the invented demo, with no image and no request", () => {
    const { container } = page(<GrimoirePage />);
    expect(
      screen.getByRole("heading", { level: 1, name: "Grimoire" }),
    ).toBeTruthy();
    expect(screen.getAllByRole("heading", { level: 3 })).toHaveLength(3);
    expect(container.textContent).toContain("made up for this demo");
    // The hub story's scanned page and its extracted text stay out.
    expect(container.querySelectorAll("img, picture, canvas")).toHaveLength(0);
    expect(fetch).not.toHaveBeenCalled();
  });

  it("is not built or linked until the section goes live", () => {
    const section = SECTIONS.find(({ name }) => name === "Grimoire")!;
    expect(section.live).toBe(false);
    expect(section.entries).toEqual(["grimoire.html", "grimoire/chat.html"]);
    for (const entry of section.entries!) expect(built(entry)).toBe(false);
  });
});

describe("Grimoire chat", () => {
  it("publishes no transcript: the page says a replay is coming", () => {
    // An approved transcript is a same-origin, versioned JSON file. Until
    // Joe approves one, the address is null and the page has no Play.
    expect(REPLAY_TRANSCRIPT).toBeNull();
    page(<GrimoireChatPage />);
    expect(
      screen.getByRole("heading", { level: 1, name: "Ask the Grimoire" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("heading", { level: 2, name: "Replay coming soon" }),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Play" })).toBeNull();
    expect(fetch).not.toHaveBeenCalled();
  });

  it("offers Play, and still makes no request, once a transcript is set", () => {
    page(<GrimoireChatPage transcript="/grimoire/replay-v1.json" />);
    expect(screen.getByRole("button", { name: "Play" })).toBeTruthy();
    expect(screen.queryByText("Replay coming soon")).toBeNull();
    expect(fetch).not.toHaveBeenCalled();
  });
});
