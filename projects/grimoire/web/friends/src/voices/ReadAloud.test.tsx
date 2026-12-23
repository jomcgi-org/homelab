import { act, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionEventView } from "../api/schema";
import { ids } from "../test/fixtures";
import { event } from "../test/fixtures/session";
import { voices } from "../test/fixtures/turns";
import { renderPanel } from "../turns/renderPanel";
import { ReadAloud, type ReadAloudProps } from "./ReadAloud";

/** A stand-in for the browser's speech queue: records what was asked of it. */
class Utterance {
  rate = 1;
  pitch = 1;
  lang = "";
  onend: (() => void) | null = null;
  onerror: ((event: { error: string }) => void) | null = null;
  constructor(readonly text: string) {}
}
let spoken: Utterance[];
/** How often the page unlocked speech with an empty utterance. */
let unlocks: number;
let cancel: ReturnType<typeof vi.fn>;

function installSpeech() {
  spoken = [];
  unlocks = 0;
  let speaking = false;
  cancel = vi.fn(() => {
    speaking = false;
  });
  vi.stubGlobal("SpeechSynthesisUtterance", Utterance);
  vi.stubGlobal("speechSynthesis", {
    getVoices: () => [],
    get speaking() {
      return speaking;
    },
    speak(utterance: Utterance) {
      if (!utterance.text) {
        unlocks += 1;
        return;
      }
      speaking = true;
      spoken.push(utterance);
    },
    cancel,
  });
}
const said = () => spoken.map((utterance) => utterance.text);
/** The shared Astryx live regions, which outlive a test. */
const regions = () => [
  ...document.querySelectorAll("[data-astryx-live-region]"),
];
const announced = () =>
  regions()
    .map((region) => region.textContent)
    .join("");

type User = ReturnType<typeof renderPanel>["user"];
const STORED = `grimoire:read-aloud:${ids.owned}`;
const narration = (text: string, overrides: Partial<SessionEventView> = {}) =>
  event({ kind: "narration", body: { text }, ...overrides });
const history = [narration("Rain hammers the shutters.")];

function open(props: Partial<ReadAloudProps> = {}) {
  const panel = (events: SessionEventView[]) => (
    <ReadAloud
      campaignId={ids.owned}
      role="dm"
      characterId={null}
      events={events}
      voices={voices}
      {...props}
    />
  );
  const view = renderPanel(panel(props.events ?? history));
  return {
    ...view,
    receive: (events: SessionEventView[]) =>
      act(() => view.rerender(panel(events))),
  };
}
const box = (name: string) =>
  screen.getByRole("checkbox", { name }) as HTMLInputElement;

beforeEach(() => {
  window.localStorage.clear();
  for (const region of regions()) region.textContent = "";
});
afterEach(() => vi.unstubAllGlobals());

describe("ReadAloud", () => {
  it("hides its controls where the browser cannot speak", () => {
    open();
    expect(screen.queryByRole("region", { name: "Read aloud" })).toBeNull();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("reads narration by default for the DM and not for a player", () => {
    installSpeech();
    open();
    expect(box("Read DM narration").checked).toBe(true);
    expect(
      screen.queryByRole("checkbox", {
        name: "Read my reveals and private narration",
      }),
    ).toBeNull();
  });

  it("offers a player both choices, off until chosen", () => {
    installSpeech();
    open({ role: "player", characterId: ids.mira });
    expect(box("Read DM narration").checked).toBe(false);
    expect(box("Read my reveals and private narration").checked).toBe(false);
  });

  it("stays silent for the history already on screen", () => {
    installSpeech();
    open();
    expect(spoken).toHaveLength(0);
  });

  it("speaks narration that arrives later, with the speaker's saved voice", () => {
    installSpeech();
    const { receive } = open();
    receive([
      ...history,
      narration("The cellar door creaks.", {
        body: { text: "The cellar door creaks.", speaker_key: "Innkeeper" },
      }),
    ]);
    expect(said()).toEqual(["The cellar door creaks."]);
    expect(spoken[0]!.rate).toBe(1.2);
  });

  it("falls back to the narrator's voice for an unknown speaker", () => {
    installSpeech();
    const { receive } = open();
    receive([...history, narration("A bell tolls.")]);
    expect(spoken[0]!.rate).toBe(0.9);
    expect(spoken[0]!.lang).toBe("en-GB");
  });

  it("does not speak when narration is turned off, and remembers the choice", async () => {
    installSpeech();
    const { user, receive } = open();
    await user.click(box("Read DM narration"));
    expect(cancel).toHaveBeenCalled();
    receive([...history, narration("A bell tolls.")]);
    expect(spoken).toHaveLength(0);
    expect(JSON.parse(window.localStorage.getItem(STORED)!)).toEqual({
      narration: false,
      reveals: false,
    });
  });

  it("restores the choices saved on this device for this campaign", () => {
    installSpeech();
    window.localStorage.setItem(
      STORED,
      JSON.stringify({ narration: true, reveals: true }),
    );
    open({ role: "player", characterId: ids.mira });
    expect(box("Read DM narration").checked).toBe(true);
    expect(box("Read my reveals and private narration").checked).toBe(true);
  });

  it("reads a player's private narration only when they opt in", async () => {
    installSpeech();
    const whisper = narration("Only you hear the whisper.", {
      audience: "pcs",
      audience_pc_ids: [ids.mira],
    });
    const { user, receive } = open({ role: "player", characterId: ids.mira });
    receive([...history, whisper]);
    expect(spoken).toHaveLength(0);
    await user.click(box("Read my reveals and private narration"));
    receive([
      ...history,
      whisper,
      narration("And again.", { audience: "pcs", audience_pc_ids: [ids.mira] }),
    ]);
    await waitFor(() => expect(said()).toEqual(["And again."]));
  });

  it("stops what plays only when the viewer turns that choice off", async () => {
    installSpeech();
    window.localStorage.setItem(
      STORED,
      JSON.stringify({ narration: true, reveals: true }),
    );
    const { user, receive } = open({ role: "player", characterId: ids.mira });
    receive([
      ...history,
      narration("Only you hear the whisper.", {
        audience: "pcs",
        audience_pc_ids: [ids.mira],
      }),
    ]);
    cancel.mockClear();
    await user.click(box("Read DM narration"));
    expect(cancel).not.toHaveBeenCalled();
    await user.click(box("Read my reveals and private narration"));
    expect(cancel).toHaveBeenCalledOnce();
  });

  it("asks for a click when the browser refuses to speak, then speaks", async () => {
    installSpeech();
    const { user, receive } = open();
    const sound = () => screen.queryByRole("button", { name: "Turn on sound" });
    receive([...history, narration("A bell tolls.")]);
    expect(sound()).toBeNull();
    act(() => spoken[0]!.onerror!({ error: "not-allowed" }));
    await user.click(screen.getByRole("button", { name: "Turn on sound" }));
    expect(sound()).toBeNull();
    await waitFor(() =>
      expect(said()).toEqual(["A bell tolls.", "A bell tolls."]),
    );
  });

  it("tells a screen reader that speech waits, and only then", async () => {
    installSpeech();
    const { receive } = open();
    receive([...history, narration("A bell tolls.")]);
    // The regions show a message in the next frame.
    await new Promise((frame) => requestAnimationFrame(frame));
    expect(announced()).toBe("");
    act(() => spoken[0]!.onerror!({ error: "not-allowed" }));
    await waitFor(() =>
      expect(announced()).toBe("Read aloud is waiting for you"),
    );
  });

  it("listens for another key when the first one did not unlock speech", async () => {
    installSpeech();
    const { user, receive } = open();
    await user.keyboard("{Escape}");
    expect(unlocks).toBe(1);
    receive([...history, narration("A bell tolls.")]);
    await waitFor(() => expect(said()).toHaveLength(1));
    act(() => spoken[0]!.onerror!({ error: "not-allowed" }));
    await user.keyboard("a");
    expect(unlocks).toBe(2);
    await waitFor(() => expect(said()).toHaveLength(2));
  });

  it("unlocks speech for a player who listens to reveals only", async () => {
    installSpeech();
    window.localStorage.setItem(
      STORED,
      JSON.stringify({ narration: false, reveals: true }),
    );
    const { user } = open({ role: "player", characterId: ids.mira });
    await user.click(document.body);
    expect(unlocks).toBe(1);
  });

  it.each([
    ["click", (user: User) => user.click(document.body)],
    ["key press", (user: User) => user.keyboard("a")],
  ])("unlocks speech with the first %s on the page", async (_, press) => {
    installSpeech();
    const { user } = open();
    expect(unlocks).toBe(0);
    await press(user);
    expect(unlocks).toBe(1);
    await press(user);
    expect(unlocks).toBe(1);
  });

  it("leaves the browser alone until the viewer turns a choice on", async () => {
    installSpeech();
    const { user } = open({ role: "player", characterId: ids.mira });
    await user.click(document.body);
    expect(unlocks).toBe(0);
    await user.click(box("Read DM narration"));
    expect(unlocks).toBe(1);
  });

  it("stops reading a reveal that the DM takes back", () => {
    installSpeech();
    window.localStorage.setItem(
      STORED,
      JSON.stringify({ narration: false, reveals: true }),
    );
    const { receive } = open({ role: "player", characterId: ids.mira });
    const reveal = event({
      kind: "reveal",
      audience: "pcs",
      audience_pc_ids: [ids.mira],
      body: { reveals: [{ entity_id: "npc", name: "The Pale Warden" }] },
    });
    receive([...history, reveal]);
    expect(said()).toEqual(["The Pale Warden"]);
    cancel.mockClear();
    receive([...history, reveal]);
    expect(cancel).not.toHaveBeenCalled();
    receive([
      ...history,
      { ...reveal, body: null, retracted_at: "2026-11-10T19:30:00Z" },
    ]);
    expect(cancel).toHaveBeenCalledOnce();
  });

  it("never speaks a retracted event", () => {
    installSpeech();
    const { receive } = open();
    receive([
      ...history,
      narration("Struck from the record.", {
        retracted_at: "2026-11-10T19:30:00Z",
      }),
    ]);
    expect(spoken).toHaveLength(0);
  });

  it("stops speech on request, and only while something is playing", async () => {
    installSpeech();
    const { user, receive } = open();
    const stop = () =>
      screen.getByRole("button", {
        name: "Stop read-aloud",
      }) as HTMLButtonElement;
    const idle = () =>
      stop().disabled || stop().getAttribute("aria-disabled") === "true";
    expect(idle()).toBe(true);
    receive([...history, narration("A bell tolls.")]);
    expect(idle()).toBe(false);
    cancel.mockClear();
    await user.click(stop());
    expect(cancel).toHaveBeenCalledOnce();
    expect(idle()).toBe(true);
  });

  it("stops speaking when the session screen lets go of it", () => {
    installSpeech();
    const { receive, rerender } = open();
    receive([...history, narration("A bell tolls.")]);
    cancel.mockClear();
    act(() => rerender(null));
    expect(cancel).toHaveBeenCalled();
  });
});
