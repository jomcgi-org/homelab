/** What the dial shows now. `station` names the station a work item is at
 * while the whole lifecycle plays. */
export interface DialState {
  selected: string | null;
  mode: "happy" | "bug";
  compare: boolean;
  witness: number;
  bug: number;
  step: number;
  steps: number;
  hasRun: boolean;
  playing: boolean;
  atEnd: boolean;
  station: string | null;
  modelled: boolean;
}

export interface DialModel {
  id: string;
  k: number;
  g: string;
  W: readonly { steps: readonly { a: string }[] }[];
  T: readonly { div: number; dr: number; steps: readonly { a: string }[] }[];
}

export interface DialLayout {
  stations: readonly string[];
  infra: readonly string[];
  packs: readonly string[];
  standsOn: Readonly<Record<string, readonly string[]>>;
  place: Readonly<Record<string, readonly [number, number]>>;
  labelSide: Readonly<Record<string, readonly [number, number]>>;
  shortName: Readonly<Record<string, string>>;
  ringName: Readonly<Record<string, readonly string[]>>;
  mediumName: Readonly<Record<string, string>>;
}

export type DialTone =
  | "bg"
  | "panel"
  | "ink"
  | "ink2"
  | "ctx"
  | "line"
  | "faint"
  | "con"
  | "rev"
  | "sub"
  | "focal";

export interface DialControls {
  select(
    id: string | null,
    mode?: "happy" | "bug",
    bug?: number,
    still?: boolean,
  ): void;
  setMode(mode: "happy" | "bug"): void;
  setCompare(on: boolean): void;
  setBug(index: number): void;
  setWitness(index: number): void;
  setTicks(on: boolean): void;
  togglePlay(): void;
  scrubTo(step: number): void;
  still(at: number): void;
  retone(): void;
  state(): DialState;
  destroy(): void;
}

export function createLifecycleDial(options: {
  canvas: HTMLCanvasElement;
  slider: HTMLElement;
  models: readonly DialModel[];
  layout: DialLayout;
  fonts: { body: string; code: string };
  tone: (name: DialTone) => string;
  reduceMotion?: boolean;
  onChange?: (state: DialState) => void;
}): DialControls;
