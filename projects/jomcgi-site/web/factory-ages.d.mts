/** The clock of the reader. */
export const NOW: string;
/** The files of an invented snapshot by their path under /data/factory. */
export function snapshotOf(age: "old" | "mixed" | "fresh"): {
  files: Map<string, string>;
  issues: unknown[];
};
