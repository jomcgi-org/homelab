import type { ProseLinks } from "../components/Prose";

/* The factory's link rules for issue and transcript text. A link stays a
 * link only when it points at this repository. An issue key becomes a link
 * when the snapshot holds that issue. */
const repository = "https://github.com/jomcgi-org/homelab/";

/** The address as the browser reads it, when it stays in this repository.
 * Dot segments and escapes cannot lead a link out of it. */
export function inRepository(address: string): string | undefined {
  try {
    const href = new URL(address).href;
    return href.startsWith(repository) ? href : undefined;
  } catch {
    return undefined;
  }
}

/** A bare repository address reads as its short name: the number of a
 * pull request or an issue, or the start of a commit. */
export function shortName(url: string): string | undefined {
  const path = url.slice(repository.length);
  const numbered = /^(?:pull|issues)\/(\d+)\/?$/.exec(path);
  if (numbered) return `#${numbered[1]}`;
  const commit = /^commit\/([a-f0-9]{7,40})$/.exec(path);
  return commit ? commit[1]!.slice(0, 10) : path || undefined;
}

/** Returns the page for an issue key, or nothing when there is no record. */
export type IssueLink = (key: string) => string | undefined;

export const factoryLinks = (issue: IssueLink): ProseLinks => ({
  // The repository's root names nothing a reader needs: it stays text.
  allow: (address) => {
    const href = inRepository(address);
    return href && href !== repository ? href : undefined;
  },
  name: shortName,
  reference: { pattern: /\b[A-Z][A-Z0-9]{1,9}-\d{1,6}\b/g, href: issue },
});

const fencePattern = /^\s*```/;
const recordPattern = /^\s*\{".*\}\s*$/;
/** The first line of a turn as plain words, for a one-line preview. */
export function excerpt(text: string, limit = 160): string {
  const line =
    text
      .split("\n")
      .map((value) => value.trim())
      .find(
        (value) =>
          value && !fencePattern.test(value) && !recordPattern.test(value),
      ) ?? "";
  const plain = line
    .replace(/^#{1,6}\s+/, "")
    .replace(/\[([^[\]]{1,300})\]\([^\s)]{1,2000}\)/g, "$1")
    .replace(/[`*]/g, "");
  return plain.length > limit ? `${plain.slice(0, limit).trimEnd()}…` : plain;
}
