import type { ReactNode } from "react";

/** Draws the small part of Markdown that Claude may use: bold and lists. */
export function RichText({ text }: { text: string }) {
  const blocks: ReactNode[] = [];
  let items: { text: string }[] = [];
  let ordered = false;
  let lines: string[] = [];
  const flush = () => {
    if (lines.length > 0) {
      blocks.push(<p key={blocks.length}>{inline(lines.join("\n"))}</p>);
      lines = [];
    }
    if (items.length > 0) {
      const List = ordered ? "ol" : "ul";
      blocks.push(
        <List key={blocks.length}>
          {items.map((item, i) => (
            <li key={i}>{inline(item.text)}</li>
          ))}
        </List>,
      );
      items = [];
    }
  };
  for (const line of text.split("\n")) {
    const item = /^\s*(?:([-*•])|\d+[.)])\s+(.*)$/.exec(line);
    if (item) {
      const isOrdered = !item[1];
      if (lines.length > 0 || (items.length > 0 && ordered !== isOrdered))
        flush();
      ordered = isOrdered;
      items.push({ text: item[2]! });
    } else if (line.trim() === "") {
      flush();
    } else {
      if (items.length > 0) flush();
      lines.push(line.replace(/^#+\s+/, ""));
    }
  }
  flush();
  return <div className="rich">{blocks}</div>;
}

const inline = (text: string): ReactNode[] =>
  text
    .split(/\*\*(.+?)\*\*/g)
    .map((part, i) => (i % 2 === 1 ? <strong key={i}>{part}</strong> : part));
