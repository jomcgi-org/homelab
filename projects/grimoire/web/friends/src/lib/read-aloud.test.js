import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  FREE_LABEL,
  createEventReader,
  createSpeaker,
  loadReadAloudSettings,
  presetSpeakers,
  readAloudDefaults,
  resolveVoice,
  saveReadAloudSettings,
  speechParts,
  voicePreset,
} from "./read-aloud.js";

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

const narration = (id, seq, extra = {}) => ({
  id,
  seq,
  kind: "narration",
  audience: "table",
  body: { text: id },
  ...extra,
});
const reveal = (id, seq, extra = {}) => ({
  id,
  seq,
  kind: "reveal",
  audience: "pcs",
  audience_pc_ids: ["pc-a"],
  body: {
    reveals: [
      {
        entity_id: "npc",
        name: "Mara",
        entity: { name: "Mara", revealed_details: { clue: "Silver compass" } },
      },
    ],
  },
  ...extra,
});

/**
 * A browser speech engine. `refuses` is how it answers before a user gesture:
 * Chromium sends an error event, iOS ignores the call.
 */
function device({ voices = [], refuses = null } = {}) {
  const listeners = new Map();
  let current;
  let gesture = refuses === null;
  const synth = {
    getVoices: vi.fn(() => voices),
    get speaking() {
      return current !== undefined;
    },
    speak: vi.fn((utterance) => {
      expect(current).toBeUndefined();
      if (!gesture) {
        if (refuses === "error") utterance.onerror?.({ error: "not-allowed" });
        return;
      }
      if (utterance.text) current = utterance;
    }),
    cancel: vi.fn(() => {
      const cut = current;
      current = undefined;
      cut?.onerror({ error: "interrupted" });
    }),
    addEventListener: vi.fn((name, fn) => listeners.set(name, fn)),
    removeEventListener: vi.fn((name) => listeners.delete(name)),
  };
  const micPauser = { pause: vi.fn(), resume: vi.fn() };
  const blocked = vi.fn();
  const speaker = createSpeaker({
    onBlockedChange: blocked,
    synth,
    Utterance: class {
      constructor(text) {
        this.text = text;
      }
    },
    micPauser,
  });
  return {
    synth,
    speaker,
    micPauser,
    blocked,
    listeners,
    said: () => synth.speak.mock.calls.map(([u]) => u.text),
    start: () => current.onstart(),
    finish(error = false) {
      const utterance = current;
      current = undefined;
      utterance[error ? "onerror" : "onend"]();
    },
    fail(error) {
      const utterance = current;
      current = undefined;
      utterance.onerror({ error });
    },
    click() {
      gesture = true;
      speaker.unlock();
    },
  };
}
const items = (...events) =>
  events.map((event) => ({ event, text: event.body.text || event.id }));

describe("read-aloud queue", () => {
  it("speaks a delivery in seq order with no overlap and advances after errors", () => {
    const d = device();
    d.speaker.deliver(
      items(
        narration("third", 3),
        narration("first", 1),
        narration("second", 2),
      ),
    );
    expect(d.synth.speak.mock.calls.map(([u]) => u.text)).toEqual(["first"]);
    d.finish();
    d.finish(true);
    d.finish();
    expect(d.synth.speak.mock.calls.map(([u]) => u.text)).toEqual([
      "first",
      "second",
      "third",
    ]);
    expect(d.micPauser.pause).toHaveBeenCalledTimes(1);
    expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
  });
  it("new narration cancels earlier current and queued speech, ignoring stale callbacks", () => {
    const d = device();
    d.speaker.deliver(items(reveal("old-current", 1), reveal("old-queued", 2)));
    const old = d.synth.speak.mock.calls[0][0];
    d.speaker.deliver(
      items(narration("new-first", 3), narration("new-second", 4)),
    );
    old.onend();
    old.onerror();
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
    // Still one run: "Stop read-aloud" must work during the gap.
    expect(d.micPauser.resume).not.toHaveBeenCalled();
    vi.advanceTimersByTime(249);
    expect(d.synth.speak).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(1);
    d.finish();
    d.finish();
    expect(d.synth.speak.mock.calls.map(([u]) => u.text)).toEqual([
      "old-current",
      "new-first",
      "new-second",
    ]);
    expect(d.micPauser.pause).toHaveBeenCalledTimes(1);
    expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
  });
  it("stops in the gap before new narration", () => {
    const d = device();
    d.speaker.deliver(items(reveal("old", 1)));
    d.speaker.deliver(items(narration("new", 2)));
    d.speaker.stop();
    vi.advanceTimersByTime(60_000);
    expect(d.said()).toEqual(["old"]);
    expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
  });
  it("lets a new reveal wait for the one that plays", () => {
    const d = device();
    d.speaker.deliver(items(reveal("one", 1)));
    d.speaker.deliver(items(reveal("two", 2)));
    expect(d.said()).toEqual(["one"]);
  });
  it("goes on when speak() throws", () => {
    const d = device();
    d.synth.speak.mockImplementationOnce(() => {
      throw new Error("busy");
    });
    d.speaker.deliver(items(reveal("one", 1), reveal("two", 2)));
    expect(d.said()).toEqual(["one", "two"]);
  });
  it.each(["interrupted", "canceled"])(
    "ends a text that another window %s, and says the next one",
    (error) => {
      const d = device();
      d.speaker.deliver([
        { event: reveal("long", 1), text: "One two three. ".repeat(30) },
        { event: reveal("next", 2), text: "next" },
      ]);
      expect(d.said()).toHaveLength(1);
      d.fail(error);
      expect(d.said().slice(1)).toEqual(["next"]);
    },
  );
  it("says the rest of a text after a part that fails", () => {
    const d = device();
    d.speaker.deliver([
      { event: reveal("long", 1), text: "One two three. ".repeat(20) },
    ]);
    d.fail("network");
    expect(d.said()).toHaveLength(2);
  });
  it("stop clears the queue and resumes the mic, dispose removes the voice listener", () => {
    const d = device();
    d.speaker.deliver(items(reveal("current", 1), reveal("queued", 2)));
    const old = d.synth.speak.mock.calls[0][0];
    d.speaker.stop();
    old.onend();
    expect(d.synth.speak).toHaveBeenCalledTimes(1);
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
    expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
    d.speaker.dispose();
    expect(d.listeners.size).toBe(0);
    expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);
  });
  it("speaks long narration in parts that end at sentences", () => {
    const sentence = "The tide turns and the lamps go out one by one.";
    const story = Array(9).fill(sentence).join(" ");
    const d = device();
    d.speaker.speak(narration("story", 1, { body: { text: story } }));
    expect(d.said()).toEqual([`${sentence} ${sentence} ${sentence}`]);
    d.finish();
    d.finish();
    d.finish();
    expect(d.said()).toHaveLength(3);
    expect(d.said().join(" ")).toBe(story);
    expect(d.micPauser.pause).toHaveBeenCalledTimes(1);
    expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
    // A slow voice says less in the same time.
    const slow = [{ speaker_key: "narrator", rate: 0.5 }];
    d.speaker.speak(narration("again", 2, { body: { text: story } }), slow);
    expect(d.said().at(-1)).toBe(sentence);
  });
  it("passes over a part that never ends, and says each part once", () => {
    const d = device();
    d.speaker.deliver(items(reveal("stuck", 1), reveal("next", 2)));
    const stuck = d.synth.speak.mock.calls[0][0];
    d.start();
    vi.advanceTimersByTime(7_000);
    expect(d.said()).toEqual(["stuck"]);
    vi.advanceTimersByTime(1_250);
    expect(d.said()).toEqual(["stuck", "next"]);
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
    stuck.onend();
    expect(d.said()).toEqual(["stuck", "next"]);
    d.finish();
    vi.advanceTimersByTime(60_000);
    expect(d.said()).toEqual(["stuck", "next"]);
    expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
  });
  it("gives each part its own time", () => {
    const d = device();
    d.speaker.deliver([
      { event: reveal("short", 1), text: "short" },
      { event: reveal("long", 2), text: "a ".repeat(75) },
    ]);
    d.start();
    vi.advanceTimersByTime(1_000);
    d.finish();
    d.start();
    vi.advanceTimersByTime(30_000);
    expect(d.synth.cancel).not.toHaveBeenCalled();
  });
  it("passes over a part that the browser loses after speech has worked", () => {
    const d = device();
    d.speaker.deliver(items(reveal("a", 1), reveal("b", 2), reveal("c", 3)));
    d.start();
    d.synth.speak.mockImplementationOnce(() => {});
    d.finish();
    vi.advanceTimersByTime(7_000);
    expect(d.said()).toEqual(["a", "b"]);
    vi.advanceTimersByTime(1_000);
    expect(d.said()).toEqual(["a", "b", "c"]);
    expect(d.blocked).not.toHaveBeenCalled();
  });
  it("allows a part the time that its length and rate need", () => {
    const d = device();
    const text = "a ".repeat(75).trim();
    const fast = [{ speaker_key: "narrator", rate: 2 }];
    d.speaker.deliver([{ event: reveal("long", 1), text }], fast);
    d.start();
    // 2 seconds to start, then 5 seconds and 149 characters at 10 a second.
    vi.advanceTimersByTime(21_800);
    expect(d.synth.cancel).not.toHaveBeenCalled();
    vi.advanceTimersByTime(200);
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
  });
  describe.each(["error", "silence"])(
    "in a browser that refuses with %s",
    (refuses) => {
      function refused() {
        const d = device({ refuses });
        d.speaker.deliver(items(reveal("first", 1), reveal("second", 2)));
        vi.advanceTimersByTime(2_000);
        expect(d.blocked.mock.calls).toEqual([[true]]);
        expect(d.micPauser.resume).toHaveBeenCalledTimes(1);
        return d;
      }
      it("keeps every part until the first click", () => {
        const d = refused();
        d.click();
        expect(d.blocked.mock.calls).toEqual([[true], [false]]);
        // The click cancels an empty utterance, so the gap comes first.
        expect(d.said()).toEqual(["first", ""]);
        vi.advanceTimersByTime(250);
        d.finish();
        expect(d.said()).toEqual(["first", "", "first", "second"]);
      });
      it("keeps only newer narration, and does not try again", () => {
        const d = refused();
        d.speaker.deliver(items(narration("newest", 3)));
        vi.advanceTimersByTime(60_000);
        expect(d.said()).toEqual(["first"]);
        d.click();
        vi.advanceTimersByTime(250);
        expect(d.said()).toEqual(["first", "", "newest"]);
      });
      it("waits no longer when the DM takes everything back", () => {
        const d = refused();
        d.speaker.keep(({ event }) => event.id === "second");
        expect(d.blocked.mock.calls).toEqual([[true]]);
        d.speaker.keep(() => false);
        expect(d.blocked.mock.calls).toEqual([[true], [false]]);
      });
    },
  );
  it("ignores a late refusal of speech that newer narration replaced", () => {
    const d = device();
    d.speaker.deliver(items(reveal("old", 1)));
    const old = d.synth.speak.mock.calls[0][0];
    d.speaker.deliver(items(narration("new", 2)));
    old.onerror({ error: "not-allowed" });
    expect(d.blocked).not.toHaveBeenCalled();
  });
  it("waits for an utterance that the browser lists as pending", () => {
    const d = device({ refuses: "silence" });
    d.synth.pending = true;
    d.speaker.deliver(items(reveal("one", 1)));
    vi.advanceTimersByTime(2_000);
    expect(d.blocked).not.toHaveBeenCalled();
  });
  it("keeps the order when iOS ignored the first of two texts", () => {
    const d = device({ refuses: "silence" });
    d.speaker.deliver(items(reveal("one", 1), reveal("two", 2)));
    vi.advanceTimersByTime(1_000);
    d.click();
    vi.advanceTimersByTime(250);
    expect(d.said()).toEqual(["one", "", "one"]);
  });
  it("says a part again that iOS ignored just before the click", () => {
    const d = device({ refuses: "silence" });
    d.speaker.deliver(items(reveal("hello", 1)));
    vi.advanceTimersByTime(1_000);
    d.click();
    vi.advanceTimersByTime(250);
    expect(d.said()).toEqual(["hello", "", "hello"]);
    expect(d.blocked).not.toHaveBeenCalled();
  });
  it("asks for another click when a page that spoke is refused later", () => {
    const d = device();
    d.speaker.deliver(items(reveal("one", 1), reveal("two", 2)));
    d.start();
    d.synth.speak.mockImplementationOnce((utterance) =>
      utterance.onerror({ error: "not-allowed" }),
    );
    d.finish();
    expect(d.blocked.mock.calls).toEqual([[true]]);
    d.click();
    vi.advanceTimersByTime(250);
    expect(d.said()).toEqual(["one", "two", "", "two"]);
  });
  it("lets the first click unlock speech before there is any", () => {
    const d = device({ refuses: "silence" });
    d.click();
    expect(d.said()).toEqual([""]);
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
    // The click cancels an empty utterance, so the gap comes first here too.
    d.speaker.deliver(items(narration("hello", 1)));
    expect(d.said()).toEqual([""]);
    vi.advanceTimersByTime(250);
    d.start();
    vi.advanceTimersByTime(2_000);
    expect(d.blocked).not.toHaveBeenCalled();
    // Speech works now, so another click leaves it alone.
    d.click();
    d.finish();
    d.click();
    expect(d.said()).toEqual(["", "hello"]);
  });
  it("waits for a voice that starts slowly", () => {
    const d = device();
    d.speaker.deliver(items(narration("slow", 1)));
    vi.advanceTimersByTime(3_000);
    d.click();
    expect(d.said()).toEqual(["slow"]);
    expect(d.blocked).not.toHaveBeenCalled();
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
  });
  it("drops speech for an event the DM took back", () => {
    const d = device();
    d.speaker.deliver(
      items(reveal("one", 1), reveal("two", 2), reveal("three", 3)),
    );
    d.speaker.keep(({ event }) => event.id === "three");
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
    // The browser reports the cancel inside cancel(): nothing starts then.
    expect(d.said()).toEqual(["one"]);
    vi.advanceTimersByTime(250);
    expect(d.said()).toEqual(["one", "three"]);
    d.speaker.keep(() => true);
    expect(d.synth.cancel).toHaveBeenCalledTimes(1);
  });
  it("skips narration that is history when the feed returns", () => {
    const at = (id, seq, created_at) => narration(id, seq, { created_at });
    const d = device();
    d.speaker.deliver(
      items(
        at("missed", 1, "2026-11-10T19:00:00Z"),
        at("recent", 2, "2026-11-10T19:09:00Z"),
        at("newest", 3, "2026-11-10T19:10:00Z"),
      ),
    );
    d.finish();
    d.finish();
    expect(d.said()).toEqual(["recent", "newest"]);
  });
  it("skips no reveal, and no narration because of a newer reveal", () => {
    const d = device();
    d.speaker.deliver(
      items(
        reveal("reveal", 1, { created_at: "2026-11-10T19:00:00Z" }),
        narration("told", 2, { created_at: "2026-11-10T19:05:00Z" }),
        reveal("later", 3, { created_at: "2026-11-10T19:10:00Z" }),
      ),
    );
    d.finish();
    d.finish();
    d.finish();
    expect(d.said()).toEqual(["reveal", "told", "later"]);
  });
  it("unavailable speech is a no-op", () => {
    const micPauser = { pause: vi.fn(), resume: vi.fn() };
    const speaker = createSpeaker({ synth: null, Utterance: null, micPauser });
    speaker.speak(narration("hello", 1));
    speaker.stop();
    speaker.unlock();
    speaker.dispose();
    expect(speaker.available).toBe(false);
    expect(micPauser.pause).not.toHaveBeenCalled();
  });
});

describe("speech parts", () => {
  it("keeps short text whole and cuts long text at the last pause", () => {
    expect(speechParts(" One. Two. ", 20)).toEqual(["One. Two."]);
    expect(speechParts("One two. Three four. Five", 20)).toEqual([
      "One two. Three four.",
      "Five",
    ]);
    expect(speechParts('He said "Run!" and then they ran', 20)).toEqual([
      'He said "Run!"',
      "and then they ran",
    ]);
    expect(speechParts("Pay 2.5 gold", 7)).toEqual(["Pay 2.5", "gold"]);
    expect(speechParts("St. Cuthbert's bell rings", 20)).toEqual([
      "St. Cuthbert's bell",
      "rings",
    ]);
    expect(speechParts("", 20)).toEqual([]);
    expect(speechParts(" \n ", 20)).toEqual([]);
  });
  it("cuts text without spaces, but never inside a surrogate pair", () => {
    expect(speechParts("🐉🐉🐉", 2)).toEqual(["🐉🐉", "🐉"]);
  });
});

describe("device voices", () => {
  const voices = [
    { name: "Default", lang: "de-DE", default: true },
    { name: "English North", lang: "en-US" },
    { name: "French", lang: "fr-FR" },
  ];
  it("resolves name, exact lang, subtag, device default and empty voice lists", () => {
    expect(
      resolveVoice(voices, { names: ["missing", "NORTH"], lang: "fr-FR" }),
    ).toBe(voices[1]);
    expect(resolveVoice(voices, { lang: "FR-fr" })).toBe(voices[2]);
    expect(resolveVoice(voices, { lang: "en-GB" })).toBe(voices[1]);
    expect(resolveVoice(voices, { lang: "it-IT" })).toBe(voices[0]);
    expect(resolveVoice([], { lang: "en" })).toBeUndefined();
    expect(resolveVoice(voices.slice(1), {})).toBeUndefined();
  });
  it("ignores the default flag when every voice has it, as in Safari", () => {
    const safari = voices.map((voice) => ({ ...voice, default: true }));
    expect(resolveVoice(safari, {})).toBeUndefined();
    expect(resolveVoice(safari, { lang: "fr" })).toBe(safari[2]);
  });
  it("prefers a voice on the device, but keeps a voice chosen by name", () => {
    const network = { name: "Net", lang: "en-GB", localService: false };
    const local = { name: "Local", lang: "en-GB", localService: true };
    const american = { name: "Us", lang: "en-US", localService: true };
    expect(resolveVoice([network, local], { lang: "en-GB" })).toBe(local);
    expect(resolveVoice([network, american], { lang: "en-GB" })).toBe(network);
    expect(resolveVoice([network, american], { lang: "en-AU" })).toBe(american);
    expect(resolveVoice([network, local], { names: ["net"] })).toBe(network);
  });
  it("uses received ref keys, narrator fallback, rate and pitch, and asynchronous voices", () => {
    const d = device();
    const presets = [
      {
        speaker_key: "ref:0123456789abcdef0123",
        voice_hint: { names: ["north"] },
        rate: 0.8,
        pitch: 0.6,
      },
      { speaker_key: "narrator", rate: 1.2, pitch: 1.1 },
    ];
    expect(voicePreset(presets, "missing")).toBe(presets[1]);
    expect(voicePreset(presets, undefined)).toBe(presets[1]);
    expect(voicePreset([], "missing")).toMatchObject({ rate: 1, pitch: 1 });
    const event = narration("hello", 1, {
      body: { text: "hello", speaker_key: presets[0].speaker_key },
    });
    d.speaker.speak(event, presets);
    expect(d.synth.speak.mock.calls[0][0]).not.toHaveProperty("voice");
    d.finish();
    d.synth.getVoices.mockReturnValue(voices);
    d.listeners.get("voiceschanged")();
    d.speaker.speak(event, presets);
    expect(d.synth.speak.mock.calls[1][0]).toMatchObject({
      voice: voices[1],
      rate: 0.8,
      pitch: 0.6,
    });
  });
});

describe("preset speakers", () => {
  it("lists named NPC presets by name, then free labels, never the narrator", () => {
    const npc = (key, name) => ({ speaker_key: key, speaker_name: name });
    expect(
      presetSpeakers([
        npc("narrator", null),
        npc("Captain North", null),
        npc("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "Zed"),
        npc("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "Mara"),
      ]),
    ).toEqual([
      { key: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", name: "Mara" },
      { key: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", name: "Zed" },
      { key: "Captain North", name: "Captain North" },
    ]);
  });

  it("keeps NPCs the DM can no longer see out of narration, for the editor to delete", () => {
    const stale = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee";
    const presets = [
      { speaker_key: stale, speaker_name: null },
      { speaker_key: stale.toUpperCase(), speaker_name: null },
      { speaker_key: "Old Salt", speaker_name: null },
      { speaker_key: "custom", speaker_name: null },
    ];
    expect(presetSpeakers(presets)).toEqual([
      { key: "Old Salt", name: "Old Salt" },
      { key: "custom", name: "custom" },
    ]);
    expect(
      presetSpeakers(presets, { includeUnavailable: true }).slice(2),
    ).toEqual([
      { key: stale, name: "Unavailable NPC", unavailable: true },
      { key: stale.toUpperCase(), name: "Unavailable NPC", unavailable: true },
    ]);
  });

  it("uses a Free label value that no saved key can take", () => {
    // Every speaker key the BFF and backend accept matches this pattern.
    expect(/^[A-Za-z0-9 _'.-]{1,64}$/.test(FREE_LABEL)).toBe(false);
  });
});

describe("received event selection", () => {
  it("speaks a PC-scoped reveal only on its recipient device, never the other player or room DM", () => {
    const serverEvents = [narration("public", 1), reveal("secret", 2)];
    for (const [role, pcId, expected] of [
      ["player", "pc-a", 1],
      ["player", "pc-b", 0],
      ["dm", null, 0],
    ]) {
      // Mirrors the backend audience predicate before delivering a feed to a device.
      const received = serverEvents.filter(
        (event) =>
          role === "dm" ||
          event.audience === "table" ||
          (event.audience === "pcs" && event.audience_pc_ids.includes(pcId)),
      );
      const reader = createEventReader();
      const d = device();
      const settings = { role, pcId, narration: false, reveals: true };
      reader.select([], settings);
      const selected = reader.select(received, settings);
      d.speaker.deliver(selected);
      expect(selected).toHaveLength(expected);
      expect(d.synth.speak).toHaveBeenCalledTimes(expected);
      if (expected)
        expect(d.synth.speak.mock.calls[0][0].text).toBe(
          "Mara. clue: Silver compass",
        );
    }
  });
  it("marks backlog and disabled events handled, skips retractions, and keeps DM private events silent", () => {
    const reader = createEventReader();
    const settings = { role: "dm", narration: true, reveals: true };
    expect(reader.select([narration("backlog", 1)], settings)).toEqual([]);
    const fresh = [
      narration("private", 2, { audience: "dm" }),
      narration("pc", 3, { audience: "pcs", audience_pc_ids: ["pc-a"] }),
      reveal("reveal", 4),
      narration("retracted", 5, { retracted_at: "now" }),
      narration("public", 6),
    ];
    expect(reader.select(fresh, settings).map(({ event }) => event.id)).toEqual(
      ["public"],
    );
    expect(reader.select(fresh, settings)).toEqual([]);
    expect(
      reader.select([narration("off", 7)], { ...settings, narration: false }),
    ).toEqual([]);
    expect(reader.select([narration("off", 7)], settings)).toEqual([]);
  });
  it("player toggles select table narration and own private replies independently", () => {
    for (const [narrationOn, reveals, expected] of [
      [false, false, []],
      [true, false, ["table"]],
      [false, true, ["mine"]],
      [true, true, ["table", "mine"]],
    ]) {
      const reader = createEventReader();
      const settings = {
        role: "player",
        pcId: "pc-a",
        narration: narrationOn,
        reveals,
      };
      reader.select([], settings);
      const feed = [
        narration("table", 1),
        narration("mine", 2, { audience: "pcs", audience_pc_ids: ["pc-a"] }),
        narration("other", 3, { audience: "pcs", audience_pc_ids: ["pc-b"] }),
        narration("dm", 4, { audience: "dm" }),
      ];
      expect(
        reader.select(feed, settings).map(({ event }) => event.id),
      ).toEqual(expected);
    }
  });
  it("no longer has an item once its event or its entity is retracted", () => {
    const viewer = { role: "player", reveals: true };
    const reader = createEventReader();
    reader.select([], viewer);
    const body = {
      reveals: [
        { entity_id: "npc", name: "Mara" },
        { entity_id: "bell", name: "The bell" },
      ],
    };
    const event = reveal("batch", 1, { body });
    const [mara, bell] = reader.select([event], viewer);
    const has = (feed) =>
      [mara, bell].map((item) => reader.stillHas(feed, viewer, item));
    expect(has([event])).toEqual([true, true]);
    expect(
      has([{ ...event, body: { ...body, retracted_entity_ids: ["npc"] } }]),
    ).toEqual([false, true]);
    expect(has([{ ...event, retracted_at: "now" }])).toEqual([false, false]);
    expect(has([{ ...event, body: null }])).toEqual([false, false]);
    expect(has([])).toEqual([false, false]);
  });
  it("honors silent and individually retracted reveal items and name-only projections", () => {
    const reader = createEventReader();
    const settings = { role: "player", reveals: true };
    reader.select([], settings);
    const event = reveal("batch", 1, {
      body: {
        retracted_entity_ids: ["gone"],
        reveals: [
          { entity_id: "silent", name: "SILENT", silent: true },
          { entity_id: "gone", name: "GONE" },
          { entity_id: "retracted", name: "RETRACTED", retracted: true },
          {
            entity_id: "name",
            name: "Known",
            grant_scope: "name_only",
            entity: { name: "Known", description: "HIDDEN" },
          },
        ],
      },
    });
    expect(reader.select([event], settings).map(({ text }) => text)).toEqual([
      "Known",
    ]);
  });
  it("defaults per role and persists per campaign, surviving unavailable storage", () => {
    expect(readAloudDefaults("dm")).toEqual({
      narration: true,
      reveals: false,
    });
    expect(readAloudDefaults("player")).toEqual({
      narration: false,
      reveals: false,
    });
    const data = new Map();
    const storage = {
      getItem: (key) => data.get(key),
      setItem: (key, value) => data.set(key, value),
    };
    saveReadAloudSettings(storage, "one", { narration: true, reveals: true });
    expect(loadReadAloudSettings(storage, "one", "player")).toEqual({
      narration: true,
      reveals: true,
    });
    expect(loadReadAloudSettings(storage, "two", "player")).toEqual(
      readAloudDefaults("player"),
    );
    expect(
      loadReadAloudSettings(
        {
          getItem() {
            throw new Error();
          },
        },
        "one",
        "dm",
      ),
    ).toEqual(readAloudDefaults("dm"));
    expect(() =>
      saveReadAloudSettings(
        {
          setItem() {
            throw new Error();
          },
        },
        "one",
        {},
      ),
    ).not.toThrow();
  });
});
