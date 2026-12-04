// Keep original lines for child descriptions, but ignore literal blocks when
// looking for Markdown headings and list markers.
function literalLines(lines: string[]) {
  let fence = "";
  let htmlEnd = "";
  return lines.map((line) => {
    if (htmlEnd) {
      if (line.toLowerCase().includes(htmlEnd)) htmlEnd = "";
      return true;
    }
    const marker = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
    if (fence) {
      if (marker && marker[1].startsWith(fence) && !marker[2].trim())
        fence = "";
      return true;
    }
    if (marker) {
      fence = marker[1];
      return true;
    }
    const html = /^\s*<(pre|script|style|textarea)\b/i.exec(line);
    if (html || /^\s*<!--/.test(line)) {
      const close = html ? "</" + html[1].toLowerCase() + ">" : "-->";
      if (!line.toLowerCase().includes(close)) htmlEnd = close;
      return true;
    }
    return false;
  });
}

export function hasDoneWhen(description: string) {
  const lines = description.split(/\r?\n/);
  const literal = literalLines(lines);
  let heading = false;
  for (const [i, line] of lines.entries()) {
    if (literal[i]) {
      heading = false;
      continue;
    }
    if (!line.trim()) continue;
    if (heading && /^ {0,3}(?:[-*+] |\d+[.)] )\S/.test(line)) return true;
    heading = /^ {0,3}#{1,6} +Done when\s*$/i.test(line);
  }
  return false;
}

// A partition contains only 1-based item numbers. All child text is sliced
// from the authenticated parent description, including continuation lines.
export function splitDescriptions(description: string, partition: number[][]) {
  const lines = description.split(/\r?\n/);
  const literal = literalLines(lines);
  const headings = lines.flatMap((line, i) =>
    !literal[i] &&
    /^ {0,3}(?:#{1,6} +)?(?:\*\*)?Done when:?(?:\*\*)?:?\s*$/i.test(line)
      ? [i]
      : [],
  );
  if (headings.length !== 1 || partition.length < 2) return;
  let end = headings[0] + 1;
  let start = end;
  const items: string[][] = [];
  let indent: number | undefined;
  while (end < lines.length) {
    const line = lines[end];
    if (!literal[end] && /^ {0,3}#{1,6} /.test(line)) break;
    const bullet =
      !literal[end] && /^( {0,3})(?:[-*+] |\d+[.)] )\s*\S/.exec(line);
    if (bullet && (indent === undefined || bullet[1].length === indent)) {
      if (indent === undefined) start = end;
      indent = bullet[1].length;
      items.push([line]);
    } else if (items.length && (literal[end] || /^\s/.test(line) || !line)) {
      items[items.length - 1].push(line);
    } else if (items.length) {
      if (!lines[end - 1].trim()) break;
      items[items.length - 1].push(line);
    }
    end++;
  }
  const used = new Set<number>();
  const results: string[] = [];
  for (const group of partition) {
    if (!group.length) return;
    const own: string[] = [];
    for (const n of group) {
      if (!Number.isInteger(n) || n < 1 || n > items.length || used.has(n))
        return;
      used.add(n);
      own.push(...items[n - 1]);
    }
    results.push(
      [...lines.slice(0, start), ...own, ...lines.slice(end)].join("\n"),
    );
  }
  if (used.size === items.length)
    return {
      descriptions: results,
      checklist: items.map((lines) => lines.join("\n").trimEnd()),
    };
}
