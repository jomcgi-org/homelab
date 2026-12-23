import { knowledgeFields, projectionOf, scopeOf } from "./knowledge-fields.js";

export function resolveVoice(voices, hint = {}) {
  for (const name of hint?.names || []) {
    const match = voices.find((voice) =>
      voice.name.toLowerCase().includes(name.toLowerCase()),
    );
    if (match) return match;
  }
  // A voice on the device needs no network and has no time limit.
  const nearest = (matches) =>
    voices.find((voice) => voice.localService !== false && matches(voice)) ||
    voices.find(matches);
  const lang = hint?.lang?.toLowerCase();
  // Safari marks every voice as the default. Then the browser picks better
  // than the first voice in the list.
  const defaults = voices.filter((voice) => voice.default);
  return (
    (lang && nearest((voice) => voice.lang.toLowerCase() === lang)) ||
    (lang &&
      nearest(
        (voice) =>
          voice.lang.toLowerCase().split("-")[0] === lang.split("-")[0],
      )) ||
    (defaults.length === 1 ? defaults[0] : undefined)
  );
}

export function voicePreset(presets, key) {
  return (
    presets.find((row) => row.speaker_key === key) ||
    presets.find((row) => row.speaker_key === "narrator") || {
      rate: 1,
      pitch: 1,
      voice_hint: {},
    }
  );
}

// The picker value for typing a new label. Speaker keys never contain a
// colon, so no saved preset can share it.
export const FREE_LABEL = "label:custom";

// NPC presets are keyed by entity UUID. One the DM view leaves unnamed is an
// NPC the DM can no longer see, which narration would reject.
const ENTITY_KEY =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const unavailable = (row) =>
  !row.speaker_name && ENTITY_KEY.test(row.speaker_key);

// DM speaker pickers list saved presets only: NPCs by the name the DM voice
// view carries, then free labels. Unavailable NPCs appear only when asked
// for, so the preset editor can delete them. A player's view has no names.
export function presetSpeakers(presets, { includeUnavailable = false } = {}) {
  const rows = presets.filter((row) => row.speaker_key !== "narrator");
  const option = (row) => ({
    key: row.speaker_key,
    name: row.speaker_name || row.speaker_key,
  });
  return [
    ...rows
      .filter((row) => row.speaker_name)
      .map(option)
      .sort((a, b) => a.name.localeCompare(b.name)),
    ...rows.filter((row) => !row.speaker_name && !unavailable(row)).map(option),
    ...(includeUnavailable
      ? rows.filter(unavailable).map((row) => ({
          key: row.speaker_key,
          name: "Unavailable NPC",
          unavailable: true,
        }))
      : []),
  ];
}

export function readAloudDefaults(role) {
  return { narration: role === "dm", reveals: false };
}

const storageKey = (campaignId) => `grimoire:read-aloud:${campaignId}`;
export function loadReadAloudSettings(storage, campaignId, role) {
  const defaults = readAloudDefaults(role);
  try {
    const saved = JSON.parse(
      storage?.getItem(storageKey(campaignId)) || "null",
    );
    return Object.fromEntries(
      Object.entries(defaults).map(([key, value]) => [
        key,
        typeof saved?.[key] === "boolean" ? saved[key] : value,
      ]),
    );
  } catch {
    return defaults;
  }
}

export function saveReadAloudSettings(storage, campaignId, settings) {
  try {
    storage?.setItem(storageKey(campaignId), JSON.stringify(settings));
  } catch {
    /* Private browsing can disable storage. */
  }
}

function revealText(item) {
  const projection = projectionOf(item);
  const details =
    scopeOf(item) === "name_only" ? [] : knowledgeFields(projection);
  return [
    projection.name,
    ...details.map(
      ([key, value]) =>
        `${key.replaceAll("_", " ")}: ${typeof value === "string" ? value : JSON.stringify(value)}`,
    ),
  ]
    .filter(Boolean)
    .join(". ");
}

/** What this viewer's device says for one event, as {event, text} items. */
function spokenItems(event, { role, pcId, narration, reveals }) {
  if (event.retracted_at || !event.body) return [];
  if (event.kind === "narration") {
    const table = event.audience === "table" && narration;
    const privateReply =
      role !== "dm" &&
      reveals &&
      pcId &&
      event.audience === "pcs" &&
      event.audience_pc_ids?.includes(pcId);
    return (table || privateReply) && event.body.text
      ? [{ event, text: event.body.text }]
      : [];
  }
  if (role === "dm" || !reveals || event.kind !== "reveal") return [];
  return (event.body.reveals || [event.body])
    .filter(
      (item) =>
        item &&
        !item.silent &&
        !item.retracted &&
        !event.body.retracted_entity_ids?.includes(item.entity_id),
    )
    .map((item) => ({ event, text: revealText(item) }))
    .filter((item) => item.text);
}

// Receives only the already-authorized page feed. This is selection, never a fetch.
export function createEventReader() {
  const handled = new Set();
  let initialized = false;
  return {
    select(events, viewer) {
      const fresh = events.filter((event) => !handled.has(event.id));
      for (const event of events) handled.add(event.id);
      if (!initialized) {
        initialized = true;
        return [];
      }
      return fresh
        .sort((a, b) => a.seq - b.seq)
        .flatMap((event) => spokenItems(event, viewer));
    },
    /** Whether the feed still has a selected item: the DM can take it back. */
    stillHas(events, viewer, { event, text }) {
      const row = events.find(({ id }) => id === event.id);
      return Boolean(
        row && spokenItems(row, viewer).some((item) => item.text === text),
      );
    },
  };
}

// Chromium stops a network voice after about 15 seconds and sends no end
// event. A part of this length takes about 12 seconds at the normal rate.
const PART_CHARS = 160;
// Safari ends an utterance at once when it follows a cancel closely:
// https://bugs.webkit.org/show_bug.cgi?id=238189
const CANCEL_GAP_MS = 250;
const START_MS = 2_000;
// Narration this much older than the newest one of its delivery is history.
const STALE_MS = 60_000;

/**
 * `text` in parts of about `limit` characters, cut at a sentence end or a
 * space. A sentence end in the first half does not count: "St." is one too.
 */
export function speechParts(text, limit = PART_CHARS) {
  const run = `[^]{1,${limit}}`;
  const sentences = `[^]{${Math.ceil(limit / 2)},${limit}}[.!?…]["'”’)]*`;
  const parts = text.match(
    new RegExp(`${run}$|${sentences}(?=\\s)|${run}(?=\\s)|${run}`, "gu"),
  );
  return (parts ?? []).map((part) => part.trim()).filter(Boolean);
}

/** The longest a part can reasonably take: a third of the usual speed. */
const longestMs = (part) =>
  5_000 + (part.text.length * 1_000) / (5 * (part.preset.rate ?? 1));

export function createSpeaker({
  synth = globalThis.speechSynthesis,
  Utterance = globalThis.SpeechSynthesisUtterance,
  micPauser = { pause() {}, resume() {} },
  onSpeakingChange = () => {},
  /** Reports whether speech waits for the user's first click or key press. */
  onBlockedChange = () => {},
} = {}) {
  const available = Boolean(synth && Utterance);
  let voices = available ? synth.getVoices() : [];
  let queue = [];
  /** The utterance the browser holds, and the part of the queue it speaks. */
  let current = null;
  let timer;
  let resting = false;
  let running = false;
  let blocked = false;
  /** An utterance has started on this page, so the browser allows speech. */
  let heard = false;
  const updateVoices = () => {
    voices = synth.getVoices();
  };
  if (available) synth.addEventListener?.("voiceschanged", updateVoices);
  /** Whether the browser accepted an utterance, also one that starts late. */
  const holds = () => synth.speaking || synth.pending;

  function finishRun() {
    if (!running) return;
    running = false;
    micPauser.resume();
    onSpeakingChange(false);
  }
  function setBlocked(next) {
    if (blocked === next) return;
    blocked = next;
    onBlockedChange(next);
  }
  /** Ends the current utterance. Its late events no longer count. */
  function interrupt() {
    const cut = current !== null;
    current = null;
    synth.cancel();
    if (cut) rest();
  }
  function rest() {
    resting = true;
    clearTimeout(timer);
    timer = setTimeout(() => {
      resting = false;
      advance();
    }, CANCEL_GAP_MS);
  }
  function clear() {
    queue = [];
    if (available) interrupt();
  }
  function stop() {
    clear();
    finishRun();
  }
  /** Keeps a part that the browser refused until the user's first action. */
  function hold(part) {
    queue.unshift(part);
    current = null;
    clearTimeout(timer);
    setBlocked(true);
    finishRun();
  }
  function advance() {
    if (current || resting || blocked || !available) return;
    const part = queue.shift();
    if (!part) {
      finishRun();
      return;
    }
    if (!running) {
      running = true;
      micPauser.pause();
      onSpeakingChange(true);
    }
    const { preset } = part;
    const utterance = new Utterance(part.text);
    const voice = resolveVoice(voices, preset.voice_hint);
    if (voice) utterance.voice = voice;
    if (preset.voice_hint?.lang) utterance.lang = preset.voice_hint.lang;
    utterance.rate = preset.rate ?? 1;
    utterance.pitch = preset.pitch ?? 1;
    current = { utterance, part };
    const active = () => current?.utterance === utterance;
    const done = () => {
      if (!active()) return;
      current = null;
      clearTimeout(timer);
      advance();
    };
    utterance.onstart = () => {
      heard = true;
    };
    utterance.onend = done;
    utterance.onerror = (event) => {
      if (!active()) return;
      if (event?.error === "not-allowed") {
        hold(part);
        return;
      }
      // Chromium has one speech queue for all windows. When another window
      // takes it, the rest of this text would play between that window's parts.
      if (/^(interrupted|canceled)$/.test(event?.error))
        queue = queue.filter(({ item }) => item !== part.item);
      done();
    };
    timer = setTimeout(() => {
      // iOS ignores speech before the first tap and sends no event.
      if (!heard && !holds()) {
        hold(part);
        return;
      }
      timer = setTimeout(interrupt, longestMs(part));
    }, START_MS);
    try {
      synth.speak(utterance);
    } catch {
      done();
    }
  }
  /**
   * Call this from a click or key press. Browsers refuse speech before the
   * first one, and iOS wants a call to speak() inside it.
   */
  function unlock() {
    if (!available || (heard && !blocked) || (current && holds())) return;
    if (current) queue.unshift(current.part);
    current = null;
    synth.speak(new Utterance(""));
    synth.cancel();
    setBlocked(false);
    rest();
  }
  /** Drops each item that waits or plays and that `allowed` refuses. */
  function keep(allowed) {
    queue = queue.filter((part) => allowed(part.item));
    if (current && !allowed(current.part.item)) interrupt();
    if (!queue.length) setBlocked(false);
  }
  // Cancel older deliveries once, then enqueue this delivery in sequence order.
  function deliver(items, presets = []) {
    if (!available || !items.length) return;
    const told = items.filter(({ event }) => event.kind === "narration");
    if (told.length) clear();
    const sentAt = ({ event }) => Date.parse(event.created_at);
    const newest = Math.max(0, ...told.map((item) => sentAt(item) || 0));
    const stale = (item) =>
      told.includes(item) && newest - sentAt(item) > STALE_MS;
    queue.push(
      ...items
        .filter((item) => !stale(item))
        .sort((a, b) => a.event.seq - b.event.seq)
        .flatMap((item) => {
          const preset = voicePreset(presets, item.event.body?.speaker_key);
          const limit = Math.round(PART_CHARS * (preset.rate ?? 1));
          return speechParts(item.text, limit).map((text) => ({
            item,
            text,
            preset,
          }));
        }),
    );
    advance();
  }
  return {
    available,
    stop,
    deliver,
    unlock,
    keep,
    speak(event, presets = []) {
      deliver([{ event, text: event.body?.text || "" }], presets);
    },
    dispose() {
      stop();
      clearTimeout(timer);
      if (available) synth.removeEventListener?.("voiceschanged", updateVoices);
    },
  };
}
