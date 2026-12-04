// Keep original lines for child descriptions, but ignore literal blocks when
// looking for Markdown headings and list markers.
function literalLines(lines: string[]) {
  let fence = "";
  let htmlEnd = "";
  let htmlBlock = false;
  return lines.map((line, index) => {
    if (htmlBlock) {
      htmlBlock = !!line.trim();
      if (htmlBlock) return true;
    }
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
    const tag = /^ {0,3}<(pre|script|style|textarea)(?=[\s>]|$)/i.exec(line);
    const delimiters = [
      ["<!--", "-->"],
      ["<?", "?>"],
      ["<![CDATA[", "]]>"],
    ];
    const opener = line.replace(/^ {0,3}/, "");
    const close = tag
      ? "</" + tag[1].toLowerCase() + ">"
      : (delimiters.find(([start]) => opener.startsWith(start))?.[1] ??
        (/^<![A-Z]/i.test(opener) ? ">" : ""));
    if (close) {
      if (!line.toLowerCase().includes(close)) htmlEnd = close;
      return true;
    }
    // CommonMark block tags continue through the next blank line.
    if (
      /^ {0,3}<\/?(?:address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|nav|noframes|ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul)(?=[\s/>]|$)/i.test(
        line,
      ) ||
      ((!index || !lines[index - 1].trim()) &&
        /^ {0,3}(?:<[a-z][\w-]*(?:\s+[a-z_:][\w.:-]*(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>`]+))?)*\s*\/?\s*>|<\/[a-z][\w-]*\s*>)\s*$/i.test(
          line,
        ))
    ) {
      htmlBlock = true;
      return true;
    }
    return false;
  });
}

const doneWhen = /^ {0,3}(?:#{1,6} +)?(?:\*\*)?Done when:?(?:\*\*)?:?\s*$/i;

// Locate the same list for delegation and split. Keep source line offsets so
// a child inherits the parent's spelling, indentation and continuations.
function checklistSource(lines: string[]) {
  const literal = literalLines(lines);
  const headings = lines.flatMap((line, i) =>
    !literal[i] && doneWhen.test(line) ? [i] : [],
  );
  if (headings.length !== 1) return;
  let end = headings[0] + 1;
  while (end < lines.length && !lines[end].trim()) end++;
  const start = end;
  const starts: number[] = [];
  let indent: number | undefined;
  let contentIndent = 0;
  while (end < lines.length) {
    const line = lines[end];
    if (!literal[end] && /^ {0,3}#{1,6} /.test(line)) break;
    const bullet =
      !literal[end] && /^( {0,3})(?:[-*+] |\d+[.)] )\s*\S/.exec(line);
    if (bullet && (indent === undefined || bullet[1].length === indent)) {
      indent = bullet[1].length;
      contentIndent = bullet[0].length - 1;
      starts.push(end);
    } else if (
      !starts.length ||
      (line.trim() &&
        line.search(/\S/) < contentIndent &&
        (literal[end] || !lines[end - 1].trim()))
    ) {
      break;
    }
    end++;
  }
  // The blank lines separating the next block belong to every child.
  while (end > start && !lines[end - 1].trim()) end--;
  if (starts.length)
    return {
      start,
      end,
      items: starts.map((i, n) => lines.slice(i, starts[n + 1] ?? end)),
    };
}

export function hasDoneWhen(description: string) {
  return !!checklistSource(description.split(/\r?\n/));
}

export function splitDescriptions(description: string, partition: number[][]) {
  const lines = description.split(/\r?\n/);
  const source = checklistSource(lines);
  if (!source || partition.length < 2) return;
  const { start, end, items } = source;
  const used = new Set<number>();
  const results: string[] = [];
  for (const group of partition) {
    if (!group.length) return;
    const own: string[] = [];
    for (const [index, n] of group.entries()) {
      if (!Number.isInteger(n) || n < 1 || n > items.length || used.has(n))
        return;
      used.add(n);
      const [marker, ...continuation] = items[n - 1];
      own.push(
        marker.replace(
          /^( *)(\d+)(?=[.)] )/,
          (_, indent) => indent + (index + 1),
        ),
        ...continuation,
      );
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
