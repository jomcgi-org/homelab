import { act, fireEvent, render, screen } from "@testing-library/react";
import axe from "axe-core";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Theme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral/built";
import { ChatReplay, type TranscriptLoader } from "./ChatReplay";
import {
  MAX_DELAY_MS,
  MAX_SPEAKER_LENGTH,
  MAX_TEXT_LENGTH,
  MAX_TURNS,
  parseTranscript,
} from "./chat-replay-transcript";

// An invented exchange for these tests only. It is not a recording, and the
// site publishes no transcript (HOME-397).
const fixture = () => ({
  version: 1,
  turns: [
    { speaker: "Player", text: "What does the test creature do?", delayMs: 0 },
    {
      speaker: "Grimoire",
      text: "It is a made-up creature for this test.",
      delayMs: 500,
    },
    { speaker: "Player", text: "Thanks.", delayMs: 300 },
  ],
});
const SRC = "/grimoire/replay-v1.json";

describe("transcript schema", () => {
  it("accepts speaker labels, display text and relative timings", () => {
    expect(parseTranscript(fixture())).toEqual(fixture());
  });

  it.each(["sessionId", "id", "title", "recordedAt", "model", "systemPrompt"])(
    "rejects the extra file field %s",
    (field) => {
      expect(() => parseTranscript({ ...fixture(), [field]: "x" })).toThrow(
        `not allowed: ${field}`,
      );
    },
  );

  it.each([
    "id",
    "role",
    "citations",
    "toolCalls",
    "prompt",
    "sources",
    "userId",
    "timestamp",
    "html",
  ])("rejects the extra turn field %s", (field) => {
    const file = fixture();
    file.turns[1] = { ...file.turns[1]!, [field]: [] };
    expect(() => parseTranscript(file)).toThrow(
      `turn 2 has a field that is not allowed: ${field}`,
    );
  });

  it.each<[string, (file: ReturnType<typeof fixture>) => unknown]>([
    ["a file that is not an object", () => [fixture()]],
    ["no file", () => null],
    ["another version", (file) => ({ ...file, version: 2 })],
    ["a version as text", (file) => ({ ...file, version: "1" })],
    ["no version", ({ turns }) => ({ turns })],
    ["no turns", (file) => ({ ...file, turns: [] })],
    ["turns that are not a list", (file) => ({ ...file, turns: {} })],
    [
      "too many turns",
      (file) => ({
        ...file,
        turns: Array.from({ length: MAX_TURNS + 1 }, () => file.turns[0]),
      }),
    ],
    ["a turn that is text", (file) => ({ ...file, turns: ["hello"] })],
    [
      "a turn with no text",
      (file) => ({ ...file, turns: [{ speaker: "Player", delayMs: 0 }] }),
    ],
    [
      "blank text",
      (file) => ({
        ...file,
        turns: [{ speaker: "Player", text: "  ", delayMs: 0 }],
      }),
    ],
    [
      "text that is not a string",
      (file) => ({
        ...file,
        turns: [{ speaker: "Player", text: { html: "x" }, delayMs: 0 }],
      }),
    ],
    [
      "text that is too long",
      (file) => ({
        ...file,
        turns: [
          {
            speaker: "Player",
            text: "x".repeat(MAX_TEXT_LENGTH + 1),
            delayMs: 0,
          },
        ],
      }),
    ],
    [
      "a speaker that is too long",
      (file) => ({
        ...file,
        turns: [
          {
            speaker: "x".repeat(MAX_SPEAKER_LENGTH + 1),
            text: "Hello.",
            delayMs: 0,
          },
        ],
      }),
    ],
    [
      "a negative delay",
      (file) => ({
        ...file,
        turns: [{ speaker: "Player", text: "Hello.", delayMs: -1 }],
      }),
    ],
    [
      "a fractional delay",
      (file) => ({
        ...file,
        turns: [{ speaker: "Player", text: "Hello.", delayMs: 0.5 }],
      }),
    ],
    [
      "a delay as clock time",
      (file) => ({
        ...file,
        turns: [{ speaker: "Player", text: "Hello.", delayMs: "12:00" }],
      }),
    ],
    [
      "a delay that is too long",
      (file) => ({
        ...file,
        turns: [
          { speaker: "Player", text: "Hello.", delayMs: MAX_DELAY_MS + 1 },
        ],
      }),
    ],
  ])("rejects %s", (_name, change) => {
    expect(() => parseTranscript(change(fixture()))).toThrow();
  });
});

function player(
  load: TranscriptLoader = vi.fn(async (_src: string) => fixture() as unknown),
) {
  const view = render(
    <Theme theme={neutralTheme}>
      <ChatReplay src={SRC} label="Recorded chat" load={load} />
    </Theme>,
  );
  return view;
}

const press = (name: string) =>
  act(async () => {
    fireEvent.click(screen.getByRole("button", { name }));
  });
const wait = (ms: number) =>
  act(async () => {
    vi.advanceTimersByTime(ms);
  });
const turns = () =>
  screen.queryAllByRole("article").map((turn) => turn.textContent);
// React schedules the next turn after each one shows, so step turn by turn.
const finish = async () => {
  await wait(0);
  await wait(500);
  await wait(300);
};

describe("replay player", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("asks for the transcript only when the reader presses Play", async () => {
    const load = vi.fn(async (_src: string) => fixture() as unknown);
    player(load);
    const play = screen.getByRole("button", { name: "Play" });
    fireEvent.pointerOver(play);
    fireEvent.focus(play);
    await wait(60_000);
    expect(load).not.toHaveBeenCalled();
    expect(turns()).toEqual([]);
    await press("Play");
    expect(load).toHaveBeenCalledTimes(1);
    expect(load).toHaveBeenCalledWith(SRC);
  });

  it("plays each turn after its own delay, with its speaker label", async () => {
    player();
    await press("Play");
    await wait(0);
    expect(turns()).toHaveLength(1);
    expect(turns()[0]).toContain("What does the test creature do?");
    expect(screen.getByRole("article", { name: "Player" })).toBeTruthy();
    await wait(499);
    expect(turns()).toHaveLength(1);
    await wait(1);
    expect(turns()).toHaveLength(2);
    expect(
      screen.getByRole("article", { name: "Grimoire" }).textContent,
    ).toContain("It is a made-up creature for this test.");
    await wait(300);
    expect(turns()).toHaveLength(3);
    expect(screen.getByText("3 of 3 turns")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Play again" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart" })).toBeNull();
  });

  it("pauses, resumes and restarts without a second request", async () => {
    const load = vi.fn(async (_src: string) => fixture() as unknown);
    player(load);
    await press("Play");
    await wait(0);
    await press("Pause");
    await wait(60_000);
    expect(turns()).toHaveLength(1);
    await press("Resume");
    await wait(500);
    expect(turns()).toHaveLength(2);
    await press("Restart");
    expect(turns()).toEqual([]);
    await finish();
    expect(turns()).toHaveLength(3);
    await press("Play again");
    expect(turns()).toEqual([]);
    await finish();
    expect(turns()).toHaveLength(3);
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("completes with every API offline: one request, for the file", async () => {
    const fetched = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) !== SRC) throw new Error("offline");
      return new Response(JSON.stringify(fixture()));
    });
    vi.stubGlobal("fetch", fetched);
    render(
      <Theme theme={neutralTheme}>
        <ChatReplay src={SRC} label="Recorded chat" />
      </Theme>,
    );
    expect(fetched).not.toHaveBeenCalled();
    await press("Play");
    await finish();
    expect(turns()).toHaveLength(3);
    expect(fetched.mock.calls.map(([input]) => String(input))).toEqual([SRC]);
  });

  it("shows nothing from a file with a field that is not allowed", async () => {
    const load = vi
      .fn<(src: string) => Promise<unknown>>()
      .mockResolvedValueOnce({ ...fixture(), sessionId: "s-1" })
      .mockResolvedValue(fixture());
    player(load);
    await press("Play");
    expect(screen.getByRole("alert").textContent).toContain("could not load");
    expect(turns()).toEqual([]);
    await press("Retry");
    await finish();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(turns()).toHaveLength(3);
  });

  it("offers a retry when the file does not load", async () => {
    const load = vi
      .fn<(src: string) => Promise<unknown>>()
      .mockRejectedValue(new Error("offline"));
    player(load);
    await press("Play");
    expect(screen.getByRole("alert")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  });

  it("shows every turn at once to a reader who asked for less motion", async () => {
    // Astryx reads other media queries through the same function, so answer
    // only the motion query and pass the rest on.
    const real = window.matchMedia.bind(window);
    vi.stubGlobal("matchMedia", (query: string) =>
      query.includes("prefers-reduced-motion")
        ? {
            matches: true,
            media: query,
            addEventListener: () => {},
            removeEventListener: () => {},
          }
        : real(query),
    );
    player();
    await press("Play");
    expect(turns()).toHaveLength(3);
    expect(screen.getByRole("button", { name: "Play again" })).toBeTruthy();
  });

  it("says a replay is coming, with no control and no request, when no transcript is approved", async () => {
    const load = vi.fn(async (_src: string) => fixture() as unknown);
    render(
      <Theme theme={neutralTheme}>
        <ChatReplay src={null} label="Recorded chat" load={load} />
      </Theme>,
    );
    expect(
      screen.getByRole("heading", { level: 2, name: "Replay coming soon" }),
    ).toBeTruthy();
    expect(screen.queryAllByRole("button")).toEqual([]);
    await wait(60_000);
    expect(load).not.toHaveBeenCalled();
    expect(fetch).not.toHaveBeenCalled();
  });
});

it("has no axe violations while it plays", async () => {
  const { container } = player();
  await press("Play");
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 20));
  });
  expect(turns()).toHaveLength(1);
  const results = await axe.run(container, {
    rules: { "color-contrast": { enabled: false } },
  });
  expect(results.violations.map((violation) => violation.id)).toEqual([]);
});
