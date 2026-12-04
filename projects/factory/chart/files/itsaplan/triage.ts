export function hasDoneWhen(description: string) {
  let fence = "";
  let heading = false;
  for (const line of description.split(/\r?\n/)) {
    const marker = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
    if (fence) {
      if (marker && marker[1].startsWith(fence) && !marker[2].trim())
        fence = "";
      continue;
    }
    if (marker) {
      fence = marker[1];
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
  if (/```|~~~|<\/?[a-z!]/i.test(description)) return;
  const lines = description.split(/\r?\n/);
  const headings = lines.flatMap((line, i) =>
    /^(?:#{1,6} +)?(?:\*\*)?Done when(?:\*\*)?:?\s*$/i.test(line) ? [i] : [],
  );
  if (headings.length !== 1 || partition.length < 2) return;
  const start = headings[0] + 1;
  let end = start;
  const items: string[][] = [];
  while (end < lines.length && !/^#{1,6} /.test(lines[end])) {
    const line = lines[end++];
    if (/^(?:[-*+] |\d+[.)] )\S/.test(line)) items.push([line]);
    else if (items.length && (/^\s/.test(line) || !line))
      items[items.length - 1].push(line);
    else if (line.trim()) return;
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
