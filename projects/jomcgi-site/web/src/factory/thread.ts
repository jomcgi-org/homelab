import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { Issue } from "../../../../factory-storyboard/schema/types";
import { type Entry } from "./data";
import { useActions } from "./parts";

/* The issues that an issue names (HOME-2709). The words of an issue come from
 * other people. This file reads the keys in them, and no other word of them goes
 * to the page. */

/** The key of an issue, with no letter, digit or line beside it. */
const keyPattern =
  /(?<![\p{L}\p{N}_-])[A-Z][A-Z0-9]{0,15}-[1-9][0-9]{0,6}(?![\p{L}\p{N}_-])/gu;
/** The part of a text that this reads, and the most keys of one issue. */
const longest = 50_000;
const most = 100;

/** The words of an issue that name its links: the brief, and the reason that the
 * work stopped. The sheet shows both. */
const wordsOf = ({ description, state, timeline }: Issue) => [
  description,
  ...(state === "Stopped"
    ? timeline.filter(({ kind }) => kind === "stopped").map(({ text }) => text)
    : []),
];

/** The keys of the published issues that an issue names, each one once. */
export function namedKeys(
  issue: Issue,
  published: ReadonlySet<string>,
): string[] {
  const keys = new Set<string>();
  const words = wordsOf(issue).join("\n");
  for (const { 0: key, index } of words
    .slice(0, longest)
    .matchAll(keyPattern)) {
    // The cut can leave the start of another key.
    if (words.length > longest && index + key.length === longest) continue;
    if (key === issue.key || !published.has(key)) continue;
    keys.add(key);
    if (keys.size === most) break;
  }
  return [...keys];
}

const none: ReadonlyMap<string, readonly string[]> = new Map();

/** The links of the issue that the reader holds in the plot. Only a hold reads a
 * record, and a new hold or a release drops the read before it. */
export function useThread(index: readonly Entry[]) {
  const { record } = useActions();
  const published = useMemo(
    () => new Set(index.map(({ issueKey }) => issueKey)),
    [index],
  );
  const [links, setLinks] = useState(none);
  const reading = useRef<AbortController>(undefined);
  const latest = useRef({ record, published });
  useEffect(() => {
    latest.current = { record, published };
  });
  useEffect(() => () => reading.current?.abort(), []);
  const onHold = useCallback((key: string | undefined) => {
    reading.current?.abort();
    setLinks(none);
    if (key === undefined) return;
    const { signal } = (reading.current = new AbortController());
    const { record, published } = latest.current;
    void record(key, signal)
      .catch(() => null)
      .then((issue) => {
        if (signal.aborted) return;
        const keys = issue ? namedKeys(issue, published) : [];
        setLinks(new Map([[key, keys]]));
      });
  }, []);
  return { links, onHold };
}
