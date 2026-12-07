// The public chat replay file (HOME-397). A replay is a recorded session that
// a person approved for publication, so the file holds only what the page
// shows: who speaks, what they say, and how long the page waits before each
// turn. It holds no tool trace, prompt, citation, identifier or session data.
//
//   {
//     "version": 1,
//     "turns": [
//       { "speaker": "Player", "text": "…", "delayMs": 0 },
//       { "speaker": "Grimoire", "text": "…", "delayMs": 1200 }
//     ]
//   }
//
// `delayMs` is the wait after the turn before it, so the file has no clock
// time. `parseTranscript` rejects a field that is not listed here: a new
// field needs a new version and a review of what it publishes.

export const TRANSCRIPT_VERSION = 1;
export const MAX_TURNS = 200;
export const MAX_SPEAKER_LENGTH = 40;
export const MAX_TEXT_LENGTH = 4000;
export const MAX_DELAY_MS = 60_000;

export interface ReplayTurn {
  /** The label shown above the turn, such as "Player". */
  speaker: string;
  /** The words shown, as plain text. The page renders no markup from it. */
  text: string;
  /** Milliseconds between the turn before this one and this turn. */
  delayMs: number;
}

export interface ReplayTranscript {
  version: typeof TRANSCRIPT_VERSION;
  turns: ReplayTurn[];
}

const FILE_FIELDS = ["version", "turns"];
const TURN_FIELDS = ["speaker", "text", "delayMs"];

function record(value: unknown, what: string): Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value))
    throw new Error(`${what} must be an object`);
  return value as Record<string, unknown>;
}

function onlyFields(
  value: Record<string, unknown>,
  allowed: string[],
  what: string,
) {
  for (const field of Object.keys(value))
    if (!allowed.includes(field))
      throw new Error(`${what} has a field that is not allowed: ${field}`);
  for (const field of allowed)
    if (!(field in value)) throw new Error(`${what} has no ${field}`);
}

function words(value: unknown, max: number, what: string): string {
  if (typeof value !== "string" || value.trim() === "")
    throw new Error(`${what} must be text`);
  if (value.length > max) throw new Error(`${what} is longer than ${max}`);
  return value;
}

/** The transcript in `value`, or an error that names the first defect. */
export function parseTranscript(value: unknown): ReplayTranscript {
  const file = record(value, "transcript");
  onlyFields(file, FILE_FIELDS, "transcript");
  if (file.version !== TRANSCRIPT_VERSION)
    throw new Error(`transcript version must be ${TRANSCRIPT_VERSION}`);
  if (!Array.isArray(file.turns) || file.turns.length === 0)
    throw new Error("transcript must have at least one turn");
  if (file.turns.length > MAX_TURNS)
    throw new Error(`transcript has more than ${MAX_TURNS} turns`);
  const turns = file.turns.map((item: unknown, index): ReplayTurn => {
    const what = `turn ${index + 1}`;
    const turn = record(item, what);
    onlyFields(turn, TURN_FIELDS, what);
    const delayMs = turn.delayMs;
    if (
      typeof delayMs !== "number" ||
      !Number.isInteger(delayMs) ||
      delayMs < 0 ||
      delayMs > MAX_DELAY_MS
    )
      throw new Error(
        `${what} delayMs must be a whole number from 0 to ${MAX_DELAY_MS}`,
      );
    return {
      speaker: words(turn.speaker, MAX_SPEAKER_LENGTH, `${what} speaker`),
      text: words(turn.text, MAX_TEXT_LENGTH, `${what} text`),
      delayMs,
    };
  });
  return { version: TRANSCRIPT_VERSION, turns };
}
