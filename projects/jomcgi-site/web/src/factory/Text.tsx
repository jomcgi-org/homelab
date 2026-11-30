import { createContext, Fragment, useContext, type ReactNode } from "react";
import { Code } from "@astryxdesign/core/Code";

/* Issue and transcript text is written as Markdown. This renders the common
 * subset as React elements, so the source never becomes HTML. A link becomes
 * an anchor only when it points at this repository; elsewhere its text stays.
 * An issue key becomes a link when the snapshot holds that issue. */
const repository = "https://github.com/jomcgi-org/homelab/";
const inlinePattern =
  /`([^`\n]+)`|\*\*([^*\n]+)\*\*|\*([^*\s][^*\n]*)\*|\[([^[\]\n]{1,300})\]\((https:\/\/[^\s)]{1,2000})\)|(https:\/\/github\.com\/jomcgi-org\/homelab\/[^\s<>()[\]]{1,500})|\b([A-Z][A-Z0-9]{1,9}-\d{1,6})\b/g;

/** Returns the page for an issue key, or nothing when there is no record. */
export type IssueLink = (key: string) => string | undefined;
const IssueLinks = createContext<IssueLink>(() => undefined);
export const IssueLinksProvider = IssueLinks.Provider;

/** A bare repository address reads as its short name: the number of a
 * pull request or an issue, or the start of a commit. */
function shortName(url: string): string {
  const path = url.slice(repository.length);
  const numbered = /^(?:pull|issues)\/(\d+)\/?$/.exec(path);
  if (numbered) return `#${numbered[1]}`;
  const commit = /^commit\/([a-f0-9]{7,40})$/.exec(path);
  return commit ? commit[1]!.slice(0, 10) : path;
}

/** The address as the browser reads it, when it stays in this repository.
 * Dot segments and escapes cannot lead a link out of it. */
function inRepository(address: string): string | undefined {
  try {
    const href = new URL(address).href;
    return href.startsWith(repository) ? href : undefined;
  } catch {
    return undefined;
  }
}

/** `anchors` is false inside an anchor: its text holds no anchor. */
function inline(text: string, link: IssueLink, anchors = true): ReactNode[] {
  const nodes: ReactNode[] = [];
  let last = 0;
  for (const match of text.matchAll(inlinePattern)) {
    if (match.index > last) nodes.push(text.slice(last, match.index));
    const key = match.index;
    let end = match.index + match[0].length;
    if (match[1] !== undefined)
      nodes.push(
        <Code key={key} size="inherit">
          {match[1]}
        </Code>,
      );
    else if (match[2] !== undefined)
      nodes.push(<strong key={key}>{inline(match[2], link, anchors)}</strong>);
    else if (match[3] !== undefined)
      nodes.push(<em key={key}>{inline(match[3], link, anchors)}</em>);
    else if (match[5] !== undefined) {
      const href = anchors ? inRepository(match[5]) : undefined;
      if (href)
        nodes.push(
          <a key={key} href={href}>
            {inline(match[4]!, link, false)}
          </a>,
        );
      else
        nodes.push(
          <Fragment key={key}>{inline(match[4]!, link, anchors)}</Fragment>,
        );
    } else if (match[6] !== undefined) {
      // A sentence's closing mark is not part of the address.
      const url = match[6].replace(/[.,;:!?'"]+$/, "");
      end = match.index + url.length;
      const href = anchors ? inRepository(url) : undefined;
      const name = href && shortName(href);
      nodes.push(
        name ? (
          <a key={key} href={href}>
            {name}
          </a>
        ) : (
          url
        ),
      );
    } else {
      const href = anchors ? link(match[7]!) : undefined;
      nodes.push(
        href ? (
          <a key={key} href={href}>
            {match[7]}
          </a>
        ) : (
          match[7]
        ),
      );
    }
    last = end;
  }
  if (last < text.length) nodes.push(text.slice(last));
  return nodes;
}

const fencePattern = /^\s*```/;
const headingPattern = /^#{1,6}\s/;
const itemPattern = /^(\s*)(?:([-*])|(\d+)[.)])\s+(.*)$/;
const taskPattern = /^\[([ xX])\]\s+/;
const rulePattern = /^\s*([-*_])(?:\s*\1){2,}\s*$/;
const rowPattern = /^\s*\|.*\|\s*$/;
/** One line that holds a JSON object: a record an agent wrote for a tool. */
const recordPattern = /^\s*\{".*\}\s*$/;
type Item = { indent: number; ordered: boolean; lines: string[] };

const cells = (row: string) =>
  row
    .trim()
    .replace(/^\|/, "")
    .replace(/\|$/, "")
    .split(/(?<!\\)\|/)
    .map((cell) => cell.trim().replaceAll("\\|", "|"));

function list(items: Item[], key: number, link: IssueLink): ReactNode {
  const { indent, ordered } = items[0]!;
  const children: ReactNode[] = [];
  for (let index = 0; index < items.length;) {
    const item = items[index]!;
    let end = index + 1;
    while (end < items.length && items[end]!.indent > indent) end++;
    const text = item.lines.join("\n");
    const task = taskPattern.exec(text);
    const done = task ? task[1] !== " " : undefined;
    children.push(
      <li
        key={index}
        className={task ? "task" : undefined}
        data-done={task ? String(done) : undefined}
      >
        {task && (
          <span
            className="task-box"
            role="img"
            aria-label={done ? "Done" : "Not done"}
          />
        )}
        {inline(task ? text.slice(task[0].length) : text, link)}
        {end > index + 1 && list(items.slice(index + 1, end), index, link)}
      </li>,
    );
    index = end;
  }
  return ordered ? (
    <ol key={key}>{children}</ol>
  ) : (
    <ul key={key}>{children}</ul>
  );
}

export function Text({ text }: { text: string }) {
  const link = useContext(IssueLinks);
  const blocks: ReactNode[] = [];
  const lines = text.replace(/\r\n?/g, "\n").split("\n");
  // The line under a table's first row holds only dashes in each cell.
  // Splitting it reads a long line in linear time.
  const tableAt = (index: number) =>
    rowPattern.test(lines[index] ?? "") &&
    cells(lines[index + 1] ?? "").every((cell) => /^:?-{3,}:?$/.test(cell));
  /** A line that starts a block of its own ends the paragraph before it. */
  const startsBlock = (index: number) =>
    fencePattern.test(lines[index]!) ||
    itemPattern.test(lines[index]!) ||
    rulePattern.test(lines[index]!) ||
    recordPattern.test(lines[index]!) ||
    tableAt(index);
  for (let index = 0; index < lines.length;) {
    const line = lines[index]!;
    const key = index;
    if (!line.trim()) {
      index++;
    } else if (fencePattern.test(line)) {
      const code: string[] = [];
      for (index++; index < lines.length && !fencePattern.test(lines[index]!);)
        code.push(lines[index++]!);
      index++;
      blocks.push(<pre key={key}>{code.join("\n")}</pre>);
    } else if (headingPattern.test(line)) {
      blocks.push(
        <p key={key} className="text-heading">
          {inline(line.replace(/^#+\s+/, ""), link)}
        </p>,
      );
      index++;
    } else if (rulePattern.test(line)) {
      blocks.push(<hr key={key} />);
      index++;
    } else if (recordPattern.test(line)) {
      blocks.push(<pre key={key}>{line.trim()}</pre>);
      index++;
    } else if (tableAt(index)) {
      const head = cells(line);
      const rows: string[][] = [];
      for (
        index += 2;
        index < lines.length && rowPattern.test(lines[index]!);
        index++
      )
        rows.push(cells(lines[index]!));
      blocks.push(
        <table key={key}>
          <thead>
            <tr>
              {head.map((cell, column) => (
                <th key={column} scope="col">
                  {inline(cell, link)}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((row, number) => (
              <tr key={number}>
                {head.map((_, column) => (
                  <td key={column}>{inline(row[column] ?? "", link)}</td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>,
      );
    } else if (itemPattern.test(line)) {
      const items: Item[] = [];
      for (
        ;
        index < lines.length &&
        lines[index]!.trim() &&
        !fencePattern.test(lines[index]!) &&
        !headingPattern.test(lines[index]!);
        index++
      ) {
        const match = itemPattern.exec(lines[index]!);
        if (match)
          items.push({
            indent: match[1]!.length,
            ordered: match[3] !== undefined,
            lines: [match[4]!],
          });
        else items.at(-1)!.lines.push(lines[index]!.trim());
      }
      blocks.push(list(items, key, link));
    } else {
      const paragraph: string[] = [lines[index++]!];
      for (
        ;
        index < lines.length && lines[index]!.trim() && !startsBlock(index);
        index++
      )
        paragraph.push(lines[index]!);
      blocks.push(<p key={key}>{inline(paragraph.join("\n"), link)}</p>);
    }
  }
  return <div className="text">{blocks}</div>;
}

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
